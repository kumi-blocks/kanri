//go:build integration

package integration

import (
	"slices"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/kumi-blocks/kanri/internal/platform/bootstrap"
)

func admit(t *testing.T, reg *registry.Registry, product string, id ids.UUID) string {
	t.Helper()
	gate, err := registry.NewGate(reg, product)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gate.Resolve(t.Context(), id); err != nil {
		kerr, ok := errs.As(err)
		if !ok {
			t.Fatal(err)
		}
		return string(kerr.Code())
	}
	return ""
}

// TestTenantLifecycle drives a tenant from creation to removal through the API, the worker and a product reading
// kanri.tenant.v1: provisioning until Kagi applies, active, suspended, reactivated, closed by two operators with the
// approver in the closing fact, and still in the registry after the 90 days, because nobody erased its data.
func TestTenantLifecycle(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Acme")
	reg := h.startFeed()

	checkProvisioning(t, h, reg, id)
	checkActivation(t, h, reg, id)
	checkSuspension(t, h, reg, id)
	checkClose(t, h, reg, id)
	checkOverdue(t, h, reg, id)

	want := []string{"tenant.created", "tenant.activated", "tenant.suspended", "tenant.reactivated", "tenant.close_requested", "tenant.closed"}
	if actions := h.listAuditActions(id); !slices.Equal(actions, want) {
		t.Fatalf("audit fact actions = %v, want %v", actions, want)
	}
	h.checkDeclaredCodes()
}

func checkProvisioning(t *testing.T, h *harness, reg *registry.Registry, id ids.UUID) {
	t.Helper()
	h.publish()
	rec := h.waitForStatus(reg, id, "provisioning")
	if len(rec.Products) != 1 || rec.IsExtensionOn("kiroku", h.clock.Now()) || rec.IsExtensionOn("nagare", h.clock.Now()) {
		t.Fatalf("record = %+v, want kura and every extension off", rec)
	}
	kura := rec.Products["kura"]
	if kura.Rate == nil || kura.Rate.RPS != 50 || kura.ResourceLimits["ledgers"] != 5 {
		t.Fatalf("kura entitlement = %+v", kura)
	}
	if code := admit(t, reg, "kura", id); code != "KUMI-0013" {
		t.Fatalf("provisioning tenant admitted: %q", code)
	}
}

func checkActivation(t *testing.T, h *harness, reg *registry.Registry, id ids.UUID) {
	t.Helper()
	h.reconcile()
	h.reconcile()
	applied, ok := h.kagi.readApplied(id.String())
	if !ok || applied.Status != "active" || len(applied.Products) != 3 {
		t.Fatalf("kagi state = %+v %v, want active with kura, nagare and kiroku", applied, ok)
	}
	calls := h.kagi.listCalls(id.String())
	if len(calls) != 2 || calls[0].State.Status != "provisioning" || calls[1].State.Version <= calls[0].State.Version {
		t.Fatalf("kagi calls = %+v", calls)
	}
	h.publish()
	h.waitForStatus(reg, id, "active")
	if code := admit(t, reg, "kura", id); code != "" {
		t.Fatalf("active tenant refused: %s", code)
	}
	if code := admit(t, reg, "mado", id); code != "KUMI-0003" {
		t.Fatalf("product not contracted answered %q, want KUMI-0003", code)
	}
}

func checkSuspension(t *testing.T, h *harness, reg *registry.Registry, id ids.UUID) {
	t.Helper()
	path := "/kanri/v1/tenants/" + id.String()
	suspend := map[string]any{"reason": "payment", "note": "invoice 42"}
	h.expect(h.send(carla.token(), "POST", path+"/suspend", newKey(), suspend), 401, "KUMI-0002")
	h.expect(h.send(appToken(platformTenant, allScopes...), "POST", path+"/suspend", newKey(), suspend), 403, "KUMI-0004")
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "boredom"}), 400, "KUMI-0001")
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), suspend), 200, "")
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), suspend), 409, "KANRI-0002")
	h.publish()
	if rec := h.waitForStatus(reg, id, "suspended"); rec.StatusReason == nil || *rec.StatusReason != "payment" {
		t.Fatalf("status_reason = %v", rec.StatusReason)
	}
	if code := admit(t, reg, "kura", id); code != "KUMI-0013" {
		t.Fatalf("suspended tenant answered %q, want KUMI-0013", code)
	}
	h.reconcile()
	if s, _ := h.kagi.readApplied(id.String()); s.Status != "suspended" {
		t.Fatalf("kagi status = %s, want suspended", s.Status)
	}

	h.expect(h.send(ana.token(), "POST", path+"/reactivate", newKey(), map[string]any{}), 200, "")
	h.publish()
	h.waitForStatus(reg, id, "active")
	if code := admit(t, reg, "kura", id); code != "" {
		t.Fatalf("reactivated tenant refused: %s", code)
	}
}

