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
	"slices"
	"testing"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"go.yaml.in/yaml/v3"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kagi"
)

const (
	committedSpec   = "../../../api/openapi/kanri.v1.yaml"
	committedMatrix = "../../../api/openapi/kanri.v1.access.csv"
)

var update = flag.Bool("update", false, "rewrite the committed OpenAPI document and the access matrix from the code")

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

func buildPolicy(t *testing.T, installation auth.Installation) *auth.RoutePolicy {
	t.Helper()
	spec, err := ExportSpec()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := auth.NewInstallationPolicyFromOpenAPI(spec, installation, httpkit.SecurityScheme)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestEveryRouteHasOneScopeUnderTheKanriPrefix(t *testing.T) {
	policy := buildPolicy(t, auth.InstallationSaaS)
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

// TestEveryScopeSaysWhereItShowsInTheConsole keeps what the catalog of Kagi needs of each scope (ADR 32, 2.2).
func TestEveryScopeSaysWhereItShowsInTheConsole(t *testing.T) {
	doc := readScopeContract(t)
	if doc.Scopes.Module != httpkit.Module {
		t.Errorf("module = %q", doc.Scopes.Module)
	}
	for _, scope := range doc.Scopes.Scopes {
		if scope.Description == "" || scope.Label["en"] == "" || scope.Label["pt"] == "" {
			t.Errorf("%s needs a description and the en and pt labels", scope.Name)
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

func newBareRouter(t *testing.T, installation auth.Installation) http.Handler {
	t.Helper()
	router, err := httpkit.NewRouter(httpkit.RouterConfig{
		Installation: installation, Verifier: authtest.NewVerifier(), Resolver: openResolver{}, Logger: slog.New(slog.DiscardHandler),
		DocsMode: httpkit.DocsProtected, Catalog: ListCatalog(), Modules: BuildRoutes(nil),
		ClientKeys: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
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

// TestEveryRouteRefusesWhoItsScopeDoesNotTake sends each refused request of the contract to every route, in both
// installations (ADR 42).
func TestEveryRouteRefusesWhoItsScopeDoesNotTake(t *testing.T) {
	for _, installation := range []auth.Installation{auth.InstallationSaaS, auth.InstallationBYOC} {
		t.Run(string(installation), func(t *testing.T) {
			policy := buildPolicy(t, installation)
			undenied, err := authtest.FindUndeniedRoutes(newBareRouter(t, installation), policy)
			if err != nil {
				t.Fatal(err)
			}
			for _, route := range undenied {
				t.Error(route)
			}
			if absent := len(policy.ListAbsent()); (absent > 0) != (installation == auth.InstallationBYOC) {
				t.Errorf("%d absent routes", absent)
			}
		})
	}
}

func TestCommittedAccessMatrixIsWhatTheContractSays(t *testing.T) {
	if err := authtest.CheckMatrixFile(committedMatrix, buildPolicy(t, auth.InstallationSaaS), *update); err != nil {
		t.Fatal(err)
	}
}

// TestOnlyKumiAuthTellsCallersApart keeps the rule of who calls in the scopes (ADR 42).
func TestOnlyKumiAuthTellsCallersApart(t *testing.T) {
	findings, err := authtest.FindCallerChecks("../..", authtest.CallerCheckException{
		File: "platform/audit/audit.go", Function: "isPlatform",
		Reason: "Tells the trail of Kumi from the one of a customer, never who calls.",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

func TestTheRoutesOutOfTheContractAskWhatTheyDeclare(t *testing.T) {
	router := newBareRouter(t, auth.InstallationSaaS)
	token := authtest.BuildToken(ids.NewV7())
	for name, c := range map[string]struct {
		path, token string
		want        int
	}{
		"the client keys":      {"/.well-known/jwks.json", "", http.StatusOK},
		"docs without a token": {"/kanri/v1/docs/", "", http.StatusUnauthorized},
		"docs":                 {"/kanri/v1/docs/", token, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s = %d, want %d", name, rec.Code, c.want)
		}
	}
}

func TestTheInstallationIsRequiredAndAgreesWithTheRest(t *testing.T) {
	build := func(installation auth.Installation, kagiURL string) Config {
		return Config{Auth: auth.Config{Installation: installation}, Kagi: kagi.Config{URL: kagiURL}}
	}
	for _, cfg := range []Config{build(auth.InstallationSaaS, "http://kagi"), build(auth.InstallationSaaS, ""), build(auth.InstallationBYOC, "")} {
		if err := cfg.checkInstallation(); err != nil {
			t.Errorf("%q refused: %v", cfg.Auth.Installation, err)
		}
	}
	for _, cfg := range []Config{build("", ""), build(auth.InstallationBYOC, "http://kagi")} {
		if err := cfg.checkInstallation(); err == nil {
			t.Errorf("%q with Kagi at %q accepted", cfg.Auth.Installation, cfg.Kagi.URL)
		}
	}
}

// TestAPlanAcceptsEverythingTheCatalogLists ties the catalog the console offers to what a plan version takes.
func TestAPlanAcceptsEverythingTheCatalogLists(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/kanri/v1/catalog", nil)
	req.Header.Set("Authorization", "Bearer "+authtest.Default().SignToken(authtest.Token{TenantID: ids.NewV7(), Subject: "ana",
		Caller: auth.CallerOperator, Scopes: []string{"kanri:plans:read"}}))
	rec := httptest.NewRecorder()
	newBareRouter(t, auth.InstallationSaaS).ServeHTTP(rec, req)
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
