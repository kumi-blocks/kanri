package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"

	"github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

type CreatePlanVersionInput struct {
	Request    idempotency.Request
	Actor      audit.Actor
	PlanID     string
	Products   map[string]domain.ProductTerms
	Extensions map[string]domain.ExtensionTerms
}

type CreatePlanVersionDeps struct {
	Plans       domain.PlanRepository
	Idempotency *idempotency.Store
	Audit       audit.Log
	Clock       clock.Clock
}

type CreatePlanVersion struct {
	deps CreatePlanVersionDeps
}

func NewCreatePlanVersion(deps CreatePlanVersionDeps) *CreatePlanVersion {
	return &CreatePlanVersion{deps: deps}
}

// Execute adds the next immutable version of a plan; the versions already contracted never change.
func (uc *CreatePlanVersion) Execute(ctx context.Context, in CreatePlanVersionInput) (domain.PlanVersion, error) {
	if err := domain.ValidateProducts(in.Products); err != nil {
		return domain.PlanVersion{}, err
	}
	if err := domain.ValidateExtensions(in.Extensions); err != nil {
		return domain.PlanVersion{}, err
	}
	if in.Extensions == nil {
		in.Extensions = map[string]domain.ExtensionTerms{}
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.PlanVersion, error) {
		plan, err := uc.deps.Plans.LockPlan(ctx, in.PlanID)
		if err != nil {
			return domain.PlanVersion{}, err
		}
		version := domain.PlanVersion{PlanID: plan.ID, Version: plan.LatestVersion + 1, Products: in.Products, Extensions: in.Extensions, CreatedAt: uc.deps.Clock.Now()}
		if err := uc.deps.Plans.InsertPlanVersion(ctx, version); err != nil {
			return version, err
		}
		return version, uc.deps.Audit.Record(ctx, audit.Entry{Actor: in.Actor, Action: "plan.version_created", TargetType: "plan",
			TargetID: plan.ID, Version: int64(version.Version), At: version.CreatedAt})
	})
}
