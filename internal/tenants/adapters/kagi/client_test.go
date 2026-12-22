package kagi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/serviceclient"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys/keystest"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"go.opentelemetry.io/otel/propagation"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

func startKagi(t *testing.T, status int, answer string) (*Client, *http.Header) {
	t.Helper()
	seen := &http.Header{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token","token_type":"Bearer","expires_in":300}`)
	})
	mux.HandleFunc("PUT /v1/tenants/{tenant_id}", func(w http.ResponseWriter, r *http.Request) {
		*seen = r.Header.Clone()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ring, err := serviceclient.NewRing(keystest.New(), "kanri-client")
	if err != nil {
		t.Fatal(err)
	}
	if err = ring.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Config{URL: server.URL, TokenURL: server.URL + "/token", ClientID: "kanri", Audience: "kagi", Timeout: 5 * time.Second},
		server.URL, ring)
	if err != nil {
		t.Fatal(err)
	}
	return client, seen
}

func TestTheVersionOfTheStateIsWhatMakesTheCallSafeToRepeat(t *testing.T) {
	state := domain.IdentityState{TenantID: ids.NewV7(), Status: tenancy.StatusActive, Version: 3}
	for name, tc := range map[string]struct {
		status  int
		answer  string
		applied bool
	}{
		"applied":               {http.StatusNoContent, "", true},
		"this version again":    {http.StatusConflict, `{"applied_version":3}`, true},
		"a newer one is there":  {http.StatusConflict, `{"applied_version":4}`, true},
		"an older one is there": {http.StatusConflict, `{"applied_version":2}`, false},
		"another conflict":      {http.StatusConflict, `{"code":"KUMI-0006"}`, false},
		"kagi is not answering": {http.StatusServiceUnavailable, "", false},
	} {
		client, _ := startKagi(t, tc.status, tc.answer)
		if err := client.ApplyTenant(t.Context(), state); (err == nil) != tc.applied {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestTheCallContinuesTheTraceOfTheReconciliation(t *testing.T) {
	const traceID = "0af7651916cd43dd8448eb211c80319c"
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{"traceparent": "00-" + traceID + "-b7ad6b7169203331-01"})

	client, seen := startKagi(t, http.StatusNoContent, "")
	if err := client.ApplyTenant(ctx, domain.IdentityState{TenantID: ids.NewV7(), Status: tenancy.StatusActive, Version: 1}); err != nil {
		t.Fatal(err)
	}
	if got := seen.Get("Traceparent"); !strings.Contains(got, traceID) {
		t.Fatalf("traceparent = %q, want the trace %s", got, traceID)
	}
}
