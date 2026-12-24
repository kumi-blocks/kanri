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
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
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

const tenantColumns = `id, name, kind, status, status_reason, version, plan_id, plan_version, to_char(contract_ends_on, 'YYYY-MM-DD'),
    overrides, products, extensions,
    identity_desired_version, identity_applied_version, identity_attempts, identity_next_attempt_at, identity_pending_since,
    COALESCE(identity_last_error, ''), closed_at, purge_after, removed_at, created_at, updated_at`

func scanTenant(row pgx.CollectableRow) (domain.Tenant, error) {
	var t domain.Tenant
	var planID, endsOn *string
	var planVersion *int
	var overrides, products, extensions []byte
	err := row.Scan(&t.ID, &t.Name, &t.Kind, &t.Status, &t.StatusReason, &t.Version, &planID, &planVersion, &endsOn,
		&overrides, &products, &extensions,
		&t.Identity.DesiredVersion, &t.Identity.AppliedVersion, &t.Identity.Attempts, &t.Identity.NextAttemptAt, &t.Identity.PendingSince,
		&t.Identity.LastError, &t.ClosedAt, &t.PurgeAfter, &t.RemovedAt, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return t, err
	}
	if planID != nil && planVersion != nil {
		t.Plan = &registry.PlanRef{ID: *planID, Version: *planVersion}
	}
	if endsOn != nil {
		t.ContractEndsOn = new(domain.Date(*endsOn))
	}
	return t, errors.Join(json.Unmarshal(overrides, &t.Overrides), json.Unmarshal(products, &t.Products), json.Unmarshal(extensions, &t.Extensions))
}

// contractRow is the columns of the contract as they are written.
type contractRow struct {
	planID      *string
	planVersion *int
	endsOn      *string
	overrides   []byte
	products    []byte
	extensions  []byte
}

func encodeContract(t domain.Tenant) (contractRow, error) {
	row := contractRow{overrides: []byte("{}")}
	if t.Plan != nil {
		row.planID, row.planVersion = &t.Plan.ID, &t.Plan.Version
	}
	if t.ContractEndsOn != nil {
		row.endsOn = new(string(*t.ContractEndsOn))
	}
	var err error
	if t.Overrides != nil {
		if row.overrides, err = json.Marshal(t.Overrides); err != nil {
			return row, fmt.Errorf("postgres: encode tenant: %w", err)
		}
	}
	if row.products, err = json.Marshal(t.Products); err != nil {
		return row, fmt.Errorf("postgres: encode tenant: %w", err)
	}
	if row.extensions, err = json.Marshal(t.Extensions); err != nil {
		return row, fmt.Errorf("postgres: encode tenant: %w", err)
	}
	return row, nil
}

const insertTenant = `INSERT INTO tenants (id, name, kind, status, status_reason, version, plan_id, plan_version, contract_ends_on,
    overrides, products, extensions, identity_desired_version, identity_applied_version, identity_attempts, identity_next_attempt_at,
    identity_pending_since, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`

func (s *Store) InsertTenant(ctx context.Context, t domain.Tenant) error {
	_, err := s.insertTenant(ctx, t, insertTenant)
	return err
}

// InsertPlatformTenant leaves the row that is there; another platform tenant in the database is an error, since the
// license and the trail of Kumi belong to one.
func (s *Store) InsertPlatformTenant(ctx context.Context, t domain.Tenant) (bool, error) {
	inserted, err := s.insertTenant(ctx, t, insertTenant+` ON CONFLICT DO NOTHING`)
	if err != nil || inserted {
		return inserted, err
	}
	stored, err := s.GetTenant(ctx, t.ID)
	if err != nil {
		return false, fmt.Errorf("postgres: another platform tenant is recorded, not %s: %w", t.ID, err)
	}
	if stored.Kind != t.Kind {
		return false, fmt.Errorf("postgres: tenant %s is recorded as %s, not as %s", t.ID, stored.Kind, t.Kind)
	}
	return false, nil
}

