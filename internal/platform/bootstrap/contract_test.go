package bootstrap

import (
	"bytes"
	"flag"
	"os"
	"slices"
	"testing"

	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"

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
