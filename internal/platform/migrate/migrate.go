// Package migrate applies the Kanri migrations with goose: one schema, the first of the connection's search_path,
// with a session lock so two replicas never migrate at once.
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kumi-blocks/libs/kumi-store/go/postgres"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

type MigrationStatus struct {
	Version   int64
	Name      string
	Applied   bool
	AppliedAt time.Time
}

type Migrator struct {
	db       *sql.DB
	appRole  string
	provider *goose.Provider
}

// New prepares the migrations of the source. appRole is the role the service runs with, granted the rows of the tables;
// empty when the service runs as their owner, as KUMI_ENV=local does.
func New(databaseURL, appRole string, source fs.FS) (*Migrator, error) {
	config, err := postgres.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	sub, err := fs.Sub(source, "kanri")
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("create migration lock: %w", err)
	}
	db := stdlib.OpenDB(*config)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, sub, goose.WithDisableGlobalRegistry(true), goose.WithSessionLocker(locker))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create migration provider: %w", err), db.Close())
	}
	return &Migrator{db: db, appRole: appRole, provider: provider}, nil
}

func (m *Migrator) Up(ctx context.Context) error {
	return errors.Join(m.up(ctx), m.db.Close())
}

func (m *Migrator) up(ctx context.Context) error {
	if m.appRole != "" {
		if err := checkAppRole(ctx, m.db, m.appRole); err != nil {
			return err
		}
	}
	if _, err := m.provider.Up(ctx); err != nil {
		return err
	}
	if m.appRole == "" {
		return nil
	}
	return grantAccess(ctx, m.db, m.appRole)
}

func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	statuses, err := m.provider.Status(ctx)
	if err != nil {
		return nil, errors.Join(err, m.db.Close())
	}
	out := make([]MigrationStatus, 0, len(statuses))
	for _, s := range statuses {
		out = append(out, MigrationStatus{Version: s.Source.Version, Name: s.Source.Path,
			Applied: s.State == goose.StateApplied, AppliedAt: s.AppliedAt})
	}
	return out, m.db.Close()
}
