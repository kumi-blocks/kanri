package domain

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type UnitOfWork interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Every read and write of one license takes the tenant too, so an id of another tenant is not found.

type LicenseRepository interface {
	// SupersedeCurrent marks the current license of the tenant, when it has one, as superseded by another.
	SupersedeCurrent(ctx context.Context, tenantID, by ids.UUID) error
	InsertLicense(ctx context.Context, l License) error
	LockLicense(ctx context.Context, tenantID, id ids.UUID) (License, error)
	SaveCancellation(ctx context.Context, l License) error
}

type LicenseReader interface {
	GetLicense(ctx context.Context, tenantID, id ids.UUID) (License, error)
	ListTenantLicenses(ctx context.Context, tenantID ids.UUID) ([]License, error)
	// ListCurrentUntil lists the current licenses that expire up to an instant, of every tenant not closed.
	ListCurrentUntil(ctx context.Context, until time.Time) ([]License, error)
}

type TenantLocker interface {
	LockTenant(ctx context.Context, id ids.UUID) (tenants.Tenant, error)
}

type TenantReader interface {
	GetTenant(ctx context.Context, id ids.UUID) (tenants.Tenant, error)
	ListTenantsByID(ctx context.Context, list []ids.UUID) ([]tenants.Tenant, error)
}
