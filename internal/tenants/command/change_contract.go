package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type ChangeContractInput struct {
	Request     idempotency.Request
	Actor       audit.Actor
	TenantID    ids.UUID
	PlanID      string
	PlanVersion int
	Overrides   commercial.Overrides
}

type ChangeContractDeps struct {
	LifecycleDeps
	Plans domain.PlanCatalog
}

type ChangeContract struct {
	deps ChangeContractDeps
}

func NewChangeContract(deps ChangeContractDeps) *ChangeContract {
	return &ChangeContract{deps: deps}
}

// Execute points the tenant to another plan version or exceptions; the products get entitlements_updated only when
// what they see changed.
func (uc *ChangeContract) Execute(ctx context.Context, in ChangeContractInput) (domain.Tenant, error) {
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Tenant, error) {
		plan, err := uc.deps.Plans.GetPlanVersion(ctx, in.PlanID, in.PlanVersion)
		if err != nil {
			return domain.Tenant{}, err
		}
		if err = commercial.ValidateOverrides(in.Overrides, plan); err != nil {
			return domain.Tenant{}, err
		}
		t, err := uc.deps.Tenants.LockTenant(ctx, in.TenantID)
		if err != nil {
			return t, err
		}
		changed, err := t.ChangeContract(plan, in.Overrides, uc.deps.Clock.Now())
		if err != nil {
			return t, err
		}
		c := change{action: "tenant.contract_changed", details: map[string]any{"plan_id": plan.PlanID, "plan_version": plan.Version}}
		if changed {
			c.event = domain.EventEntitlementsUpdated
		}
		return t, uc.deps.saveChange(ctx, t, in.Actor, c)
	})
}
