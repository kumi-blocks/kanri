package command

import (
	"context"
	"strings"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

type CreatePlanInput struct {
	Request idempotency.Request
	Actor   audit.Actor
	ID      string
	Name    string
}

type CreatePlanDeps struct {
	Plans       domain.PlanRepository
	Idempotency *idempotency.Store
	Audit       audit.Log
	Clock       clock.Clock
}

type CreatePlan struct {
	deps CreatePlanDeps
}

func NewCreatePlan(deps CreatePlanDeps) *CreatePlan {
	return &CreatePlan{deps: deps}
}

func (uc *CreatePlan) Execute(ctx context.Context, in CreatePlanInput) (domain.Plan, error) {
	if err := domain.ValidatePlanID(in.ID); err != nil {
		return domain.Plan{}, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return domain.Plan{}, errs.New(errs.InvalidField, "plan name is required")
	}
	return idempotency.Run(ctx, uc.deps.Idempotency, in.Request, func(ctx context.Context) (domain.Plan, error) {
		plan := domain.Plan{ID: in.ID, Name: strings.TrimSpace(in.Name), CreatedAt: uc.deps.Clock.Now()}
		if err := uc.deps.Plans.InsertPlan(ctx, plan); err != nil {
			return plan, err
		}
		return plan, uc.deps.Audit.Record(ctx, audit.Entry{Actor: in.Actor, Action: "plan.created", TargetType: "plan", TargetID: plan.ID, At: plan.CreatedAt})
	})
}
