//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
)

const ownExtensions = "/kanri/v1/tenant/extensions/"

func buildSwitch(enabled bool) map[string]any {
	return map[string]any{"enabled": enabled, "reason": "cost"}
}

func (h *harness) readExtension(id ids.UUID, name string) map[string]any {
	h.t.Helper()
	return h.getTenant(id)["extensions"].(map[string]any)[name].(map[string]any)
}

func TestACustomerTurnsItsOwnExtensionsOnAndOff(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id, neighbour := h.createActive("Acme", "saas"), h.createActive("Neighbour", "saas")
	reg := h.startFeed()
	h.publish()
	version := h.waitForStatus(reg, id, "active").Version
	calls := len(h.kagi.listCalls(id.String()))
	admin := customerAdmin(id)

	h.expect(h.send(customerToken(id, "kanri:extensions:write"), "PUT", ownExtensions+"nagare", newKey(), buildSwitch(true)), 403, "KUMI-0004")
	h.expect(h.send(admin, "PUT", ownExtensions+"kura", newKey(), buildSwitch(false)), 400, "")
	h.expect(h.send(admin, "PUT", ownExtensions+"nagare", newKey(), map[string]any{"enabled": true, "reason": " "}), 400, "KUMI-0010")
	key := newKey()
	now := h.clock.Now()
	first := h.expect(h.send(admin, "PUT", ownExtensions+"nagare", key, buildSwitch(true)), 200, "")
	if first.body["enabled"] != false || first.body["desired"] != true || first.body["effective_at"] != now.Add(2*time.Minute).Format(time.RFC3339) {
		t.Fatalf("nagare = %s", first.raw)
	}
	h.expect(h.send(admin, "PUT", ownExtensions+"nagare", key, buildSwitch(true)), 200, "")
	h.expect(h.send(customerAdmin(neighbour), "PUT", ownExtensions+"nagare", key, buildSwitch(true)), 422, "KUMI-0008")
	h.expect(h.send(admin, "PUT", ownExtensions+"nagare", newKey(), buildSwitch(true)), 200, "")

	h.publish()
	h.eventually("switch in the registry", func() bool {
		rec, _ := reg.Lookup(id)
		return rec.Version == version+1 && !rec.IsExtensionOn("nagare", now.Add(119*time.Second)) && rec.IsExtensionOn("nagare", now.Add(2*time.Minute))
	})
	h.clock.Advance(2 * time.Minute)
	if got := h.readExtension(id, "nagare"); got["enabled"] != true || got["effective_at"] != nil {
		t.Fatalf("nagare after 2 minutes = %v", got)
	}
	if got := h.readExtension(neighbour, "nagare"); got["enabled"] != false || got["desired"] != false {
		t.Fatalf("nagare of the neighbour = %v", got)
	}
	h.reconcile()
	if n := len(h.kagi.listCalls(id.String())); n != calls {
		t.Fatalf("a switch called kagi: %d calls, had %d", n, calls)
	}

	h.checkSwitchFact(id)
	h.checkDeclaredCodes()
}

func (h *harness) checkSwitchFact(id ids.UUID) {
	h.t.Helper()
	fact := h.readFact(id, "extension.enabled")
	if len(h.readFacts("extension.enabled")) != 1 || fact.fact.Reason != "cost" || fact.fact.TargetType != "extension" || fact.fact.TargetID != "nagare" ||
		fact.fact.Operator != nil || fact.headers[cloudevent.HeaderActorID] != "customer-admin" || fact.fact.ActorLabel != "Customer Admin" {
		h.t.Fatalf("fact = %+v %v", fact.fact, fact.headers)
	}
}

