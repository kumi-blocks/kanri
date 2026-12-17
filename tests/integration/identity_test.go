//go:build integration

package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/twmb/franz-go/pkg/kgo"
)

func buildStaleRecord(t *testing.T, topic string, rec registry.Record) *kgo.Record {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: topic, Key: []byte(rec.TenantID.String() + ":" + rec.TenantID.String()), Value: raw}
}

// TestKagiFailuresBackOffAndKeepTheTenantProvisioning: Kagi down keeps the tenant in provisioning with the error
// visible, retries after the backoff only, and the first success activates it.
func TestKagiFailuresBackOffAndKeepTheTenantProvisioning(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Patient")
	h.kagi.failNextCalls(2)

	h.reconcile()
	tenant := h.getTenant(id)
	identity := tenant["identity"].(map[string]any)
	if tenant["status"] != "provisioning" || identity["attempts"] != float64(1) || identity["last_error"] == nil {
		t.Fatalf("after one failure: %v", tenant)
	}
	h.reconcile()
	if calls := h.kagi.listCalls(id.String()); len(calls) != 1 {
		t.Fatalf("kagi called %d times before the backoff passed", len(calls))
	}
	h.clock.Advance(time.Second)
	h.reconcile()
	h.clock.Advance(2 * time.Second)
	h.reconcile()
	tenant = h.getTenant(id)
	if tenant["status"] != "active" {
		t.Fatalf("after the retries: %v", tenant)
	}
	if identity = tenant["identity"].(map[string]any); identity["attempts"] != float64(0) || identity["last_error"] != nil {
		t.Fatalf("identity after success = %v", identity)
	}
	if calls := h.kagi.listCalls(id.String()); len(calls) != 3 {
		t.Fatalf("kagi calls = %d, want 3", len(calls))
	}
	h.reconcile()
	if s, _ := h.kagi.readApplied(id.String()); s.Status != "active" {
		t.Fatalf("kagi status = %s, want active", s.Status)
	}
	if pending := h.countRows(`SELECT count(*) FROM tenants WHERE identity_applied_version < identity_desired_version`); pending != 0 {
		t.Fatalf("tenants behind in kagi = %d", pending)
	}
}

// TestKagiConflictWithANewerVersionCountsAsApplied: Kagi already holds this version or a newer one.
func TestKagiConflictWithANewerVersionCountsAsApplied(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Ahead")
	h.kagi.setApplied(id.String(), kagiState{Status: "provisioning", Version: 1})

	h.reconcile()
	if got := h.getTenant(id)["status"]; got != "active" {
		t.Fatalf("status after a 409 with the version applied = %v", got)
	}
	calls := h.kagi.listCalls(id.String())
	if len(calls) != 1 {
		t.Fatalf("kagi calls = %+v", calls)
	}
}
