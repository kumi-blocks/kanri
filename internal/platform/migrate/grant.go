package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"
)

// checkAppRole refuses an application role with the powers that the split takes away: a superuser, a role with
// BYPASSRLS, or the role that runs the migrations and owns the tables.
func checkAppRole(ctx context.Context, db *sql.DB, role string) error {
	var powerful, ownsTables bool
	err := db.QueryRowContext(ctx, "SELECT rolsuper OR rolbypassrls, pg_has_role(oid, current_user, 'USAGE') FROM pg_roles WHERE rolname = $1", role).
		Scan(&powerful, &ownsTables)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("application role %q does not exist", role)
	}
	if err != nil {
		return fmt.Errorf("read application role %q: %w", role, err)
	}
	if powerful {
		return fmt.Errorf("application role %q is a superuser or has BYPASSRLS", role)
	}
	if ownsTables {
		return fmt.Errorf("application role %q is, or inherits, the role that owns the tables", role)
	}
	return nil
}

// grantAccess gives the role the rows of every table of the schema, and nothing of the version table.
func grantAccess(ctx context.Context, db *sql.DB, role string) error {
	var schema string
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		return fmt.Errorf("read the schema: %w", err)
	}
	quotedSchema, quotedRole := pgx.Identifier{schema}.Sanitize(), pgx.Identifier{role}.Sanitize()
	for _, statement := range []string{
		"GRANT USAGE ON SCHEMA " + quotedSchema + " TO " + quotedRole,
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + quotedSchema + " TO " + quotedRole,
		"REVOKE ALL ON " + pgx.Identifier{schema, goose.DefaultTablename}.Sanitize() + " FROM " + quotedRole,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("grant %s: %w", role, err)
		}
	}
	return nil
}
