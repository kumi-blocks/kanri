package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type ReactivateTenantInput struct {
	Request  idempotency.Request
	Actor    audit.Actor
	TenantID ids.UUID
	Note     string
}

type ReactivateTenant struct {
	deps LifecycleDeps
}

func NewReactivateTenant(deps LifecycleDeps) *ReactivateTenant {
	return &ReactivateTenant{deps: deps}
}

func (uc *ReactivateTenant) Execute(ctx context.Context, in ReactivateTenantInput) (domain.Tenant, error) {
	if err := requireMFA(in.Actor); err != nil {
		return domain.Tenant{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Tenant, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return t, err
		}
		if err = t.Reactivate(uc.deps.Clock.Now()); err != nil {
			return t, err
		}
		return t, uc.deps.saveChange(ctx, t, in.Actor, change{event: domain.EventReactivated, action: "tenant.reactivated",
			details: map[string]any{"note": in.Note}})
	})
}
