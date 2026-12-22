// Package httpapi is the HTTP surface of the licensing module: operators draft, register and cancel licenses, and a
// customer sees and downloads its own.
package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"

	"github.com/kumi-blocks/kanri/internal/licensing/command"
	"github.com/kumi-blocks/kanri/internal/licensing/domain"
	"github.com/kumi-blocks/kanri/internal/licensing/query"
	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	tenants "github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	ScopeRead    = "kanri:licenses:read"
	ScopeIssue   = "kanri:licenses:issue"
	ScopeOwnRead = "kanri:tenant_licenses:read"

	mediaZip = "application/zip"
)

type Handlers struct {
	Caller          httpkit.Caller
	RegisterLicense *command.RegisterLicense
	CancelLicense   *command.CancelLicense
	DownloadPackage *command.DownloadPackage
	Licenses        *query.Licenses
}

// OwnLicenseBody is a license as its customer sees it, without what Kumi writes about it.
type OwnLicenseBody struct {
	ID              string     `json:"id" doc:"License id, the license_id of the token"`
	TenantID        string     `json:"tenant_id" doc:"Tenant id"`
	KeyID           string     `json:"kid" doc:"Key that signed it"`
	Products        []string   `json:"products" doc:"Products it covers"`
	RegistrySHA256  *string    `json:"registry_sha256" doc:"SHA-256 of the tenants.json issued with it; null in the license of our own SaaS"`
	NotBefore       time.Time  `json:"not_before" doc:"When it starts"`
	ExpiresAt       time.Time  `json:"expires_at" doc:"When it expires"`
	ContractEndsOn  *string    `json:"contract_ends_on" doc:"End of the contract when it was issued, YYYY-MM-DD"`
	Origin          string     `json:"origin" enum:"registered,issued" doc:"Signed offline and registered, or signed by Kanri"`
	State           string     `json:"state" enum:"active,expiring,expired,superseded,cancelled" doc:"State now. A superseded or cancelled license still works where it is installed, until it expires"`
	MatchesContract bool       `json:"matches_contract" doc:"False when the contract or the state of the tenant changed after it was issued"`
	SupersededBy    *string    `json:"superseded_by" doc:"License that took its place"`
	CancelledAt     *time.Time `json:"cancelled_at" doc:"When it was cancelled"`
	CreatedAt       time.Time  `json:"created_at" doc:"When it was registered"`
}

type LicenseBody struct {
	OwnLicenseBody
	CreatedBy    string  `json:"created_by" doc:"Operator who registered it"`
	Reason       string  `json:"reason" doc:"Why it was registered"`
	CancelReason *string `json:"cancel_reason" doc:"Why it was cancelled"`
}

func toOwnBody(v domain.View) OwnLicenseBody {
	body := OwnLicenseBody{
		ID: v.ID.String(), TenantID: v.TenantID.String(), KeyID: v.KeyID, Products: v.Claims.Products, NotBefore: v.Claims.NotBefore,
		ExpiresAt: v.Claims.ExpiresAt, Origin: v.Origin, State: string(v.State), MatchesContract: v.MatchesContract,
		CancelledAt: v.CancelledAt, CreatedAt: v.CreatedAt,
	}
	if v.Claims.RegistrySHA256 != "" {
		body.RegistrySHA256 = &v.Claims.RegistrySHA256
	}
	if v.ContractEndsOn != nil {
		body.ContractEndsOn = new(string(*v.ContractEndsOn))
	}
	if v.SupersededBy != nil {
		body.SupersededBy = new(v.SupersededBy.String())
	}
	return body
}

func toBody(v domain.View) LicenseBody {
	return LicenseBody{OwnLicenseBody: toOwnBody(v), CreatedBy: v.CreatedBy, Reason: v.Reason, CancelReason: v.CancelReason}
}

func toList[T any](views []domain.View, convert func(domain.View) T) []T {
	out := make([]T, 0, len(views))
	for _, v := range views {
		out = append(out, convert(v))
	}
	return out
}

type LicenseOutput struct {
	Body LicenseBody
}

type ListLicensesOutput struct {
	Body struct {
		Licenses []LicenseBody `json:"licenses" doc:"Licenses"`
	}
}

