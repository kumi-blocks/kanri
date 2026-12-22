package domain

import "github.com/kumi-blocks/libs/kumi-core/go/errs"

var (
	ErrInvalidTransition      = errs.Define("KANRI-0002", "invalid_transition", 409, 9, "Invalid tenant transition")
	ErrCloseNotApproved       = errs.Define("KANRI-0004", "close_not_approved", 409, 9, "Close request cannot be approved")
	ErrTenantNotFound         = errs.Define("KANRI-0005", "tenant_not_found", 404, 5, "Tenant not found")
	ErrTenantKindNotSupported = errs.Define("KANRI-0012", "tenant_kind_not_supported", 409, 9, "Not available for this kind of tenant")
)
