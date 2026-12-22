//go:build integration

package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-keys/go/keys/keystest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/kafkatest"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"

	"github.com/kumi-blocks/kanri/internal/tenants/adapters/kagi"
)

const (
	// kagiSourceEnv is the Kagi repository the test builds.
	kagiSourceEnv       = "KANRI_E2E_KAGI_DIR"
	platformAdminSecret = "platform-admin-secret-for-the-e2e"
	tokenPath           = "/api/login/oauth/access_token"
)

type realKagi struct {
	url       string
	adminAddr string
}

// TestTheKanriAppliesATenantInARealKagiWithItsOwnKey follows ADR 42 section 3: each side starts without the other, the
// Kanri proves itself only with its key, a new key needs nothing from Kagi, and nobody else applies a tenant.
func TestTheKanriAppliesATenantInARealKagiWithItsOwnKey(t *testing.T) {
	source := os.Getenv(kagiSourceEnv)
	if source == "" {
		t.Skipf("set %s to the Kagi repository", kagiSourceEnv)
	}
	h := newHarness(t)
	h.createStarterPlan()
	kagiAddr, jwksAddr := reserveAddr(t), reserveAddr(t)
	clientID := platformTenant.String() + ".kanri"
	cfg := kagi.Config{URL: "http://" + kagiAddr, TokenURL: "http://" + kagiAddr + tokenPath, ClientID: clientID}
	h.connectKagi(cfg, cfg.URL, h.ring)

	id := h.createTenant("Before Kagi")
	h.reconcile()
	h.expectProvisioning(id, "without Kagi")

	k := startRealKagi(t, source, kagiAddr, "http://"+jwksAddr+"/.well-known/jwks.json")
	h.clock.Advance(time.Hour)
	h.reconcile()
	h.expectProvisioning(id, "without the keys of the Kanri")

	h.serveClientKeys(jwksAddr)
	h.applyUntilActive(id)

	path := "/v1/tenants/" + id.String()
	version := int64(h.getTenant(id)["version"].(float64))
	suspend := fmt.Sprintf(`{"status":"suspended","products":[],"version":%d}`, version+1)
	admin := url.Values{"client_id": {platformTenant.String() + ".admin"}, "client_secret": {platformAdminSecret}}
	adminToken := k.requestToken(t, admin, "kagi:users:read")
	if adminToken == "" {
		t.Fatal("the admin app of the platform got no token")
	}
	if status := k.put(t, adminToken, path, suspend); status != http.StatusForbidden {
		t.Errorf("the admin app of the platform applied a tenant: %d", status)
	}
	for _, scope := range []string{"kagi:tenants:apply", "kanri:tenants:read", "kanri:registry:write"} {
		if k.requestToken(t, admin, scope) != "" {
			t.Errorf("the admin app of the platform got %s", scope)
		}
	}
	stranger, err := newClientRing(t, keystest.New()).SignAssertion(t.Context(), clientID, []string{k.url}, nil)
	if err != nil {
		t.Fatal(err)
	}
	forged := url.Values{"client_id": {clientID}, "client_assertion": {stranger},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"}}
	if k.requestToken(t, forged, "kagi:tenants:apply") != "" {
		t.Error("another key signed the Kanri in")
	}

	h.keys.SetNow(func() time.Time { return time.Now().Add(-10 * time.Minute) })
	if _, err = h.keys.Rotate(t.Context(), "kanri-client"); err != nil {
		t.Fatal(err)
	}
	h.connectKagi(cfg, cfg.URL, newClientRing(t, h.keys))
	h.applyUntilActive(h.createTenant("After the rotation"))
}

func (h *harness) expectProvisioning(id ids.UUID, when string) {
	h.t.Helper()
	tenant := h.getTenant(id)
	if tenant["status"] != "provisioning" || tenant["identity"].(map[string]any)["last_error"] == nil {
		h.t.Fatalf("%s: tenant = %v", when, tenant)
	}
}

// applyUntilActive retries as the worker does, past the longest backoff. Kagi asks for the keys of a service again at
// most once a minute.
func (h *harness) applyUntilActive(id ids.UUID) {
	h.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		h.clock.Advance(10 * time.Minute)
		h.reconcile()
		tenant := h.getTenant(id)
		if tenant["status"] == "active" {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("Kagi never took the tenant: %v", tenant)
		}
		time.Sleep(time.Second)
	}
}

