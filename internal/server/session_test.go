// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
)

// guardTarget имитирует ядро с одной общей сессией: Login запоминает пользователя.
type guardTarget struct{ user *auth.UserInfo }

func (g *guardTarget) Login(name, pass string) (*auth.UserInfo, error) {
	if pass != "ok" {
		return nil, auth.ErrInvalidCredentials
	}
	g.user = &auth.UserInfo{ID: "id-" + name, Username: name}
	return g.user, nil
}
func (g *guardTarget) Logout() { g.user = nil }
func (g *guardTarget) AuthStatus() (*auth.Status, error) {
	return &auth.Status{User: g.user}, nil
}
func (g *guardTarget) Add(a, b int) (int, error) {
	if g.user == nil {
		return 0, auth.ErrNotAuthenticated
	}
	return a + b, nil
}

func newGuarded(t *testing.T) (http.Handler, *guardTarget, *Sessions) {
	t.Helper()
	tg := &guardTarget{}
	d, err := NewDispatcher(tg, []string{"Login", "Logout", "AuthStatus", "Add"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ss := NewSessions(time.Hour, true)
	return NewHandler(d, nil, &Guard{Sessions: ss}), tg, ss
}

func cookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName || c.Name == secureCookieName {
			return c
		}
	}
	return nil
}

