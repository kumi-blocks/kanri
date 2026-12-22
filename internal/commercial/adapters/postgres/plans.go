package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
)

type Store struct {
	db *pgtx.DB
}

var (
	_ domain.PlanRepository = (*Store)(nil)
	_ domain.PlanReader     = (*Store)(nil)
)

func NewStore(db *pgtx.DB) *Store {
	return &Store{db: db}
}

func (s *Store) RunInTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.db.RunInTx(ctx, fn)
}

func (s *Store) InsertPlan(ctx context.Context, p domain.Plan) error {
	_, err := s.db.ReadQuerier(ctx).Exec(ctx, `INSERT INTO plans (id, name, latest_version, created_at) VALUES ($1, $2, 0, $3)`, p.ID, p.Name, p.CreatedAt)
	if pgtx.IsUniqueViolation(err) {
		return errs.Newf(domain.ErrPlanExists, "plan %s already exists", p.ID)
	}
	if err != nil {
		return fmt.Errorf("postgres: insert plan: %w", err)
	}
	return nil
}

func (s *Store) LockPlan(ctx context.Context, id string) (domain.Plan, error) {
	return s.readPlan(ctx, id, " FOR UPDATE")
}

func (s *Store) readPlan(ctx context.Context, id, lock string) (domain.Plan, error) {
	var p domain.Plan
	err := s.db.ReadQuerier(ctx).QueryRow(ctx, `SELECT id, name, latest_version, created_at FROM plans WHERE id = $1`+lock, id).
		Scan(&p.ID, &p.Name, &p.LatestVersion, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errs.Newf(domain.ErrPlanNotFound, "plan %s does not exist", id)
	}
	if err != nil {
		return p, fmt.Errorf("postgres: read plan: %w", err)
	}
	return p, nil
}

func (s *Store) InsertPlanVersion(ctx context.Context, v domain.PlanVersion) error {
	products, err := json.Marshal(v.Products)
	if err != nil {
		return fmt.Errorf("postgres: encode plan products: %w", err)
	}
	extensions, err := json.Marshal(v.Extensions)
	if err != nil {
		return fmt.Errorf("postgres: encode plan extensions: %w", err)
	}
	q := s.db.ReadQuerier(ctx)
	if _, err = q.Exec(ctx, `INSERT INTO plan_versions (plan_id, version, products, extensions, created_at) VALUES ($1, $2, $3, $4, $5)`,
		v.PlanID, v.Version, products, extensions, v.CreatedAt); err != nil {
		return fmt.Errorf("postgres: insert plan version: %w", err)
	}
	if _, err = q.Exec(ctx, `UPDATE plans SET latest_version = $2 WHERE id = $1`, v.PlanID, v.Version); err != nil {
		return fmt.Errorf("postgres: update plan version: %w", err)
	}
	return nil
}

func (s *Store) GetPlan(ctx context.Context, id string) (domain.Plan, []domain.PlanVersion, error) {
	p, err := s.readPlan(ctx, id, "")
	if err != nil {
		return p, nil, err
	}
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT plan_id, version, products, extensions, created_at FROM plan_versions WHERE plan_id = $1 ORDER BY version`, id)
	if err != nil {
		return p, nil, fmt.Errorf("postgres: list plan versions: %w", err)
	}
	versions, err := pgx.CollectRows(rows, scanVersion)
	if err != nil {
		return p, nil, fmt.Errorf("postgres: list plan versions: %w", err)
	}
	return p, versions, nil
}

func (s *Store) ListPlans(ctx context.Context) ([]domain.Plan, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT id, name, latest_version, created_at FROM plans ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list plans: %w", err)
	}
	plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Plan, error) {
		var p domain.Plan
		return p, row.Scan(&p.ID, &p.Name, &p.LatestVersion, &p.CreatedAt)
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: list plans: %w", err)
	}
	return plans, nil
}

func (s *Store) GetPlanVersion(ctx context.Context, id string, version int) (domain.PlanVersion, error) {
	rows, err := s.db.ReadQuerier(ctx).Query(ctx, `SELECT plan_id, version, products, extensions, created_at FROM plan_versions WHERE plan_id = $1 AND version = $2`, id, version)
	if err != nil {
		return domain.PlanVersion{}, fmt.Errorf("postgres: read plan version: %w", err)
	}
	v, err := pgx.CollectExactlyOneRow(rows, scanVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, errs.Newf(domain.ErrPlanNotFound, "plan %s has no version %d", id, version)
	}
	if err != nil {
		return v, fmt.Errorf("postgres: read plan version: %w", err)
	}
	return v, nil
}

func scanVersion(row pgx.CollectableRow) (domain.PlanVersion, error) {
	var v domain.PlanVersion
	var products, extensions []byte
	if err := row.Scan(&v.PlanID, &v.Version, &products, &extensions, &v.CreatedAt); err != nil {
		return v, err
	}
	return v, errors.Join(json.Unmarshal(products, &v.Products), json.Unmarshal(extensions, &v.Extensions))
}
