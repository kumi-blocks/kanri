package domain

import (
	"slices"
	"testing"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

func TestValidateProductsRefusesBadTerms(t *testing.T) {
	cases := map[string]map[string]ProductTerms{
		"empty":        {},
		"product name": {"Kura": {}},
		"not sold":     {"kura": {}, "mado": {}},
		"kiroku":       {"kura": {}, "kiroku": {}},
		"nagare":       {"nagare": {}},
		"rate":         {"kura": {Rate: &tenancy.Rate{RPS: 0, Burst: 1}}},
		"half a rate":  {"kura": {Rate: &tenancy.Rate{RPS: 0.5, Burst: 1}}},
		"a fraction":   {"kura": {Rate: &tenancy.Rate{RPS: 10.5, Burst: 20}}},
		"huge rate":    {"kura": {Rate: &tenancy.Rate{RPS: 1_000_001, Burst: 1}}},
		"no burst":     {"kura": {Rate: &tenancy.Rate{RPS: 1, Burst: 0}}},
		"huge burst":   {"kura": {Rate: &tenancy.Rate{RPS: 1, Burst: 1_000_001}}},
		"limit":        {"kura": {ResourceLimits: map[string]int64{"ledgers": -1}}},
		"meter period": {"kura": {Meters: []Meter{{Name: "tx", Period: "year", QuotaPolicy: QuotaSoft}}}},
		"meter policy": {"kura": {Meters: []Meter{{Name: "tx", Period: PeriodMonth, QuotaPolicy: "loose"}}}},
	}
	for name, products := range cases {
		if err := ValidateProducts(products); !errs.HasCode(err, errs.InvalidField) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	ok := map[string]ProductTerms{"kura": {Rate: &tenancy.Rate{RPS: 1, Burst: 1}, Meters: []Meter{{Name: "tx", Period: PeriodMonth, QuotaPolicy: QuotaHard}}}}
	if err := ValidateProducts(ok); err != nil {
		t.Fatal(err)
	}
	for _, product := range SoldProducts {
		if err := ValidateProducts(map[string]ProductTerms{product: {}}); err != nil {
			t.Errorf("%s alone: %v", product, err)
		}
	}
}

func TestResolveEntitlementsAppliesOverridesFieldByField(t *testing.T) {
	version := PlanVersion{PlanID: "growth", Version: 3, Products: map[string]ProductTerms{
		"kura": {Rate: &tenancy.Rate{RPS: 10, Burst: 20}, ResourceLimits: map[string]int64{"ledgers": 5, "accounts": 100}},
	}}
	overrides := Overrides{"kura": {ResourceLimits: map[string]int64{"ledgers": 50}}}
	if err := ValidateOverrides(overrides, version); err != nil {
		t.Fatal(err)
	}
	got := ResolveEntitlements(version, overrides)
	kura := got["kura"]
	if kura.Rate.RPS != 10 || kura.ResourceLimits["ledgers"] != 50 || kura.ResourceLimits["accounts"] != 100 {
		t.Fatalf("kura = %+v", kura)
	}
	if version.Products["kura"].ResourceLimits["ledgers"] != 5 {
		t.Fatal("the plan version changed")
	}
	if names := ListProductNames(got); !slices.Equal(names, []string{"kura"}) {
		t.Fatalf("products = %v, want only what the plan sells", names)
	}
	if err := ValidateOverrides(Overrides{"mado": {}}, version); !errs.HasCode(err, errs.InvalidField) {
		t.Fatalf("override of a product outside the plan = %v", err)
	}
	if len(ResolveEntitlements(PlanVersion{}, nil)) != 0 {
		t.Fatal("an empty plan gives products")
	}
}

func TestAnExtensionTakesNoOverride(t *testing.T) {
	version := PlanVersion{PlanID: "growth", Version: 1, Products: map[string]ProductTerms{"kura": {}},
		Extensions: map[string]ExtensionTerms{"kiroku": {ResourceLimits: map[string]int64{"exports": 3}}}}
	if err := ValidateOverrides(Overrides{"kiroku": {}}, version); !errs.HasCode(err, errs.InvalidField) {
		t.Fatalf("override of an extension = %v", err)
	}
}

func TestValidateExtensionsTakesOnlyLimitsOfKnownExtensions(t *testing.T) {
	cases := map[string]map[string]ExtensionTerms{
		"product":  {"kura": {}},
		"platform": {"mado": {}},
		"rate":     {"nagare": {Rate: &tenancy.Rate{RPS: 0, Burst: 1}}},
		"limit":    {"kiroku": {ResourceLimits: map[string]int64{"exports": -1}}},
	}
	for name, extensions := range cases {
		if err := ValidateExtensions(extensions); !errs.HasCode(err, errs.InvalidField) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	for name, extensions := range map[string]map[string]ExtensionTerms{"absent": nil, "limits": {"nagare": {ResourceLimits: map[string]int64{"webhooks": 0}}}} {
		if err := ValidateExtensions(extensions); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestResolveExtensionTermsListsEveryExtension(t *testing.T) {
	version := PlanVersion{Extensions: map[string]ExtensionTerms{"kiroku": {ResourceLimits: map[string]int64{"exports": 3}}}}
	got := ResolveExtensionTerms(version)
	if len(got) != 2 || got["kiroku"].ResourceLimits["exports"] != 3 || got["nagare"].ResourceLimits == nil {
		t.Fatalf("extensions = %+v", got)
	}
	got["kiroku"].ResourceLimits["exports"] = 9
	if version.Extensions["kiroku"].ResourceLimits["exports"] != 3 {
		t.Fatal("the plan version changed")
	}
}