func (s *Store) insertTenant(ctx context.Context, t domain.Tenant, query string) (bool, error) {
	c, err := encodeContract(t)
	if err != nil {
		return false, err
	}
	tag, err := s.db.ReadQuerier(ctx).Exec(ctx, query,
		t.ID, t.Name, t.Kind, t.Status, t.StatusReason, t.Version, c.planID, c.planVersion, c.endsOn, c.overrides, c.products, c.extensions,
		t.Identity.DesiredVersion, t.Identity.AppliedVersion, t.Identity.Attempts, t.Identity.NextAttemptAt, t.Identity.PendingSince,
		t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return false, fmt.Errorf("postgres: insert tenant: %w", err)
	}
	return tag.RowsAffected() == 1, nil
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

// UpdateTenant never writes kind: it does not change once the tenant exists.
func (s *Store) UpdateTenant(ctx context.Context, t domain.Tenant) error {
	c, err := encodeContract(t)
	if err != nil {
		return err
	}
	_, err = s.db.ReadQuerier(ctx).Exec(ctx, `UPDATE tenants SET name = $2, status = $3, status_reason = $4, version = $5, plan_id = $6,
    plan_version = $7, contract_ends_on = $8, overrides = $9, products = $10, extensions = $11, identity_desired_version = $12,
    identity_applied_version = $13, identity_attempts = $14, identity_next_attempt_at = $15, identity_pending_since = $16,
    identity_last_error = NULLIF($17, ''), closed_at = $18, purge_after = $19, updated_at = $20
WHERE id = $1`,
		t.ID, t.Name, t.Status, t.StatusReason, t.Version, c.planID, c.planVersion, c.endsOn, c.overrides, c.products, c.extensions,
		t.Identity.DesiredVersion, t.Identity.AppliedVersion, t.Identity.Attempts, t.Identity.NextAttemptAt, t.Identity.PendingSince,
		t.Identity.LastError, t.ClosedAt, t.PurgeAfter, t.UpdatedAt)
	if err != nil {
		return fmt.Errorf("postgres: update tenant: %w", err)
	}
	return nil
}

func (s *Store) ListTenants(ctx context.Context, after ids.UUID, limit int) ([]domain.Tenant, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT `+tenantColumns+` FROM tenants
WHERE removed_at IS NULL AND kind <> 'platform' AND id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants: %w", err)
	}
	tenants, err := pgx.CollectRows(rows, scanTenant)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants: %w", err)
	}
	return tenants, nil
}

func (s *Store) ListTenantsByID(ctx context.Context, list []ids.UUID) ([]domain.Tenant, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE removed_at IS NULL AND id = ANY($1)`, list)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants by id: %w", err)
	}
	tenants, err := pgx.CollectRows(rows, scanTenant)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tenants by id: %w", err)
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

func (s *Store) ListOverdueErasures(ctx context.Context, now time.Time) ([]domain.OverdueErasure, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT id, purge_after FROM tenants
WHERE status = 'closed' AND removed_at IS NULL AND purge_after <= $1 ORDER BY purge_after`, now)
	if err != nil {
		return nil, fmt.Errorf("postgres: list overdue erasures: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OverdueErasure])
	if err != nil {
		return nil, fmt.Errorf("postgres: list overdue erasures: %w", err)
	}
	return list, nil
}

// Resolver is the kumi-auth resolver of Kanri: every tenant it knows, the platform one included.
type Resolver struct {
	store *Store
}

func NewResolver(store *Store) *Resolver {
	return &Resolver{store: store}
}

func (r *Resolver) Resolve(ctx context.Context, id ids.UUID) (tenancy.Tenant, error) {
	if _, err := r.store.GetTenant(ctx, id); err != nil {
		if errs.HasCode(err, domain.ErrTenantNotFound) {
			return tenancy.Tenant{}, errs.New(errs.TenantNotResolved, "unknown tenant")
		}
		return tenancy.Tenant{}, err
	}
	return tenancy.Tenant{ID: id}, nil
}
