//go:build integration

package integration

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"
)

func (h *harness) readZip(r response) map[string][]byte {
	h.t.Helper()
	h.expect(r, 200, "")
	if r.header.Get("Content-Type") != "application/zip" || !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment") {
		h.t.Fatalf("headers = %v", r.header)
	}
	archive, err := zip.NewReader(bytes.NewReader(r.raw), int64(len(r.raw)))
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range archive.File {
		content, err := f.Open()
		if err != nil {
			h.t.Fatal(err)
		}
		if out[f.Name], err = io.ReadAll(content); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

func buildLicensesPath(id ids.UUID) string {
	return "/kanri/v1/tenants/" + id.String() + "/licenses"
}

// signDraft is the operator with the offline key: the claims of the draft, changed when the test wants, signed.
func (h *harness) signDraft(id ids.UUID, change func(*license.License)) (string, map[string][]byte) {
	h.t.Helper()
	files := h.readZip(h.send(ana.token(), "GET", buildLicensesPath(id)+"/draft", "", nil))
	var claims license.License
	if err := json.Unmarshal(files["claims.json"], &claims); err != nil {
		h.t.Fatal(err)
	}
	if change != nil {
		change(&claims)
	}
	return strings.TrimSpace(string(h.issuer.Issue(h.t, claims))), files
}

func (h *harness) register(id ids.UUID, token string) response {
	h.t.Helper()
	return h.send(ana.token(), "POST", buildLicensesPath(id)+"/register", newKey(), map[string]any{"token": token, "reason": "renewal"})
}

func (h *harness) issueLicense(id ids.UUID) string {
	h.t.Helper()
	token, _ := h.signDraft(id, nil)
	return h.expect(h.register(id, token), 201, "").body["id"].(string)
}

func listLicenses(r response) []map[string]any {
	list := r.body["licenses"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, l := range list {
		out = append(out, l.(map[string]any))
	}
	return out
}

func TestALicenseFromTheDraftToTheCustomer(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createActive("Own Install", "byoc")
	path := buildLicensesPath(id)

	token, draft := h.signDraft(id, nil)
	h.clock.Advance(time.Hour)
	first := h.expect(h.register(id, token), 201, "").body
	if first["state"] != "active" || first["matches_contract"] != true || first["kid"] != h.issuer.KeyID() || first["created_by"] != ana.subject ||
		first["expires_at"] != "2027-07-30T23:59:59Z" || first["contract_ends_on"] != "2027-06-30" {
		t.Fatalf("license = %v", first)
	}
	h.expect(h.register(id, token), 409, "KUMI-0006")
	lid := first["id"].(string)
	h.checkInstalledPackage(id, lid, token, draft["tenants.json"])

	h.expect(h.send(ana.token(), "PUT", "/kanri/v1/tenants/"+id.String()+"/contract", newKey(), map[string]any{"plan_id": "starter", "plan_version": 1,
		"contract_ends_on": "2028-06-30", "overrides": map[string]any{"kura": map[string]any{"resource_limits": map[string]any{"ledgers": 50}}}}), 200, "")
	if got := listLicenses(h.expect(h.send(ana.token(), "GET", path, "", nil), 200, "")); len(got) != 1 || got[0]["matches_contract"] != false {
		t.Fatalf("licenses after another contract = %v", got)
	}
	second := h.issueLicense(id)
	got := listLicenses(h.expect(h.send(ana.token(), "GET", path, "", nil), 200, ""))
	if len(got) != 2 || got[0]["id"] != second || got[1]["state"] != "superseded" || got[1]["superseded_by"] != second {
		t.Fatalf("licenses = %v", got)
	}
	h.expect(h.send(ana.token(), "GET", path+"/"+lid+"/package", "", nil), 409, "KANRI-0011")
	h.readZip(h.send(ana.token(), "GET", path+"/"+second+"/package", "", nil))
	h.checkCancellation(id, second)
	h.checkLicenseFacts(id)
	h.checkDeclaredCodes()
}

// checkInstalledPackage downloads the package as the customer and compares it with what was drafted and signed.
func (h *harness) checkInstalledPackage(id ids.UUID, lid, token string, tenantsFile []byte) {
	h.t.Helper()
	files := h.readZip(h.send(customerAdmin(id), "GET", "/kanri/v1/tenant/licenses/"+lid+"/package", "", nil))
	if len(files) != 2 || !bytes.Equal(files["tenants.json"], tenantsFile) || strings.TrimSpace(string(files["license.jwt"])) != token {
		h.t.Fatalf("package = %q", files)
	}
	verified, err := h.issuer.BuildVerifier(h.t).Verify(files["license.jwt"])
	if err != nil || verified.RegistrySHA256 != license.HashRegistry(files["tenants.json"]) {
		h.t.Fatalf("installed license = %+v %v", verified, err)
	}
}

func (h *harness) checkCancellation(id ids.UUID, lid string) {
	h.t.Helper()
	path := buildLicensesPath(id) + "/" + lid
	cancelled := h.expect(h.send(ana.token(), "POST", path+"/cancel", newKey(), map[string]any{"reason": "wrong file"}), 200, "").body
	if cancelled["state"] != "cancelled" || cancelled["cancel_reason"] != "wrong file" {
		h.t.Fatalf("cancelled = %v", cancelled)
	}
	h.expect(h.send(ana.token(), "POST", path+"/cancel", newKey(), map[string]any{"reason": "again"}), 409, "KANRI-0011")
	h.expect(h.send(customerAdmin(id), "GET", "/kanri/v1/tenant/licenses/"+lid+"/package", "", nil), 409, "KANRI-0011")
	own := h.expect(h.send(customerAdmin(id), "GET", "/kanri/v1/tenant/licenses", "", nil), 200, "")
	for _, l := range listLicenses(own) {
		for _, field := range []string{"created_by", "reason", "cancel_reason"} {
			if _, ok := l[field]; ok {
				h.t.Fatalf("the customer sees %s: %v", field, l)
			}
		}
	}
}

func (h *harness) checkLicenseFacts(id ids.UUID) {
	h.t.Helper()
	h.readOperatorFact(id, "license.cancelled")
	if facts := h.readFacts("license.registered"); len(facts) != 4 {
		h.t.Fatalf("license.registered facts = %d, want 2 in each trail", len(facts))
	}
	byActor := map[string]int{}
	for _, f := range h.readFacts("license.downloaded") {
		actor := f.headers["ce_actorid"]
		byActor[actor]++
		if f.fact.Details["tenant_id"] != id.String() || f.fact.TargetType != "license" {
			h.t.Fatalf("fact = %+v", f.fact)
		}
		if f.tenantID == platformTenant && actor == "customer-admin" && f.fact.ActorLabel != "" {
			h.t.Fatalf("the platform trail has the name of a customer: %+v", f.fact)
		}
	}
	if byActor["customer-admin"] != 2 || byActor[ana.subject] != 2 {
		h.t.Fatalf("downloads in the trails = %v", byActor)
	}
}

// TestACustomerNeverReachesTheLicenseOrTheExtensionsOfAnother uses tokens that are valid in everything but the owner.
func TestACustomerNeverReachesTheLicenseOrTheExtensionsOfAnother(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	victim, stranger := h.createActive("Victim", "byoc"), h.createActive("Stranger", "byoc")
	own, theirs := h.issueLicense(stranger), h.issueLicense(victim)
	token := customerAdmin(stranger)

	if list := listLicenses(h.expect(h.send(token, "GET", "/kanri/v1/tenant/licenses", "", nil), 200, "")); len(list) != 1 || list[0]["id"] != own {
		t.Fatalf("licenses = %v, want only its own", list)
	}
	h.readZip(h.send(token, "GET", "/kanri/v1/tenant/licenses/"+own+"/package", "", nil))
	refused := h.expect(h.send(token, "GET", "/kanri/v1/tenant/licenses/"+theirs+"/package", "", nil), 404, "KANRI-0010")
	unknown := h.expect(h.send(token, "GET", "/kanri/v1/tenant/licenses/"+ids.NewV7().String()+"/package", "", nil), 404, "KANRI-0010")
	if refused.body["title"] != unknown.body["title"] {
		t.Fatalf("the answer tells that the license exists: %s and %s", refused.raw, unknown.raw)
	}
	for _, query := range []string{"?tenant_id=" + victim.String(), "?id=" + victim.String()} {
		r := h.send(token, "GET", "/kanri/v1/tenant/licenses"+query, "", nil)
		if strings.Contains(string(r.raw), theirs) {
			t.Fatalf("%s answered the license of another: %s", query, r.raw)
		}
	}

	admin := customerScopes(stranger, "kanri:licenses:read", "kanri:licenses:issue", "kanri:tenants:read", "kanri:tenants:write")
	path := buildLicensesPath(victim)
	for _, call := range []struct{ method, path string }{
		{"GET", path}, {"GET", path + "/draft"}, {"GET", path + "/" + theirs + "/package"}, {"GET", "/kanri/v1/licenses"},
		{"GET", "/kanri/v1/tenants/" + victim.String()},
	} {
		h.expect(h.send(admin, call.method, call.path, "", nil), 403, "KANRI-0001")
	}
	h.expect(h.send(admin, "POST", path+"/"+theirs+"/cancel", newKey(), map[string]any{"reason": "x"}), 403, "KANRI-0001")
	h.expect(h.send(admin, "POST", path+"/register", newKey(), map[string]any{"token": "x", "reason": "x"}), 403, "KANRI-0001")
	if list := listLicenses(h.send(ana.token(), "GET", path, "", nil)); len(list) != 1 || list[0]["state"] != "active" {
		t.Fatalf("licenses of the victim = %v", list)
	}
	h.expect(h.send(ana.token(), "GET", buildLicensesPath(stranger)+"/"+theirs+"/package", "", nil), 404, "KANRI-0010")
	h.expect(h.send(ana.token(), "POST", buildLicensesPath(stranger)+"/"+theirs+"/cancel", newKey(), map[string]any{"reason": "x"}), 404, "KANRI-0010")

	saas, neighbour := h.createActive("One", "saas"), h.createActive("Two", "saas")
	h.expect(h.send(customerAdmin(saas), "PUT", ownExtensions+"kiroku?tenant_id="+neighbour.String(), newKey(), buildSwitch(false)), 200, "")
	if got := h.readExtension(neighbour, "kiroku"); got["desired"] != true {
		t.Fatalf("kiroku of the neighbour = %v", got)
	}
	if got := h.readExtension(saas, "kiroku"); got["desired"] != false {
		t.Fatalf("own kiroku = %v", got)
	}
	h.checkDeclaredCodes()
}

func TestAnOperatorNeverLicensesWhatIsNotContracted(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id, other := h.createActive("Own Install", "byoc"), h.createActive("Other", "byoc")
	for name, change := range map[string]func(*license.License){
		"another product": func(l *license.License) { l.Products = []string{"kura", "mado"} },
		"a longer term":   func(l *license.License) { l.ExpiresAt = l.ExpiresAt.AddDate(1, 0, 0) },
		"another tenant":  func(l *license.License) { l.DeploymentID = other.String() },
		"another file":    func(l *license.License) { l.RegistrySHA256 = strings.Repeat("0", 64) },
	} {
		token, _ := h.signDraft(id, change)
		if r := h.register(id, token); r.status != 422 || r.code() != "KANRI-0009" {
			t.Fatalf("%s: %d %s", name, r.status, r.raw)
		}
	}
	token, _ := h.signDraft(id, nil)
	h.expect(h.register(other, token), 422, "KANRI-0009")
	h.expect(h.register(id, token+"x"), 422, "KANRI-0013")
	h.expect(h.send(appToken(platformTenant, allScopes...), "POST", buildLicensesPath(id)+"/register", newKey(), map[string]any{"token": token, "reason": "x"}), 403, "KUMI-0004")
	h.expect(h.send(carla.token(), "POST", buildLicensesPath(id)+"/register", newKey(), map[string]any{"token": token, "reason": "x"}), 401, "KUMI-0002")

	path := "/kanri/v1/tenants/" + id.String()
	h.expect(h.send(ana.token(), "POST", path+"/suspend", newKey(), map[string]any{"reason": "payment"}), 200, "")
	h.expect(h.register(id, token), 409, "KANRI-0002")
	h.expect(h.send(ana.token(), "GET", path+"/licenses/draft", "", nil), 409, "KANRI-0002")
	h.expect(h.send(ana.token(), "POST", path+"/reactivate", newKey(), map[string]any{}), 200, "")
	h.expect(h.register(id, token), 422, "KANRI-0009")

	saas := h.createActive("Hosted", "saas")
	h.expect(h.send(ana.token(), "GET", buildLicensesPath(saas)+"/draft", "", nil), 409, "KANRI-0012")
	h.expect(h.register(saas, token), 409, "KANRI-0012")
	if n := h.countRows(`SELECT count(*) FROM licenses`); n != 0 {
		t.Fatalf("licenses = %d, want none", n)
	}
	if facts := h.readFacts("license.registered"); len(facts) != 0 {
		t.Fatalf("facts of refused licenses = %+v", facts)
	}
	h.checkDeclaredCodes()
}

func TestTheLicensesAboutToExpire(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id, closed := h.createActive("Own Install", "byoc"), h.createActive("Closed", "byoc")
	byoc, platform := h.issueLicense(id), h.issueLicense(platformTenant)
	h.issueLicense(closed)
	path := "/kanri/v1/tenants/" + closed.String()
	h.expect(h.send(ana.token(), "POST", path+"/close", newKey(), map[string]any{"reason": "end"}), 202, "")
	h.expect(h.send(bruno.token(), "POST", path+"/close/approve", newKey(), nil), 200, "")

	list := func(query string) []map[string]any {
		return listLicenses(h.expect(h.send(ana.token(), "GET", "/kanri/v1/licenses"+query, "", nil), 200, ""))
	}
	if got := list(""); len(got) != 0 {
		t.Fatalf("licenses in 60 days = %v", got)
	}
	if got := list("?expiring_within_days=400"); len(got) != 2 || got[0]["id"] != byoc || got[1]["id"] != platform || got[1]["registry_sha256"] != nil {
		t.Fatalf("licenses in 400 days = %v", got)
	}
	h.clock.Advance(250 * 24 * time.Hour)
	if got := list("?expiring_within_days=0"); len(got) != 1 || got[0]["state"] != "expired" {
		t.Fatalf("expired licenses = %v", got)
	}
	h.checkDeclaredCodes()
}

func TestTheHistoryOfLicensesIsAppendOnly(t *testing.T) {
	h := newHarness(t)
	h.createStarterPlan()
	id := h.createActive("Own Install", "byoc")
	h.issueLicense(id)
	h.issueLicense(id)
	for _, statement := range []string{
		`UPDATE licenses SET token = 'x'`, `UPDATE licenses SET expires_at = expires_at + interval '1 year'`, `DELETE FROM licenses`, `TRUNCATE licenses`,
		`UPDATE licenses SET superseded_by = NULL WHERE superseded_by IS NOT NULL`,
		`UPDATE licenses SET cancelled_at = now()`,
	} {
		if _, err := h.pool.Exec(h.ctx, statement); err == nil {
			t.Errorf("accepted: %s", statement)
		}
	}
}
