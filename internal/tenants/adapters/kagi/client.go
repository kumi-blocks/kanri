// Package kagi applies the identity state of a tenant through Kagi's /v1 (ADR 09 section 3): PUT /v1/tenants/{id}
// with the status, the products and the version, idempotent by version, as the service the scope of the route names.
package kagi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-runtime/go/app"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/kumi-blocks/kanri/internal/tenants/domain"
)

const maxErrorBody = 512

type Config struct {
	URL          string        `env:"KAGI_URL"`
	TokenURL     string        `env:"KAGI_TOKEN_URL"`
	ClientID     string        `env:"KAGI_CLIENT_ID"`
	ClientSecret string        `env:"KAGI_CLIENT_SECRET"`
	Audience     string        `env:"KAGI_AUDIENCE" envDefault:"kagi"`
	Timeout      time.Duration `env:"KAGI_TIMEOUT" envDefault:"5s"`
}

func (c Config) Validate() error {
	if c.URL == "" || c.TokenURL == "" || c.ClientID == "" || c.ClientSecret == "" {
		return errors.New("kagi: KAGI_URL, KAGI_TOKEN_URL, KAGI_CLIENT_ID and KAGI_CLIENT_SECRET are required")
	}
	return nil
}

type Client struct {
	base string
	http *http.Client
}

var _ domain.IdentityProvider = (*Client)(nil)

// NewClient authenticates with client credentials; the token is kept until shortly before it expires. The request names
// no scope: Kagi gives the Kanri every scope that has it in callers, and only those (ADR 42).
func NewClient(ctx context.Context, cfg Config) (*Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	credentials := clientcredentials.Config{
		ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, TokenURL: cfg.TokenURL,
		AuthStyle:      oauth2.AuthStyleInHeader,
		EndpointParams: url.Values{"audience": {cfg.Audience}},
	}
	base := &http.Client{Timeout: cfg.Timeout, Transport: app.NewTracedTransport(http.DefaultTransport)}
	client := credentials.Client(context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, base))
	client.Timeout = cfg.Timeout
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
