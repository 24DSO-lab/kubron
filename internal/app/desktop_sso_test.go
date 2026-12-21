// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/sso"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type desktopTestPlatform struct {
	openURL func(string)
}

func (p *desktopTestPlatform) Emit(string, ...any)             {}
func (p *desktopTestPlatform) PickFile(string) (string, error) { return "", nil }
func (p *desktopTestPlatform) OpenURL(raw string) {
	if p.openURL != nil {
		p.openURL(raw)
	}
}
func (p *desktopTestPlatform) Capabilities() Capabilities {
	return Capabilities{FileDialog: true}
}

func TestDesktopSSOCallbackRejectsInvalidAndReplay(t *testing.T) {
	callback := make(chan url.Values, 1)
	handler := desktopSSOCallbackHandler("expected-state", callback)

	request := func(rawQuery, remote string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/callback?"+rawQuery, nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	if got := request("state=wrong&code=code", "127.0.0.1:1234").Code; got != http.StatusBadRequest {
		t.Fatalf("wrong state status = %d", got)
	}
	if got := request("state=expected-state&state=duplicate&code=code", "127.0.0.1:1234").Code; got != http.StatusBadRequest {
		t.Fatalf("duplicate state status = %d", got)
	}
	if got := request("state=expected-state&code=code", "192.0.2.1:1234").Code; got != http.StatusForbidden {
		t.Fatalf("non-loopback status = %d", got)
	}
	if got := request("state=expected-state&code=code", "127.0.0.1:1234").Code; got != http.StatusOK {
		t.Fatalf("valid callback status = %d", got)
	}
	if got := request("state=expected-state&code=again", "127.0.0.1:1234").Code; got != http.StatusConflict {
		t.Fatalf("replayed callback status = %d", got)
	}
	select {
	case query := <-callback:
		if query.Get("code") != "code" {
			t.Fatalf("callback code = %q", query.Get("code"))
		}
	default:
		t.Fatal("valid callback was not delivered")
	}
	if len(callback) != 0 {
		t.Fatal("callback was delivered more than once")
	}
}

func TestDesktopSSOSettingsArePrivateAndValidated(t *testing.T) {
	dir := t.TempDir()
	settings := DesktopSSOSettings{
		Issuer: "https://id.example.test", ClientID: "kubron",
		AdminGroups: []string{"platform-admins", "platform-admins"},
		DefaultRole: "operator",
	}
	normalized, err := settings.normalized()
	if err != nil {
		t.Fatal(err)
	}
	if len(normalized.AdminGroups) != 1 || normalized.UsernameClaim != "preferred_username" || normalized.GroupsClaim != "groups" {
		t.Fatalf("unexpected normalized settings: %#v", normalized)
	}
	if err := saveDesktopSSOSettings(dir, normalized); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, desktopSSOFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "clientSecret") {
		t.Fatal("desktop OIDC settings unexpectedly contain a client secret")
	}
	info, err := os.Stat(filepath.Join(dir, desktopSSOFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0600 {
			t.Fatalf("settings file permissions = %04o, want 0600", got)
		}
	}
	loaded, err := loadDesktopSSOSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Issuer != settings.Issuer || loaded.ClientID != settings.ClientID || loaded.DefaultRole != settings.DefaultRole {
		t.Fatalf("settings round trip mismatch: %#v", loaded)
	}
	httpSettings, err := (DesktopSSOSettings{Issuer: "http://id.example.test", ClientID: "kubron"}).normalized()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := desktopSSOProvider(httpSettings); !errors.Is(err, sso.ErrInvalidConfig) {
		t.Fatalf("non-loopback HTTP issuer error = %v", err)
	}
	if _, err := (DesktopSSOSettings{Issuer: "https://id.example.test"}).normalized(); !errors.Is(err, sso.ErrInvalidConfig) {
		t.Fatalf("missing client ID error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, desktopSSOFile), []byte("{\"issuer\":\"https://id.example.test\",\"clientSecret\":\"must-not-be-accepted\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDesktopSSOSettings(dir); !errors.Is(err, sso.ErrInvalidConfig) {
		t.Fatalf("unknown client secret field error = %v", err)
	}
	if _, err := (DesktopSSOSettings{Issuer: "https://id.example.test", ClientID: "kubron", AdminGroups: []string{"bad\nclaim"}}).normalized(); !errors.Is(err, sso.ErrInvalidConfig) {
		t.Fatalf("invalid group error = %v", err)
	}
}

func TestDesktopSSOLoginWithFakeIdentityProvider(t *testing.T) {
	idp := newDesktopFakeIDP(t)
	defer idp.server.Close()
	idp.mu.Lock()
	idp.claims = map[string]any{
		"preferred_username": "alice",
		"email":              "alice@example.test",
		"groups":             []string{"platform-admins"},
	}
	idp.mu.Unlock()

	opened := &desktopTestPlatform{}
	opened.openURL = func(raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			t.Errorf("parse authorization URL: %v", err)
			return
		}
		q := u.Query()
		idp.mu.Lock()
		idp.nonce = q.Get("nonce")
		idp.verifierChallenge = q.Get("code_challenge")
		idp.mu.Unlock()
		callback, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			t.Errorf("parse callback URL: %v", err)
			return
		}
		callbackQuery := url.Values{
			"state": {q.Get("state")},
			"code":  {"test-code"},
			"iss":   {idp.server.URL},
		}
		callback.RawQuery = callbackQuery.Encode()
		resp, err := http.Get(callback.String())
		if err != nil {
			t.Errorf("call loopback callback: %v", err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("callback status = %d", resp.StatusCode)
		}
	}

	settings := DesktopSSOSettings{
		Issuer: idp.server.URL, ClientID: "kubron", DefaultRole: "user",
		AdminGroups: []string{"platform-admins"},
	}
	provider, err := desktopSSOProvider(settings)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auth.NewService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Setup("owner", "LongPassword!123"); err != nil {
		t.Fatal(err)
	}
	a := NewApp(opened)
	a.auth = svc
	a.base = context.Background()
	a.desktopSSO = &desktopSSOState{settings: settings, provider: provider}

	status, err := a.AuthStatus()
	if err != nil || status.SSO == nil || !status.SSO.Enabled || status.SSO.LoginURL != "" || !a.GetCapabilities().SSO {
		t.Fatalf("desktop SSO status/capability mismatch: status=%#v error=%v", status, err)
	}

	user, err := a.LoginSSO()
	if err != nil {
		t.Fatal(err)
	}
	if user.Username != "alice" || user.Role != auth.RoleAdmin {
		t.Fatalf("unexpected SSO user: %#v", user)
	}
	current, err := svc.Current()
	if err != nil || current.ID != user.ID {
		t.Fatalf("current user = %#v, error = %v", current, err)
	}
}

func TestDesktopSSORejectsConcurrentFlowAndSupportsCancellation(t *testing.T) {
	idp := newDesktopFakeIDP(t)
	defer idp.server.Close()
	provider, err := idp.provider(t)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan string, 1)
	platform := &desktopTestPlatform{openURL: func(raw string) { opened <- raw }}
	svc, err := auth.NewService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Setup("owner", "LongPassword!123"); err != nil {
		t.Fatal(err)
	}
	a := NewApp(platform)
	a.auth = svc
	a.base = context.Background()
	a.desktopSSO = &desktopSSOState{settings: defaultDesktopSSOSettings(), provider: provider}

	result := make(chan error, 1)
	go func() {
		_, err := a.LoginSSO()
		result <- err
	}()
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("system browser was not opened")
	}
	if _, err := a.LoginSSO(); !errors.Is(err, ErrDesktopSSOInProgress) {
		t.Fatalf("second LoginSSO error = %v", err)
	}
	a.CancelSSOLogin()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled LoginSSO error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoginSSO did not stop after cancellation")
	}
}

