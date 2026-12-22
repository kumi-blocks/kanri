package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/tenants/command"
	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

type ExtensionBody struct {
	Name           string           `json:"name" enum:"kiroku,nagare" doc:"Extension"`
	Enabled        bool             `json:"enabled" doc:"Whether it is on now"`
	Desired        bool             `json:"desired" doc:"What the customer asked for last"`
	EffectiveAt    *time.Time       `json:"effective_at" doc:"When desired takes effect; null when it already did"`
	AlwaysOn       bool             `json:"always_on" doc:"Whether it has no switch"`
	ResourceLimits map[string]int64 `json:"resource_limits" doc:"Limits the plan sets"`
}

func toExtensionBody(s domain.ExtensionState) ExtensionBody {
	return ExtensionBody{Name: s.Name, Enabled: s.Enabled, Desired: s.Desired, EffectiveAt: s.EffectiveAt, AlwaysOn: s.AlwaysOn,
		ResourceLimits: s.ResourceLimits}
}

type SwitchExtensionInput struct {
	Name           string `path:"name" enum:"kiroku,nagare" doc:"Extension"`
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Enabled bool   `json:"enabled" doc:"What the extension must be"`
		Reason  string `json:"reason" minLength:"1" maxLength:"500" doc:"Why, for the audit trail"`
	}
}

type ExtensionOutput struct {
	Body ExtensionBody
}

func (h Handlers) registerExtensions(api huma.API) {
	huma.Register(api, declare(httpkit.NewOperation(huma.Operation{
		OperationID: "switchExtension", Method: http.MethodPut, Path: "/v1/tenant/extensions/{name}", Tags: []string{"Extensions"},
		Summary: "Turn an extension on or off",
		Description: "Changes an extension of the tenant of the token, 2 minutes from now. Asking for what already holds, or is already on its way, " +
			"changes nothing. What happens while an extension is off is never recovered. A Kumi operator sees the state and cannot change it. " + freshMFA,
	}, ScopeExtensions, "write"), append([]errs.Definition{httpkit.ErrCustomerTokenRequired, domain.ErrTenantNotFound, domain.ErrInvalidTransition,
		domain.ErrTenantKindNotSupported, errs.InvalidField}, idempotencyErrors...)...), h.switchExtension)
}

func (h Handlers) switchExtension(ctx context.Context, in *SwitchExtensionInput) (*ExtensionOutput, error) {
	actor, err := h.Caller.RequireCustomer(ctx)
	if err != nil {
		return nil, err
	}
	sent := struct {
		TenantID string
		Input    *SwitchExtensionInput
	}{actor.TenantID.String(), in}
	req, err := httpkit.BuildRequest(actor, "switchExtension", in.IdempotencyKey, sent)
	if err != nil {
		return nil, err
	}
	state, err := h.SwitchExtension.Execute(ctx, command.SwitchExtensionInput{Request: req, Actor: actor, Extension: in.Name,
		Enabled: in.Body.Enabled, Reason: in.Body.Reason})
	if err != nil {
		return nil, err
	}
	return &ExtensionOutput{Body: toExtensionBody(state)}, nil
}
