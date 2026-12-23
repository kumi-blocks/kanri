package domain

import (
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

const (
	QuotaSoft   = "soft"
	QuotaHard   = "hard"
	PeriodMonth = "month"

	maxRate = 1_000_000
)

const (
	ExtensionKiroku = "kiroku"
	ExtensionNagare = "nagare"
)

var (
	// SoldProducts is everything Kumi sells: what a plan may list, and what the license of our own SaaS covers.
	SoldProducts = []string{"kura", "mamori"}
	// Extensions come with any product. A plan only limits them, and the customer turns them on and off (ADR 41).
	Extensions = []string{ExtensionKiroku, ExtensionNagare}

	planIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	limitPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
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

// ExtensionTerms is what a plan version allows on one extension. It never says whether the extension is on.
type ExtensionTerms struct {
	Rate           *tenancy.Rate    `json:"rate,omitempty"`
	ResourceLimits map[string]int64 `json:"resource_limits,omitempty"`
}

type Plan struct {
	ID            string
	Name          string
	LatestVersion int
	CreatedAt     time.Time
}

// PlanVersion never changes once created; a contract points to one.
type PlanVersion struct {
	PlanID     string
	Version    int
	Products   map[string]ProductTerms
	Extensions map[string]ExtensionTerms
	CreatedAt  time.Time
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
		if slices.Contains(Extensions, name) {
			return errs.Newf(errs.InvalidField, "%s is an extension, not a product: its limits go in extensions", name)
		}
		if !slices.Contains(SoldProducts, name) {
			return errs.Newf(errs.InvalidField, "product %q is not sold, a plan lists only %s", name, strings.Join(SoldProducts, ", "))
		}
		if err := validateTerms("product "+name, terms.Rate, terms.ResourceLimits); err != nil {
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

func ValidateExtensions(extensions map[string]ExtensionTerms) error {
	for name, terms := range extensions {
		if !slices.Contains(Extensions, name) {
			return errs.Newf(errs.InvalidField, "extension %q must be one of %s", name, strings.Join(Extensions, ", "))
		}
		if err := validateTerms("extension "+name, terms.Rate, terms.ResourceLimits); err != nil {
			return err
		}
	}
	return nil
}

func validateTerms(subject string, rate *tenancy.Rate, limits map[string]int64) error {
	if rate != nil && !isEnforceable(*rate) {
		return errs.Newf(errs.InvalidField, "%s: rate needs a whole rps and a burst, both from 1 to %d", subject, maxRate)
	}
	for name, limit := range limits {
		if !limitPattern.MatchString(name) || limit < 0 {
			return errs.Newf(errs.InvalidField, "%s: resource limit %q must be a name with a value >= 0", subject, name)
		}
	}
	return nil
}

// isEnforceable reports whether kumi-ratelimit can hold the rate as it is written: it counts whole requests.
func isEnforceable(rate tenancy.Rate) bool {
	return rate.RPS >= 1 && rate.RPS <= maxRate && rate.RPS == math.Trunc(rate.RPS) && rate.Burst >= 1 && rate.Burst <= maxRate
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
		if err := validateTerms("product "+name, o.Rate, o.ResourceLimits); err != nil {
			return err
		}
	}
	return nil
}

// ResolveEntitlements is the contract as the products see it: the plan version with the overrides applied. Meters stay
// with Kanri.
func ResolveEntitlements(version PlanVersion, overrides Overrides) map[string]tenancy.Entitlement {
	out := make(map[string]tenancy.Entitlement, len(version.Products))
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
	return out
}

// ResolveExtensionTerms is the limits of every extension, also of the ones the plan version does not mention.
func ResolveExtensionTerms(version PlanVersion) map[string]ExtensionTerms {
	out := make(map[string]ExtensionTerms, len(Extensions))
	for _, name := range Extensions {
		terms := ExtensionTerms{Rate: version.Extensions[name].Rate, ResourceLimits: maps.Clone(version.Extensions[name].ResourceLimits)}
		if terms.ResourceLimits == nil {
			terms.ResourceLimits = map[string]int64{}
		}
		out[name] = terms
	}
	return out
}

func ListProductNames(products map[string]tenancy.Entitlement) []string {
	return slices.Sorted(maps.Keys(products))
}
