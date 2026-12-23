// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"go/parser"
	gotoken "go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

type memVault struct {
	mu          sync.Mutex
	items       map[string]string
	unavailable bool
	failSet     bool
}

func (v *memVault) Get(k string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.unavailable {
		return "", false
	}
	s, ok := v.items[k]
	return s, ok
}
func (v *memVault) Set(k, s string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.unavailable || v.failSet {
		return false
	}
	v.items[k] = s
	return true
}
func (v *memVault) Delete(k string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.items, k)
}

func (v *memVault) LoadPending(k string) (pendingCommand, bool, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.unavailable {
		return pendingCommand{}, false, false
	}
	raw, ok := v.items[k]
	if !ok {
		return pendingCommand{}, false, true
	}
	var value pendingCommand
	if json.Unmarshal([]byte(raw), &value) != nil {
		return pendingCommand{}, false, false
	}
	return value, true, true
}
func (v *memVault) SavePending(k string, value pendingCommand) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	return v.Set(k, string(data))
}
func (v *memVault) DeletePending(k string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.unavailable {
		return false
	}
	delete(v.items, k)
	return true
}

// harness — тестовый IdP и сервер API на TLS. Это только тестовый двойник: продуктовый код его не содержит.
type harness struct {
	t                  *testing.T
	srv                *httptest.Server
	mu                 sync.Mutex
	audience           string
	expires            int
	issued             int
	refresh            int
	revoked            int
	grantErr           bool
	pkceMethods        []string
	omitPKCE           bool
	badDiscovery       bool
	lastIdempotencyKey string
	posts              int
	gets               int
	api                func(w http.ResponseWriter, r *http.Request)
	user               string
	bridge             *Bridge
	vault              *memVault
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, pkceMethods: []string{"S256"}, audience: "kubron-api", expires: 3600, user: "user-1", vault: &memVault{items: map[string]string{}}}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(h.srv.Certificate())
	dir := t.TempDir()
	h.bridge = New(Options{
		Dir:         func() string { return dir },
		CurrentUser: func() (string, bool) { return h.user, h.user != "" },
		OpenURL:     h.browser,
		CallbackHandler: func(_ string, out chan<- url.Values) http.Handler {
			return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { out <- r.URL.Query() })
		},
	})
	h.bridge.http = newHTTPClient(roots)
	h.bridge.vault = h.vault
	t.Cleanup(func() { Shutdown(h.bridge) })
	return h
}

func (h *harness) browser(raw string) {
	u, err := url.Parse(raw)
	if err != nil {
		h.t.Error(err)
		return
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("client_secret") != "" {
		h.t.Error("authorization request is not a public PKCE request")
	}
	go func() {
		resp, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {"code"}}.Encode())
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
}

func (h *harness) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		if h.badDiscovery {
			_, _ = w.Write([]byte("{"))
			return
		}
		discovery := map[string]any{"issuer": h.srv.URL, "authorization_endpoint": h.srv.URL + "/auth",
			"token_endpoint": h.srv.URL + "/token", "jwks_uri": h.srv.URL + "/keys", "revocation_endpoint": h.srv.URL + "/revoke"}
		if !h.omitPKCE {
			discovery["code_challenge_methods_supported"] = h.pkceMethods
		}
		_ = json.NewEncoder(w).Encode(discovery)
	case "/token":
		if r.PostFormValue("grant_type") == "refresh_token" {
			h.refresh++
			if h.grantErr {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
		} else if r.PostFormValue("code_verifier") == "" {
			h.t.Error("code exchange without PKCE verifier")
		}
		h.issued++
		claims, _ := json.Marshal(map[string]any{"iss": h.srv.URL, "aud": h.audience, "n": h.issued})
		enc := base64.RawURLEncoding.EncodeToString
		header := enc([]byte(`{"alg":"RS256","typ":"JWT"}`))
		_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "expires_in": h.expires,
			"access_token":  header + "." + enc(claims) + ".sig",
			"refresh_token": "refresh-" + strings.Repeat("x", h.issued)})
	case "/revoke":
		h.revoked++
	default:
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || len(r.Cookies()) != 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			h.posts++
			h.lastIdempotencyKey = r.Header.Get("Idempotency-Key")
		} else {
			h.gets++
		}
		h.api(w, r)
	}
}

