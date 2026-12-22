// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	requestTimeout = 20 * time.Second
	signInTimeout  = 5 * time.Minute
	expirySkew     = 30 * time.Second
	defaultExpiry  = 5 * time.Minute // провайдер не сообщил срок: считаем коротким
)

// newHTTPClient — единственный сетевой клиент пакета: системная проверка TLS, без proxy из окружения
// и без редиректов (ни Authorization, ни refresh token не уходят на другой адрес). roots задают только тесты.
func newHTTPClient(roots *x509.CertPool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	return &http.Client{
		Transport:     tr,
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// token — результат входа или обновления. refresh может быть пустым.
type token struct {
	access  string
	refresh string
	expiry  time.Time
}

type provider struct {
	oauth      oauth2.Config
	issuer     string
	revocation string
}

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func discover(ctx context.Context, hc *http.Client, c Connection) (provider, error) {
	p, err := gooidc.NewProvider(gooidc.ClientContext(ctx, hc), c.Issuer)
	if err != nil {
		return provider{}, errUnavailable
	}
	var extra struct {
		Revocation string   `json:"revocation_endpoint"`
		PKCE       []string `json:"code_challenge_methods_supported"`
	}
	endpoint := p.Endpoint()
	if p.Claims(&extra) != nil || !httpsURL(endpoint.AuthURL) || !httpsURL(endpoint.TokenURL) ||
		(len(extra.PKCE) == 0 || !slices.Contains(extra.PKCE, "S256")) {
		return provider{}, ErrSignInFailed
	}
	if !httpsURL(extra.Revocation) {
		extra.Revocation = ""
	}
	endpoint.AuthStyle = oauth2.AuthStyleInParams // публичный клиент без секрета
	return provider{
		oauth:      oauth2.Config{ClientID: c.ClientID, Endpoint: endpoint, Scopes: c.Scopes},
		issuer:     c.Issuer,
		revocation: extra.Revocation,
	}, nil
}

// checkAccessToken — защита в глубину для JWT: чужие issuer и audience отклоняются до отправки.
// Непрозрачный токен проверяет только сервер; он остаётся единственным authority.
func checkAccessToken(c Connection, t *oauth2.Token) (token, error) {
	id, _ := t.Extra("id_token").(string)
	if t.AccessToken == "" || t.AccessToken == id || !strings.EqualFold(t.Type(), "Bearer") {
		return token{}, ErrSignInFailed
	}
	if parts := strings.Split(t.AccessToken, "."); len(parts) == 3 {
		// A three-part token is treated as a JWT. Malformed JWTs must not fall
		// through as opaque tokens: that would bypass the local issuer/audience
		// defense-in-depth checks.
		if parts[0] == "" || parts[2] == "" {
			return token{}, ErrSignInFailed
		}
		header, err := base64.RawURLEncoding.DecodeString(parts[0])
		var metadata struct {
			Algorithm string `json:"alg"`
		}
		if err != nil || json.Unmarshal(header, &metadata) != nil || metadata.Algorithm == "" || strings.EqualFold(metadata.Algorithm, "none") {
			return token{}, ErrSignInFailed
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return token{}, ErrSignInFailed
		}
		var claims struct {
			Issuer   string `json:"iss"`
			Audience any    `json:"aud"`
		}
		if err := json.Unmarshal(payload, &claims); err != nil {
			return token{}, ErrSignInFailed
		}
		audiences, _ := claims.Audience.([]any)
		if s, ok := claims.Audience.(string); ok {
			audiences = []any{s}
		}
		if claims.Issuer != c.Issuer || !slices.Contains(audiences, any(c.Audience)) {
			return token{}, ErrSignInFailed
		}
	}
	expiry := t.Expiry
	if expiry.IsZero() {
		expiry = time.Now().Add(defaultExpiry)
	}
	return token{access: t.AccessToken, refresh: t.RefreshToken, expiry: expiry}, nil
}

// signIn проводит Authorization Code + PKCE S256 через системный браузер и loopback callback.
func (b *Bridge) signIn(ctx context.Context, c Connection) (token, error) {
	p, err := discover(ctx, b.http, c)
	if err != nil {
		return token{}, err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return token{}, ErrSignInFailed
	}
	defer listener.Close()

	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return token{}, ErrSignInFailed
	}
	state := base64.RawURLEncoding.EncodeToString(random)
	verifier := oauth2.GenerateVerifier()
	p.oauth.RedirectURL = "http://" + listener.Addr().String() + "/callback"
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier)}
	if c.AudienceParameter != AudienceViaScope {
		options = append(options, oauth2.SetAuthURLParam(c.AudienceParameter, c.Audience))
	}

	callback := make(chan url.Values, 1)
	server := &http.Server{Handler: b.opts.CallbackHandler(state, callback), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()

	b.opts.OpenURL(p.oauth.AuthCodeURL(state, options...))
	var query url.Values
	select {
	case query = <-callback:
	case <-ctx.Done():
		return token{}, ErrSignInFailed
	}
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1 || query.Get("code") == "" ||
		(query.Get("iss") != "" && query.Get("iss") != c.Issuer) {
		return token{}, ErrSignInFailed
	}
	exchange := []oauth2.AuthCodeOption{oauth2.VerifierOption(verifier)}
	if c.AudienceParameter == AudienceViaResource {
		exchange = append(exchange, oauth2.SetAuthURLParam(c.AudienceParameter, c.Audience))
	}
	t, err := p.oauth.Exchange(context.WithValue(ctx, oauth2.HTTPClient, b.http), query.Get("code"), exchange...)
	if err != nil {
		return token{}, ErrSignInFailed
	}
	return checkAccessToken(c, t)
}

// refresh выполняет стандартный refresh grant. errUnavailable означает, что запрос точно не отправлен и
// credential можно сохранить; любой другой сбой требует повторного входа (rotation могла произойти).
func refresh(ctx context.Context, hc *http.Client, c Connection, secret string) (token, error) {
	p, err := discover(ctx, hc, c)
	if err != nil {
		return token{}, errUnavailable
	}
	t, err := p.oauth.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, hc), &oauth2.Token{RefreshToken: secret}).Token()
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return token{}, errUnavailable
		}
		return token{}, errReauth
	}
	out, err := checkAccessToken(c, t)
	if err != nil {
		return token{}, errReauth
	}
	return out, nil
}

// revoke отзывает refresh credential, если провайдер это поддерживает; локальное удаление от него не зависит.
func revoke(ctx context.Context, hc *http.Client, c Connection, secret string) {
	p, err := discover(ctx, hc, c)
	if err != nil || p.revocation == "" {
		return
	}
	form := url.Values{"token": {secret}, "token_type_hint": {"refresh_token"}, "client_id": {c.ClientID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.revocation, strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := hc.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}
