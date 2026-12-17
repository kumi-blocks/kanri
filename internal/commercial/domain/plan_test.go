package domain

import (
	"testing"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

func TestValidateProductsRefusesBadTerms(t *testing.T) {
	cases := map[string]map[string]ProductTerms{
		"empty":        {},
		"product name": {"Kura": {}},
		"rate":         {"kura": {Rate: &tenancy.Rate{RPS: 0, Burst: 1}}},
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
	if _, ok := got[IncludedProduct]; !ok {
		t.Fatal("nagare is not included")
	}
	if err := ValidateOverrides(Overrides{"mado": {}}, version); !errs.HasCode(err, errs.InvalidField) {
		t.Fatalf("override of a product outside the plan = %v", err)
	}
	if len(ResolveEntitlements(PlanVersion{}, nil)) != 0 {
		t.Fatal("an empty plan gives products")
	}
}
