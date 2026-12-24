package command

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type fakeErasures struct {
	list []domain.OverdueErasure
	err  error
}

func (f fakeErasures) ListOverdueErasures(context.Context, time.Time) ([]domain.OverdueErasure, error) {
	return f.list, f.err
}

func TestReportOverdueErasuresNamesEveryTenant(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	first, second := ids.NewV7(), ids.NewV7()
	unavailable := errors.New("database down")
	tests := map[string]struct {
		erasures fakeErasures
		warnings int
		err      error
	}{
		"nothing overdue": {},
		"two overdue": {
			erasures: fakeErasures{list: []domain.OverdueErasure{{TenantID: first, PurgeAfter: now}, {TenantID: second, PurgeAfter: now}}},
			warnings: 2,
		},
		"database down": {erasures: fakeErasures{err: unavailable}, err: unavailable},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			uc := NewReportOverdueErasures(ReportOverdueErasuresDeps{Erasures: tt.erasures, Clock: clock.NewFake(now),
				Logger: slog.New(slog.NewTextHandler(&logged, nil))})
			if err := uc.Execute(t.Context()); !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if n := strings.Count(logged.String(), "level=WARN"); n != tt.warnings {
				t.Fatalf("warnings = %d, want %d: %s", n, tt.warnings, logged.String())
			}
			for _, o := range tt.erasures.list {
				if !strings.Contains(logged.String(), o.TenantID.String()) {
					t.Errorf("tenant %s is not named", o.TenantID)
				}
			}
		})
	}
}
