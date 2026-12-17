package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type SuspendTenantInput struct {
	Request  idempotency.Request
	Actor    audit.Actor
	TenantID ids.UUID
	Reason   string
	Note     string
}

type SuspendTenant struct {
	deps LifecycleDeps
}

func NewSuspendTenant(deps LifecycleDeps) *SuspendTenant {
	return &SuspendTenant{deps: deps}
}

// Execute suspends in the same transaction that writes the event, so the products refuse the tenant in seconds even
// when Kagi is down (ADR 09 section 3).
func (uc *SuspendTenant) Execute(ctx context.Context, in SuspendTenantInput) (domain.Tenant, error) {
	if err := requireMFA(in.Actor); err != nil {
		return domain.Tenant{}, err
	}
	if err := domain.ValidateReason(in.Reason); err != nil {
		return domain.Tenant{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Tenant, error) {
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return t, err
		}
		if err = t.Suspend(in.Reason, uc.deps.Clock.Now()); err != nil {
			return t, err
		}
		return t, uc.deps.saveChange(ctx, t, in.Actor, change{event: domain.EventSuspended, action: "tenant.suspended",
			reason: in.Reason, details: map[string]any{"note": in.Note}})
	})
}
