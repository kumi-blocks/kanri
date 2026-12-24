package command

import (
	"context"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type ReportOverdueErasuresDeps struct {
	Erasures domain.ErasureReader
	Clock    clock.Clock
	Logger   *slog.Logger
}

// ReportOverdueErasures warns about every closed tenant past its retention. It changes nothing: a tombstone tells the
// products to forget the tenant, so it cannot go out while they still have its data (ADR 44).
type ReportOverdueErasures struct {
	deps ReportOverdueErasuresDeps
}

func NewReportOverdueErasures(deps ReportOverdueErasuresDeps) *ReportOverdueErasures {
	return &ReportOverdueErasures{deps: deps}
}

func (uc *ReportOverdueErasures) Execute(ctx context.Context) error {
	overdue, err := uc.deps.Erasures.ListOverdueErasures(ctx, uc.deps.Clock.Now())
	if err != nil {
		return err
	}
	for _, o := range overdue {
		uc.deps.Logger.WarnContext(ctx, "closed tenant past its retention still has its data", "tenant_id", o.TenantID.String(), "purge_after", o.PurgeAfter)
	}
	return nil
}
