package bootstrap

import (
	"context"
	"log/slog"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-license/go/license"

	commercialpg "github.com/kumi-blocks/kanri/internal/commercial/adapters/postgres"
	commercialcmd "github.com/kumi-blocks/kanri/internal/commercial/command"
	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	commercialapi "github.com/kumi-blocks/kanri/internal/commercial/httpapi"
	commercialq "github.com/kumi-blocks/kanri/internal/commercial/query"
	licensingpg "github.com/kumi-blocks/kanri/internal/licensing/adapters/postgres"
	licensingcmd "github.com/kumi-blocks/kanri/internal/licensing/command"
	licensing "github.com/kumi-blocks/kanri/internal/licensing/domain"
	licensingapi "github.com/kumi-blocks/kanri/internal/licensing/httpapi"
	licensingq "github.com/kumi-blocks/kanri/internal/licensing/query"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	tenantspg "github.com/kumi-blocks/kanri/internal/tenants/adapters/postgres"
	tenantscmd "github.com/kumi-blocks/kanri/internal/tenants/command"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
	tenantsapi "github.com/kumi-blocks/kanri/internal/tenants/httpapi"
	tenantsq "github.com/kumi-blocks/kanri/internal/tenants/query"
)

// ListCatalog is every code Kanri answers besides the chain ones; the contract test fails when a route declares none.
func ListCatalog() []errs.Definition {
	return []errs.Definition{
		httpkit.ErrPlatformTenantRequired, domain.ErrInvalidTransition, domain.ErrCloseNotApproved,
		domain.ErrTenantNotFound, domain.ErrTenantKindNotSupported, commercial.ErrPlanNotFound, commercial.ErrPlanExists, httpkit.ErrCustomerTokenRequired,
		licensing.ErrContractMismatch, licensing.ErrLicenseNotFound, licensing.ErrLicenseNotAvailable, licensing.ErrTokenRejected,
		errs.IdempotencyKeyRequired, errs.IdempotencyKeyReused, errs.IdempotencyInProgress, errs.InvalidField, errs.InvalidCursor,
		errs.Conflict,
	}
}

// Modules is every piece of Kanri over one database: the stores, the outbox of the registry and of the audit facts,
// and the use cases.
type Modules struct {
	DB        *pgtx.DB
	Tenants   *tenantspg.Store
	Plans     *commercialpg.Store
	Licenses  *licensingpg.Store
	Registry  *tenantspg.Registry
	Lifecycle tenantscmd.LifecycleDeps
	// Verifier trusts the license keys of the binary; Kanri registers only what a product would accept.
	Verifier *license.Verifier
	Clock    clock.Clock
	Logger   *slog.Logger
}

func NewModules(db *pgtx.DB, topic string, platform ids.UUID, verifier *license.Verifier, c clock.Clock, logger *slog.Logger) *Modules {
	tenants := tenantspg.NewStore(db)
	registry := tenantspg.NewRegistry(db, topic)
	return &Modules{
		DB: db, Tenants: tenants, Plans: commercialpg.NewStore(db), Licenses: licensingpg.NewStore(db), Registry: registry,
		Verifier: verifier, Clock: c, Logger: logger,
		Lifecycle: tenantscmd.LifecycleDeps{Tenants: tenants, Outbox: registry, Idempotency: idempotency.NewStore(db), Audit: audit.Log{Platform: platform}, Clock: c},
	}
}

// BuildRoutes is the HTTP surface of every module. With a nil Modules the handlers are empty: enough to export the
// OpenAPI document.
func BuildRoutes(m *Modules, platform ids.UUID) []httpkit.Register {
	caller := httpkit.Caller{Platform: platform}
	if m == nil {
		return []httpkit.Register{tenantsapi.Handlers{Caller: caller}.Register, commercialapi.Handlers{Caller: caller}.Register,
			licensingapi.Handlers{Caller: caller}.Register}
	}
	l := m.Lifecycle
	tenants := tenantsapi.Handlers{
		Caller:            caller,
		CreateTenant:      tenantscmd.NewCreateTenant(tenantscmd.CreateTenantDeps{LifecycleDeps: l, Plans: m.Plans, IDs: ids.NewGenerator(m.Clock)}),
		SuspendTenant:     tenantscmd.NewSuspendTenant(l),
		ReactivateTenant:  tenantscmd.NewReactivateTenant(l),
		RequestClose:      tenantscmd.NewRequestClose(l),
		ApproveClose:      tenantscmd.NewApproveClose(l),
		ChangeContract:    tenantscmd.NewChangeContract(tenantscmd.ChangeContractDeps{LifecycleDeps: l, Plans: m.Plans}),
		RepublishRegistry: tenantscmd.NewRepublishRegistry(tenantscmd.RepublishRegistryDeps{LifecycleDeps: l, Reader: m.Tenants}),
		SwitchExtension:   tenantscmd.NewSwitchExtension(l),
		Tenants:           tenantsq.NewTenants(m.Tenants),
		Clock:             m.Clock,
	}
	plans := commercialapi.Handlers{
		Caller:            caller,
		CreatePlan:        commercialcmd.NewCreatePlan(commercialcmd.CreatePlanDeps{Plans: m.Plans, Idempotency: l.Idempotency, Audit: l.Audit, Clock: m.Clock}),
		CreatePlanVersion: commercialcmd.NewCreatePlanVersion(commercialcmd.CreatePlanVersionDeps{Plans: m.Plans, Idempotency: l.Idempotency, Audit: l.Audit, Clock: m.Clock}),
		Plans:             commercialq.NewPlans(m.Plans),
	}
	licenseDeps := licensingcmd.Deps{UnitOfWork: m.DB, Licenses: m.Licenses, Tenants: m.Tenants, Idempotency: l.Idempotency, Audit: l.Audit, Clock: m.Clock}
	licenses := licensingapi.Handlers{
		Caller:          caller,
		RegisterLicense: licensingcmd.NewRegisterLicense(licenseDeps, m.Verifier),
		CancelLicense:   licensingcmd.NewCancelLicense(licenseDeps),
		DownloadPackage: licensingcmd.NewDownloadPackage(licenseDeps),
		Licenses:        licensingq.NewLicenses(m.Licenses, m.Tenants, m.Clock),
	}
	return []httpkit.Register{tenants.Register, plans.Register, licenses.Register}
}

// EnsurePlatformTenant records the tenant of Kumi itself, which every start needs.
func (m *Modules) EnsurePlatformTenant(ctx context.Context, platform ids.UUID) error {
	return tenantscmd.NewEnsurePlatformTenant(tenantscmd.EnsurePlatformTenantDeps{LifecycleDeps: m.Lifecycle, UnitOfWork: m.DB}).Execute(ctx, platform)
}

// ExportSpec is the OpenAPI document Kanri serves.
func ExportSpec() ([]byte, error) {
	return httpkit.ExportSpec(ListCatalog(), BuildRoutes(nil, ids.Nil)...)
}