func (h *harness) connection() Connection {
	return Connection{ServerURL: h.srv.URL, Issuer: h.srv.URL, ClientID: "kubron-desktop", Audience: "kubron-api", Scopes: []string{"offline_access"}}
}

func (h *harness) signIn() {
	h.t.Helper()
	if err := h.bridge.SaveConnection(h.connection(), h.srv.URL); err != nil {
		h.t.Fatal(err)
	}
	if err := h.bridge.SignIn(); err != nil {
		h.t.Fatal(err)
	}
}

func killRecord(active bool, revision uint64) autonomy.KillSwitchRecord {
	r := autonomy.KillSwitchRecord{Scope: autonomy.KillSwitchScope{Kind: autonomy.KillScopeOrganization, DeploymentID: "dep", OrganizationID: "org"}}
	if revision > 0 {
		r.Active, r.Revision, r.At, r.ReasonCode, r.AuditEventID = active, revision, time.Now().UTC(), "incident", "audit-1"
		r.Actor = autonomy.Actor{Kind: autonomy.ActorUser, ID: "admin"}
	}
	return r
}

var orgScope = SwitchScope{Kind: "organization", OrganizationID: "org"}

func TestNewIdempotencyKeyIsOpaqueAndUnique(t *testing.T) {
	seen := make(map[string]bool)
	for range 32 {
		key, err := newIdempotencyKey()
		if err != nil {
			t.Fatal(err)
		}
		if len(key) != 64 {
			t.Fatalf("unexpected key length %d", len(key))
		}
		if _, err := hex.DecodeString(key); err != nil {
			t.Fatalf("key is not lowercase hex: %q", key)
		}
		if seen[key] {
			t.Fatal("idempotency key repeated")
		}
		seen[key] = true
	}
}

func TestCanonicalOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Kubron.Example:443/": "https://kubron.example", "https://kubron.example:8443": "https://kubron.example:8443",
		"http://kubron.example": "", "http://127.0.0.1": "", "https://u:p@kubron.example": "", "https://kubron.example/api": "",
		"https://kubron.example?x=1": "", "kubron.example": "",
	} {
		got, err := canonicalOrigin(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
}

func TestSaveConnectionNeedsConfirmationAndUser(t *testing.T) {
	h := newHarness(t)
	if err := h.bridge.SaveConnection(h.connection(), ""); err != ErrNotConfirmed {
		t.Fatalf("unconfirmed: %v", err)
	}
	bad := h.connection()
	bad.Audience = bad.ClientID
	if err := h.bridge.SaveConnection(bad, h.srv.URL); err != ErrInvalidConnection {
		t.Fatalf("audience equal to client ID: %v", err)
	}
	h.user = ""
	if _, err := h.bridge.Status(); err != ErrNoLocalUser {
		t.Fatalf("no local user: %v", err)
	}
}

func TestSignInPersistence(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	st, err := h.bridge.Status()
	if err != nil || st.State != StateSignedIn || st.Persistence != PersistenceVault || st.Verified {
		t.Fatalf("status: %+v %v", st, err)
	}
	files, _ := filepath.Glob(filepath.Join(h.bridge.opts.Dir(), "*"))
	for _, f := range files {
		if data, _ := os.ReadFile(f); strings.Contains(string(data), "refresh-x") {
			t.Fatalf("credential written to %s", f)
		}
	}
	h.vault.failSet = true
	if err := h.bridge.SignIn(); err != nil {
		t.Fatal(err)
	}
	if st, _ = h.bridge.Status(); st.Persistence != PersistenceMemory || len(h.vault.items) != 0 {
		t.Fatalf("memory-only expected: %+v, %d items", st, len(h.vault.items))
	}
	h.bridge.mu.Lock()
	refresh := h.bridge.session.token.refresh
	h.bridge.mu.Unlock()
	if refresh != "" {
		t.Fatal("refresh credential remained in memory after OS vault failure")
	}
}

func TestRefreshRotationVaultFailureRequiresReauthentication(t *testing.T) {
	h := newHarness(t)
	h.expires = 1
	h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode([]any{}) }
	h.signIn()
	h.vault.mu.Lock()
	h.vault.failSet = true
	h.vault.mu.Unlock()
	if result, _ := h.bridge.ListTriggerSources(); result.Result != ResultSignInRequired {
		t.Fatalf("vault failure during refresh rotation returned %s", result.Result)
	}
	if st, _ := h.bridge.Status(); st.State != StateReauthRequired {
		t.Fatalf("status after failed refresh-token persistence = %s", st.State)
	}
	h.bridge.mu.Lock()
	refresh := h.bridge.session.token.refresh
	h.bridge.mu.Unlock()
	if refresh != "" {
		t.Fatal("rotated refresh credential remained in memory after OS vault failure")
	}
}

