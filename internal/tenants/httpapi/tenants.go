// Package httpapi is the HTTP surface of the tenants module: operators manage tenants and their lifecycle, a
// customer reads its own tenant.
package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/command"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
	"github.com/kumi-blocks/kanri/internal/tenants/query"
)

const (
	ScopeRead       = "kanri:tenants:read"
	ScopeWrite      = "kanri:tenants:write"
	ScopeLifecycle  = "kanri:tenants:lifecycle"
	ScopeRegistry   = "kanri:registry:write"
	ScopeExtensions = "kanri:extensions:write"
	ScopeSelf       = "kanri:tenant:read"
)

type Handlers struct {
	Caller            httpkit.Caller
	CreateTenant      *command.CreateTenant
	SuspendTenant     *command.SuspendTenant
	ReactivateTenant  *command.ReactivateTenant
	RequestClose      *command.RequestClose
	ApproveClose      *command.ApproveClose
	ChangeContract    *command.ChangeContract
	RepublishRegistry *command.RepublishRegistry
	SwitchExtension   *command.SwitchExtension
	Tenants           *query.Tenants
	Clock             clock.Clock
}

type TenantBody struct {
	ID             string                         `json:"id" doc:"Tenant id"`
	Name           string                         `json:"name" doc:"Display name"`
	Kind           string                         `json:"kind" enum:"saas,byoc,platform" doc:"Customer of our SaaS, customer that runs its own installation, or Kumi itself"`
	Status         string                         `json:"status" enum:"provisioning,active,suspended,closed" doc:"Lifecycle state"`
	StatusReason   *string                        `json:"status_reason,omitempty" doc:"Why the tenant is suspended or closed"`
	Version        int64                          `json:"version" doc:"Version of the tenant record; grows with every change"`
	Plan           *registry.PlanRef              `json:"plan,omitempty" doc:"Plan version of the contract; absent only in the platform tenant"`
	ContractEndsOn *string                        `json:"contract_ends_on" format:"date" doc:"Last day of the contract, YYYY-MM-DD"`
	Overrides      commercial.Overrides           `json:"overrides" doc:"Negotiated exceptions per product"`
	Products       map[string]tenancy.Entitlement `json:"products" doc:"What each contracted product enforces"`
	Extensions     map[string]ExtensionBody       `json:"extensions" doc:"State of each extension; only the customer turns them on and off"`
	Identity       IdentityBody                   `json:"identity" doc:"State of the tenant in Kagi"`
	ClosedAt       *time.Time                     `json:"closed_at,omitempty" doc:"When the tenant was closed"`
	PurgeAfter     *time.Time                     `json:"purge_after,omitempty" doc:"When the tenant leaves the registry"`
	CreatedAt      time.Time                      `json:"created_at" doc:"When the tenant was created"`
	UpdatedAt      time.Time                      `json:"updated_at" doc:"When the tenant last changed"`
}

type IdentityBody struct {
	DesiredVersion int64      `json:"desired_version" doc:"Version Kagi must apply"`
	AppliedVersion int64      `json:"applied_version" doc:"Version Kagi applied"`
	Attempts       int        `json:"attempts" doc:"Failed calls since the last success"`
	PendingSince   *time.Time `json:"pending_since,omitempty" doc:"Since when Kagi is behind"`
	LastError      string     `json:"last_error,omitempty" doc:"Last error of Kagi"`
}

func (h Handlers) toBody(t domain.Tenant) TenantBody {
	body := TenantBody{
		ID: t.ID.String(), Name: t.Name, Kind: string(t.Kind), Status: string(t.Status), StatusReason: t.StatusReason, Version: t.Version,
		Plan: t.Plan, Overrides: t.Overrides, Products: t.Products, ClosedAt: t.ClosedAt, PurgeAfter: t.PurgeAfter,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Identity: IdentityBody{DesiredVersion: t.Identity.DesiredVersion, AppliedVersion: t.Identity.AppliedVersion,
			Attempts: t.Identity.Attempts, PendingSince: t.Identity.PendingSince, LastError: t.Identity.LastError},
		Extensions: make(map[string]ExtensionBody, len(t.Extensions)),
	}
	if t.ContractEndsOn != nil {
		body.ContractEndsOn = new(string(*t.ContractEndsOn))
	}
	now := h.Clock.Now()
	for name := range t.Extensions {
		body.Extensions[name] = toExtensionBody(t.DescribeExtension(name, now))
	}
	return body
}

