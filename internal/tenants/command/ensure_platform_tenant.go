package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type EnsurePlatformTenantDeps struct {
	LifecycleDeps
	UnitOfWork domain.UnitOfWork
}

type EnsurePlatformTenant struct {
	deps EnsurePlatformTenantDeps
}

func NewEnsurePlatformTenant(deps EnsurePlatformTenantDeps) *EnsurePlatformTenant {
	return &EnsurePlatformTenant{deps: deps}
}

// Execute records the tenant of Kumi itself, once: every start calls it (ADR 39 section 6). Without the row its trail
// is in no registry, so nobody could read it, and the license of our own SaaS would have no owner.
func (uc *EnsurePlatformTenant) Execute(ctx context.Context, id ids.UUID) error {
	return uc.deps.UnitOfWork.RunInTx(ctx, func(ctx context.Context) error {
		t := domain.NewPlatformTenant(id, uc.deps.Clock.Now())
		inserted, err := uc.deps.Tenants.InsertPlatformTenant(ctx, t)
		if err != nil || !inserted {
			return err
		}
		return uc.deps.recordChange(ctx, t, audit.System, change{event: domain.EventCreated, action: "tenant.created",
			details: map[string]any{"kind": string(t.Kind)}})
	})
}
