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

	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type Store struct {
	db *pgtx.DB
}

var (
	_ domain.LicenseRepository = (*Store)(nil)
	_ domain.LicenseReader     = (*Store)(nil)
)

func NewStore(db *pgtx.DB) *Store {
	return &Store{db: db}
}

const licenseColumns = `id, tenant_id, kid, claims, token, tenants_file, to_char(contract_ends_on, 'YYYY-MM-DD'), origin, reason,
    created_by, created_at, superseded_by, cancelled_at, cancelled_by, cancel_reason`

func scanLicense(row pgx.CollectableRow) (domain.License, error) {
	var l domain.License
	var claims []byte
	var endsOn *string
	err := row.Scan(&l.ID, &l.TenantID, &l.KeyID, &claims, &l.Token, &l.TenantsFile, &endsOn, &l.Origin, &l.Reason,
		&l.CreatedBy, &l.CreatedAt, &l.SupersededBy, &l.CancelledAt, &l.CancelledBy, &l.CancelReason)
	if err != nil {
		return l, err
	}
	if endsOn != nil {
		l.ContractEndsOn = new(tenants.Date(*endsOn))
	}
	return l, json.Unmarshal(claims, &l.Claims)
}

func (s *Store) SupersedeCurrent(ctx context.Context, tenantID, by ids.UUID) error {
	_, err := s.db.ReadQuerier(ctx).Exec(ctx, `UPDATE licenses SET superseded_by = $2
WHERE tenant_id = $1 AND superseded_by IS NULL AND cancelled_at IS NULL`, tenantID, by)
	if err != nil {
		return fmt.Errorf("postgres: supersede license: %w", err)
	}
	return nil
}

func (s *Store) InsertLicense(ctx context.Context, l domain.License) error {
	claims, err := json.Marshal(l.Claims)
	if err != nil {
		return fmt.Errorf("postgres: encode license claims: %w", err)
	}
	var endsOn *string
	if l.ContractEndsOn != nil {
		endsOn = new(string(*l.ContractEndsOn))
	}
	_, err = s.db.ReadQuerier(ctx).Exec(ctx, `INSERT INTO licenses (id, tenant_id, kid, claims, token, tenants_file, not_before, expires_at,
    contract_ends_on, origin, reason, created_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		l.ID, l.TenantID, l.KeyID, claims, l.Token, l.TenantsFile, l.Claims.NotBefore, l.Claims.ExpiresAt, endsOn, l.Origin, l.Reason,
		l.CreatedBy, l.CreatedAt)
	if pgtx.IsUniqueViolation(err) {
		return errs.Newf(errs.Conflict, "license %s is already registered", l.ID)
	}
	if err != nil {
		return fmt.Errorf("postgres: insert license: %w", err)
	}
	return nil
}

func (s *Store) GetLicense(ctx context.Context, tenantID, id ids.UUID) (domain.License, error) {
	return s.readLicense(ctx, tenantID, id, "")
}

func (s *Store) LockLicense(ctx context.Context, tenantID, id ids.UUID) (domain.License, error) {
	return s.readLicense(ctx, tenantID, id, " FOR UPDATE")
}

func (s *Store) readLicense(ctx context.Context, tenantID, id ids.UUID, lock string) (domain.License, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT `+licenseColumns+` FROM licenses WHERE tenant_id = $1 AND id = $2`+lock, tenantID, id)
	if err != nil {
		return domain.License{}, fmt.Errorf("postgres: read license: %w", err)
	}
	l, err := pgx.CollectExactlyOneRow(rows, scanLicense)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, errs.Newf(domain.ErrLicenseNotFound, "the tenant has no license %s", id)
	}
	if err != nil {
		return l, fmt.Errorf("postgres: read license: %w", err)
	}
	return l, nil
}

func (s *Store) SaveCancellation(ctx context.Context, l domain.License) error {
	_, err := s.db.ReadQuerier(ctx).Exec(ctx, `UPDATE licenses SET cancelled_at = $3, cancelled_by = $4, cancel_reason = $5
WHERE tenant_id = $1 AND id = $2`, l.TenantID, l.ID, l.CancelledAt, l.CancelledBy, l.CancelReason)
	if err != nil {
		return fmt.Errorf("postgres: cancel license: %w", err)
	}
	return nil
}

func (s *Store) ListTenantLicenses(ctx context.Context, tenantID ids.UUID) ([]domain.License, error) {
	return s.listLicenses(ctx, `SELECT `+licenseColumns+` FROM licenses WHERE tenant_id = $1 ORDER BY created_at DESC, id DESC`, tenantID)
}

func (s *Store) ListCurrentUntil(ctx context.Context, until time.Time) ([]domain.License, error) {
	return s.listLicenses(ctx, `SELECT `+licenseColumns+` FROM licenses
WHERE superseded_by IS NULL AND cancelled_at IS NULL AND expires_at <= $1
    AND EXISTS (SELECT 1 FROM tenants t WHERE t.id = licenses.tenant_id AND t.status <> 'closed')
ORDER BY expires_at, id`, until)
}

func (s *Store) listLicenses(ctx context.Context, query string, args ...any) ([]domain.License, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres: list licenses: %w", err)
	}
	list, err := pgx.CollectRows(rows, scanLicense)
	if err != nil {
		return nil, fmt.Errorf("postgres: list licenses: %w", err)
	}
	return list, nil
}
