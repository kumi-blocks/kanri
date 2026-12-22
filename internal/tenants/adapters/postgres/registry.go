package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-events/go/relay"
	"github.com/kumi-blocks/libs/kumi-store/go/outbox"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	tryLockPublication = "SELECT pg_try_advisory_xact_lock(hashtextextended('kanri.registry.publication', 0))"
	aggregateTenant    = "tenant"
)

// Registry is the outbox of kanri.tenant.v1 and its publication state. Only one replica publishes at a time, under
// an advisory lock, so the single partition gets one order (ADR 13 section 4). The relay also publishes the
// kanri.audit.v1 facts of the same outbox, each to its row's topic; the pending check and published_version only look
// at tenants and at the registry topic, so an audit fact never holds the heartbeat nor moves a tenant's version.
type Registry struct {
	db          *pgtx.DB
	topic       string
	maxAttempts int
}

var (
	_ domain.RegistryOutbox      = (*Registry)(nil)
	_ domain.RegistryPublication = (*Registry)(nil)
	_ relay.Source               = (*Registry)(nil)
)

func NewRegistry(db *pgtx.DB, topic string) *Registry {
	return &Registry{db: db, topic: topic, maxAttempts: relay.DefaultMaxAttempts}
}

// AppendTenantEvent writes the event in the outbox, with the trace and the actor of the change in its headers.
func (r *Registry) AppendTenantEvent(ctx context.Context, t domain.Tenant, eventType string, actor domain.Actor) error {
	tx, err := pgtx.ReadTx(ctx)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(t.BuildRecord())
	if err != nil {
		return fmt.Errorf("postgres: encode tenant record: %w", err)
	}
	headers, err := cloudevent.BuildHeaders(ctx, cloudevent.Actor(actor))
	if err != nil {
		return fmt.Errorf("postgres: build headers of the tenant event: %w", err)
	}
	msg := outbox.Message{
		ID: ids.NewV7(), TenantID: t.ID, AggregateType: aggregateTenant, AggregateID: t.ID.String(), AggregateVersion: t.Version,
		EventType: eventType, Topic: r.topic, Headers: headers, Payload: payload,
	}
	if err := outbox.Write(tenancy.WithTenant(ctx, tenancy.Tenant{ID: t.ID}), tx, msg); err != nil {
		return fmt.Errorf("postgres: write tenant event: %w", err)
	}
	return nil
}

// ProcessBatch is the relay.Source: the relay of the kumi-events lib publishes and marks under the publication lock.
func (r *Registry) ProcessBatch(ctx context.Context, fn func(context.Context, relay.Batch) error) error {
	_, err := r.RunLocked(ctx, func(ctx context.Context) error {
		tx, err := pgtx.ReadTx(ctx)
		if err != nil {
			return err
		}
		return fn(ctx, registryBatch{tx: tx, topic: r.topic})
	})
	return err
}

func (r *Registry) RunLocked(ctx context.Context, fn func(ctx context.Context) error) (bool, error) {
	var locked bool
	err := r.db.RunInTx(ctx, func(ctx context.Context) error {
		tx, err := pgtx.ReadTx(ctx)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, tryLockPublication).Scan(&locked); err != nil {
			return fmt.Errorf("postgres: lock registry publication: %w", err)
		}
		if !locked {
			return nil
		}
		return fn(ctx)
	})
	return locked, err
}