func call(h http.Handler, method, body string, c *http.Cookie, csrf string) (*httptest.ResponseRecorder, rpcReply) {
	req := httptest.NewRequest(http.MethodPost, "/api/rpc/"+method, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c != nil {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set(csrfHeader, csrf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var rep rpcReply
	_ = json.Unmarshal(rec.Body.Bytes(), &rep)
	return rec, rep
}

func login(t *testing.T, h http.Handler, name string) (*http.Cookie, string) {
	t.Helper()
	rec, rep := call(h, "Login", `["`+name+`","ok"]`, nil, "")
	c := cookieOf(rec)
	if rec.Code != 200 || rep.Error != nil || c == nil {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	return c, rec.Header().Get(csrfHeader)
}

func TestWebOIDCCallbackUsesAuthenticatedSessionAndDoesNotReflectInput(t *testing.T) {
	d, err := NewDispatcher(httpTarget{}, []string{"Add"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessions(time.Hour, false)
	view := &struct{ marker string }{marker: "session-view"}
	token, _ := sessions.Create("user-1", view)
	called := false
	h := NewHandler(d, nil, &Guard{Sessions: sessions}, WithWebOIDCCallback(
		func(_ context.Context, got any, state, redirectURL string) error {
			called = true
			if got != view || state != "challenge-123" {
				t.Fatalf("callback received view=%p state=%q", got, state)
			}
			if !strings.Contains(redirectURL, "code=CANARY-code") || !strings.Contains(redirectURL, "state=challenge-123") {
				t.Fatalf("callback URL is incomplete: %q", redirectURL)
			}
			return nil
		},
	))

	req := httptest.NewRequest(http.MethodGet, "https://kubron.example.test/auth/cluster/callback?code=CANARY-code&state=challenge-123", nil)
	req.AddCookie(&http.Cookie{Name: secureCookieName, Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("callback: status=%d called=%v body=%s", rec.Code, called, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "CANARY-code") || strings.Contains(rec.Body.String(), "challenge-123") {
		t.Fatalf("callback page reflected OAuth parameters: %s", rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("callback headers: %v", rec.Header())
	}

	called = false
	req = httptest.NewRequest(http.MethodGet, "https://kubron.example.test/auth/cluster/callback?code=CANARY-code&state=challenge-123", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || called || strings.Contains(rec.Body.String(), "CANARY-code") {
		t.Fatalf("anonymous callback: status=%d called=%v body=%s", rec.Code, called, rec.Body.String())
	}
}

func TestWebOIDCCallbackRejectsMissingOrDuplicateState(t *testing.T) {
	d, err := NewDispatcher(httpTarget{}, []string{"Add"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessions(time.Hour, false)
	token, _ := sessions.Create("user-1", &struct{}{})
	called := false
	h := NewHandler(d, nil, &Guard{Sessions: sessions}, WithWebOIDCCallback(
		func(context.Context, any, string, string) error { called = true; return nil },
	))
	for _, target := range []string{
		"https://kubron.example.test/auth/cluster/callback?code=CANARY-code",
		"https://kubron.example.test/auth/cluster/callback?code=CANARY-code&state=one&state=two",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.AddCookie(&http.Cookie{Name: secureCookieName, Value: token})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || called || strings.Contains(rec.Body.String(), "CANARY-code") {
			t.Fatalf("invalid callback %q: status=%d called=%v body=%s", target, rec.Code, called, rec.Body.String())
		}
	}
}

func TestLoginSetsHardenedCookieAndCSRF(t *testing.T) {
	h, _, _ := newGuarded(t)
	c, csrf := login(t, h, "ann")
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Secure || c.MaxAge <= 0 {
		t.Errorf("cookie: %+v", c)
	}
	if len(c.Value) < 40 || csrf == "" || csrf == c.Value {
		t.Errorf("tokens: cookie=%q csrf=%q", c.Value, csrf)
	}
}

func TestSecureCookieBehindTrustedProxyAndTLS(t *testing.T) {
	d, _ := NewDispatcher(&guardTarget{}, []string{"Login"}, nil)
	h := NewHandler(d, nil, &Guard{Sessions: NewSessions(time.Hour, true), TrustProxy: true})
	rec, _ := post(h, "/api/rpc/Login", `["a","ok"]`, map[string]string{"X-Forwarded-Proto": "https"})
	c := cookieOf(rec)
	if c == nil || !c.Secure || c.Name != secureCookieName {
		t.Errorf("expected a __Host- cookie with Secure: %+v", c)
	}
	// Без доверия к прокси заголовок игнорируется.
	h = NewHandler(d, nil, &Guard{Sessions: NewSessions(time.Hour, true)})
	rec, _ = post(h, "/api/rpc/Login", `["a","ok"]`, map[string]string{"X-Forwarded-Proto": "https"})
	if c := cookieOf(rec); c == nil || c.Secure {
		t.Errorf("X-Forwarded-Proto without trust-proxy must not enable Secure: %+v", c)
	}
}

func TestProtectedMethodNeedsSessionAndCSRF(t *testing.T) {
	h, _, _ := newGuarded(t)
	if rec, rep := call(h, "Add", `[1,2]`, nil, ""); rec.Code != 401 || rep.Error.Code != "unauthenticated" {
		t.Errorf("no session: %d %s", rec.Code, rec.Body.String())
	}
	c, csrf := login(t, h, "ann")
	if rec, rep := call(h, "Add", `[1,2]`, c, ""); rec.Code != 403 || rep.Error.Code != "csrf" {
		t.Errorf("no CSRF: %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := call(h, "Add", `[1,2]`, c, "foreign"); rec.Code != 403 {
		t.Errorf("with a foreign CSRF: %d", rec.Code)
	}
	if rec, rep := call(h, "Add", `[1,2]`, c, csrf); rec.Code != 200 || string(rep.Result) != "3" {
		t.Errorf("with session and CSRF: %d %s", rec.Code, rec.Body.String())
	}
	forged := &http.Cookie{Name: cookieName, Value: "forged-token"}
	if rec, _ := call(h, "Add", `[1,2]`, forged, csrf); rec.Code != 401 {
		t.Errorf("foreign cookie: %d", rec.Code)
	}
}

func TestAuthStatusHidesUserWithoutSession(t *testing.T) {
	h, _, _ := newGuarded(t)
	c, csrf := login(t, h, "ann")
	_, anon := call(h, "AuthStatus", `[]`, nil, "")
	if strings.Contains(string(anon.Result), "ann") {
		t.Errorf("anonymous sees a user: %s", anon.Result)
	}
	_, mine := call(h, "AuthStatus", `[]`, c, csrf)
	if !strings.Contains(string(mine.Result), "ann") {
		t.Errorf("the session owner does not see themselves: %s", mine.Result)
	}
}

func TestExclusiveLoginRevokesPreviousSession(t *testing.T) {
	h, _, ss := newGuarded(t)
	c1, csrf1 := login(t, h, "ann")
	c2, csrf2 := login(t, h, "bob")
	if ss.Len() != 1 {
		t.Fatalf("%d sessions, expected 1", ss.Len())
	}
	if rec, _ := call(h, "Add", `[1,1]`, c1, csrf1); rec.Code != 401 {
		t.Errorf("the old session must be revoked: %d", rec.Code)
	}
	if rec, _ := call(h, "Add", `[1,1]`, c2, csrf2); rec.Code != 200 {
		t.Errorf("new session: %d", rec.Code)
	}
}

func TestFailedLoginKeepsSessionsAndSetsNoCookie(t *testing.T) {
	h, _, ss := newGuarded(t)
	c, csrf := login(t, h, "ann")
	rec, _ := call(h, "Login", `["bob","плохой"]`, nil, "")
	if rec.Code == 200 || cookieOf(rec) != nil {
		t.Errorf("failed login: %d cookie=%v", rec.Code, cookieOf(rec))
	}
	if rec, _ := call(h, "Add", `[1,1]`, c, csrf); rec.Code != 200 || ss.Len() != 1 {
		t.Errorf("ann's session must stay alive: %d", rec.Code)
	}
}

func TestLogoutClosesSession(t *testing.T) {
	h, _, ss := newGuarded(t)
	c, csrf := login(t, h, "ann")
	rec, _ := call(h, "Logout", `[]`, c, csrf)
	if rec.Code != 200 || ss.Len() != 0 {
		t.Fatalf("logout: %d, %d sessions", rec.Code, ss.Len())
	}
	if cc := cookieOf(rec); cc == nil || cc.MaxAge >= 0 {
		t.Errorf("the cookie must be deleted: %+v", cc)
	}
	if rec, _ := call(h, "Add", `[1,1]`, c, csrf); rec.Code != 401 {
		t.Errorf("after logout: %d", rec.Code)
	}
}

func TestCoreSessionLossDropsWebSession(t *testing.T) {
	h, tg, ss := newGuarded(t)
	c, csrf := login(t, h, "ann")
	tg.user = nil // ядро закрыло сессию по простою
	rec, _ := call(h, "Add", `[1,1]`, c, csrf)
	if rec.Code != 401 || ss.Len() != 0 {
		t.Errorf("expected 401 and session removal: %d, %d sessions", rec.Code, ss.Len())
	}
}

func TestSessionExpiresAbsolutely(t *testing.T) {
	ss := NewSessions(time.Minute, false)
	now := time.Now()
	ss.now = func() time.Time { return now }
	tok, _ := ss.Create("u", nil)
	if _, ok := ss.Get(tok); !ok {
		t.Fatal("the session must be alive")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := ss.Get(tok); ok {
		t.Error("the session must expire")
	}
}

func TestSessionsNonExclusiveKeepsMany(t *testing.T) {
	ss := NewSessions(time.Hour, false)
	ss.Create("a", nil)
	ss.Create("b", nil)
	if ss.Len() != 2 {
		t.Errorf("expected 2, have %d", ss.Len())
	}
}

func TestSessionEndpoint(t *testing.T) {
	h, _, _ := newGuarded(t)
	get := func(c *http.Cookie) map[string]any {
		req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return m
	}
	if m := get(nil); m["authenticated"] != false || m["csrfToken"] != nil {
		t.Errorf("anonymous: %v", m)
	}
	c, csrf := login(t, h, "ann")
	if m := get(c); m["authenticated"] != true || m["csrfToken"] != csrf {
		t.Errorf("logged in: %v", m)
	}
}

func TestCrossSiteFetchMetadataRejected(t *testing.T) {
	h, _, _ := newGuarded(t)
	for _, v := range []string{"cross-site", "same-site"} {
		if rec, _ := post(h, "/api/rpc/AuthStatus", `[]`, map[string]string{"Sec-Fetch-Site": v}); rec.Code != 403 {
			t.Errorf("Sec-Fetch-Site=%s: %d", v, rec.Code)
		}
	}
	if rec, _ := post(h, "/api/rpc/AuthStatus", `[]`, map[string]string{"Sec-Fetch-Site": "same-origin"}); rec.Code != 200 {
		t.Errorf("same-origin: %d", rec.Code)
	}
}

func TestReapEndsSessionsWithDeadViewsAndReleasesThem(t *testing.T) {
	ss := NewSessions(time.Hour, false)
	var released []any
	var ended []string
	ss.Release = func(v any) { released = append(released, v) }
	ss.OnEnd = func(id string) { ended = append(ended, id) }

	live, dead := &struct{ n int }{1}, &struct{ n int }{2}
	tokLive, sLive := ss.Create("a", live)
	_, sDead := ss.Create("b", dead)
	_, _ = ss.Create("c", nil) // без вида (общий экземпляр) уборка не трогает

	n := ss.Reap(func(v any) bool { return v == live })
	if n != 1 || len(released) != 1 || released[0] != dead || len(ended) != 1 || ended[0] != sDead.ID {
		t.Fatalf("Reap=%d released=%v ended=%v", n, released, ended)
	}
	if _, ok := ss.Get(tokLive); !ok {
		t.Error("the live session must remain")
	}
	if ss.Len() != 2 {
		t.Errorf("%d sessions left, expected 2 (live and view-less)", ss.Len())
	}
	_ = sLive
}

func TestViewsListsLiveViewsOnly(t *testing.T) {
	ss := NewSessions(time.Hour, false)
	a, b := &struct{ n int }{1}, &struct{ n int }{2}
	_, _ = ss.Create("a", a)
	tokB, _ := ss.Create("b", b)
	_, _ = ss.Create("c", nil) // без вида
	if v := ss.Views(); len(v) != 2 {
		t.Fatalf("got %d views, expected 2", len(v))
	}
	ss.Delete(tokB)
	if v := ss.Views(); len(v) != 1 || v[0] != any(a) {
		t.Fatalf("got %v", v)
	}
}

func TestReapAlsoSweepsExpired(t *testing.T) {
	ss := NewSessions(time.Hour, false)
	now := time.Now()
	ss.now = func() time.Time { return now }
	var released int
	ss.Release = func(any) { released++ }
	ss.Create("a", &struct{}{})
	now = now.Add(2 * time.Hour)
	if n := ss.Reap(func(any) bool { return true }); n != 1 || released != 1 {
		t.Fatalf("Reap=%d released=%d", n, released)
	}
}

// По защищённому каналу принимается только __Host- cookie: обычная kubron_session (её может подменить соседний
// поддомен или открытое HTTP-соединение) игнорируется, в том числе когда есть и настоящая __Host- cookie.
func TestSecureRequestIgnoresPlainSessionCookie(t *testing.T) {
	tg := &guardTarget{}
	d, _ := NewDispatcher(tg, []string{"Login", "AuthStatus", "Add"}, nil)
	g := &Guard{Sessions: NewSessions(time.Hour, true), TrustProxy: true}
	h := NewHandler(d, nil, g)
	xfp := map[string]string{"X-Forwarded-Proto": "https"}

	rec, _ := post(h, "/api/rpc/Login", `["alice","ok"]`, xfp)
	real := cookieOf(rec)
	csrf := rec.Header().Get(csrfHeader)
	if real == nil || real.Name != secureCookieName {
		t.Fatalf("login over HTTPS must set the __Host- cookie: %+v", real)
	}
	withCookies := func(secure bool, csrf string, cs ...*http.Cookie) (*httptest.ResponseRecorder, rpcReply) {
		req := httptest.NewRequest(http.MethodPost, "/api/rpc/Add", strings.NewReader(`[1,2]`))
		req.Header.Set("Content-Type", "application/json")
		if secure {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		if csrf != "" {
			req.Header.Set(csrfHeader, csrf)
		}
		for _, c := range cs {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var rep rpcReply
		_ = json.Unmarshal(w.Body.Bytes(), &rep)
		return w, rep
	}
	plain := &http.Cookie{Name: cookieName, Value: real.Value}

	// Настоящая сессия, но под обычным именем: по HTTPS не принимается
	if w, _ := withCookies(true, csrf, plain); w.Code != http.StatusUnauthorized {
		t.Errorf("a plain cookie over HTTPS must not authenticate: %d", w.Code)
	}
	// Подменная обычная cookie рядом с настоящей __Host-: берётся настоящая, подмена не влияет
	forged := &http.Cookie{Name: cookieName, Value: "forged-token-value"}
	if w, rep := withCookies(true, csrf, forged, real); w.Code != 200 || rep.Error != nil {
		t.Errorf("the real __Host- cookie must win over a forged plain one: %d %s", w.Code, w.Body.String())
	}
	// Обратный порядок cookie даёт тот же результат
	if w, _ := withCookies(true, csrf, real, forged); w.Code != 200 {
		t.Errorf("cookie order must not matter: %d", w.Code)
	}
	// Подмена вместо настоящей по HTTPS — отказ
	if w, _ := withCookies(true, csrf, forged); w.Code != http.StatusUnauthorized {
		t.Errorf("a forged plain cookie alone must not authenticate: %d", w.Code)
	}
	// /api/session тоже не видит обычную cookie по HTTPS
	req := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(plain)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), `"authenticated":true`) {
		t.Errorf("/api/session must ignore the plain cookie over HTTPS: %s", w.Body.String())
	}
	// По HTTP (loopback, без прокси) обычная cookie по-прежнему работает, а __Host- — тоже принимается
	hp := NewHandler(d, nil, &Guard{Sessions: NewSessions(time.Hour, true)})
	rec, _ = post(hp, "/api/rpc/Login", `["bob","ok"]`, nil)
	c, csrf2 := cookieOf(rec), rec.Header().Get(csrfHeader)
	if c == nil || c.Name != cookieName {
		t.Fatalf("plain HTTP issues the plain cookie: %+v", c)
	}
	if w, rep := call(hp, "Add", `[1,2]`, c, csrf2); w.Code != 200 || rep.Error != nil {
		t.Errorf("the plain cookie works over plain HTTP: %d", w.Code)
	}
}

func TestAuthenticateAPIRequestUsesSharedSessionAndCSRFBoundary(t *testing.T) {
	sessions := NewSessions(time.Hour, false)
	token, sess, err := sessions.Open("user-1", nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Sessions: sessions}
	req := httptest.NewRequest(http.MethodPost, "/api/autonomy/kill-switches", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	if _, err := guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, true); !errors.Is(err, ErrInvalidCSRF) {
		t.Fatalf("state-changing request without CSRF = %v, want ErrInvalidCSRF", err)
	}
	req.Header.Set(csrfHeader, sess.CSRF)
	got, err := guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, true)
	if err != nil || got.UserID != "user-1" {
		t.Fatalf("authenticated API session = %+v, %v", got, err)
	}
	got, err = guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, false)
	if err != nil || got.UserID != "user-1" {
		t.Fatalf("read-only API session = %+v, %v", got, err)
	}
}