type ListOwnLicensesOutput struct {
	Body struct {
		Licenses []OwnLicenseBody `json:"licenses" doc:"Every license of the tenant, newest first"`
	}
}

// ArchiveOutput is a zip. JSON would change the bytes the license holds the hash of.
type ArchiveOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	CacheControl       string `header:"Cache-Control"`
	Body               []byte
}

func toArchive(name string, content []byte) *ArchiveOutput {
	return &ArchiveOutput{ContentType: mediaZip, ContentDisposition: `attachment; filename="` + name + `.zip"`, CacheControl: "no-store", Body: content}
}

type TenantPathInput struct {
	TenantID string `path:"tenant_id" format:"uuid" doc:"Tenant id"`
}

type LicensePathInput struct {
	TenantPathInput
	LicenseID string `path:"license_id" format:"uuid" doc:"License id"`
}

type OwnLicensePathInput struct {
	LicenseID string `path:"license_id" format:"uuid" doc:"License id"`
}

type RegisterInput struct {
	TenantPathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Token  string `json:"token" minLength:"1" maxLength:"16384" doc:"The license.jwt signed from the draft"`
		Reason string `json:"reason" minLength:"1" maxLength:"500" doc:"Why it is issued, for the trails"`
	}
}

type CancelInput struct {
	LicensePathInput
	IdempotencyKey string `header:"Idempotency-Key" required:"true" minLength:"1" maxLength:"255" doc:"Unique key of the request"`
	Body           struct {
		Reason string `json:"reason" minLength:"1" maxLength:"500" doc:"Why it is cancelled, for the trails"`
	}
}

type ListExpiringInput struct {
	Days int `query:"expiring_within_days" minimum:"0" maximum:"3650" default:"60" doc:"Days until it expires; the expired ones are always listed"`
}

func parseID(field, raw string) (ids.UUID, error) {
	id, err := ids.Parse(raw)
	if err != nil {
		return id, errs.Newf(errs.InvalidField, "%s must be a UUID", field)
	}
	return id, nil
}

func (in LicensePathInput) parse() (tenantID, licenseID ids.UUID, err error) {
	if tenantID, err = parseID("tenant_id", in.TenantID); err != nil {
		return tenantID, licenseID, err
	}
	licenseID, err = parseID("license_id", in.LicenseID)
	return tenantID, licenseID, err
}

var (
	idempotencyErrors = []errs.Definition{errs.IdempotencyKeyRequired, errs.IdempotencyKeyReused, errs.IdempotencyInProgress}
	pageLicenses      = httpkit.PageLabel{EN: "Licenses", PT: "Licenças"}
)

// ListScopes is every scope the license operations require. Only the customer's own read is not for the platform tenant.
func ListScopes() []httpkit.ScopeDeclaration {
	return []httpkit.ScopeDeclaration{
		{Name: ScopeRead, Description: "Read the licenses of every tenant and download their drafts and packages", Label: pageLicenses,
			Marks: []string{httpkit.MarkPlatformOnly}},
		{Name: ScopeIssue, Description: "Register and cancel licenses", Label: pageLicenses,
			Marks: []string{httpkit.MarkPlatformOnly, httpkit.MarkFreshMFA}},
		{Name: ScopeOwnRead, Description: "Read and download the licenses of your own tenant", Label: pageLicenses},
	}
}

// Register adds the license operations to api.
func (h Handlers) Register(api huma.API) {
	httpkit.DeclareScopes(api, ListScopes()...)
	h.registerOperator(api)
	h.registerCustomer(api)
}

func declareArchive(op huma.Operation, description string) huma.Operation {
	op.Responses = map[string]*huma.Response{"200": {Description: description,
		Content: map[string]*huma.MediaType{mediaZip: {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}}}}
	return op
}

