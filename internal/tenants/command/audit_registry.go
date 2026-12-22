package command

import (
	"context"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type AuditRegistryDeps struct {
	LifecycleDeps
	UnitOfWork  domain.UnitOfWork
	Publication domain.RegistryPublication
	Topic       domain.RegistryTopic
	Logger      *slog.Logger
}

type AuditRegistryOutput struct {
	Republished int
	Tombstoned  int
}

// AuditRegistry compares the topic with the database when the worker starts and every 10 min (ADR 09 section 4.4): a
// tenant missing from the topic or at another version than the database has is published again, unless its event is
// still queued, and a removed tenant still there gets its tombstone again. It cures, with no manual step, a topic lost
// and created again, an event the relay gave up on, and a migration that changed every tenant.
type AuditRegistry struct {
	deps AuditRegistryDeps
}

func NewAuditRegistry(deps AuditRegistryDeps) *AuditRegistry {
	return &AuditRegistry{deps: deps}
}

func (uc *AuditRegistry) Execute(ctx context.Context) (AuditRegistryOutput, error) {
	var out AuditRegistryOutput
	inTopic, err := uc.deps.Topic.ReadVersions(ctx)
	if err != nil {
		return out, err
	}
	recorded, err := uc.deps.Publication.ListRecordedVersions(ctx)
	if err != nil {
		return out, err
	}
	var stale []ids.UUID
	for _, r := range recorded {
		version, present := inTopic[r.TenantID]
		switch {
		case r.Removed && present:
			if err = uc.deps.Topic.PublishTombstone(ctx, r.TenantID); err != nil {
				return out, err
			}
			out.Tombstoned++
		case !r.Removed && !r.Queued && version != r.Version:
			stale = append(stale, r.TenantID)
		}
	}
	if len(stale) > 0 {
		err = uc.deps.UnitOfWork.RunInTx(ctx, func(ctx context.Context) error {
			return republishTenants(ctx, uc.deps.LifecycleDeps, stale, audit.System)
		})
		if err != nil {
			return out, err
		}
		out.Republished = len(stale)
	}
	if out.Republished > 0 || out.Tombstoned > 0 {
		uc.deps.Logger.WarnContext(ctx, "tenant topic diverged from the database", "republished", out.Republished, "tombstoned", out.Tombstoned)
	}
	return out, nil
}
