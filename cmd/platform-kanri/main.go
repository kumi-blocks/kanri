package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"

	"github.com/kumi-blocks/libs/kumi-runtime/go/config"

	"github.com/kumi-blocks/kanri/internal/platform/bootstrap"
	"github.com/kumi-blocks/kanri/internal/platform/migrate"
	"github.com/kumi-blocks/kanri/migrations"
)

const migrateUsage = "usage: platform-kanri migrate <up|status>"

var version = "dev"

type migrateConfig struct {
	DatabaseURL          string `env:"DATABASE_URL,notEmpty"`
	MigrationDatabaseURL string `env:"DATABASE_MIGRATION_URL"`
	AppRole              string `env:"DATABASE_APP_ROLE"`
}

func (c migrateConfig) resolveURL() string {
	if c.MigrationDatabaseURL != "" {
		return c.MigrationDatabaseURL
	}
	return c.DatabaseURL
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "openapi":
			spec, err := bootstrap.ExportSpec()
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(spec)
			return err
		case "healthcheck":
			return bootstrap.CheckHealth(ctx)
		case "migrate":
			return runMigrate(ctx, args[1:], os.Stdout)
		}
	}
	return bootstrap.Run(ctx, version)
}

func runMigrate(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "up" && args[0] != "status") {
		return errors.New(migrateUsage)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := config.Load[migrateConfig]()
	if err != nil {
		return fmt.Errorf("parse migrate config: %w", err)
	}
	migrator, err := migrate.New(cfg.resolveURL(), cfg.AppRole, migrations.FS)
	if err != nil {
		return err
	}
	if args[0] == "up" {
		return migrator.Up(ctx)
	}
	statuses, err := migrator.Status(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "VERSION\tMIGRATION\tSTATE\tAPPLIED AT")
	for _, s := range statuses {
		state, appliedAt := "pending", "-"
		if s.Applied {
			state, appliedAt = "applied", s.AppliedAt.UTC().Format("2006-01-02T15:04:05Z")
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", s.Version, s.Name, state, appliedAt)
	}
	return w.Flush()
}