func TestSignInRejectsWrongAudience(t *testing.T) {
	h := newHarness(t)
	h.audience = "other-api"
	if err := h.bridge.SaveConnection(h.connection(), h.srv.URL); err != nil {
		t.Fatal(err)
	}
	if err := h.bridge.SignIn(); err != ErrSignInFailed {
		t.Fatalf("got %v", err)
	}
	if len(h.vault.items) != 0 {
		t.Fatal("credential stored for a rejected token")
	}
}

func TestRefreshRotationAndReuseFailure(t *testing.T) {
	h := newHarness(t)
	h.expires = 1 // меньше expirySkew: каждое обращение обновляет token
	h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode([]any{}) }
	h.signIn()
	if r, err := h.bridge.ListTriggerSources(); err != nil || r.Result != ResultOK {
		t.Fatalf("%+v %v", r, err)
	}
	for _, secret := range h.vault.items {
		if secret != "refresh-xx" {
			t.Fatalf("rotated credential not stored: %q", secret)
		}
	}
	h.grantErr = true
	for range 3 {
		if r, _ := h.bridge.ListTriggerSources(); r.Result != ResultSignInRequired {
			t.Fatalf("got %s", r.Result)
		}
	}
	if h.refresh != 2 || len(h.vault.items) != 0 {
		t.Fatalf("refresh calls %d, vault %d: a failed refresh must not be repeated", h.refresh, len(h.vault.items))
	}
	if st, _ := h.bridge.Status(); st.State != StateReauthRequired {
		t.Fatalf("state %s", st.State)
	}
}

func TestMutationsStayClosedUntilServerAcceptsToken(t *testing.T) {
	h := newHarness(t)
	h.api = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	h.signIn()
	if r, _ := h.bridge.SetKillSwitch(orgScope, true, 0, "incident"); r.Result != ResultUnverified {
		t.Fatalf("got %s", r.Result)
	}
	if r, _ := h.bridge.GetKillSwitch(orgScope); r.Result != ResultRejected || r.Switch != nil {
		t.Fatalf("got %+v", r)
	}
	if h.posts != 0 {
		t.Fatal("mutation sent to an unverified server")
	}
}

func TestUnknownMutationReadsBackAndNeverRepeats(t *testing.T) {
	h := newHarness(t)
	active := false
	revision := uint64(0)
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			key := r.Header.Get("Idempotency-Key")
			if len(key) != 64 {
				t.Errorf("POST missing valid Idempotency-Key: %q", key)
			} else if _, err := hex.DecodeString(key); err != nil {
				t.Errorf("POST Idempotency-Key is not hex: %q", key)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if scope, _ := body["scope"].(map[string]any); scope["DeploymentID"] != "" {
				t.Error("client supplied a deployment ID")
			}
			active, revision = true, 1
			w.WriteHeader(http.StatusServiceUnavailable) // записано, но подтверждение потеряно
			return
		}
		if h.posts > 0 && r.Header.Get("Idempotency-Key") != h.lastIdempotencyKey {
			h.t.Errorf("readback key %q differs from mutation key %q", r.Header.Get("Idempotency-Key"), h.lastIdempotencyKey)
		}
		_ = json.NewEncoder(w).Encode(killRecord(active, revision))
	}
	h.signIn()
	if r, _ := h.bridge.GetKillSwitch(orgScope); r.Result != ResultOK || r.Switch.Active {
		t.Fatalf("%+v", r)
	}
	r, err := h.bridge.SetKillSwitch(orgScope, true, 0, "incident")
	if err != nil || r.Result != ResultOK || !r.Observed || r.Switch == nil || r.Switch.Revision != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if h.posts != 1 {
		t.Fatalf("posts: %d", h.posts)
	}
}

