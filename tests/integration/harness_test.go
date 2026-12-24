//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-auth/go/serviceclient"
	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys/keystest"
	"github.com/kumi-blocks/libs/kumi-license/go/license/licensetest"
	"github.com/kumi-blocks/libs/kumi-openapi/go/apierr"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/registry"
	"github.com/kumi-blocks/libs/kumi-testkit/go/authtest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/kumi-blocks/kanri/internal/platform/bootstrap"
	"github.com/kumi-blocks/kanri/internal/platform/httpkit"
	"github.com/kumi-blocks/kanri/internal/platform/migrate"
	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kafka"
	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kagi"
	tenantspg "github.com/kumi-blocks/kanri/internal/tenants/adapters/postgres"
	"github.com/kumi-blocks/kanri/migrations"
)

var (
	platformTenant = mustParse("0190c0de-0000-7000-8000-000000000001")
	harnessSeq     atomic.Int64
	nonWord        = regexp.MustCompile(`[^a-z0-9]+`)
	allScopes      = []string{"kanri:tenants:read", "kanri:tenants:write", "kanri:tenants:lifecycle", "kanri:registry:write",
		"kanri:licenses:read", "kanri:licenses:issue", "kanri:plans:read", "kanri:plans:write"}
)

type harness struct {
	t        *testing.T
	ctx      context.Context
	clock    *clock.Fake
	pool     *pgxpool.Pool
	modules  *bootstrap.Modules
	router   http.Handler
	recorder *apierr.Recorder
	worker   *bootstrap.Worker
	topic    *kafka.Topic
	name     string
	producer *kgo.Client
	kagi     *fakeKagi
	keys     *keystest.Fake
	ring     *serviceclient.Ring
	issuer   *licensetest.Issuer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	ctx := t.Context()
	n := harnessSeq.Add(1)
	name := fmt.Sprintf("kanri_%s_%d", strings.Trim(nonWord.ReplaceAllString(strings.ToLower(t.Name()), "_"), "_"), n)
	if len(name) > 60 {
		name = name[len(name)-60:]
		name = "k" + strings.TrimLeft(name, "_0123456789")
	}
	db, err := postgresServer.CreateDatabase(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	migrator, err := migrate.New(db.AdminURL, pgtest.AppRole, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if err = migrator.Up(ctx); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, db.AppURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	h := &harness{t: t, ctx: ctx, clock: clock.NewFake(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)), pool: pool,
		name: fmt.Sprintf("kanri.tenant.v1.%s", strings.ReplaceAll(name, "_", "-")), keys: keystest.New(), issuer: licensetest.NewIssuer(t)}
	h.ring = newClientRing(t, h.keys)
	h.kagi = startFakeKagi(t, h.ring)
	logger := slog.New(slog.DiscardHandler)
	h.modules = bootstrap.NewModules(pgtx.New(pool), h.name, platformTenant, h.issuer.BuildVerifier(t), h.clock, logger)
	if err = h.modules.EnsurePlatformTenant(ctx, platformTenant); err != nil {
		t.Fatal(err)
	}

	h.recorder = apierr.NewRecorder()
	verifier, err := auth.NewVerifier(auth.NewStaticKeySet(authtest.Default().ToJWK(), operatorKey().jwk), authtest.IssuerURL,
		authtest.Audience, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	router, err := httpkit.NewRouter(httpkit.RouterConfig{
		Installation: auth.InstallationSaaS, Verifier: verifier, Resolver: tenantspg.NewResolver(h.modules.Tenants), Logger: logger,
		DocsMode: httpkit.DocsOff, Catalog: bootstrap.ListCatalog(), Modules: bootstrap.BuildRoutes(h.modules), ClientKeys: h.ring.NewJWKSHandler(logger),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.router = h.recorder.Wrap(router)

	if h.producer, err = kgo.NewClient(kgo.SeedBrokers(broker.Seeds...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.producer.Close)
	h.topic = kafka.NewTopic(kafka.Config{Brokers: broker.Seeds, Topic: h.name, Source: "/kanri", Replication: 1, PlatformTenantID: platformTenant}, h.producer)
	if err = errors.Join(h.topic.EnsureTopic(ctx), h.topic.EnsureAuditTopic(ctx)); err != nil {
		t.Fatal(err)
	}
	h.connectKagi(kagi.Config{URL: h.kagi.server.URL, TokenURL: h.kagi.server.URL + "/oauth/token", ClientID: kagiClientID}, h.kagi.server.URL, h.ring)
	return h
}

func newClientRing(t *testing.T, signer keys.Signer) *serviceclient.Ring {
	t.Helper()
	ring, err := serviceclient.NewRing(signer, "kanri-client")
	if err != nil {
		t.Fatal(err)
	}
	if err = ring.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	return ring
}

// connectKagi builds the worker over the Kagi of cfg, where the Kanri signs in with ring.
func (h *harness) connectKagi(cfg kagi.Config, issuer string, ring *serviceclient.Ring) {
	h.t.Helper()
	cfg.Audience, cfg.Timeout = "kagi", 5*time.Second
	identity, err := kagi.NewClient(cfg, issuer, ring)
	if err != nil {
		h.t.Fatal(err)
	}
	if h.worker, err = bootstrap.NewWorker(h.modules, h.topic, h.producer, identity, 30*time.Second); err != nil {
		h.t.Fatal(err)
	}
}

type operator struct {
	subject string
	name    string
	mfa     bool
}

var (
	ana   = operator{subject: "op-ana", name: "Ana Operator", mfa: true}
	bruno = operator{subject: "op-bruno", name: "Bruno Operator", mfa: true}
	carla = operator{subject: "op-carla", name: "Carla Operator"}
)

type signingKey struct {
	private *ecdsa.PrivateKey
	jwk     jose.JSONWebKey
}

// operatorKey signs the operator tokens, which carry the name claim that authtest.Token does not have.
var operatorKey = sync.OnceValue(func() signingKey {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return signingKey{private: key, jwk: jose.JSONWebKey{Key: &key.PublicKey, KeyID: "kanri-operators", Algorithm: string(jose.ES256), Use: "sig"}}
})

func (o operator) token() string {
	return o.signToken(allScopes)
}

// signOperatorToken is ana with other scopes than the ones of an operator.
func signOperatorToken(scopes []string) string {
	return ana.signToken(scopes)
}

func customerScopes(id ids.UUID, scopes ...string) string {
	return authtest.Default().SignToken(authtest.Token{TenantID: id, Subject: "customer-admin", Scopes: scopes, AuthMethods: []string{"pwd", "mfa"},
		AuthTime: time.Now()})
}

func (o operator) signToken(scopes []string) string {
	amr := []string{"pwd"}
	if o.mfa {
		amr = append(amr, "mfa")
	}
	now := time.Now()
	claims := map[string]any{
		"iss": authtest.IssuerURL, "aud": authtest.Audience, "sub": o.subject, "client_id": "console", "iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(), "scope": strings.Join(scopes, " "), "tid": platformTenant.String(), auth.CallerClaim: string(auth.CallerOperator), "amr": amr, "name": o.name, "auth_time": now.Unix(),
	}
	key := operatorKey()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key.private, KeyID: key.jwk.KeyID}},
		(&jose.SignerOptions{}).WithType(auth.AccessTokenType))
	if err != nil {
		panic(err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		panic(err)
	}
	return raw
}

func customerToken(id ids.UUID, scopes ...string) string {
	return authtest.Default().SignToken(authtest.Token{TenantID: id, Subject: "customer-user", Scopes: scopes})
}

// customerAdmin is a person of a customer with the scopes of the customer and a recent second factor.
func customerAdmin(id ids.UUID) string {
	return authtest.Default().SignToken(authtest.Token{TenantID: id, Subject: "customer-admin", Name: "Customer Admin",
		Scopes:      []string{"kanri:tenant:read", "kanri:tenant_licenses:read", "kanri:extensions:write"},
		AuthMethods: []string{"pwd", "mfa"}, AuthTime: time.Now()})
}

// appToken is an app of a tenant, which never has a second factor.
func appToken(id ids.UUID, scopes ...string) string {
	return authtest.Default().SignToken(authtest.Token{TenantID: id, Subject: "robot", ClientID: "robot", Scopes: scopes})
}

type response struct {
	header http.Header
	status int
	body   map[string]any
	raw    []byte
}

func (r response) code() any { return r.body["code"] }

func (h *harness) send(token, method, path, key string, body any) response {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequestWithContext(h.ctx, method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	out := response{header: rec.Header(), status: rec.Code, raw: rec.Body.Bytes()}
	_ = json.Unmarshal(out.raw, &out.body)
	return out
}

func (h *harness) expect(r response, status int, code string) response {
	h.t.Helper()
	if r.status != status || (code != "" && r.code() != code) {
		h.t.Fatalf("got %d %v, want %d %s: %s", r.status, r.code(), status, code, r.raw)
	}
	return r
}

var keySeq atomic.Int64

func newKey() string {
	return fmt.Sprintf("key-%d", keySeq.Add(1))
}

func (h *harness) createStarterPlan() {
	h.t.Helper()
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/plans", newKey(), map[string]any{"id": "starter", "name": "Starter"}), 201, "")
	h.expect(h.send(ana.token(), "POST", "/kanri/v1/plans/starter/versions", newKey(), map[string]any{"products": map[string]any{
		"kura": map[string]any{"rate": map[string]any{"rps": 50, "burst": 100}, "resource_limits": map[string]any{"ledgers": 5},
			"meters": []map[string]any{{"name": "transactions", "included": 100000, "period": "month", "quota_policy": "soft"}}},
	}}), 201, "")
}

func (h *harness) createTenant(name string) ids.UUID {
	h.t.Helper()
	r := h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", newKey(), map[string]any{"name": name, "plan_id": "starter", "plan_version": 1}), 201, "")
	return mustParse(r.body["id"].(string))
}

func (h *harness) getTenant(id ids.UUID) map[string]any {
	h.t.Helper()
	return h.expect(h.send(ana.token(), "GET", "/kanri/v1/tenants/"+id.String(), "", nil), 200, "").body
}

// createActive creates a tenant of a kind on the starter plan and lets Kagi activate it.
func (h *harness) createActive(name, kind string) ids.UUID {
	h.t.Helper()
	body := map[string]any{"name": name, "kind": kind, "plan_id": "starter", "plan_version": 1}
	if kind == "byoc" {
		body["contract_ends_on"] = "2027-06-30"
	}
	r := h.expect(h.send(ana.token(), "POST", "/kanri/v1/tenants", newKey(), body), 201, "")
	h.reconcile()
	id := mustParse(r.body["id"].(string))
	if got := h.getTenant(id); got["status"] != "active" || got["kind"] != kind {
		h.t.Fatalf("tenant = %v", got)
	}
	return id
}

// publish is one tick of the publication loop, a minute later: the outbox, the removals due and the heartbeat.
func (h *harness) publish() {
	h.t.Helper()
	h.clock.Advance(time.Minute)
	if err := h.worker.Publish.Execute(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) reconcile() {
	h.t.Helper()
	if _, err := h.worker.Identity.Execute(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

// startFeed is what a product runs: the kumi-tenancy registry fed by the topic, ready once it read to the end.
func (h *harness) startFeed() *registry.Registry {
	h.t.Helper()
	reg := registry.New()
	feed, err := registry.NewKafkaFeed(registry.KafkaConfig{Brokers: broker.Seeds, Topic: h.name, StaleAfter: time.Hour,
		Logger: slog.New(slog.DiscardHandler)}, reg)
	if err != nil {
		h.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = feed.Run(ctx)
	}()
	h.t.Cleanup(func() { cancel(); <-done })
	h.eventually("feed ready", func() bool { return feed.Ready(h.ctx) == nil })
	return reg
}

func (h *harness) eventually(what string, ok func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *harness) waitForStatus(reg *registry.Registry, id ids.UUID, status string) registry.Record {
	h.t.Helper()
	var rec registry.Record
	h.eventually("tenant "+status+" in the registry", func() bool {
		var ok bool
		rec, ok = reg.Lookup(id)
		return ok && string(rec.Status) == status
	})
	return rec
}

func (h *harness) countRows(query string) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(h.ctx, query).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// listAuditActions reads the actions of the audit facts in the tenant's trail, in the order they were recorded.
func (h *harness) listAuditActions(id ids.UUID) []string {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `SELECT convert_from(payload, 'UTF8')::jsonb->>'action' FROM outbox
WHERE topic = 'kanri.audit.v1' AND tenant_id = $1 ORDER BY created_at, id`, id)
	if err != nil {
		h.t.Fatal(err)
	}
	actions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	return actions
}

// checkDeclaredCodes fails when a route answered a code its operation does not declare.
func (h *harness) checkDeclaredCodes() {
	h.t.Helper()
	spec, err := bootstrap.ExportSpec()
	if err != nil {
		h.t.Fatal(err)
	}
	undeclared, err := h.recorder.FindUndeclared(spec)
	if err != nil || len(undeclared) > 0 {
		h.t.Errorf("codes answered but not declared: %v %v", undeclared, err)
	}
}

func mustParse(s string) ids.UUID {
	id, err := ids.Parse(s)
	if err != nil {
		panic(err)
	}
	return id
}
