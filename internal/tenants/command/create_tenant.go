package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type CreateTenantInput struct {
	Request     idempotency.Request
	Actor       audit.Actor
	Name        string
	Kind        tenancy.Kind
	PlanID      string
	PlanVersion int
	Overrides   commercial.Overrides
	EndsOn      *domain.Date
}

type CreateTenantDeps struct {
	LifecycleDeps
	Plans domain.PlanCatalog
	IDs   *ids.Generator
}

type CreateTenant struct {
	deps CreateTenantDeps
}

func NewCreateTenant(deps CreateTenantDeps) *CreateTenant {
	return &CreateTenant{deps: deps}
}

// Execute records the tenant in provisioning; the reconciler then asks Kagi for the organization and activates it.
func (uc *CreateTenant) Execute(ctx context.Context, in CreateTenantInput) (domain.Tenant, error) {
	if err := domain.ValidateName(in.Name); err != nil {
		return domain.Tenant{}, err
	}
	if err := domain.ValidateKind(in.Kind); err != nil {
		return domain.Tenant{}, err
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Tenant, error) {
		plan, err := uc.deps.Plans.GetPlanVersion(ctx, in.PlanID, in.PlanVersion)
		if err != nil {
			return domain.Tenant{}, err
		}
		contract := domain.Contract{Plan: plan, Overrides: in.Overrides, EndsOn: in.EndsOn}
		if err = contract.Validate(in.Kind); err != nil {
			return domain.Tenant{}, err
		}
		id, err := uc.deps.IDs.NewV7()
		if err != nil {
			return domain.Tenant{}, err
		}
		t := domain.NewTenant(id, in.Name, in.Kind, contract, uc.deps.Clock.Now())
		if err = uc.deps.Tenants.InsertTenant(ctx, t); err != nil {
			return t, err
		}
		return t, uc.deps.recordChange(ctx, t, in.Actor, change{event: domain.EventCreated, action: "tenant.created",
			details: describeContract(t)})
	})
}
