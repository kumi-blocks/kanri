package domain

import (
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

const (
	QuotaSoft   = "soft"
	QuotaHard   = "hard"
	PeriodMonth = "month"
)

var (
	// IncludedProducts come with any contracted product: nagare (ADR 09 section 4.2, ADR-0027 C1) and kiroku (ADR 23).
	IncludedProducts = []string{"nagare", "kiroku"}

	planIDPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	productPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,30}$`)
	limitPattern   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
)

type Meter struct {
	Name        string `json:"name"`
	Included    int64  `json:"included"`
	Period      string `json:"period"`
	QuotaPolicy string `json:"quota_policy"`
}

// ProductTerms is what a plan version gives on one product, without price (ADR 04 section 1).
type ProductTerms struct {
	Rate           *tenancy.Rate    `json:"rate"`
	ResourceLimits map[string]int64 `json:"resource_limits"`
	Meters         []Meter          `json:"meters"`
}

type Plan struct {
	ID            string
	Name          string
	LatestVersion int
	CreatedAt     time.Time
}

// PlanVersion never changes once created; a contract points to one.
type PlanVersion struct {
	PlanID    string
	Version   int
	Products  map[string]ProductTerms
	CreatedAt time.Time
}

// ProductOverride is a negotiated exception: each field set replaces the plan's.
type ProductOverride struct {
	Rate           *tenancy.Rate    `json:"rate,omitempty"`
	ResourceLimits map[string]int64 `json:"resource_limits,omitempty"`
}

type Overrides map[string]ProductOverride

func ValidatePlanID(id string) error {
	if !planIDPattern.MatchString(id) {
		return errs.Newf(errs.InvalidField, "plan id %q must match %s", id, planIDPattern)
	}
	return nil
}

func ValidateProducts(products map[string]ProductTerms) error {
	if len(products) == 0 {
		return errs.New(errs.InvalidField, "a plan version needs at least one product")
	}
	for name, terms := range products {
		if !productPattern.MatchString(name) {
			return errs.Newf(errs.InvalidField, "product %q must match %s", name, productPattern)
		}
		if err := validateTerms(name, terms.Rate, terms.ResourceLimits); err != nil {
			return err
		}
		for _, m := range terms.Meters {
			if err := validateMeter(name, m); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTerms(product string, rate *tenancy.Rate, limits map[string]int64) error {
	if rate != nil && (rate.RPS <= 0 || rate.Burst < 1) {
		return errs.Newf(errs.InvalidField, "product %s: rate needs rps > 0 and burst >= 1", product)
	}
	for name, limit := range limits {
		if !limitPattern.MatchString(name) || limit < 0 {
			return errs.Newf(errs.InvalidField, "product %s: resource limit %q must be a name with a value >= 0", product, name)
		}
	}
	return nil
}

func validateMeter(product string, m Meter) error {
	switch {
	case !limitPattern.MatchString(m.Name):
		return errs.Newf(errs.InvalidField, "product %s: meter name %q must match %s", product, m.Name, limitPattern)
	case m.Included < 0:
		return errs.Newf(errs.InvalidField, "product %s: meter %s includes a negative amount", product, m.Name)
	case m.Period != PeriodMonth:
		return errs.Newf(errs.InvalidField, "product %s: meter %s period must be month", product, m.Name)
	case m.QuotaPolicy != QuotaSoft && m.QuotaPolicy != QuotaHard:
		return errs.Newf(errs.InvalidField, "product %s: meter %s quota_policy must be soft or hard", product, m.Name)
	}
	return nil
}

// ValidateOverrides accepts exceptions only for products the plan version has.
func ValidateOverrides(overrides Overrides, version PlanVersion) error {
	for name, o := range overrides {
		if _, ok := version.Products[name]; !ok {
			return errs.Newf(errs.InvalidField, "override of product %s, which plan %s v%d does not have", name, version.PlanID, version.Version)
		}
		if err := validateTerms(name, o.Rate, o.ResourceLimits); err != nil {
			return err
		}
	}
	return nil
}

// ResolveEntitlements is the contract as the products see it: the plan version with the overrides applied, plus the
// included products when anything is contracted. Meters stay with Kanri.
func ResolveEntitlements(version PlanVersion, overrides Overrides) map[string]tenancy.Entitlement {
	out := make(map[string]tenancy.Entitlement, len(version.Products)+len(IncludedProducts))
	for name, terms := range version.Products {
		e := tenancy.Entitlement{Rate: terms.Rate, ResourceLimits: maps.Clone(terms.ResourceLimits)}
		if o, ok := overrides[name]; ok {
			if o.Rate != nil {
				e.Rate = o.Rate
			}
			if e.ResourceLimits == nil && len(o.ResourceLimits) > 0 {
				e.ResourceLimits = map[string]int64{}
			}
			maps.Copy(e.ResourceLimits, o.ResourceLimits)
		}
		if e.ResourceLimits == nil {
			e.ResourceLimits = map[string]int64{}
		}
		out[name] = e
	}
	if len(out) == 0 {
		return out
	}
	for _, name := range IncludedProducts {
		if _, ok := out[name]; !ok {
			out[name] = tenancy.Entitlement{ResourceLimits: map[string]int64{}}
		}
	}
	return out
}

func ListProductNames(products map[string]tenancy.Entitlement) []string {
	return slices.Sorted(maps.Keys(products))
}