func (h Handlers) registerOperator(api huma.API) {
	tags := []string{"Licenses"}
	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "listLicenses", Method: http.MethodGet, Path: "/v1/licenses", Tags: tags, Summary: "List the licenses about to expire",
		Description: "Answers the current licenses of every tenant that is not closed, by expiry. A superseded or cancelled one is not listed.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired), h.listExpiring)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "listTenantLicenses", Method: http.MethodGet, Path: "/v1/tenants/{tenant_id}/licenses", Tags: tags,
		Summary: "List the licenses of a tenant", Description: "Answers every license of the tenant, newest first.",
	}, ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, tenants.ErrTenantNotFound, errs.InvalidField), h.listTenantLicenses)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(declareArchive(huma.Operation{
		OperationID: "getLicenseDraft", Method: http.MethodGet, Path: "/v1/tenants/{tenant_id}/licenses/draft", Tags: tags,
		Summary: "Get a license to sign offline",
		Description: "Answers a zip with claims.json and, for a byoc tenant, tenants.json, made from the contract. The kumi-license CLI signs it. " +
			"Any change of the contract or of the state of the tenant makes the draft useless.",
	}, "The draft"), ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, tenants.ErrTenantNotFound, tenants.ErrTenantKindNotSupported,
		tenants.ErrInvalidTransition, domain.ErrContractMismatch, errs.InvalidField), h.readDraft)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "registerLicense", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/licenses/register", Tags: tags,
		Summary: "Register a signed license", DefaultStatus: http.StatusCreated,
		Description: "Verifies the token, makes the claims and the tenants.json again from the contract and refuses a token that says anything else. " +
			"The license the tenant had becomes superseded. Needs multi-factor authentication in the last 10 minutes, and refuses apps.",
	}, ScopeIssue, "write"), append([]errs.Definition{httpkit.ErrPlatformTenantRequired, tenants.ErrTenantNotFound, tenants.ErrTenantKindNotSupported,
		tenants.ErrInvalidTransition, domain.ErrContractMismatch, domain.ErrTokenRejected, errs.Conflict, errs.InvalidField},
		idempotencyErrors...)...), h.registerLicense)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "cancelLicense", Method: http.MethodPost, Path: "/v1/tenants/{tenant_id}/licenses/{license_id}/cancel", Tags: tags,
		Summary: "Cancel a license",
		Description: "Blocks the download and marks the history. The file already installed works until it expires: there is no revocation offline. " +
			"Needs multi-factor authentication in the last 10 minutes, and refuses apps.",
	}, ScopeIssue, "write"), append([]errs.Definition{httpkit.ErrPlatformTenantRequired, tenants.ErrTenantNotFound, domain.ErrLicenseNotFound,
		domain.ErrLicenseNotAvailable, errs.InvalidField}, idempotencyErrors...)...), h.cancelLicense)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(declareArchive(huma.Operation{
		OperationID: "getLicensePackage", Method: http.MethodGet, Path: "/v1/tenants/{tenant_id}/licenses/{license_id}/package", Tags: tags,
		Summary: "Download the package of a license",
		Description: "Answers a zip with license.jwt and, for a byoc tenant, tenants.json, as they were registered. " +
			"The two files are installed together. The download goes to the trails.",
	}, "The package"), ScopeRead, "query"), httpkit.ErrPlatformTenantRequired, domain.ErrLicenseNotFound, domain.ErrLicenseNotAvailable,
		errs.InvalidField), h.readPackage)
}

func (h Handlers) registerCustomer(api huma.API) {
	tags := []string{"Licenses"}
	huma.Register(api, apierr.Declare(httpkit.NewOperation(huma.Operation{
		OperationID: "listOwnLicenses", Method: http.MethodGet, Path: "/v1/tenant/licenses", Tags: tags, Summary: "List your licenses",
		Description: "Answers every license of the tenant of the token, newest first. A tenant of our SaaS has none.",
	}, ScopeOwnRead, "query"), httpkit.ErrCustomerTokenRequired, tenants.ErrTenantNotFound), h.listOwnLicenses)

	huma.Register(api, apierr.Declare(httpkit.NewOperation(declareArchive(huma.Operation{
		OperationID: "getOwnLicensePackage", Method: http.MethodGet, Path: "/v1/tenant/licenses/{license_id}/package", Tags: tags,
		Summary: "Download the package of your license",
		Description: "Answers a zip with license.jwt and tenants.json. Install the two files together. " +
			"The license of another tenant is not found. The download goes to the trails.",
	}, "The package"), ScopeOwnRead, "query"), httpkit.ErrCustomerTokenRequired, domain.ErrLicenseNotFound, domain.ErrLicenseNotAvailable,
		errs.InvalidField), h.readOwnPackage)
}