func TestForeignScopeAndUnknownShapeFailClosed(t *testing.T) {
	h := newHarness(t)
	h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(killRecord(true, 1)) }
	h.signIn()
	other := SwitchScope{Kind: "organization", OrganizationID: "other-org"}
	if r, _ := h.bridge.GetKillSwitch(other); r.Result != ResultUnavailable || r.Switch != nil {
		t.Fatalf("%+v", r)
	}
	h.api = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`[{"state":"paused"}]`)) }
	if r, _ := h.bridge.ListTriggerSources(); r.Result != ResultUnavailable || len(r.Sources) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRedirectAndUntrustedCertificateGetNoToken(t *testing.T) {
	h := newHarness(t)
	leaked := make(chan string, 1)
	other := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked <- r.Header.Get("Authorization") }))
	defer other.Close()
	h.api = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}
	h.signIn()
	if r, _ := h.bridge.ListTriggerSources(); r.Result != ResultUnavailable {
		t.Fatalf("got %s", r.Result)
	}
	select {
	case <-leaked:
		t.Fatal("redirect was followed")
	default:
	}
	h.bridge.http = newHTTPClient(nil) // системные корни не доверяют тестовому сертификату
	if r, _ := h.bridge.ListTriggerSources(); r.Result != ResultUnavailable {
		t.Fatalf("untrusted certificate: %s", r.Result)
	}
}

func TestUserAndEndpointSwitchIsolateCredentials(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	h.user = "user-2"
	if st, _ := h.bridge.Status(); st.State != StateNotConfigured {
		t.Fatalf("second user sees %s", st.State)
	}
	h.user = "user-1"
	changed := h.connection()
	changed.ServerURL = "https://other.example"
	if err := h.bridge.SaveConnection(changed, changed.ServerURL); err != nil {
		t.Fatal(err)
	}
	st, _ := h.bridge.Status()
	if st.State != StateSignedOut || len(h.vault.items) != 0 || h.revoked != 1 {
		t.Fatalf("%+v vault=%d revoked=%d", st, len(h.vault.items), h.revoked)
	}
}

