//go:build integration

package integration

import (
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"

	"github.com/kumi-blocks/kanri/internal/platform/migrate"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	tenantspg "github.com/kumi-blocks/kanri/internal/tenants/adapters/postgres"
	"github.com/kumi-blocks/kanri/migrations"
)

// readOldMigrations is what the binary before 00003 has.
func readOldMigrations(t *testing.T) fs.FS {
	t.Helper()
	out := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "kanri/0000[12]_*.sql")
	if err != nil || len(files) != 2 {
		t.Fatalf("migrations = %v %v", files, err)
	}
	for _, name := range files {
		raw, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = &fstest.MapFile{Data: raw}
	}
	return out
}

const (
	liveTenant    = "0190c0de-0000-7000-8000-00000000000a"
	removedTenant = "0190c0de-0000-7000-8000-00000000000b"
)

func migrateUp(t *testing.T, databaseURL string, source fs.FS) {
	t.Helper()
	migrator, err := migrate.New(databaseURL, pgtest.AppRole, source)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrator.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func insertOldTenants(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO plans (id, name, created_at) VALUES ('starter', 'Starter', now())`,
		`INSERT INTO plan_versions (plan_id, version, products, created_at) VALUES
    ('starter', 1, '{"kura":{"rate":null,"resource_limits":{"ledgers":5},"meters":[]},"nagare":{"rate":null,"resource_limits":{"webhooks":3},"meters":[]}}', now())`,
		`INSERT INTO tenants (id, name, status, plan_id, plan_version, overrides, products, version, published_version, identity_desired_version,
    identity_applied_version, identity_next_attempt_at, created_at, updated_at, removed_at)
SELECT v.id::uuid, 'Acme', v.status, 'starter', 1, '{"nagare":{"resource_limits":{"webhooks":9}}}',
    '{"kura":{"rate":null,"resource_limits":{"ledgers":5},"usage_blocked":false},"nagare":{"rate":null,"resource_limits":{"webhooks":9},"usage_blocked":false},"kiroku":{"rate":null,"resource_limits":{},"usage_blocked":false}}',
    7, 7, 1, 1, now(), '2026-03-01T10:20:30.123456Z', now(), v.removed_at::timestamptz
FROM (VALUES ('` + liveTenant + `', 'active', NULL), ('` + removedTenant + `', 'closed', '2026-11-01T00:00:00Z')) v (id, status, removed_at)`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheMigrationKeepsWhatATenantHas upgrades a database with tenants that had Nagare and Kiroku as products: both
// stay on since the tenant was created, with their limits, and the new version makes the audit of the topic publish it.
func TestTheMigrationKeepsWhatATenantHas(t *testing.T) {
	db, err := postgresServer.CreateDatabase(t.Context(), "kanri_upgrade")
	if err != nil {
		t.Fatal(err)
	}
	migrateUp(t, db.AdminURL, readOldMigrations(t))
	pool, err := pgxpool.New(t.Context(), db.AdminURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	insertOldTenants(t, pool)
	migrateUp(t, db.AdminURL, migrations.FS)

	tenant, err := tenantspg.NewStore(pgtx.New(pool)).GetTenant(t.Context(), mustParse(liveTenant))
	if err != nil {
		t.Fatal(err)
	}
	checkMigratedRecord(t, tenant.BuildRecord())
	if len(tenant.Overrides) != 0 {
		t.Fatalf("overrides = %v", tenant.Overrides)
	}
	var version, limit int
	if err = pool.QueryRow(t.Context(), `SELECT (SELECT version FROM tenants WHERE id = $1),
    (SELECT (extensions->'nagare'->'resource_limits'->>'webhooks')::int FROM plan_versions WHERE NOT products ? 'nagare')`, removedTenant).Scan(&version, &limit); err != nil {
		t.Fatal(err)
	}
	if version != 7 || limit != 3 {
		t.Fatalf("version of the removed tenant = %d, nagare limit of the plan = %d", version, limit)
	}
}

func checkMigratedRecord(t *testing.T, record registry.Record) {
	t.Helper()
	if err := record.Validate(); err != nil || record.Version != 8 || len(record.Products) != 1 || len(record.Extensions) != 2 {
		t.Fatalf("record = %+v %v", record, err)
	}
	created := time.Date(2026, 3, 1, 10, 20, 30, 123456000, time.UTC)
	for _, name := range []string{"nagare", "kiroku"} {
		if !record.IsExtensionOn(name, created) || record.IsExtensionOn(name, created.Add(-time.Microsecond)) || !record.IsExtensionOn(name, time.Now()) {
			t.Fatalf("%s = %+v, want on since the tenant was created", name, record.Extensions[name])
		}
	}
	if record.Extensions["nagare"].ResourceLimits["webhooks"] != 9 {
		t.Fatalf("nagare limits = %v", record.Extensions["nagare"].ResourceLimits)
	}
}