// serveClientKeys serves the router of the Kanri at addr, where Kagi reads its public keys.
func (h *harness) serveClientKeys(addr string) {
	h.t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		h.t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(h.router)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	h.t.Cleanup(server.Close)
}

// requestToken answers the access token of the client, empty when Kagi refuses it.
func (k *realKagi) requestToken(t *testing.T, client url.Values, scope string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {scope}}
	for name, value := range client {
		form[name] = value
	}
	resp, err := http.PostForm(k.url+tokenPath, form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.AccessToken
}

func (k *realKagi) put(t *testing.T, token, path, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, k.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// startRealKagi builds Kagi from source, as the SaaS runs it, and waits until it is ready.
func startRealKagi(t *testing.T, source, addr, kanriJWKS string) *realKagi {
	t.Helper()
	ctx := context.Background()
	kagiBroker, err := kafkatest.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kagiBroker.Terminate)
	if err = kagiBroker.CreateTopics(ctx, 1, "kagi.access.v1", "kagi.key.v1", "kagi.audit.v1"); err != nil {
		t.Fatal(err)
	}
	engine, err := postgresServer.CreateDatabase(ctx, "kagi_engine")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := postgresServer.CreateDatabase(ctx, "kagi_identity")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	binary := filepath.Join(dir, "kagi")
	build := exec.Command("go", "build", "-tags", "kumi", "-o", binary, ".")
	build.Dir = source
	if raw, buildErr := build.CombinedOutput(); buildErr != nil {
		t.Fatalf("build Kagi: %v\n%s", buildErr, raw)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(source, "conf", "app.conf"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "conf", "app.conf"), []byte(strings.Replace(string(conf), "httpport = 8000", "httpport = "+port, 1)))

	k := &realKagi{url: "http://" + addr, adminAddr: reserveAddr(t)}
	cmd := exec.Command(binary)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"driverName=postgres", "dataSourceName="+buildEngineDataSource(t, engine.AdminURL), "dbName=kagi_engine",
		"origin="+k.url, "AUTH_ISSUER="+k.url, "ADMIN_ADDR="+k.adminAddr, "OTEL_SDK_DISABLED=true",
		"KUMI_INSTALLATION=saas", "TENANCY_TENANT_ID="+platformTenant.String(),
		"KEYS_PROVIDER=local", "KEYS_LOCAL_DIR="+writeKagiKeys(t, dir), "KEYS_SIGNING_RING=kumi-access", "KEYS_CIPHER_KEY=kagi-cipher",
		"DATABASE_URL="+identity.AppURL, "DATABASE_MIGRATION_URL="+identity.AdminURL, "DATABASE_APP_ROLE="+pgtest.AppRole, "DATABASE_SCHEMA=kumi",
		"KAFKA_BROKERS="+strings.Join(kagiBroker.Seeds, ","),
		"KAGI_PLATFORM_ADMIN_SECRET="+platformAdminSecret,
		"KAGI_SERVICES=kanri="+kanriJWKS,
		"KAGI_CONSOLE_REDIRECT_URIS=http://localhost:7002/bff/callback",
	)
	logPath := filepath.Join(dir, "kagi.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = logFile.Close()
		if t.Failed() {
			raw, _ := os.ReadFile(logPath)
			t.Logf("kagi log:\n%s", raw[max(0, len(raw)-6000):])
		}
	})
	deadline := time.Now().Add(3 * time.Minute)
	for !isReady(k.adminAddr) {
		if time.Now().After(deadline) {
			t.Fatalf("Kagi is not ready: %v", readChecks(k.adminAddr))
		}
		time.Sleep(time.Second)
	}
	return k
}

func buildEngineDataSource(t *testing.T, adminURL string) string {
	t.Helper()
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	return fmt.Sprintf("user=%s password=%s host=%s port=%s sslmode=disable dbname=%s", u.User.Username(), password,
		u.Hostname(), u.Port(), strings.TrimPrefix(u.Path, "/"))
}

func writeKagiKeys(t *testing.T, dir string) string {
	t.Helper()
	keysDir := filepath.Join(dir, "keys")
	for _, ring := range []string{"kumi-access", "kumi-access-id-token"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(keysDir, ring, "v1.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(keysDir, "kagi-cipher", "v1"), []byte(base64.StdEncoding.EncodeToString(master)))
	return keysDir
}

func writeTestFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}
