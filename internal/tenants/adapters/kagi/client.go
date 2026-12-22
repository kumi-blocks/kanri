// Package kagi applies the identity state of a tenant through Kagi's /v1 (ADR 09 section 3): PUT /v1/tenants/{id}
// with the status, the products and the version, idempotent by version, as the service:kanri the scope of the route
// names (ADR 42).
package kagi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-auth/go/serviceclient"
	"github.com/kumi-blocks/libs/kumi-runtime/go/app"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const (
	maxErrorBody     = 512
	scopeApplyTenant = "kagi:tenants:apply"
)

type Config struct {
	URL      string `env:"KAGI_URL"`
	TokenURL string `env:"KAGI_TOKEN_URL"`
	ClientID string `env:"KAGI_CLIENT_ID"`
	// ClientRing is the ring of kumi-keys that signs the assertions of the Kanri.
	ClientRing string        `env:"KANRI_CLIENT_SIGNING_RING" envDefault:"kanri-client"`
	Audience   string        `env:"KAGI_AUDIENCE" envDefault:"kagi"`
	Timeout    time.Duration `env:"KAGI_TIMEOUT" envDefault:"5s"`
}

func (c Config) validate() error {
	if c.URL == "" || c.TokenURL == "" || c.ClientID == "" {
		return errors.New("kagi: KAGI_URL, KAGI_TOKEN_URL and KAGI_CLIENT_ID are required")
	}
	return nil
}

type Client struct {
	base string
	http *http.Client
}

var _ domain.IdentityProvider = (*Client)(nil)

// NewClient proves the Kanri with an assertion signed by ring, whose public keys Kagi reads at the Kanri's JWKS (ADR 42
// section 3). issuer is the iss of the tokens of Kagi.
func NewClient(cfg Config, issuer string, ring *serviceclient.Ring) (*Client, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	tokens, err := serviceclient.NewClient(serviceclient.Config{
		ClientID: cfg.ClientID, Issuer: issuer, TokenURL: cfg.TokenURL, Audience: cfg.Audience, Scopes: []string{scopeApplyTenant}, Timeout: cfg.Timeout,
	}, ring, serviceclient.WithTransport(app.NewTracedTransport(http.DefaultTransport)))
	if err != nil {
		return nil, fmt.Errorf("kagi: %w", err)
	}
	client, err := tokens.NewHTTPClient(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("kagi: %w", err)
	}
	return &Client{base: strings.TrimRight(cfg.URL, "/"), http: client}, nil
}

type tenantState struct {
	Status   string   `json:"status"`
	Products []string `json:"products"`
	Version  int64    `json:"version"`
}

type versionConflict struct {
	AppliedVersion int64 `json:"applied_version"`
}

func (c *Client) ApplyTenant(ctx context.Context, state domain.IdentityState) error {
	products := state.Products
	if products == nil {
		products = []string{}
	}
	body, err := json.Marshal(tenantState{Status: string(state.Status), Products: products, Version: state.Version})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+"/v1/tenants/"+state.TenantID.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kagi: put tenant: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusConflict && isNewerApplied(raw, state.Version):
		return nil
	default:
		return fmt.Errorf("kagi: put tenant answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
}

// isNewerApplied reads a 409 that says Kagi already has this version or a newer one, which counts as applied.
func isNewerApplied(raw []byte, version int64) bool {
	var conflict versionConflict
	return json.Unmarshal(raw, &conflict) == nil && conflict.AppliedVersion >= version
}