type desktopFakeIDP struct {
	server            *httptest.Server
	key               *rsa.PrivateKey
	mu                sync.RWMutex
	nonce             string
	verifierChallenge string
	claims            map[string]any
}

func newDesktopFakeIDP(t *testing.T) *desktopFakeIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &desktopFakeIDP{key: key, claims: map[string]any{}}
	mux := http.NewServeMux()
	f.server = httptest.NewServer(mux)
	issuer := f.server.URL

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
			"id_token_signing_alg_values_supported":          []string{"RS256"},
			"authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key: &key.PublicKey, KeyID: "desktop-test-key", Algorithm: string(jose.RS256), Use: "sig",
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		f.mu.RLock()
		nonce, challenge := f.nonce, f.verifierChallenge
		extraClaims := make(map[string]any, len(f.claims))
		for name, value := range f.claims {
			extraClaims[name] = value
		}
		f.mu.RUnlock()
		if desktopSSOSHA256(r.Form.Get("code_verifier")) != challenge {
			http.Error(w, "invalid verifier", http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{
			"iss": issuer, "sub": "desktop-subject", "aud": "kubron",
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "nonce": nonce,
		}
		for name, value := range extraClaims {
			claims[name] = value
		}
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.RS256, Key: key},
			(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "desktop-test-key"),
		)
		if err != nil {
			http.Error(w, "signing failed", http.StatusInternalServerError)
			return
		}
		raw, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			http.Error(w, "signing failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access", "token_type": "Bearer", "expires_in": 3600, "id_token": raw,
		})
	})
	return f
}

func (f *desktopFakeIDP) provider(t *testing.T) (*sso.Provider, error) {
	t.Helper()
	return sso.NewProvider(sso.Config{
		Issuer: f.server.URL, ClientID: "kubron", Desktop: true,
		Scopes:        []string{"openid", "profile", "email"},
		UsernameClaim: "preferred_username", GroupsClaim: "groups", DefaultRole: "user",
	})
}

func desktopSSOSHA256(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestDesktopSSOFlowTimeout(t *testing.T) {
	idp := newDesktopFakeIDP(t)
	defer idp.server.Close()
	provider, err := idp.provider(t)
	if err != nil {
		t.Fatal(err)
	}
	a := NewApp(&desktopTestPlatform{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = a.runDesktopSSO(ctx, provider, defaultDesktopSSOSettings())
	if !errors.Is(err, ErrDesktopSSOTimeout) {
		t.Fatalf("timed out flow error = %v", err)
	}
}