// HasUnpublishedTenants also counts a tenant whose event the relay gave up on: the heartbeat tells consumers they know
// every change, so it waits until the audit of the topic publishes that tenant again (ADR 41 section 3).
func (r *Registry) HasUnpublishedTenants(ctx context.Context) (bool, error) {
	var pending bool
	err := r.db.ReadQuerier(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE removed_at IS NULL AND version > published_version)
    OR EXISTS (SELECT 1 FROM outbox WHERE published_at IS NULL AND topic = $1 AND attempts < $2)`, r.topic, r.maxAttempts).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("postgres: read unpublished tenants: %w", err)
	}
	return pending, nil
}

func (r *Registry) ListRecordedVersions(ctx context.Context) ([]domain.RecordedVersion, error) {
	rows, err := r.db.ReadQuerier(ctx).Query(ctx, `SELECT t.id, t.version, t.removed_at IS NOT NULL, EXISTS (
    SELECT 1 FROM outbox o WHERE o.tenant_id = t.id AND o.topic = $1 AND o.published_at IS NULL AND o.attempts < $2 AND o.aggregate_version = t.version)
FROM tenants t ORDER BY t.id`, r.topic, r.maxAttempts)
	if err != nil {
		return nil, fmt.Errorf("postgres: list recorded versions: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.RecordedVersion, error) {
		var v domain.RecordedVersion
		return v, row.Scan(&v.TenantID, &v.Version, &v.Removed, &v.Queued)
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: list recorded versions: %w", err)
	}
	return list, nil
}

func (r *Registry) ListPublishedVersions(ctx context.Context) ([]domain.PublishedVersion, error) {
	rows, err := r.db.ReadQuerier(ctx).Query(ctx, `SELECT id, published_version, removed_at IS NOT NULL FROM tenants WHERE published_version > 0 ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list published versions: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PublishedVersion, error) {
		var v domain.PublishedVersion
		return v, row.Scan(&v.TenantID, &v.Version, &v.Removed)
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: list published versions: %w", err)
	}
	return list, nil
}

func (r *Registry) ListDueRemovals(ctx context.Context, now time.Time) ([]ids.UUID, error) {
	rows, err := r.db.ReadQuerier(ctx).Query(ctx, `SELECT id FROM tenants
WHERE status = 'closed' AND removed_at IS NULL AND purge_after <= $1 AND published_version = version ORDER BY purge_after`, now)
	if err != nil {
		return nil, fmt.Errorf("postgres: list due removals: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[ids.UUID])
	if err != nil {
		return nil, fmt.Errorf("postgres: list due removals: %w", err)
	}
	return list, nil
}

func (r *Registry) MarkRemoved(ctx context.Context, id ids.UUID, now time.Time) error {
	if _, err := r.db.ReadQuerier(ctx).Exec(ctx, `UPDATE tenants SET removed_at = $2, updated_at = $2 WHERE id = $1`, id, now); err != nil {
		return fmt.Errorf("postgres: mark tenant removed: %w", err)
	}
	return nil
}

type registryBatch struct {
	tx    pgx.Tx
	topic string
}

func (b registryBatch) FetchPending(ctx context.Context, limit, maxAttempts int, heldAggregates []string) ([]outbox.Message, error) {
	return outbox.FetchRetryable(ctx, b.tx, limit, maxAttempts, heldAggregates...)
}

func (b registryBatch) DeletePublishedBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	return outbox.DeletePublishedBefore(ctx, b.tx, cutoff, limit)
}

func (b registryBatch) CountBacklog(ctx context.Context, maxAttempts int) (outbox.Backlog, error) {
	return outbox.CountBacklog(ctx, b.tx, maxAttempts)
}

// MarkPublished also moves published_version, in the same transaction: the checkpoint digest is built from it, so it
// reflects what the topic has and not what the database has.
func (b registryBatch) MarkPublished(ctx context.Context, messageIDs ...ids.UUID) error {
	if err := outbox.MarkPublished(ctx, b.tx, messageIDs...); err != nil {
		return err
	}
	_, err := b.tx.Exec(ctx, `UPDATE tenants t SET published_version = o.version
FROM (SELECT tenant_id, max(aggregate_version) AS version FROM outbox WHERE id = ANY($1) AND topic = $2 GROUP BY tenant_id) o
WHERE o.tenant_id = t.id AND o.version > t.published_version`, messageIDs, b.topic)
	if err != nil {
		return fmt.Errorf("postgres: move published version: %w", err)
	}
	return nil
}

func (b registryBatch) MarkFailed(ctx context.Context, id ids.UUID, cause error) error {
	return outbox.MarkFailed(ctx, b.tx, id, cause)
}