func checkClose(t *testing.T, h *harness, reg *registry.Registry, id ids.UUID) {
	t.Helper()
	path := "/kanri/v1/tenants/" + id.String()
	closeBody := map[string]any{"reason": "contract ended"}
	h.expect(h.send(carla.token(), "POST", path+"/close", newKey(), closeBody), 401, "KUMI-0002")
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), closeBody), 202, "")
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), closeBody), 409, "KUMI-0006")
	h.expect(h.send(ana.token(), "POST", path+"/close/approve", newKey(), nil), 409, "KANRI-0004")
	if got := h.getTenant(id)["status"]; got != "active" {
		t.Fatalf("status after a refused approval = %v", got)
	}
	closed := h.expect(h.send(bruno.token(), "POST", path+"/close/approve", newKey(), nil), 200, "").body
	if closed["status"] != "closed" || closed["purge_after"] == nil {
		t.Fatalf("closed tenant = %v", closed)
	}
	requested := h.readOperatorFact(id, "tenant.close_requested")
	checkOperator(t, requested, ana.name, auditfact.Operator{ID: ana.subject, Role: auditfact.RoleKumiOperator, Reason: "contract ended", MFA: true})
	approved := h.readOperatorFact(id, "tenant.closed")
	if approved.fact.Details["requested_by"] != ana.subject {
		t.Fatalf("closed fact = %+v in trail %s", approved.fact, id)
	}
	checkOperator(t, approved, bruno.name, auditfact.Operator{ID: bruno.subject, Role: auditfact.RoleKumiOperator, Reason: "contract ended",
		MFA: true, ApprovedBy: bruno.subject})
	h.publish()
	h.waitForStatus(reg, id, "closed")
	if code := admit(t, reg, "kura", id); code != "KUMI-0013" {
		t.Fatalf("closed tenant answered %q, want KUMI-0013", code)
	}
	h.expect(h.send(ana.token(), "POST", path+"/reactivate", newKey(), map[string]any{}), 409, "KANRI-0002")
}

// checkOverdue proves that the deadline alone removes nothing: the tombstone would tell the products to forget a tenant
// whose data they still have (ADR 44).
func checkOverdue(t *testing.T, h *harness, reg *registry.Registry, id ids.UUID) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	if err := bootstrap.RegisterErasureMetrics(meter, h.modules.Tenants, h.clock); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(89 * 24 * time.Hour)
	if count, age := readOverdue(t, reader); count != 0 || age != 0 {
		t.Fatalf("overdue before 90 days = %d, %v s", count, age)
	}
	h.clock.Advance(48 * time.Hour)
	h.publish()
	if count, age := readOverdue(t, reader); count != 1 || age < (24*time.Hour).Seconds() || age > (25*time.Hour).Seconds() {
		t.Fatalf("overdue = %d, %v s, want 1 tenant for about a day", count, age)
	}
	if _, err := h.worker.Audit.Execute(h.ctx); err != nil {
		t.Fatal(err)
	}
	versions, err := h.topic.ReadVersions(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := versions[id]; !ok {
		t.Fatal("the deadline took the tenant out of the topic")
	}
	h.waitForStatus(reg, id, "closed")
	if code := admit(t, reg, "kura", id); code != "KUMI-0013" {
		t.Fatalf("overdue tenant answered %q, want KUMI-0013", code)
	}
	if got := h.getTenant(id)["status"]; got != "closed" {
		t.Fatalf("status of the overdue tenant = %v, want closed", got)
	}
}

func readOverdue(t *testing.T, reader sdkmetric.Reader) (count int64, age float64) {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Gauge[int64]:
				count = data.DataPoints[0].Value
			case metricdata.Gauge[float64]:
				age = data.DataPoints[0].Value
			}
			found++
		}
	}
	if found != 2 {
		t.Fatalf("metrics = %+v, want the count and the age", collected.ScopeMetrics)
	}
	return count, age
}