type TenantOutput struct {
	Body TenantBody
}

type TenantPathInput struct {
	TenantID string `path:"tenant_id" format:"uuid" doc:"Tenant id"`
}

type ContractBody struct {
	PlanID         string               `json:"plan_id" minLength:"2" maxLength:"63" doc:"Plan id"`
	PlanVersion    int                  `json:"plan_version" minimum:"1" doc:"Plan version"`
	Overrides      commercial.Overrides `json:"overrides,omitempty" doc:"Negotiated exceptions per product"`
	ContractEndsOn string               `json:"contract_ends_on,omitempty" format:"date" doc:"Last day of the contract, YYYY-MM-DD; required for a byoc tenant"`
}

func (b ContractBody) parseEndsOn() (*domain.Date, error) {
	if b.ContractEndsOn == "" {
		return nil, nil
	}
	date, err := domain.ParseDate(b.ContractEndsOn)
	return &date, err
}

type CreateTenantInput struct {
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Name string `json:"name" minLength:"1" maxLength:"200" doc:"Display name"`
		Kind string `json:"kind,omitempty" enum:"saas,byoc" default:"saas" doc:"byoc is a customer that runs its own installation. It never changes"`
		ContractBody
	}
}

type ListTenantsInput struct {
	After string `query:"after" doc:"Cursor: the next value of the previous page"`
	Limit int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"Page size"`
}

type ListTenantsOutput struct {
	Body struct {
		Tenants []TenantBody `json:"tenants" doc:"One page of tenants, by id"`
		Next    *string      `json:"next,omitempty" doc:"Cursor of the next page, absent on the last one"`
	}
}

type SuspendInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Reason string `json:"reason" enum:"payment,fraud,request" doc:"Why the tenant is suspended"`
		Note   string `json:"note,omitempty" maxLength:"500" doc:"Free text for the audit log"`
	}
}

type ReactivateInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Note string `json:"note,omitempty" maxLength:"500" doc:"Free text for the audit log"`
	}
}

type CloseInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Reason string `json:"reason" minLength:"1" maxLength:"500" doc:"Why the tenant is closed"`
	}
}

type CloseRequestOutput struct {
	Body struct {
		TenantID    string    `json:"tenant_id" doc:"Tenant id"`
		RequestedBy string    `json:"requested_by" doc:"Operator who asked"`
		Reason      string    `json:"reason" doc:"Why the tenant is closed"`
		RequestedAt time.Time `json:"requested_at" doc:"When it was asked"`
		ExpiresAt   time.Time `json:"expires_at" doc:"Until when another operator can approve it"`
	}
}

type ApproveCloseInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
}

type ChangeContractInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           ContractBody
}

type RepublishInput struct {
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
}

type RepublishOutput struct {
	Body command.RepublishRegistryOutput
}

func parseTenantID(raw string) (ids.UUID, error) {
	id, err := ids.Parse(raw)
	if err != nil {
		return id, errs.New(errs.InvalidField, "tenant_id must be a UUID")
	}
	return id, nil
}

var idempotencyErrors = []errs.Definition{errs.IdempotencyKeyRequired, errs.IdempotencyKeyReused, errs.IdempotencyInProgress}

func declare(op huma.Operation, defs ...errs.Definition) huma.Operation {
	return apierr.Declare(op, defs...)
}

var (
	pageExtensions = httpkit.PageLabel{EN: "Extensions", PT: "Extensões"}
	pageHome       = httpkit.PageLabel{EN: "Home", PT: "Início"}
	pageTenants    = httpkit.PageLabel{EN: "Tenants", PT: "Tenants"}
	pageRegistry   = httpkit.PageLabel{EN: "Registry", PT: "Registro"}
	platformOnly   = []string{httpkit.MarkPlatformOnly}
	operatorFresh  = []string{httpkit.MarkPlatformOnly, httpkit.MarkFreshMFA}
)

// ListScopes is every scope the tenant operations require, with the marks of ADR 32 and ADR 40: the operator
// scopes are only for the platform tenant, and what changes a tenant asks a person for a recent second factor.
func ListScopes() []httpkit.ScopeDeclaration {
	return []httpkit.ScopeDeclaration{
		{Name: ScopeSelf, Description: "Read your own tenant: its state, contract, products and extensions", Label: pageHome},
		{Name: ScopeRead, Description: "Read every tenant, its contract and its state in Kagi", Label: pageTenants, Marks: platformOnly},
		{Name: ScopeWrite, Description: "Create tenants and change their contract", Label: pageTenants, Marks: operatorFresh},
		{Name: ScopeLifecycle, Description: "Suspend and reactivate tenants and request or approve their closing", Label: pageTenants, Marks: operatorFresh},
		{Name: ScopeRegistry, Description: "Publish the tenant registry again", Label: pageRegistry, Marks: platformOnly},
		{Name: ScopeExtensions, Description: "Turn the extensions of your own tenant on and off", Label: pageExtensions,
			Marks: []string{httpkit.MarkFreshMFA}},
	}
}

// Register adds the tenant operations to api.
func (h Handlers) Register(api huma.API) {
	httpkit.DeclareScopes(api, ListScopes()...)
	h.registerReads(api)
	h.registerLifecycle(api)
	h.registerContract(api)
	h.registerExtensions(api)
}

func (h Handlers) registerReads(api huma.API) {
	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "listTenants", Method: http.MethodGet, Path: "/v1/tenants", Tags: []string{"Tenants"},
		Summary: "List tenants", Description: "Pages the tenants by id. Removed tenants and the platform tenant are not listed.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, errs.InvalidCursor), h.listTenants)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "getTenant", Method: http.MethodGet, Path: "/v1/tenants/{tenant_id}", Tags: []string{"Tenants"},
		Summary: "Get a tenant", Description: "Answers the tenant, its contract, its entitlements and its state in Kagi.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, domain.ErrTenantNotFound, errs.InvalidField), h.readTenant)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "getOwnTenant", Method: http.MethodGet, Path: "/v1/tenant", Tags: []string{"Tenants"},
		Summary: "Get your tenant", Description: "Answers the tenant of the token: its state, contract, entitlements and extensions.",
	}, ScopeSelf, "query"), httpkit.ErrCustomerTokenRequired, domain.ErrTenantNotFound), h.readOwnTenant)
}

func (h Handlers) listTenants(ctx context.Context, in *ListTenantsInput) (*ListTenantsOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	var after ids.UUID
	if in.After != "" {
		var err error
		if after, err = ids.Parse(in.After); err != nil {
			return nil, errs.New(errs.InvalidCursor, "")
		}
	}
	page, err := h.Tenants.ListTenants(ctx, after, in.Limit)
	if err != nil {
		return nil, err
	}
	out := &ListTenantsOutput{}
	out.Body.Tenants = make([]TenantBody, 0, len(page.Tenants))
	for _, t := range page.Tenants {
		out.Body.Tenants = append(out.Body.Tenants, h.toBody(t))
	}
	if page.Next != nil {
		next := page.Next.String()
		out.Body.Next = &next
	}
	return out, nil
}

func (h Handlers) readTenant(ctx context.Context, in *TenantPathInput) (*TenantOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	t, err := h.Tenants.GetTenant(ctx, id)
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}

func (h Handlers) readOwnTenant(ctx context.Context, _ *struct{}) (*TenantOutput, error) {
	actor, err := h.Caller.RequireCustomer(ctx)
	if err != nil {
		return nil, err
	}
	t, err := h.Tenants.GetTenant(ctx, actor.TenantID)
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}
