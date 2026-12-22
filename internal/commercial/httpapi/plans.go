// Package httpapi is the HTTP surface of the commercial module: the catalog of plans and their versions.
package httpapi

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"

	"github.com/kumi-blocks/kanri/internal/commercial/command"
	"github.com/kumi-blocks/kanri/internal/commercial/domain"
	"github.com/kumi-blocks/kanri/internal/commercial/query"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
)

const (
	ScopeRead  = "kanri:plans:read"
	ScopeWrite = "kanri:plans:write"
)

type Handlers struct {
	Caller            httpkit.Caller
	CreatePlan        *command.CreatePlan
	CreatePlanVersion *command.CreatePlanVersion
	Plans             *query.Plans
}

type PlanBody struct {
	ID            string    `json:"id" doc:"Plan id"`
	Name          string    `json:"name" doc:"Display name"`
	LatestVersion int       `json:"latest_version" doc:"Highest version; 0 before the first"`
	CreatedAt     time.Time `json:"created_at" doc:"When the plan was created"`
}

type VersionBody struct {
	PlanID     string                           `json:"plan_id" doc:"Plan id"`
	Version    int                              `json:"version" doc:"Version, never changed once created"`
	Products   map[string]domain.ProductTerms   `json:"products" doc:"Terms per product sold"`
	Extensions map[string]domain.ExtensionTerms `json:"extensions" doc:"Limits per extension; an extension not listed has none"`
	CreatedAt  time.Time                        `json:"created_at" doc:"When the version was created"`
}

func toPlanBody(p domain.Plan) PlanBody {
	return PlanBody{ID: p.ID, Name: p.Name, LatestVersion: p.LatestVersion, CreatedAt: p.CreatedAt}
}

func toVersionBody(v domain.PlanVersion) VersionBody {
	return VersionBody{PlanID: v.PlanID, Version: v.Version, Products: v.Products, Extensions: v.Extensions, CreatedAt: v.CreatedAt}
}

type CreatePlanInput struct {
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		ID   string `json:"id" minLength:"2" maxLength:"63" doc:"Readable id, as starter or growth-2027"`
		Name string `json:"name" minLength:"1" maxLength:"200" doc:"Display name"`
	}
}

type PlanOutput struct {
	Body PlanBody
}

type PlanPathInput struct {
	PlanID string `path:"plan_id" minLength:"2" maxLength:"63" doc:"Plan id"`
}

type CreateVersionInput struct {
	PlanPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Products   map[string]domain.ProductTerms   `json:"products" doc:"Terms per product sold; an extension is refused here"`
		Extensions map[string]domain.ExtensionTerms `json:"extensions,omitempty" doc:"Limits per extension (kiroku, nagare). The customer turns them on and off, not the plan"`
	}
}

type VersionOutput struct {
	Body VersionBody
}

type PlanDetailOutput struct {
	Body struct {
		PlanBody
		Versions []VersionBody `json:"versions" doc:"Every version, oldest first"`
	}
}

type CatalogItem struct {
	Name string `json:"name" doc:"Name a plan version uses for it"`
}

type CatalogOutput struct {
	Body struct {
		Products   []CatalogItem `json:"products" doc:"Every product Kumi sells, by name: what products of a plan version accepts"`
		Extensions []CatalogItem `json:"extensions" doc:"Every extension, by name: what extensions of a plan version accepts. They come with any product"`
	}
}

type ListPlansOutput struct {
	Body struct {
		Plans []PlanBody `json:"plans" doc:"Every plan, by id"`
	}
}

var idempotencyErrors = []errs.Definition{errs.IdempotencyKeyRequired, errs.IdempotencyKeyReused, errs.IdempotencyInProgress}

var pagePlans = httpkit.PageLabel{EN: "Plans", PT: "Planos"}

// ListScopes is every scope the plan operations require; plans are managed only from the platform tenant (ADR 32), and
// written only by a person with a recent second factor (ADR 40).
func ListScopes() []httpkit.ScopeDeclaration {
	return []httpkit.ScopeDeclaration{
		{Name: ScopeRead, Description: "Read plans and their versions", Label: pagePlans, Marks: []string{httpkit.MarkPlatformOnly}},
		{Name: ScopeWrite, Description: "Create plans and their versions", Label: pagePlans,
			Marks: []string{httpkit.MarkPlatformOnly, httpkit.MarkFreshMFA}},
	}
}

