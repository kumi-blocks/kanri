package httpkit

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
)

const (
	ScopesKey = "x-kumi-scopes"
	Module    = "kanri"

	// MarkFreshMFA asks for a person with a second factor in the last 10 minutes; kumi-auth enforces it (ADR 40).
	MarkFreshMFA = auth.MarkFreshMFA
)

var (
	OperatorCallers = []auth.Caller{auth.CallerOperator}
	// CustomerCallers read the tenant of the token; PersonCallers change it with a second factor, which no app has.
	CustomerCallers = []auth.Caller{auth.CallerPerson, auth.CallerApp}
	PersonCallers   = []auth.Caller{auth.CallerPerson}

	FreshMFA = []string{MarkFreshMFA}
)

// PageLabel names the console page a scope serves, in both languages of the profile editor (ADR 32, 2.1).
type PageLabel struct {
	EN string `json:"en"`
	PT string `json:"pt"`
}

// ScopeDeclaration is one scope of the contract. Kagi builds its catalog from it (ADR 32, 2.2) and gives the scope only to
// Callers; kumi-auth refuses everybody else on its routes (ADR 42).
type ScopeDeclaration struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Label       PageLabel     `json:"label"`
	Callers     []auth.Caller `json:"callers"`
	Tenant      auth.Reach    `json:"tenant"`
	Marks       []string      `json:"marks,omitempty"`
}

// ScopeBlock is the x-kumi-scopes extension at the root of the contract.
type ScopeBlock struct {
	Module string             `json:"module"`
	Scopes []ScopeDeclaration `json:"scopes"`
}

// DeclareScopes adds the scopes of a module to the x-kumi-scopes block of api, in the order the modules register.
func DeclareScopes(api huma.API, scopes ...ScopeDeclaration) {
	oapi := api.OpenAPI()
	if oapi.Extensions == nil {
		oapi.Extensions = map[string]any{}
	}
	block, _ := oapi.Extensions[ScopesKey].(ScopeBlock)
	block.Module = Module
	block.Scopes = append(block.Scopes, scopes...)
	oapi.Extensions[ScopesKey] = block
}
