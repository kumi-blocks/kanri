package httpapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/command"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

// freshMFA ends the description of every operation whose scope is marked fresh_mfa.
const freshMFA = "Needs multi-factor authentication in the last 10 minutes, and refuses apps."

func lifecycleErrors(extra ...errs.Definition) []errs.Definition {
	defs := make([]errs.Definition, 0, 5+len(idempotencyErrors)+len(extra))
	defs = append(defs, domain.ErrTenantNotFound, domain.ErrInvalidTransition,
		domain.ErrTenantKindNotSupported, errs.InvalidField)
	return append(append(defs, idempotencyErrors...), extra...)
}

func (h Handlers) registerLifecycle(api huma.API) {
	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "suspendTenant", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/suspend", Tags: []string{"Tenants"},
		Summary: "Suspend a tenant", Description: "Every product refuses the tenant's requests until it is reactivated. " + freshMFA,
	}, ScopeLifecycle, "write"), lifecycleErrors()...), h.suspendTenant)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "reactivateTenant", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/reactivate", Tags: []string{"Tenants"},
		Summary: "Reactivate a tenant", Description: "Brings a suspended tenant back. " + freshMFA,
	}, ScopeLifecycle, "write"), lifecycleErrors()...), h.reactivateTenant)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "requestTenantClose", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/close", Tags: []string{"Tenants"},
		Summary: "Ask to close a tenant", DefaultStatus: http.StatusAccepted,
		Description: "Records the first of the two operators who close a tenant; another operator approves within 24 hours. " + freshMFA,
	}, ScopeLifecycle, "write"), lifecycleErrors(errs.Conflict)...), h.requestClose)

	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "approveTenantClose", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/close/approve", Tags: []string{"Tenants"},
		Summary:     "Approve closing a tenant",
		Description: "Closes the tenant when an operator other than the one who asked approves. Its data is kept for at least 90 days, and it stays in the registry until every service confirms that the data was erased. " + freshMFA,
	}, ScopeLifecycle, "write"), lifecycleErrors(domain.ErrCloseNotApproved)...), h.approveClose)
}

func (h Handlers) suspendTenant(ctx context.Context, in *SuspendInput) (*TenantOutput, error) {
	actor, err := httpkit.ReadActor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "suspendTenant", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	t, err := h.SuspendTenant.Execute(ctx, command.SuspendTenantInput{Request: req, Actor: actor, TenantID: id, Reason: in.Body.Reason, Note: in.Body.Note})
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}

func (h Handlers) reactivateTenant(ctx context.Context, in *ReactivateInput) (*TenantOutput, error) {
	actor, err := httpkit.ReadActor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "reactivateTenant", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	t, err := h.ReactivateTenant.Execute(ctx, command.ReactivateTenantInput{Request: req, Actor: actor, TenantID: id, Note: in.Body.Note})
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}

func (h Handlers) requestClose(ctx context.Context, in *CloseInput) (*CloseRequestOutput, error) {
	actor, err := httpkit.ReadActor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "requestTenantClose", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	r, err := h.RequestClose.Execute(ctx, command.RequestCloseInput{Request: req, Actor: actor, TenantID: id, Reason: in.Body.Reason})
	if err != nil {
		return nil, err
	}
	out := &CloseRequestOutput{}
	out.Body.TenantID, out.Body.RequestedBy, out.Body.Reason = r.TenantID.String(), r.RequestedBy, r.Reason
	out.Body.RequestedAt, out.Body.ExpiresAt = r.RequestedAt, r.ExpiresAt
	return out, nil
}

func (h Handlers) approveClose(ctx context.Context, in *ApproveCloseInput) (*TenantOutput, error) {
	actor, err := httpkit.ReadActor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := parseTenantID(in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "approveTenantClose", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	t, err := h.ApproveClose.Execute(ctx, command.ApproveCloseInput{Request: req, Actor: actor, TenantID: id})
	if err != nil {
		return nil, err
	}
	return &TenantOutput{Body: h.toBody(t)}, nil
}
