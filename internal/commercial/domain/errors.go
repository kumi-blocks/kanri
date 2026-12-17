package domain

import "github.com/kumi-blocks/libs/kumi-core/go/errs"

var (
	ErrPlanNotFound = errs.Define("KANRI-0006", "plan_not_found", 404, 5, "Plan not found")
	ErrPlanExists   = errs.Define("KANRI-0007", "plan_exists", 409, 6, "Plan already exists")
)
