package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"go.yaml.in/yaml/v3"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
)

const committedSpec = "../../../api/openapi/kanri.v1.yaml"

var update = flag.Bool("update", false, "rewrite the committed OpenAPI document from the code")

func TestCommittedSpecIsWhatTheCodeServes(t *testing.T) {
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err = os.WriteFile(committedSpec, spec, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed, err := os.ReadFile(committedSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(spec, committed) {
		t.Fatalf("%s is out of date: run go test ./internal/platform/bootstrap -run TestCommittedSpec -update and commit", committedSpec)
	}
	again, err := ExportSpec()
	if err != nil || !bytes.Equal(spec, again) {
		t.Fatal("the export is not deterministic")
	}
}

func TestEveryRouteHasOneScopeUnderTheKanriPrefix(t *testing.T) {
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := auth.NewRoutePolicyFromOpenAPI(spec, httpkit.SecurityScheme)
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range policy.ListPatterns() {
		if !bytes.Contains([]byte(pattern), []byte(" /kanri/v1/")) {
			t.Errorf("route %s is outside /kanri/v1", pattern)
		}
	}
	want := []auth.Permission{"kanri:extensions:write", "kanri:licenses:issue", "kanri:licenses:read", "kanri:plans:read", "kanri:plans:write", "kanri:registry:write",
		"kanri:tenant:read", "kanri:tenant_licenses:read", "kanri:tenants:lifecycle", "kanri:tenants:read", "kanri:tenants:write"}
	if got := policy.ListPermissions(); !slices.Equal(got, want) {
		t.Errorf("permissions = %v, want %v", got, want)
	}
}

func TestEveryCatalogCodeIsDeclaredByARoute(t *testing.T) {
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	undocumented, err := apierr.FindUndocumented(spec, ListCatalog()...)
	if err != nil || len(undocumented) > 0 {
		t.Errorf("catalog codes no route declares: %v %v", undocumented, err)
	}
}

type scopeContract struct {
	Paths map[string]map[string]struct {
		Security []map[string][]string `yaml:"security"`
		Codes    []string              `yaml:"x-kumi-error-codes"`
	} `yaml:"paths"`
	Scopes struct {
		Module string `yaml:"module"`
		Scopes []struct {
			Name        string            `yaml:"name"`
			Description string            `yaml:"description"`
			Label       map[string]string `yaml:"label"`
			Marks       []string          `yaml:"marks"`
		} `yaml:"scopes"`
	} `yaml:"x-kumi-scopes"`
}

func readScopeContract(t *testing.T) scopeContract {
	t.Helper()
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc scopeContract
	if err := yaml.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// listScopeRoutes answers, per scope a route requires, whether every route of it is for the platform tenant only.
func listScopeRoutes(doc scopeContract) map[string]bool {
	platformOnly := map[string]bool{}
	for _, item := range doc.Paths {
		for _, op := range item {
			for _, requirement := range op.Security {
				for _, scope := range requirement[httpkit.SecurityScheme] {
					operatorRoute := slices.Contains(op.Codes, string(httpkit.ErrPlatformTenantRequired.Code))
					previous, seen := platformOnly[scope]
					platformOnly[scope] = operatorRoute && (!seen || previous)
				}
			}
		}
	}
	return platformOnly
}

// TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire keeps the x-kumi-scopes block, the source of the catalog of
// Kagi, equal to what the routes enforce (ADR 32, 2.2).
func TestScopeBlockDeclaresExactlyTheScopesTheRoutesRequire(t *testing.T) {
	doc := readScopeContract(t)
	routes := listScopeRoutes(doc)
	required := make([]string, 0, len(routes))
	for scope := range routes {
		required = append(required, scope)
	}
	slices.Sort(required)
	declared := make([]string, 0, len(doc.Scopes.Scopes))
	for _, scope := range doc.Scopes.Scopes {
		declared = append(declared, scope.Name)
	}
	slices.Sort(declared)
	if doc.Scopes.Module != httpkit.Module || !slices.Equal(declared, required) {
		t.Errorf("x-kumi-scopes of %q declares %v, the routes require %v", doc.Scopes.Module, declared, required)
	}
}

// TestPlatformOnlyMarksTheScopesOfTheOperatorRoutes ties the platform_only mark to the routes that refuse a customer
// tenant (KANRI-0001), so Kagi never grants a customer what Kanri would refuse.
func TestPlatformOnlyMarksTheScopesOfTheOperatorRoutes(t *testing.T) {
	doc := readScopeContract(t)
	routes := listScopeRoutes(doc)
	for _, scope := range doc.Scopes.Scopes {
		if scope.Description == "" || scope.Label["en"] == "" || scope.Label["pt"] == "" {
			t.Errorf("%s needs a description and the en and pt labels", scope.Name)
		}
		if marked := slices.Contains(scope.Marks, httpkit.MarkPlatformOnly); marked != routes[scope.Name] {
			t.Errorf("%s: platform_only = %v, its routes are for the platform tenant only = %v", scope.Name, marked, routes[scope.Name])
		}
	}
}

// TestFreshMFAMarksTheScopesThatChangeATenantAPlanOrALicense is the table of ADR 40: a write scope left out of it is a
// decision to take there, not here.
func TestFreshMFAMarksTheScopesThatChangeATenantAPlanOrALicense(t *testing.T) {
	want := []string{"kanri:extensions:write", "kanri:licenses:issue", "kanri:plans:write", "kanri:tenants:lifecycle", "kanri:tenants:write"}
	var got []string
	for _, scope := range readScopeContract(t).Scopes.Scopes {
		if slices.Contains(scope.Marks, httpkit.MarkFreshMFA) {
			got = append(got, scope.Name)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("fresh_mfa scopes = %v, want %v", got, want)
	}
}

func newRefusingRouter(t *testing.T) http.Handler {
	t.Helper()
	router, err := httpkit.NewRouter(httpkit.RouterConfig{
		Verifier: authtest.Default().NewVerifier(), Resolver: openResolver{}, Logger: slog.New(slog.DiscardHandler), DocsMode: httpkit.DocsOff,
		Catalog: ListCatalog(), Modules: BuildRoutes(nil, platformTenant),
	})
	if err != nil {
		t.Fatal(err)
	}
	return router
}

type openResolver struct{}

func (openResolver) Resolve(_ context.Context, id ids.UUID) (tenancy.Tenant, error) {
	return tenancy.Tenant{ID: id}, nil
}

var platformTenant = ids.NewV7()

// TestEveryMarkedRouteAnswersTheChallenge fails when the API ignores a mark of its own contract (ADR 40).
func TestEveryMarkedRouteAnswersTheChallenge(t *testing.T) {
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	unchallenged, err := authtest.FindUnchallengedRoutes(newRefusingRouter(t), spec, httpkit.SecurityScheme)
	if err != nil || len(unchallenged) > 0 {
		t.Fatalf("marked routes with no challenge: %v %v", unchallenged, err)
	}
}

// TestNoRouteTakesTheTokenOfTheOtherSide sends to every route a token with its scope and a recent second factor, from
// the wrong side: a customer to the routes of the operator, and an operator to the routes of the customer. Both are
// refused before any use case runs, so a customer never reaches another tenant, and Kumi never reaches the switch that
// turns the trail of a customer off.
func TestNoRouteTakesTheTokenOfTheOtherSide(t *testing.T) {
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := auth.NewRoutePolicyFromOpenAPI(spec, httpkit.SecurityScheme)
	if err != nil {
		t.Fatal(err)
	}
	router := newRefusingRouter(t)
	customerRoutes := 0
	for _, pattern := range policy.ListPatterns() {
		route, _ := policy.ReadRoute(pattern)
		method, path, _ := strings.Cut(pattern, " ")
		tenantID, code := ids.NewV7(), httpkit.ErrPlatformTenantRequired.Code
		if path == "/kanri/v1/tenant" || strings.HasPrefix(path, "/kanri/v1/tenant/") {
			tenantID, code = platformTenant, httpkit.ErrCustomerTokenRequired.Code
			customerRoutes++
		}
		path = strings.NewReplacer("{name}", "kiroku", "{plan_id}", "starter").Replace(path)
		path = regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, ids.NewV7().String())
		req := httptest.NewRequest(method, path, strings.NewReader(requestBodies[pattern]))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "key")
		req.Header.Set("Authorization", "Bearer "+authtest.Default().SignToken(authtest.Token{TenantID: tenantID, Subject: "person",
			Scopes: []string{string(route.Permission)}, AuthMethods: []string{"pwd", "mfa"}, AuthTime: time.Now()}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(code)) {
			t.Errorf("%s: got %d, want 403 %s: %s", pattern, rec.Code, code, rec.Body)
		}
	}
	if customerRoutes != 4 {
		t.Errorf("customer routes = %d, want 4", customerRoutes)
	}
}

// TestAPlanAcceptsEverythingTheCatalogLists ties the catalog the console offers to what a plan version takes.
func TestAPlanAcceptsEverythingTheCatalogLists(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/kanri/v1/catalog", nil)
	req.Header.Set("Authorization", "Bearer "+authtest.Default().SignToken(authtest.Token{TenantID: platformTenant, Subject: "ana",
		Scopes: []string{"kanri:plans:read"}}))
	rec := httptest.NewRecorder()
	newRefusingRouter(t).ServeHTTP(rec, req)
	var catalog struct{ Products, Extensions []struct{ Name string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("got %d %v: %s", rec.Code, err, rec.Body)
	}
	if len(catalog.Products) != len(commercial.SoldProducts) || len(catalog.Extensions) != len(commercial.Extensions) {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, product := range catalog.Products {
		if err := commercial.ValidateProducts(map[string]commercial.ProductTerms{product.Name: {}}); err != nil {
			t.Error(err)
		}
	}
	for _, extension := range catalog.Extensions {
		if err := commercial.ValidateExtensions(map[string]commercial.ExtensionTerms{extension.Name: {}}); err != nil {
			t.Error(err)
		}
	}
}

var requestBodies = map[string]string{
	"PUT /kanri/v1/tenant/extensions/{name}":                          `{"enabled":false,"reason":"x"}`,
	"POST /kanri/v1/plans":                                            `{"id":"starter","name":"Starter"}`,
	"POST /kanri/v1/plans/{plan_id}/versions":                         `{"products":{}}`,
	"POST /kanri/v1/tenants":                                          `{"name":"A","plan_id":"starter","plan_version":1}`,
	"PUT /kanri/v1/tenants/{tenant_id}/contract":                      `{"plan_id":"starter","plan_version":1}`,
	"POST /kanri/v1/tenants/{tenant_id}/suspend":                      `{"reason":"fraud"}`,
	"POST /kanri/v1/tenants/{tenant_id}/reactivate":                   `{}`,
	"POST /kanri/v1/tenants/{tenant_id}/close":                        `{"reason":"x"}`,
	"POST /kanri/v1/tenants/{tenant_id}/licenses/register":            `{"token":"x","reason":"x"}`,
	"POST /kanri/v1/tenants/{tenant_id}/licenses/{license_id}/cancel": `{"reason":"x"}`,
}
