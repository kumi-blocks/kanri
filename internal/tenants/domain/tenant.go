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
	// RetentionAfterClose is how long the data of a closed tenant is kept, exportable, before it is erased (ADR 09, U4).
	RetentionAfterClose = 90 * 24 * time.Hour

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
	ID           ids.UUID                       `json:"id"`
	Name         string                         `json:"name"`
	Status       tenancy.Status                 `json:"status"`
	StatusReason *string                        `json:"status_reason,omitempty"`
	Version      int64                          `json:"version"`
	Plan         registry.PlanRef               `json:"plan"`
	Overrides    commercial.Overrides           `json:"overrides"`
	Products     map[string]tenancy.Entitlement `json:"products"`
	Identity     Identity                       `json:"identity"`
	ClosedAt     *time.Time                     `json:"closed_at,omitempty"`
	PurgeAfter   *time.Time                     `json:"purge_after,omitempty"`
	RemovedAt    *time.Time                     `json:"removed_at,omitempty"`
	CreatedAt    time.Time                      `json:"created_at"`
	UpdatedAt    time.Time                      `json:"updated_at"`
}

func ValidateName(name string) error {
	if n := strings.TrimSpace(name); n == "" || len(n) > 200 {
		return errs.New(errs.InvalidField, "tenant name must have 1 to 200 characters")
	}
	return nil
}

// NewTenant starts in provisioning: products refuse it until Kagi confirms the organization.
func NewTenant(id ids.UUID, name string, plan commercial.PlanVersion, overrides commercial.Overrides, now time.Time) Tenant {
	t := Tenant{
		ID: id, Name: strings.TrimSpace(name), Status: tenancy.StatusProvisioning, Version: 1,
		Plan: registry.PlanRef{ID: plan.PlanID, Version: plan.Version}, Overrides: overrides,
		Products: commercial.ResolveEntitlements(plan, overrides), CreatedAt: now, UpdatedAt: now,
	}
	t.requestIdentity(now)
	return t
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

// ChangeContract points the tenant to another plan version or exceptions. It reports whether what the products see
// changed; Kagi only follows the product names.
func (t *Tenant) ChangeContract(plan commercial.PlanVersion, overrides commercial.Overrides, now time.Time) (bool, error) {
	if t.Status == tenancy.StatusClosed {
		return false, invalidTransition(*t, "change the contract of")
	}
	products := commercial.ResolveEntitlements(plan, overrides)
	namesChanged := !slices.Equal(commercial.ListProductNames(products), commercial.ListProductNames(t.Products))
	changed := !reflect.DeepEqual(products, t.Products)
	t.Plan = registry.PlanRef{ID: plan.PlanID, Version: plan.Version}
	t.Overrides = overrides
	t.Products = products
	t.UpdatedAt = now
	if changed {
		t.Version++
	}
	if namesChanged {
		t.requestIdentity(now)
	}
	return changed, nil
}

// BuildRecord is what the products see: the body of every kanri.tenant.* event and of the BYOC file.
func (t Tenant) BuildRecord() registry.Record {
	plan := t.Plan
	return registry.Record{
		TenantID: t.ID, Version: t.Version, Status: t.Status, StatusReason: t.StatusReason,
		Products: maps.Clone(t.Products), Plan: &plan, UpdatedAt: t.UpdatedAt,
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
	return IdentityState{TenantID: t.ID, Status: t.Status, Products: commercial.ListProductNames(t.Products), Version: t.Identity.DesiredVersion}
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