func (h Handlers) listExpiring(ctx context.Context, in *ListExpiringInput) (*ListLicensesOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	views, err := h.Licenses.ListExpiring(ctx, in.Days)
	if err != nil {
		return nil, err
	}
	out := &ListLicensesOutput{}
	out.Body.Licenses = toList(views, toBody)
	return out, nil
}

func (h Handlers) listTenantLicenses(ctx context.Context, in *TenantPathInput) (*ListLicensesOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	tenantID, err := parseID("tenant_id", in.TenantID)
	if err != nil {
		return nil, err
	}
	views, err := h.Licenses.ListTenantLicenses(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &ListLicensesOutput{}
	out.Body.Licenses = toList(views, toBody)
	return out, nil
}

func (h Handlers) readDraft(ctx context.Context, in *TenantPathInput) (*ArchiveOutput, error) {
	if _, err := h.Caller.RequireOperator(ctx); err != nil {
		return nil, err
	}
	tenantID, err := parseID("tenant_id", in.TenantID)
	if err != nil {
		return nil, err
	}
	content, err := h.Licenses.BuildDraft(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return toArchive("kumi-license-draft-"+tenantID.String(), content), nil
}

func (h Handlers) registerLicense(ctx context.Context, in *RegisterInput) (*LicenseOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	tenantID, err := parseID("tenant_id", in.TenantID)
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "registerLicense", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	v, err := h.RegisterLicense.Execute(ctx, command.RegisterLicenseInput{Request: req, Actor: actor, TenantID: tenantID,
		Token: in.Body.Token, Reason: in.Body.Reason})
	if err != nil {
		return nil, err
	}
	return &LicenseOutput{Body: toBody(v)}, nil
}

func (h Handlers) cancelLicense(ctx context.Context, in *CancelInput) (*LicenseOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	tenantID, licenseID, err := in.parse()
	if err != nil {
		return nil, err
	}
	req, err := httpkit.BuildRequest(actor, "cancelLicense", in.IdempotencyKey, in)
	if err != nil {
		return nil, err
	}
	v, err := h.CancelLicense.Execute(ctx, command.CancelLicenseInput{Request: req, Actor: actor, TenantID: tenantID, LicenseID: licenseID,
		Reason: in.Body.Reason})
	if err != nil {
		return nil, err
	}
	return &LicenseOutput{Body: toBody(v)}, nil
}

func (h Handlers) readPackage(ctx context.Context, in *LicensePathInput) (*ArchiveOutput, error) {
	actor, err := h.Caller.RequireOperator(ctx)
	if err != nil {
		return nil, err
	}
	tenantID, licenseID, err := in.parse()
	if err != nil {
		return nil, err
	}
	return h.downloadPackage(ctx, actor, tenantID, licenseID)
}

func (h Handlers) listOwnLicenses(ctx context.Context, _ *struct{}) (*ListOwnLicensesOutput, error) {
	actor, err := h.Caller.RequireCustomer(ctx)
	if err != nil {
		return nil, err
	}
	views, err := h.Licenses.ListTenantLicenses(ctx, actor.TenantID)
	if err != nil {
		return nil, err
	}
	out := &ListOwnLicensesOutput{}
	out.Body.Licenses = toList(views, toOwnBody)
	return out, nil
}

func (h Handlers) readOwnPackage(ctx context.Context, in *OwnLicensePathInput) (*ArchiveOutput, error) {
	actor, err := h.Caller.RequireCustomer(ctx)
	if err != nil {
		return nil, err
	}
	licenseID, err := parseID("license_id", in.LicenseID)
	if err != nil {
		return nil, err
	}
	return h.downloadPackage(ctx, actor, actor.TenantID, licenseID)
}

func (h Handlers) downloadPackage(ctx context.Context, actor audit.Actor, tenantID, licenseID ids.UUID) (*ArchiveOutput, error) {
	content, err := h.DownloadPackage.Execute(ctx, command.DownloadPackageInput{Actor: actor, TenantID: tenantID, LicenseID: licenseID})
	if err != nil {
		return nil, err
	}
	return toArchive("kumi-license-"+licenseID.String(), content), nil
}
