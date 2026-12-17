package domain

import "context"

type UnitOfWork interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type PlanRepository interface {
	InsertPlan(ctx context.Context, p Plan) error
	LockPlan(ctx context.Context, id string) (Plan, error)
	InsertPlanVersion(ctx context.Context, v PlanVersion) error
}

type PlanReader interface {
	GetPlan(ctx context.Context, id string) (Plan, []PlanVersion, error)
	ListPlans(ctx context.Context) ([]Plan, error)
	GetPlanVersion(ctx context.Context, id string, version int) (PlanVersion, error)
}
