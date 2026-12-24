//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"

	"github.com/kumi-blocks/kanri/internal/platform/migrate"
	"github.com/kumi-blocks/kanri/migrations"
)

const insufficientPrivilege = "42501"

// TestTheServiceDoesNotOwnItsTables upgrades a database from the time when the service ran as the owner: the
// application role gets the rows, and neither the tables nor the migrations.
func TestTheServiceDoesNotOwnItsTables(t *testing.T) {
	db, err := postgresServer.CreateDatabase(t.Context(), "kanri_roles")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"", pgtest.AppRole} {
		if err = migrateAs(t, db.AdminURL, role); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.Connect(t.Context(), db.AppURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	if _, err = conn.Exec(t.Context(), "SELECT count(*) FROM tenants"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"DROP TABLE tenants", "ALTER TABLE tenants ADD COLUMN x int", "TRUNCATE tenants CASCADE",
		"CREATE TABLE intruder (id int)", "SELECT * FROM goose_db_version", "DELETE FROM goose_db_version",
	} {
		_, err = conn.Exec(t.Context(), statement)
		if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != insufficientPrivilege {
			t.Errorf("%s: %v, want %s", statement, err, insufficientPrivilege)
		}
	}
}

func TestMigrateRefusesARoleWithTooMuchPower(t *testing.T) {
	db, err := postgresServer.CreateDatabase(t.Context(), "kanri_powerful")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Exec(t.Context(), "CREATE ROLE bypasses LOGIN BYPASSRLS", "CREATE ROLE plain_owner LOGIN PASSWORD 'owner'",
		"CREATE ROLE inherits LOGIN IN ROLE plain_owner", "ALTER DATABASE kanri_powerful OWNER TO plain_owner"); err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(db.AdminURL)
	if err != nil {
		t.Fatal(err)
	}
	ownerURL := strings.Replace(db.AdminURL, config.User+":"+config.Password+"@", "plain_owner:owner@", 1)
	for role, want := range map[string]string{
		config.User: "superuser", "bypasses": "BYPASSRLS", "plain_owner": "owns the tables", "inherits": "owns the tables", "nobody": "does not exist",
	} {
		if err = migrateAs(t, ownerURL, role); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", role, err, want)
		}
	}
	if err = migrateAs(t, ownerURL, pgtest.AppRole); err != nil {
		t.Errorf("a plain owner and a plain role: %v", err)
	}
}

func migrateAs(t *testing.T, databaseURL, appRole string) error {
	t.Helper()
	migrator, err := migrate.New(databaseURL, appRole, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	return migrator.Up(t.Context())
}
