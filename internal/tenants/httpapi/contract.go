package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	commercial "github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/command"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

func (h Handlers) registerContract(api huma.API) {
	writeErrors := append([]errs.Definition{httpkit.ErrPlatformTenantRequired, commercial.ErrPlanNotFound, errs.InvalidField}, idempotencyErrors...)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "createTenant", Method: http.MethodPost, Path: "/v1/tenants", Tags: []string{"Tenants"},
		Summary: "Create a tenant", DefaultStatus: http.StatusCreated,
		Description: "Creates the tenant in provisioning with its contract; it becomes active once Kagi has its organization. " +
			"Every extension of a saas tenant starts off, and the customer turns on what it uses. " + freshMFA,
	}, ScopeWrite, "write"), writeErrors...), h.createTenant)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "changeTenantContract", Method: http.MethodPut, Path: "/v1/tenants/{tenant_id}/contract", Tags: []string{"Tenants"},
		Summary: "Change the contract of a tenant",
		Description: "Points the tenant to another plan version, exceptions or end date, and publishes the new entitlements when they change. " +
			"The kind and the extensions stay as they are. " + freshMFA,
	}, ScopeWrite, "write"), append(writeErrors, domain.ErrTenantNotFound, domain.ErrInvalidTransition, domain.ErrTenantKindNotSupported)...), h.changeContract)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "republishRegistry", Method: http.MethodPost, Path: "/v1/registry/republish", Tags: []string{"Registry"},
		Summary:     "Publish every tenant again",
		Description: "Writes every live tenant to kanri.tenant.v1 again, at its current version. For a topic lost or a product that needs a fresh start.",
	}, ScopeRegistry, "write"), append([]errs.Definition{httpkit.ErrPlatformTenantRequired}, idempotencyErrors...)...), h.republishRegistry)
}

func (h Handlers) createTenant(ctx context.Context, in *CreateTenantInput) (*TenantOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "createTenant", in.IdempotencyKey, in.Body)
	if err != nil {
		return nil, err
	}
	endsOn, err := in.Body.parseEndsOn()
	if err != nil {
		return nil, err
	}
	t, err := h.CreateTenant.Execute(ctx, command.CreateTenantInput{Request: req, Actor: actor, Name: in.Body.Name, Kind: tenancy.Kind(in.Body.Kind),
		PlanID: in.Body.PlanID, PlanVersion: in.Body.PlanVersion, Overrides: in.Body.Overrides, EndsOn: endsOn})
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}

func (h Handlers) changeContract(ctx context.Context, in *ChangeContractInput) (*TenantOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "changeTenantContract", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	endsOn, err := in.Body.parseEndsOn()
	if err != nil {
		return nil, err
	}
	t, err := h.ChangeContract.Execute(ctx, command.ChangeContractInput{Request: req, Actor: actor, TenantID: id,
		PlanID: in.Body.PlanID, PlanVersion: in.Body.PlanVersion, Overrides: in.Body.Overrides, EndsOn: endsOn})
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}

func (h Handlers) republishRegistry(ctx context.Context, in *RepublishInput) (*RepublishOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "republishRegistry", in.IdempotencyKey, struct{}{})
	if err != nil {
		return nil, err
	}
	out, err := h.RepublishRegistry.Execute(ctx, command.RepublishRegistryInput{Request: req, Actor: actor})
	if err != nil {
		return nil, err
	}
	return &RepublishOutput{Body: out}, nil
}
