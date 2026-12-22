//go:build integration

package integration

import (
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// TestTheWorkerExportsTheMetricsOfTheOutbox: the relay registers them itself, so building the worker is all it takes.
func TestTheWorkerExportsTheMetricsOfTheOutbox(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	h := newHarness(t)
	h.createStarterPlan()
	h.createTenant("Measured")
	h.publish()

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(h.ctx, &collected); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			names = append(names, m.Name)
		}
	}
	for _, want := range []string{"kumi.outbox.pending", "kumi.outbox.quarantined", "kumi.outbox.oldest_pending", "kumi.outbox.waiting",
		"kumi.outbox.publish.duration"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s is not exported: %v", want, names)
		}
	}
}
