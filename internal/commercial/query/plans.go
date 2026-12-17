package query

import (
	"context"

	"github.com/kumi-blocks/kanri/internal/commercial/domain"
)

type Plans struct {
	reader domain.PlanReader
}

func NewPlans(reader domain.PlanReader) *Plans {
	return &Plans{reader: reader}
}

func (q *Plans) GetPlan(ctx context.Context, id string) (domain.Plan, []domain.PlanVersion, error) {
	return q.reader.GetPlan(ctx, id)
}

func (q *Plans) ListPlans(ctx context.Context) ([]domain.Plan, error) {
	return q.reader.ListPlans(ctx)
}