func TestCorruptConnectionFileCanBeReplaced(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(connectionPath(h.bridge.opts.Dir(), h.user), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := h.bridge.Status(); err != nil || st.State != StateNotConfigured {
		t.Fatalf("%+v %v", st, err)
	}
	h.signIn()
}

// Пакет — только клиент управления: ни Run Engine, ни Kubernetes, ни хранилища, ни планировщика.
func TestNoLocalAutonomousRuntime(t *testing.T) {
	forbidden := []string{"/internal/run", "/internal/k8s", "/internal/pgstore", "/internal/store", "/internal/jobs", "/internal/app", "k8s.io/"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		parsed, err := parser.ParseFile(gotoken.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			if slices.ContainsFunc(forbidden, func(p string) bool { return strings.Contains(imp.Path.Value, p) }) {
				t.Errorf("%s imports %s", f, imp.Path.Value)
			}
		}
	}
}

func TestUnknownCommandRetainsKeyAndBlocksDifferentMutationUntilReadback(t *testing.T) {
	h := newHarness(t)
	active := false
	revision := uint64(0)
	readbacks := 0
	h.api = func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			active, revision = true, 1
			w.WriteHeader(http.StatusServiceUnavailable)
		case http.MethodGet:
			if h.posts > 0 {
				if r.Header.Get("Idempotency-Key") != h.lastIdempotencyKey {
					h.t.Errorf("readback key %q differs from mutation key %q", r.Header.Get("Idempotency-Key"), h.lastIdempotencyKey)
				}
				readbacks++
				if readbacks == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
			_ = json.NewEncoder(w).Encode(killRecord(active, revision))
		}
	}
	h.signIn()
	if got, _ := h.bridge.GetKillSwitch(orgScope); got.Result != ResultOK {
		t.Fatalf("initial read: %+v", got)
	}
	first, err := h.bridge.SetKillSwitch(orgScope, true, 0, "incident")
	if err != nil || first.Result != ResultUnknown || first.Observed {
		t.Fatalf("first mutation: %+v %v", first, err)
	}
	blocked, err := h.bridge.SetKillSwitch(orgScope, false, 1, "different-command")
	if err != nil || blocked.Result != ResultUnknown || h.posts != 1 {
		t.Fatalf("different command was not blocked: %+v %v posts=%d", blocked, err, h.posts)
	}
	resolved, err := h.bridge.ResolveKillSwitch(orgScope, true, 0, "incident")
	if err != nil || resolved.Result != ResultOK || !resolved.Observed || resolved.Switch == nil || !resolved.Switch.Active {
		t.Fatalf("same-key readback did not resolve: %+v %v", resolved, err)
	}
	if h.posts != 1 || readbacks != 2 {
		t.Fatalf("posts=%d readbacks=%d; mutation must not be repeated", h.posts, readbacks)
	}
}

func TestResolveKillSwitchWithoutPendingNeverMutates(t *testing.T) {
	h := newHarness(t)
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Fatal("readback-only resolver sent a mutation")
		}
		w.WriteHeader(http.StatusAccepted)
	}
	h.signIn()
	result, err := h.bridge.ResolveKillSwitch(orgScope, true, 0, "incident")
	if err != nil || result.Result != ResultUnknown || h.posts != 0 {
		t.Fatalf("resolve without pending = %+v, %v; posts=%d", result, err, h.posts)
	}
}

func TestPendingMutationSurvivesBridgeRestartAndVaultFailureFailsClosed(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	first, err := h.bridge.current()
	if err != nil {
		t.Fatal(err)
	}
	key, pending, blocked := h.bridge.beginCommand(first, "trigger-source:source-1", "fingerprint-1")
	if key == "" || pending || blocked != "" {
		t.Fatalf("begin command = %q, %v, %q", key, pending, blocked)
	}

	// A fresh Bridge represents a process restart. The connection and OS vault remain.
	opts := h.bridge.opts
	Shutdown(h.bridge)
	restarted := New(opts)
	restarted.http = h.bridgeHTTPForTest()
	restarted.vault = h.vault
	h.bridge = restarted
	t.Cleanup(func() { Shutdown(restarted) })
	session, err := restarted.current()
	if err != nil {
		t.Fatal(err)
	}
	recovered, pending, blocked := restarted.beginCommand(session, "trigger-source:source-1", "fingerprint-1")
	if recovered != key || !pending || blocked != "" {
		t.Fatalf("recovered command = %q, %v, %q; want original key %q", recovered, pending, blocked, key)
	}
	if _, pending, blocked = restarted.beginCommand(session, "trigger-source:source-1", "different-fingerprint"); !pending || blocked != ResultUnknown {
		t.Fatalf("different command was not blocked: pending=%v blocked=%q", pending, blocked)
	}

	h.vault.mu.Lock()
	h.vault.unavailable = true
	h.vault.mu.Unlock()
	other := "trigger-source:source-2"
	if got, pending, blocked := restarted.beginCommand(session, other, "fingerprint-2"); got != "" || pending || blocked != ResultUnavailable {
		t.Fatalf("vault outage must fail closed: key=%q pending=%v blocked=%q", got, pending, blocked)
	}
}

func (h *harness) bridgeHTTPForTest() *http.Client {
	roots := x509.NewCertPool()
	roots.AddCert(h.srv.Certificate())
	return newHTTPClient(roots)
}