// TestKumiHasNoWayToTurnOffTheTrailOfACustomer runs with a real tenant every write an operator has, with every scope
// and a recent second factor: the Kiroku the customer turned on stays on in what the products read, whatever the plan and the state.
func TestKumiHasNoWayToTurnOffTheTrailOfACustomer(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createActive("Acme", "saas")
	h.expect(h.send(customerAdmin(id), "PUT", ownExtensions+"kiroku", newKey(), buildSwitch(true)), 200, "")
	h.clock.Advance(2 * time.Minute)
	reg := h.startFeed()
	path := "/kanri/v1/tenants/" + id.String()
	check := func(step string) {
		t.Helper()
		if got := h.readExtension(id, "kiroku"); got["enabled"] != true || got["desired"] != true || got["effective_at"] != nil {
			t.Fatalf("%s: kiroku = %v", step, got)
		}
		h.publish()
		version := int64(h.getTenant(id)["version"].(float64))
		h.eventually(step+" in the registry", func() bool {
			rec, _ := reg.Lookup(id)
			return rec.Version == version && rec.IsExtensionOn("kiroku", h.clock.Now().Add(365*24*time.Hour))
		})
	}
	check("turned on by the customer")

	all := append([]string{"kanri:extensions:write"}, allScopes...)
	h.expect(h.send(signOperatorToken(all), "PUT", ownExtensions+"kiroku", newKey(), buildSwitch(false)), 409, "KANRI-0012")
	h.expect(h.send(ana.token(), "PUT", path+"/extensions/kiroku", newKey(), buildSwitch(false)), 404, "")
	terms := map[string]any{"rate": map[string]any{"rps": 50, "burst": 100}, "resource_limits": map[string]any{}, "meters": []any{}}
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/plans/starter/versions", newKey(), map[string]any{
		"products": map[string]any{"kura": terms, "kiroku": terms}}), 400, "KUMI-0010")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/plans/starter/versions", newKey(), map[string]any{
		"products": map[string]any{"kura": terms}, "extensions": map[string]any{"kiroku": map[string]any{"enabled": false}}}), 400, "")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/plans/starter/versions", newKey(), map[string]any{
		"products":   map[string]any{"kura": terms},
		"extensions": map[string]any{"kiroku": map[string]any{"resource_limits": map[string]any{"exports": 0}}}}), 201, "")
	contract := map[string]any{"plan_id": "starter", "plan_version": 2}
	h.expect(h.send(ana.token(), "PUT", path+"/contract", newKey(), map[string]any{"plan_id": "starter", "plan_version": 2,
		"extensions": map[string]any{"kiroku": false}}), 400, "")
	h.expect(h.send(ana.token(), "PUT", path+"/contract", newKey(), contract), 200, "")
	check("contract")
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "fraud"}), 200, "")
	check("suspended")
	h.expect(h.send(ana.token(), "POST", path+"/reactivate", newKey(), map[string]any{}), 200, "")
	check("reactivated")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/registry/republish", newKey(), nil), 200, "")
	check("republished")
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), map[string]any{"reason": "end"}), 202, "")
	h.expect(h.send(bruno.token(), "POST", path+"/close/approve", newKey(), nil), 200, "")
	check("closed")
	h.checkDeclaredCodes()
}

func TestBYOCAndPlatformRecordsHaveOnlyTheTrailAlwaysOn(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", newKey(), map[string]any{"name": "X", "kind": "byoc", "plan_id": "starter", "plan_version": 1}), 400, "KUMI-0010")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", newKey(), map[string]any{"name": "X", "kind": "platform", "plan_id": "starter", "plan_version": 1}), 400, "")
	id := h.createActive("Own Install", "byoc")
	h.publish()
	reg := h.startFeed()
	for _, tenant := range []ids.UUID{id, platformTenant} {
		rec := h.waitForStatus(reg, tenant, "active")
		if len(rec.Products) != 0 || len(rec.Extensions) != 1 || !rec.Extensions["kiroku"].AlwaysOn {
			t.Fatalf("record = %+v", rec)
		}
		if code := admit(t, reg, "kura", tenant); code != "KUMI-0003" {
			t.Fatalf("kura admitted %s: %q", tenant, code)
		}
	}
	if applied, _ := h.kagi.readApplied(id.String()); len(applied.Products) != 1 || applied.Products[0] != "kiroku" {
		t.Fatalf("kagi products = %v", applied.Products)
	}
	h.expect(h.send(customerAdmin(id), "PUT", ownExtensions+"kiroku", newKey(), buildSwitch(false)), 409, "KANRI-0012")
	self := h.expect(h.send(customerAdmin(id), "GET", "/kanri/v1/tenant", "", nil), 200, "").body
	if self["contract_ends_on"] != "2027-06-30" || self["kind"] != "byoc" {
		t.Fatalf("own tenant = %v", self)
	}
	h.checkDeclaredCodes()
}

func TestThePlatformTenantIsRecordedOnceAndOutOfTheList(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	for range 2 {
		if err := h.modules.EnsurePlatformTenant(h.ctx, platformTenant); err != nil {
			t.Fatal(err)
		}
	}
	h.reconcile()
	h.publish()
	if calls := h.kagi.listCalls(platformTenant.String()); len(calls) != 0 {
		t.Fatalf("kagi called for the platform tenant: %+v", calls)
	}
	if n := h.countRows(`SELECT count(*) FROM tenants`); n != 1 {
		t.Fatalf("tenants = %d, want 1", n)
	}
	h.readFact(platformTenant, "tenant.created")
	page := h.expect(h.send(ana.token(), "GET", "/kanri/v1/tenants", "", nil), 200, "").body
	if list := page["tenants"].([]any); len(list) != 0 {
		t.Fatalf("tenants = %v", list)
	}
	path := "/kanri/v1/tenants/" + platformTenant.String()
	h.expect(h.send(ana.token(), "GET", path, "", nil), 200, "")
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "fraud"}), 409, "KANRI-0012")
	h.expect(h.send(ana.token(), "PUT", path+"/contract", newKey(), map[string]any{"plan_id": "starter", "plan_version": 1}), 409, "KANRI-0012")
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), map[string]any{"reason": "end"}), 409, "KANRI-0012")
	h.checkDeclaredCodes()
}