func TestCloseRequestExpiresAfter24Hours(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Expiring")
	h.reconcile()
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close", newKey(), map[string]any{"reason": "asked"}), 202, "")
	h.clock.Advance(25 * time.Hour)
	h.expect(h.send(bruno.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close/approve", newKey(), nil), 409, "KANRI-0004")
	h.expect(h.send(bruno.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close", newKey(), map[string]any{"reason": "asked again"}), 202, "")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants/"+id.String()+"/close/approve", newKey(), nil), 200, "")
	h.checkDeclaredCodes()
}

func TestOnlyOperatorsManageTenantsAndCustomersReadTheirOwn(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Self")
	customer := customerToken(id, "kanri:tenant:read", "kanri:tenants:read")

	h.expect(h.send(customer, "GET", "/kanri/v1/tenants/"+id.String(), "", nil), 403, "KUMI-0004")
	self := h.expect(h.send(customer, "GET", "/kanri/v1/tenant", "", nil), 200, "").body
	if self["id"] != id.String() || self["status"] != "provisioning" {
		t.Fatalf("own tenant = %v", self)
	}
	h.expect(h.send(ana.token(), "GET", "/kanri/v1/tenant", "", nil), 403, "KUMI-0004")
	platform := h.expect(h.send(signOperatorToken([]string{"kanri:tenant:read"}), "GET", "/kanri/v1/tenant", "", nil), 200, "").body
	if platform["id"] != platformTenant.String() || platform["kind"] != "platform" {
		t.Fatalf("own tenant of an operator = %v", platform)
	}
	h.expect(h.send(customerToken(ids.NewV7(), "kanri:tenant:read"), "GET", "/kanri/v1/tenant", "", nil), 401, "KUMI-0013")
	h.expect(h.send("", "GET", "/kanri/v1/tenants", "", nil), 401, "KUMI-0002")

	page := h.expect(h.send(ana.token(), "GET", "/kanri/v1/tenants?limit=1", "", nil), 200, "").body
	if list := page["tenants"].([]any); len(list) != 1 || page["next"] != nil {
		t.Fatalf("page = %v", page)
	}
	h.checkDeclaredCodes()
}

func TestIdempotencyKeyReplaysAndRefusesAnotherBody(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	key := newKey()
	body := map[string]any{"name": "Once", "plan_id": "starter", "plan_version": 1}
	first := h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", key, body), 201, "")
	again := h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", key, body), 201, "")
	if first.body["id"] != again.body["id"] {
		t.Fatalf("replay created another tenant: %v and %v", first.body["id"], again.body["id"])
	}
	if n := h.countRows(`SELECT count(*) FROM tenants WHERE kind <> 'platform'`); n != 1 {
		t.Fatalf("tenants = %d, want 1", n)
	}
	if n := h.countRows(`SELECT count(*) FROM outbox WHERE aggregate_type = 'tenant' AND aggregate_id <> '` + platformTenant.String() + `'`); n != 1 {
		t.Fatalf("tenant events = %d, want 1", n)
	}
	if n := h.countRows(`SELECT count(*) FROM outbox WHERE topic = 'kanri.audit.v1' AND convert_from(payload, 'UTF8')::jsonb->>'action' = 'tenant.created' AND convert_from(payload, 'UTF8')::jsonb->>'operator' IS NOT NULL`); n != 2 {
		t.Fatalf("tenant.created facts = %d, want one per trail", n)
	}
	body["name"] = "Twice"
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", key, body), 422, "KUMI-0008")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", "", body), 400, "")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", newKey(), map[string]any{"name": "X", "plan_id": "starter", "plan_version": 9}), 404, "KANRI-0006")
	h.checkDeclaredCodes()
}

func TestChangeContractPublishesNewEntitlements(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createTenant("Grows")
	reg := h.startFeed()
	h.publish()
	before := h.waitForStatus(reg, id, "provisioning")

	body := map[string]any{"plan_id": "starter", "plan_version": 1, "overrides": map[string]any{"kura": map[string]any{"rate": map[string]any{"rps": 500, "burst": 1000}}}}
	h.expect(h.send(ana.token(), "PUT", "/kanri/v1/tenants/"+id.String()+"/contract", newKey(), body), 200, "")
	h.publish()
	h.eventually("new entitlements", func() bool {
		rec, ok := reg.Lookup(id)
		return ok && rec.Version > before.Version && rec.Products["kura"].Rate != nil && rec.Products["kura"].Rate.RPS == 500
	})
	bad := map[string]any{"plan_id": "starter", "plan_version": 1, "overrides": map[string]any{"mado": map[string]any{}}}
	h.expect(h.send(ana.token(), "PUT", "/kanri/v1/tenants/"+id.String()+"/contract", newKey(), bad), 400, "KUMI-0010")
	h.checkDeclaredCodes()
}
