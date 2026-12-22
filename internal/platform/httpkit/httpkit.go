// Package httpkit is what the HTTP surface of every Kanri module shares: the huma configuration, kumi-auth in front
// of every route, the actor of an operation and the Idempotency-Key of a write.
package httpkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apidocs"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"

	"github.com/kumi-blocks/kanri/internal/platform/audit"
	"github.com/kumi-blocks/kanri/internal/platform/idempotency"
)

const (
	SecurityScheme = "bearerAuth"
	SurfaceKey     = "x-kumi-surface"
	Prefix         = "/kanri"

	docsPath    = Prefix + "/v1/docs"
	docsPattern = "GET " + docsPath + "/"
	// jwksPattern is outside the prefix, so the public route of the installation does not reach it.
	jwksPattern = "GET /.well-known/jwks.json"

	DocsPublic    = "public"
	DocsProtected = "protected"
	DocsOff       = "off"
)

// Register adds the operations of one module to api.
type Register func(api huma.API)

// NewConfig is the huma configuration of Kanri: OpenAPI 3.1, the docs served by kumi-openapi apidocs and the bearer
// scheme kumi-auth reads. Every route lives under /kanri (ADR 05 item 3).
func NewConfig() huma.Config {
	config := huma.DefaultConfig("Kumi Kanri API", "1.0.0")
	config.Info.Description = "Control plane of Kumi: tenants, their lifecycle, plans, licenses and the tenant registry."
	config.Info.License = &huma.License{Name: "Proprietary", Identifier: "LicenseRef-Proprietary"}
	config.Info.Contact = &huma.Contact{Name: "Kumi", URL: "https://kumi.dev"}
	config.Servers = []*huma.Server{{URL: "https://api.kumi.dev", Description: "Edge"}}
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		SecurityScheme: {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	config.Tags = []*huma.Tag{
		{Name: "Tenants", Description: "Tenants and their lifecycle."},
		{Name: "Registry", Description: "The tenant registry the products read."},
		{Name: "Extensions", Description: "Nagare and Kiroku, turned on and off by the customer."},
		{Name: "Licenses", Description: "Licenses of the installations: drafted, registered, listed and downloaded."},
		{Name: "Plans", Description: "Plans and their immutable versions."},
	}
	config.DocsPath = ""
	config.OpenAPIPath = ""
	config.SchemasPath = ""
	config.CreateHooks = nil
	return config
}

// NewAPI registers the operations of every module on mux.
func NewAPI(mux humago.Mux, catalog []errs.Definition, modules ...Register) huma.API {
	api := humago.New(mux, NewConfig())
	apierr.Install(api, catalog)
	for _, register := range modules {
		register(api)
	}
	return api
}

// ExportSpec is the OpenAPI document of the service, in YAML, from routes registered on a mux thrown away.
func ExportSpec(catalog []errs.Definition, modules ...Register) ([]byte, error) {
	return NewAPI(http.NewServeMux(), catalog, modules...).OpenAPI().YAML()
}

// NewOperation fills what every Kanri operation has: its one scope and its CQRS surface.
func NewOperation(op huma.Operation, scope, surface string) huma.Operation {
	op.Path = Prefix + op.Path
	op.Security = []map[string][]string{{SecurityScheme: {scope}}}
	op.Extensions = map[string]any{SurfaceKey: surface}
	return op
}

type RouterConfig struct {
	// Installation leaves out, in byoc, the routes on customers (ADR 42).
	Installation   auth.Installation
	Verifier       *auth.Verifier
	Resolver       tenancy.Resolver
	Logger         *slog.Logger
	DocsMode       string
	Catalog        []errs.Definition
	Modules        []Register
	AccessRecorder auth.AccessRecorder
	// ClientKeys serves the public keys the Kanri signs in to Kagi with; nil while Kagi is not configured.
	ClientKeys http.Handler
}

// authMux puts kumi-auth in front of every route huma registers, with r.Pattern as the route policy key, and leaves out
// the routes this installation does not have.
type authMux struct {
	*http.ServeMux
	isAbsent     func(pattern string) bool
	authenticate func(http.Handler) http.Handler
}

func (m authMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	if m.isAbsent(pattern) {
		return
	}
	m.Handle(pattern, m.authenticate(http.HandlerFunc(handler)))
}

// NewRouter builds the route policy from the generated document and serves the document under /kanri/v1/docs. With an
// AccessRecorder, kumi-auth hands it every authenticated request (ADR 23 section 4).
func NewRouter(cfg RouterConfig) (http.Handler, error) {
	spec, err := ExportSpec(cfg.Catalog, cfg.Modules...)
	if err != nil {
		return nil, fmt.Errorf("export the OpenAPI document: %w", err)
	}
	policy, err := auth.NewInstallationPolicyFromOpenAPI(spec, cfg.Installation, SecurityScheme)
	if err != nil {
		return nil, err
	}
	if err = policy.AddOpenRoutes(cfg.listOpenRoutes()); err != nil {
		return nil, err
	}
	var opts []auth.MiddlewareOption
	if cfg.AccessRecorder != nil {
		opts = append(opts, auth.WithAccessAudit(cfg.AccessRecorder))
	}
	mux := http.NewServeMux()
	NewAPI(authMux{ServeMux: mux, isAbsent: policy.IsAbsent, authenticate: auth.NewMiddleware(cfg.Verifier, policy, cfg.Resolver, cfg.Logger, opts...)},
		cfg.Catalog, cfg.Modules...)
	if cfg.ClientKeys != nil {
		mux.Handle(jwksPattern, cfg.ClientKeys)
	}
	if cfg.DocsMode == DocsOff {
		return mux, nil
	}
	docs, err := apidocs.NewHandler(spec, apidocs.WithTitle("Kumi Kanri API"))
	if err != nil {
		return nil, err
	}
	var served http.Handler = docs
	if cfg.DocsMode == DocsProtected {
		served = requireToken(cfg.Verifier, docs)
	}
	if err := apidocs.Mount(mux, docsPath, served); err != nil {
		return nil, err
	}
	return mux, nil
}

// listOpenRoutes are the routes out of the contract, which NewRouter mounts itself.
func (c RouterConfig) listOpenRoutes() map[string]auth.OpenRoute {
	routes := map[string]auth.OpenRoute{}
	if c.ClientKeys != nil {
		routes[jwksPattern] = auth.OpenRoute{Class: auth.OpenPublic, Reason: "The public keys Kagi verifies the Kanri with."}
	}
	switch c.DocsMode {
	case DocsPublic:
		routes[docsPattern] = auth.OpenRoute{Class: auth.OpenPublic, Reason: "The public contract, where API_DOCS_MODE opens it."}
	case DocsProtected:
		routes[docsPattern] = auth.OpenRoute{Class: auth.OpenToken, Reason: "The public contract, to who has a token."}
	}
	return routes
}

func requireToken(verifier *auth.Verifier, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := verifier.VerifyAuthorization(r.Context(), r.Header.Get("Authorization")); err != nil {
			kerr, ok := errs.As(err)
			if !ok {
				kerr = errs.New(errs.Unauthenticated, "")
			}
			_ = errs.WriteProblem(w, errs.ToProblem(kerr, r.URL.Path, ""))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ReadActor answers who calls, as the token says; whether it may call is the scope of the route (ADR 42).
func ReadActor(ctx context.Context) (audit.Actor, error) {
	claims, ok := auth.FromContext(ctx)
	if !ok {
		return audit.Actor{}, errs.New(errs.Unauthenticated, "")
	}
	return audit.Actor{Subject: claims.Subject, ClientID: claims.ClientID, TenantID: claims.TenantID, Caller: claims.Caller,
		Name: auth.ReadActorLabel(ctx), MFA: claims.HasMFA()}, nil
}

// BuildRequest is the Idempotency-Key of a write: per subject and operation, with the hash of what was sent.
func BuildRequest(actor audit.Actor, operation, key string, sent any) (idempotency.Request, error) {
	raw, err := json.Marshal(sent)
	if err != nil {
		return idempotency.Request{}, err
	}
	sum := sha256.Sum256(raw)
	return idempotency.Request{Subject: actor.ReadID(), Operation: operation, Key: key, RequestHash: hex.EncodeToString(sum[:])}, nil
}
