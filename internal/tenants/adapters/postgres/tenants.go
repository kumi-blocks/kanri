package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type Store struct {
	db *pgtx.DB
}

var (
	_ domain.TenantRepository = (*Store)(nil)
	_ domain.TenantReader     = (*Store)(nil)
	_ domain.IdentityQueue    = (*Store)(nil)
)

func NewStore(db *pgtx.DB) *Store {
	return &Store{db: db}
}

func (s *Store) RunInTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.db.RunInTx(ctx, fn)
}

const tenantColumns = `id, name, status, status_reason, version, plan_id, plan_version, overrides, products,
    identity_desired_version, identity_applied_version, identity_attempts, identity_next_attempt_at, identity_pending_since,
    COALESCE(identity_last_error, ''), closed_at, purge_after, removed_at, created_at, updated_at`

func scanTenant(row pgx.CollectableRow) (domain.Tenant, error) {
	var t domain.Tenant
	var overrides, products []byte
	err := row.Scan(&t.ID, &t.Name, &t.Status, &t.StatusReason, &t.Version, &t.Plan.ID, &t.Plan.Version, &overrides, &products,
		&t.Identity.DesiredVersion, &t.Identity.AppliedVersion, &t.Identity.Attempts, &t.Identity.NextAttemptAt, &t.Identity.PendingSince,
		&t.Identity.LastError, &t.ClosedAt, &t.PurgeAfter, &t.RemovedAt, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return t, err
	}
	if err = json.Unmarshal(overrides, &t.Overrides); err != nil {
		return t, err
	}
	return t, json.Unmarshal(products, &t.Products)
}

func encodeContract(t domain.Tenant) (overrides, products []byte, err error) {
	if t.Overrides == nil {
		overrides = []byte("{}")
	} else if overrides, err = json.Marshal(t.Overrides); err != nil {
		return nil, nil, err
	}
	products, err = json.Marshal(t.Products)
	return overrides, products, err
}

func (s *Store) InsertTenant(ctx context.Context, t domain.Tenant) error {
	overrides, products, err := encodeContract(t)
	if err != nil {
		return fmt.Errorf("postgres: encode tenant: %w", err)
	}
	_, err = s.db.ReadQuerier(ctx).Exec(ctx, `INSERT INTO tenants (id, name, status, status_reason, version, plan_id, plan_version, overrides,
    products, identity_desired_version, identity_applied_version, identity_attempts, identity_next_attempt_at, identity_pending_since,
    created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		t.ID, t.Name, t.Status, t.StatusReason, t.Version, t.Plan.ID, t.Plan.Version, overrides, products,
		t.Identity.DesiredVersion, t.Identity.AppliedVersion, t.Identity.Attempts, t.Identity.NextAttemptAt, t.Identity.PendingSince,
		t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return fmt.Errorf("postgres: insert tenant: %w", err)
	}
	return nil
}

func (s *Store) LockTenant(ctx context.Context, id ids.UUID) (domain.Tenant, error) {
	return s.readTenant(ctx, id, " FOR UPDATE")
}

func (s *Store) GetTenant(ctx context.Context, id ids.UUID) (domain.Tenant, error) {
	return s.readTenant(ctx, id, "")
}

func (s *Store) readTenant(ctx context.Context, id ids.UUID, lock string) (domain.Tenant, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE id = $1 AND removed_at IS NULL`+lock, id)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("postgres: read tenant: %w", err)
	}
	t, err := pgx.CollectExactlyOneRow(rows, scanTenant)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, errs.Newf(domain.ErrTenantNotFound, "tenant %s does not exist", id)
	}
	if err != nil {
		return t, fmt.Errorf("postgres: read tenant: %w", err)
	}
	return t, nil
}

func (s *Store) UpdateTenant(ctx context.Context, t domain.Tenant) error {
	overrides, products, err := encodeContract(t)
	if err != nil {
		return fmt.Errorf("postgres: encode tenant: %w", err)
	}
	_, err = s.db.ReadQuerier(ctx).Exec(ctx, `UPDATE tenants SET name = $2, status = $3, status_reason = $4, version = $5, plan_id = $6,
    plan_version = $7, overrides = $8, products = $9, identity_desired_version = $10, identity_applied_version = $11,
    identity_attempts = $12, identity_next_attempt_at = $13, identity_pending_since = $14, identity_last_error = NULLIF($15, ''),
    closed_at = $16, purge_after = $17, updated_at = $18
WHERE id = $1`,
		t.ID, t.Name, t.Status, t.StatusReason, t.Version, t.Plan.ID, t.Plan.Version, overrides, products,
		t.Identity.DesiredVersion, t.Identity.AppliedVersion, t.Identity.Attempts, t.Identity.NextAttemptAt, t.Identity.PendingSince,
		t.Identity.LastError, t.ClosedAt, t.PurgeAfter, t.UpdatedAt)
	if err != nil {
		return fmt.Errorf("postgres: update tenant: %w", err)
	}
	return nil
}

