package domain

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
)

const (
	// RetentionAfterClose is how long the data of a closed tenant is kept before it may be erased. The end of it
	// erases nothing and removes nothing from the registry: that takes the confirmation of every service (ADR 44).
	RetentionAfterClose = 90 * 24 * time.Hour

	// PlatformName is the customer of the license of our own SaaS.
	PlatformName = "Kumi"

	ReasonPayment = "payment"
	ReasonFraud   = "fraud"
	ReasonRequest = "request"
)

const (
	EventCreated             = "kanri.tenant.created.v1"
	EventActivated           = "kanri.tenant.activated.v1"
	EventSuspended           = "kanri.tenant.suspended.v1"
	EventReactivated         = "kanri.tenant.reactivated.v1"
	EventEntitlementsUpdated = "kanri.tenant.entitlements_updated.v1"
	EventClosed              = "kanri.tenant.closed.v1"
	EventRepublished         = "kanri.tenant.republished.v1"
	EventRemoved             = "kanri.tenant.removed.v1"
)

// Identity is how far Kagi is from the organization the tenant should have (ADR 09 section 3).
type Identity struct {
	DesiredVersion int64      `json:"desired_version"`
	AppliedVersion int64      `json:"applied_version"`
	Attempts       int        `json:"attempts"`
	NextAttemptAt  time.Time  `json:"next_attempt_at"`
	PendingSince   *time.Time `json:"pending_since,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
}

type Tenant struct {
	ID           ids.UUID       `json:"id"`
	Name         string         `json:"name"`
	Kind         tenancy.Kind   `json:"kind"`
	Status       tenancy.Status `json:"status"`
	StatusReason *string        `json:"status_reason,omitempty"`
	Version      int64          `json:"version"`
	// Plan is nil only in the platform tenant, which has no contract.
	Plan           *registry.PlanRef              `json:"plan,omitempty"`
	ContractEndsOn *Date                          `json:"contract_ends_on,omitempty"`
	Overrides      commercial.Overrides           `json:"overrides"`
	Products       map[string]tenancy.Entitlement `json:"products"`
	// Extensions has the limits of the contract and the switch of the customer. Only SwitchExtension moves the switch.
	Extensions map[string]registry.Extension `json:"extensions"`
	Identity   Identity                      `json:"identity"`
	ClosedAt   *time.Time                    `json:"closed_at,omitempty"`
	PurgeAfter *time.Time                    `json:"purge_after,omitempty"`
	RemovedAt  *time.Time                    `json:"removed_at,omitempty"`
	CreatedAt  time.Time                     `json:"created_at"`
	UpdatedAt  time.Time                     `json:"updated_at"`
}

func ValidateName(name string) error {
	if n := strings.TrimSpace(name); n == "" || len(n) > 200 {
		return errs.New(errs.InvalidField, "tenant name must have 1 to 200 characters")
	}
	return nil
}

// Contract is what an operator agrees with a customer.
type Contract struct {
	Plan      commercial.PlanVersion
	Overrides commercial.Overrides
	EndsOn    *Date
}

// Validate refuses an installation of the customer without an end date, since the license takes its term from it.
func (c Contract) Validate(kind tenancy.Kind) error {
	if kind == tenancy.KindBYOC && c.EndsOn == nil {
		return errs.New(errs.InvalidField, "contract_ends_on is required for a byoc tenant")
	}
	return commercial.ValidateOverrides(c.Overrides, c.Plan)
}

func ValidateKind(kind tenancy.Kind) error {
	if kind != tenancy.KindSaaS && kind != tenancy.KindBYOC {
		return errs.Newf(errs.InvalidField, "kind must be saas or byoc, not %q", kind)
	}
	return nil
}

// NewTenant starts in provisioning: products refuse it until Kagi confirms the organization.
func NewTenant(id ids.UUID, name string, kind tenancy.Kind, contract Contract, now time.Time) Tenant {
	t := Tenant{ID: id, Name: strings.TrimSpace(name), Kind: kind, Status: tenancy.StatusProvisioning, Version: 1, CreatedAt: now, UpdatedAt: now}
	t.applyContract(contract)
	t.startExtensions()
	t.requestIdentity(now)
	return t
}

// NewPlatformTenant is Kumi itself (ADR 39 section 6): active from the start, without a contract and with the identity
// already applied, because Kagi refuses the state of its own platform tenant.
func NewPlatformTenant(id ids.UUID, now time.Time) Tenant {
	return Tenant{
		ID: id, Name: PlatformName, Kind: tenancy.KindPlatform, Status: tenancy.StatusActive, Version: 1,
		Products:   map[string]tenancy.Entitlement{},
		Extensions: map[string]registry.Extension{commercial.ExtensionKiroku: buildAlwaysOn()},
		Identity:   Identity{DesiredVersion: 1, AppliedVersion: 1, NextAttemptAt: now},
		CreatedAt:  now, UpdatedAt: now,
	}
}

func (t *Tenant) applyContract(contract Contract) {
	t.Plan = &registry.PlanRef{ID: contract.Plan.PlanID, Version: contract.Plan.Version}
	t.Overrides = contract.Overrides
	t.ContractEndsOn = contract.EndsOn
	t.Products = commercial.ResolveEntitlements(contract.Plan, contract.Overrides)
	t.Extensions = t.limitExtensions(commercial.ResolveExtensionTerms(contract.Plan))
}

// checkManageable refuses the platform tenant, which has no contract nor lifecycle.
func (t Tenant) checkManageable() error {
	if t.Kind == tenancy.KindPlatform {
		return errs.New(ErrTenantKindNotSupported, "the platform tenant has no contract nor lifecycle")
	}
	return nil
}

func (t *Tenant) bump(now time.Time) {
	t.Version++
	t.UpdatedAt = now
}

// requestIdentity asks for a new Kagi state; the reconciler applies it.
func (t *Tenant) requestIdentity(now time.Time) {
	t.Identity.DesiredVersion++
	t.Identity.Attempts = 0
	t.Identity.NextAttemptAt = now
	t.Identity.LastError = ""
	if t.Identity.PendingSince == nil {
		t.Identity.PendingSince = &now
	}
}

func invalidTransition(t Tenant, action string) error {
	return errs.Newf(ErrInvalidTransition, "cannot %s a tenant that is %s", action, t.Status)
}

func (t *Tenant) Activate(now time.Time) error {
	if t.Status != tenancy.StatusProvisioning {
		return invalidTransition(*t, "activate")
	}
	t.Status = tenancy.StatusActive
	t.bump(now)
	t.requestIdentity(now)
	return nil
}

func ValidateReason(reason string) error {
	switch reason {
	case ReasonPayment, ReasonFraud, ReasonRequest:
		return nil
	default:
		return errs.Newf(errs.InvalidField, "reason must be payment, fraud or request, not %q", reason)
	}
}

func (t *Tenant) Suspend(reason string, now time.Time) error {
	if err := ValidateReason(reason); err != nil {
		return err
	}
	if err := t.checkManageable(); err != nil {
		return err
	}
	if t.Status != tenancy.StatusActive {
		return invalidTransition(*t, "suspend")
	}
	t.Status = tenancy.StatusSuspended
	t.StatusReason = &reason
	t.bump(now)
	t.requestIdentity(now)
	return nil
}

func (t *Tenant) Reactivate(now time.Time) error {
	if err := t.checkManageable(); err != nil {
		return err
	}
	if t.Status != tenancy.StatusSuspended {
		return invalidTransition(*t, "reactivate")
	}
	t.Status = tenancy.StatusActive
	t.StatusReason = nil
	t.bump(now)
	t.requestIdentity(now)
	return nil
}

func (t *Tenant) CheckClosable() error {
	if err := t.checkManageable(); err != nil {
		return err
	}
	if t.Status != tenancy.StatusActive && t.Status != tenancy.StatusSuspended {
		return invalidTransition(*t, "close")
	}
	return nil
}

// Close is final: the tenant stays in the registry as closed until its data is erased.
func (t *Tenant) Close(reason string, now time.Time) error {
	if err := t.CheckClosable(); err != nil {
		return err
	}
	purge := now.Add(RetentionAfterClose)
	t.Status = tenancy.StatusClosed
	t.StatusReason = &reason
	t.ClosedAt, t.PurgeAfter = &now, &purge
	t.bump(now)
	t.requestIdentity(now)
	return nil
}

// ChangeContract points the tenant to another plan version, exceptions or end date. It reports whether what the
// products see changed; Kagi only follows the names. The switches of the extensions are the customer's and stay.
func (t *Tenant) ChangeContract(contract Contract, now time.Time) (bool, error) {
	if err := t.checkManageable(); err != nil {
		return false, err
	}
	if t.Status == tenancy.StatusClosed {
		return false, invalidTransition(*t, "change the contract of")
	}
	if err := contract.Validate(t.Kind); err != nil {
		return false, err
	}
	before := *t
	t.applyContract(contract)
	t.UpdatedAt = now
	changed := !reflect.DeepEqual(before.Products, t.Products) || !reflect.DeepEqual(before.Extensions, t.Extensions)
	if changed {
		t.Version++
	}
	if !slices.Equal(before.listIdentityProducts(), t.listIdentityProducts()) {
		t.requestIdentity(now)
	}
	return changed, nil
}

// BuildRecord is what our products see, the body of every kanri.tenant.* event. A tenant that runs elsewhere, or that
// is Kumi itself, has here only the trail of its account (ADR 39 section 6, ADR 41 section 7).
func (t Tenant) BuildRecord() registry.Record {
	record := registry.Record{
		TenantID: t.ID, Version: t.Version, Status: t.Status, StatusReason: t.StatusReason, Kind: t.Kind,
		Products: maps.Clone(t.Products), Extensions: maps.Clone(t.Extensions), Plan: t.Plan, UpdatedAt: t.UpdatedAt,
	}
	if t.Kind != tenancy.KindSaaS {
		record.Products = map[string]tenancy.Entitlement{}
		record.Extensions = map[string]registry.Extension{commercial.ExtensionKiroku: buildAlwaysOn()}
	}
	return record
}

// BuildFileRecord is the entry of the tenants.json of an installation of the customer. It has no kind: with byoc in it,
// the products there would skip the tenant.
func (t Tenant) BuildFileRecord() registry.Record {
	return registry.Record{
		TenantID: t.ID, Version: t.Version, Status: t.Status, StatusReason: t.StatusReason,
		Products: maps.Clone(t.Products), Extensions: maps.Clone(t.Extensions), Plan: t.Plan, UpdatedAt: t.UpdatedAt,
	}
}

// IdentityState is the organization Kagi should have for the tenant at a desired version.
type IdentityState struct {
	TenantID ids.UUID
	Status   tenancy.Status
	Products []string
	Version  int64
}

func (t Tenant) BuildIdentityState() IdentityState {
	return IdentityState{TenantID: t.ID, Status: t.Status, Products: t.listIdentityProducts(), Version: t.Identity.DesiredVersion}
}

// listIdentityProducts is the products and the extensions the tenant may use in our environment, on or off: a switch
// changes neither the profiles nor the scopes in Kagi (ADR 41 section 1).
func (t Tenant) listIdentityProducts() []string {
	if t.Kind == tenancy.KindBYOC {
		return []string{commercial.ExtensionKiroku}
	}
	names := append(commercial.ListProductNames(t.Products), commercial.Extensions...)
	slices.Sort(names)
	return names
}

// MarkIdentityApplied records that Kagi applied version. A provisioning tenant whose organization now exists becomes
// active, which asks Kagi to enable the organization.
func (t *Tenant) MarkIdentityApplied(version int64, now time.Time) (activated bool) {
	if version > t.Identity.AppliedVersion {
		t.Identity.AppliedVersion = version
	}
	t.Identity.Attempts, t.Identity.LastError = 0, ""
	if t.Identity.AppliedVersion >= t.Identity.DesiredVersion {
		t.Identity.PendingSince = nil
	}
	if t.Status == tenancy.StatusProvisioning {
		_ = t.Activate(now)
		return true
	}
	return false
}

func (t *Tenant) MarkIdentityFailed(cause string, retryAt time.Time) {
	t.Identity.Attempts++
	t.Identity.LastError = cause
	t.Identity.NextAttemptAt = retryAt
}
