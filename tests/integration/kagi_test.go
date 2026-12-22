//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/kumi-blocks/libs/kumi-auth/go/serviceclient"
)

const (
	kagiClientID    = "kanri-test"
	kagiAccessToken = "kagi-test-access-token"
)

type kagiState struct {
	Status   string   `json:"status"`
	Products []string `json:"products"`
	Version  int64    `json:"version"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

type versionConflict struct {
	Code           string `json:"code"`
	AppliedVersion int64  `json:"applied_version"`
}

type kagiCall struct {
	TenantID string
	State    kagiState
}

// fakeKagi is Kagi's PUT /v1/tenants/{tenant_id} as ADR 09 section 3 and ADR 13 section 5 describe it: client
// credentials with an assertion signed by the ring of the Kanri (ADR 42), 401 without the token, and idempotent by
// version (a version at or below the applied one answers 409 with applied_version).
type fakeKagi struct {
	server   *httptest.Server
	ring     *serviceclient.Ring
	mu       sync.Mutex
	applied  map[string]kagiState
	calls    []kagiCall
	failNext int
	tokens   int
}

func startFakeKagi(t *testing.T, ring *serviceclient.Ring) *fakeKagi {
	t.Helper()
	k := &fakeKagi{ring: ring, applied: map[string]kagiState{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", k.issueToken)
	mux.HandleFunc("PUT /v1/tenants/{tenant_id}", k.putTenant)
	k.server = httptest.NewServer(mux)
	t.Cleanup(k.server.Close)
	return k
}

func (k *fakeKagi) issueToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.Form.Get("client_id") != kagiClientID || r.Form.Has("client_secret") || !k.isSignedByTheKanri(r) ||
		r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("scope") != "kagi:tenants:apply" || r.Form.Get("audience") != "kagi" {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
		return
	}
	k.mu.Lock()
	k.tokens++
	k.mu.Unlock()
	writeJSON(w, http.StatusOK, tokenResponse{AccessToken: kagiAccessToken, TokenType: "Bearer", ExpiresIn: 300})
}

func (k *fakeKagi) isSignedByTheKanri(r *http.Request) bool {
	set, err := k.ring.ListKeys(r.Context())
	if err != nil {
		return false
	}
	assertion, err := jwt.ParseSigned(r.Form.Get("client_assertion"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return false
	}
	var claims jwt.Claims
	return assertion.Claims(set, &claims) == nil &&
		claims.Validate(jwt.Expected{Issuer: kagiClientID, Subject: kagiClientID, AnyAudience: jwt.Audience{k.server.URL}, Time: time.Now()}) == nil
}

func (k *fakeKagi) putTenant(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+kagiAccessToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var state kagiState
	if err := json.NewDecoder(r.Body).Decode(&state); err != nil || state.Version < 1 || state.Status == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	id := r.PathValue("tenant_id")
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, kagiCall{TenantID: id, State: state})
	if k.failNext > 0 {
		k.failNext--
		http.Error(w, "kagi is down", http.StatusServiceUnavailable)
		return
	}
	if current, ok := k.applied[id]; ok && state.Version <= current.Version {
		writeJSON(w, http.StatusConflict, versionConflict{Code: "KAGI-0409", AppliedVersion: current.Version})
		return
	}
	k.applied[id] = state
	w.WriteHeader(http.StatusNoContent)
}

func (k *fakeKagi) failNextCalls(n int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.failNext = n
}

func (k *fakeKagi) setApplied(id string, state kagiState) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.applied[id] = state
}

func (k *fakeKagi) readApplied(id string) (kagiState, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.applied[id]
	return s, ok
}

func (k *fakeKagi) listCalls(id string) []kagiCall {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []kagiCall
	for _, c := range k.calls {
		if strings.EqualFold(c.TenantID, id) {
			out = append(out, c)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