func (s *Store) ListTenants(ctx context.Context, after ids.UUID, limit int) ([]domain.Tenant, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE removed_at IS NULL AND id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants: %w", err)
	}
	tenants, err := pgx.CollectRows(rows, scanTenant)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants: %w", err)
	}
	return tenants, nil
}

func (s *Store) ListLiveTenantIDs(ctx context.Context) ([]ids.UUID, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT id FROM tenants WHERE removed_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenant ids: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[ids.UUID])
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenant ids: %w", err)
	}
	return list, nil
}

func (s *Store) SaveCloseRequest(ctx context.Context, r domain.CloseRequest) error {
	_, err := s.db.ReadQuerier(ctx).Exec(ctx, `INSERT INTO close_requests (tenant_id, requested_by, reason, requested_at, expires_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id) DO UPDATE SET requested_by = EXCLUDED.requested_by, reason = EXCLUDED.reason,
    requested_at = EXCLUDED.requested_at, expires_at = EXCLUDED.expires_at`, r.TenantID, r.RequestedBy, r.Reason, r.RequestedAt, r.ExpiresAt)
	if err != nil {
		return fmt.Errorf("postgres: save close request: %w", err)
	}
	return nil
}

func (s *Store) LockCloseRequest(ctx context.Context, tenantID ids.UUID) (domain.CloseRequest, bool, error) {
	var r domain.CloseRequest
	err := s.db.ReadQuerier(ctx).QueryRow(ctx, `SELECT tenant_id, requested_by, reason, requested_at, expires_at FROM close_requests
WHERE tenant_id = $1 FOR UPDATE`, tenantID).Scan(&r.TenantID, &r.RequestedBy, &r.Reason, &r.RequestedAt, &r.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("postgres: read close request: %w", err)
	}
	return r, true, nil
}

func (s *Store) DeleteCloseRequest(ctx context.Context, tenantID ids.UUID) error {
	if _, err := s.db.ReadQuerier(ctx).Exec(ctx, `DELETE FROM close_requests WHERE tenant_id = $1`, tenantID); err != nil {
		return fmt.Errorf("postgres: delete close request: %w", err)
	}
	return nil
}

func (s *Store) ClaimPendingIdentities(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.Tenant, error) {
	var claimed []domain.Tenant
	err := s.db.RunInTx(ctx, func(ctx context.Context) error {
		q := s.db.ReadQuerier(ctx)
		rows, err := q.Query(ctx, `SELECT `+tenantColumns+` FROM tenants
WHERE identity_desired_version > identity_applied_version AND identity_next_attempt_at <= $1 AND removed_at IS NULL
ORDER BY identity_next_attempt_at LIMIT $2 FOR UPDATE SKIP LOCKED`, now, limit)
		if err != nil {
			return err
		}
		if claimed, err = pgx.CollectRows(rows, scanTenant); err != nil {
			return err
		}
		for _, t := range claimed {
			if _, err = q.Exec(ctx, `UPDATE tenants SET identity_next_attempt_at = $2 WHERE id = $1`, t.ID, now.Add(lease)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: claim pending identities: %w", err)
	}
	return claimed, nil
}

func (s *Store) ReadIdentityLag(ctx context.Context, now time.Time) (int, time.Duration, error) {
	var pending int
	var oldest *time.Time
	err := s.db.ReadQuerier(ctx).QueryRow(ctx, `SELECT count(*), min(identity_pending_since) FROM tenants
WHERE identity_desired_version > identity_applied_version AND removed_at IS NULL`).Scan(&pending, &oldest)
	if err != nil {
		return 0, 0, fmt.Errorf("postgres: read identity lag: %w", err)
	}
	if oldest == nil {
		return pending, 0, nil
	}
	return pending, now.Sub(*oldest), nil
}

// ResolveTenant is the kumi-auth resolver of Kanri: the platform tenant and every tenant Kanri knows.
type Resolver struct {
	store    *Store
	platform ids.UUID
}

func NewResolver(store *Store, platform ids.UUID) *Resolver {
	return &Resolver{store: store, platform: platform}
}

func (r *Resolver) Resolve(ctx context.Context, id ids.UUID) (tenancy.Tenant, error) {
	if id == r.platform {
		return tenancy.Tenant{ID: id}, nil
	}
	if _, err := r.store.GetTenant(ctx, id); err != nil {
		if errs.HasCode(err, domain.ErrTenantNotFound) {
			return tenancy.Tenant{}, errs.New(errs.TenantNotResolved, "unknown tenant")
		}
		return tenancy.Tenant{}, err
	}
	return tenancy.Tenant{ID: id}, nil
}