// Register adds the plan operations to api.
func (h Handlers) Register(api huma.API) {
	httpkit.DeclareScopes(api, ListScopes()...)
	writeErrors := append([]errs.Definition{httpkit.ErrPlatformTenantRequired, errs.InvalidField}, idempotencyErrors...)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "createPlan", Method: http.MethodPost, Path: "/v1/plans", Tags: []string{"Plans"},
		Summary: "Create a plan", DefaultStatus: http.StatusCreated, Description: "Creates a plan without versions. Needs multi-factor authentication in the last 10 minutes, and refuses apps.",
	}, ScopeWrite, "write"), append(writeErrors, domain.ErrPlanExists)...), h.createPlan)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "createPlanVersion", Method: http.MethodPost, Path: "/v1/plans/{plan_id}/versions", Tags: []string{"Plans"},
		Summary: "Create a plan version", DefaultStatus: http.StatusCreated,
		Description: "Adds the next version of the plan. A version never changes; contracts point to one. Needs multi-factor authentication in the last 10 minutes, and refuses apps.",
	}, ScopeWrite, "write"), append(writeErrors, domain.ErrPlanNotFound)...), h.createPlanVersion)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "getCatalog", Method: http.MethodGet, Path: "/v1/catalog", Tags: []string{"Plans"},
		Summary: "Get what a plan can list", Description: "Answers the products Kumi sells and the extensions, the names a plan version accepts.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired), h.readCatalog)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "listPlans", Method: http.MethodGet, Path: "/v1/plans", Tags: []string{"Plans"},
		Summary: "List plans", Description: "Answers every plan.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired), h.listPlans)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "getPlan", Method: http.MethodGet, Path: "/v1/plans/{plan_id}", Tags: []string{"Plans"},
		Summary: "Get a plan", Description: "Answers the plan and every version of it.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, domain.ErrPlanNotFound), h.readPlan)
}

func (h Handlers) readCatalog(ctx context.Context, _ *struct{}) (*CatalogOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	out := &CatalogOutput{}
	out.Body.Products = toCatalogItems(domain.SoldProducts)
	out.Body.Extensions = toCatalogItems(domain.Extensions)
	return out, nil
}

func toCatalogItems(names []string) []CatalogItem {
	items := make([]CatalogItem, 0, len(names))
	for _, name := range slices.Sorted(slices.Values(names)) {
		items = append(items, CatalogItem{Name: name})
	}
	return items
}

func (h Handlers) createPlan(ctx context.Context, in *CreatePlanInput) (*PlanOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "createPlan", in.IdempotencyKey, in.Body)
	if err != nil {
		return nil, err
	}
	p, err := h.CreatePlan.Execute(ctx, command.CreatePlanInput{Request: req, Actor: actor, ID: in.Body.ID, Name: in.Body.Name})
	if err != nil {
		return nil, err
	}
	return &PlanOutput{Body: toPlanBody(p)}, nil
}

func (h Handlers) createPlanVersion(ctx context.Context, in *CreateVersionInput) (*VersionOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "createPlanVersion", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	v, err := h.CreatePlanVersion.Execute(ctx, command.CreatePlanVersionInput{Request: req, Actor: actor, PlanID: in.PlanID,
		Products: in.Body.Products, Extensions: in.Body.Extensions})
	if err != nil {
		return nil, err
	}
	return &VersionOutput{Body: toVersionBody(v)}, nil
}

func (h Handlers) listPlans(ctx context.Context, _ *struct{}) (*ListPlansOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	plans, err := h.Plans.ListPlans(ctx)
	if err != nil {
		return nil, err
	}
	out := &ListPlansOutput{}
	out.Body.Plans = make([]PlanBody, 0, len(plans))
	for _, p := range plans {
		out.Body.Plans = append(out.Body.Plans, toPlanBody(p))
	}
	return out, nil
}

func (h Handlers) readPlan(ctx context.Context, in *PlanPathInput) (*PlanDetailOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	p, versions, err := h.Plans.GetPlan(ctx, in.PlanID)
	if err != nil {
		return nil, err
	}
	out := &PlanDetailOutput{}
	out.Body.PlanBody = toPlanBody(p)
	out.Body.Versions = make([]VersionBody, 0, len(versions))
	for _, v := range versions {
		out.Body.Versions = append(out.Body.Versions, toVersionBody(v))
	}
	return out, nil
}
