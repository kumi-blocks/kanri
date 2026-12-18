package bootstrap

import (
	"bytes"
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"go.yaml.in/yaml/v3"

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
	want := []auth.Permission{"kanri:licenses:read", "kanri:plans:read", "kanri:plans:write", "kanri:registry:write",
		"kanri:tenant:read", "kanri:tenants:lifecycle", "kanri:tenants:read", "kanri:tenants:write"}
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
		stepUp := slices.Contains(scope.Marks, httpkit.MarkStepUp)
		if stepUp != (scope.Name == "kanri:tenants:lifecycle") {
			t.Errorf("%s: step_up = %v, only the lifecycle asks for it", scope.Name, stepUp)
		}
	}
}
