// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package sso implements the storage-independent OpenID Connect sign-in core.
package sso

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/idpnet"
	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/crypto/hkdf"
	"golang.org/x/oauth2"
)

const (
	flowLifetime = 10 * time.Minute
	flowKeyInfo  = "kubron/oidc/sign-in-flow/v1"
)

var (
	ErrDisabled        = errors.New("OIDC sign-in is disabled")
	ErrInvalidConfig   = errors.New("OIDC configuration is invalid")
	ErrStateMismatch   = errors.New("OIDC state does not match")
	ErrIssuerMismatch  = errors.New("OIDC issuer does not match")
	ErrIDToken         = errors.New("OIDC ID token is invalid")
	ErrNoUsername      = errors.New("OIDC identity has no valid username")
	ErrFlowExpired     = errors.New("OIDC sign-in flow has expired")
	ErrFlowInvalid     = errors.New("OIDC sign-in flow is invalid")
	ErrProvider        = errors.New("OIDC provider is unavailable")
	ErrAuthorization   = errors.New("OIDC authorization was rejected")
	ErrMissingCode     = errors.New("OIDC authorization code is missing")
	ErrInvalidRedirect = errors.New("OIDC redirect URL is invalid")
	ErrAccessToken     = errors.New("OIDC API access token is invalid")
)

// ConfigError describes which setting is invalid. It unwraps to ErrInvalidConfig so callers can use errors.Is.
type ConfigError struct{ Problem string }

func (e *ConfigError) Error() string { return ErrInvalidConfig.Error() + ": " + e.Problem }
func (e *ConfigError) Unwrap() error { return ErrInvalidConfig }

func invalidConfig(problem string) error { return &ConfigError{Problem: problem} }

type Config struct {
	Issuer            string
	ClientID          string
	ClientSecret      string
	Scopes            []string
	UsernameClaim     string
	GroupsClaim       string
	AdminGroups       []string
	OperatorGroups    []string
	DefaultRole       string
	AutoCreate        bool
	LinkExisting      bool
	DisableLocalLogin bool
	ButtonLabel       string
	CAFile            string
	APIAudience       string
	APITokenMode      string
	APIClientIDs      []string
	APIScopes         []string
	Desktop           bool
}

func LoadConfig(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	linkExisting, err := parseEnvBool(getenv("KUBRON_OIDC_LINK_EXISTING"))
	if err != nil {
		return Config{}, invalidConfig("KUBRON_OIDC_LINK_EXISTING must be a boolean")
	}
	disableLocalLogin, err := parseEnvBool(getenv("KUBRON_OIDC_DISABLE_LOCAL_LOGIN"))
	if err != nil {
		return Config{}, invalidConfig("KUBRON_OIDC_DISABLE_LOCAL_LOGIN must be a boolean")
	}
	cfg := Config{
		Issuer:            strings.TrimSpace(getenv("KUBRON_OIDC_ISSUER")),
		ClientID:          strings.TrimSpace(getenv("KUBRON_OIDC_CLIENT_ID")),
		ClientSecret:      getenv("KUBRON_OIDC_CLIENT_SECRET"),
		Scopes:            strings.Fields(getenv("KUBRON_OIDC_SCOPES")),
		UsernameClaim:     strings.TrimSpace(getenv("KUBRON_OIDC_USERNAME_CLAIM")),
		GroupsClaim:       strings.TrimSpace(getenv("KUBRON_OIDC_GROUPS_CLAIM")),
		AdminGroups:       splitList(getenv("KUBRON_OIDC_ADMIN_GROUPS")),
		OperatorGroups:    splitList(getenv("KUBRON_OIDC_OPERATOR_GROUPS")),
		DefaultRole:       strings.TrimSpace(getenv("KUBRON_OIDC_DEFAULT_ROLE")),
		AutoCreate:        true,
		LinkExisting:      linkExisting,
		DisableLocalLogin: disableLocalLogin,
		ButtonLabel:       strings.TrimSpace(getenv("KUBRON_OIDC_BUTTON_LABEL")),
		CAFile:            strings.TrimSpace(getenv("KUBRON_OIDC_CA_FILE")),
		APIAudience:       strings.TrimSpace(getenv("KUBRON_OIDC_API_AUDIENCE")),
		APITokenMode:      strings.TrimSpace(getenv("KUBRON_OIDC_API_TOKEN_MODE")),
		APIClientIDs:      splitList(getenv("KUBRON_OIDC_API_CLIENT_IDS")),
		APIScopes:         strings.Fields(getenv("KUBRON_OIDC_API_SCOPES")),
		// Desktop is deliberately never taken from the environment: it relaxes the transport and SSRF
		// policy, so only the native application sets it explicitly (see app.desktopSSOProvider).
	}
	if raw := strings.TrimSpace(getenv("KUBRON_OIDC_AUTO_CREATE")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, invalidConfig("KUBRON_OIDC_AUTO_CREATE must be a boolean")
		}
		cfg.AutoCreate = v
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "preferred_username"
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.DefaultRole == "" {
		cfg.DefaultRole = "user"
	}
	if err := validateAPIAccessConfig(cfg); err != nil {
		return Config{}, err
	}
	if cfg.Issuer == "" {
		if cfg.ClientID != "" || cfg.ClientSecret != "" || cfg.APIAudience != "" || len(cfg.APIClientIDs) != 0 || len(cfg.APIScopes) != 0 {
			return Config{}, invalidConfig("KUBRON_OIDC_ISSUER is required when OIDC client or API access-token settings are set")
		}
		return cfg, nil
	}
	if cfg.ClientID == "" {
		return Config{}, invalidConfig("KUBRON_OIDC_CLIENT_ID is required when KUBRON_OIDC_ISSUER is set")
	}
	if err := validateIssuer(cfg.Issuer, cfg.Desktop); err != nil {
		return Config{}, invalidConfig("KUBRON_OIDC_ISSUER must be an https URL without credentials, query or fragment")
	}
	if !validRole(cfg.DefaultRole) {
		return Config{}, invalidConfig("KUBRON_OIDC_DEFAULT_ROLE must be admin, operator or user")
	}
	return cfg, nil
}

func validateAPIAccessConfig(cfg Config) error {
	enabled := cfg.APIAudience != "" || cfg.APITokenMode != "" || len(cfg.APIClientIDs) != 0 || len(cfg.APIScopes) != 0
	if !enabled {
		return nil
	}
	if cfg.APIAudience == "" || !validConfigAtom(cfg.APIAudience, 256) || cfg.APITokenMode != "jwt" ||
		len(cfg.APIClientIDs) == 0 || len(cfg.APIClientIDs) > 16 ||
		len(cfg.APIScopes) == 0 || len(cfg.APIScopes) > 32 {
		return invalidConfig("KUBRON_OIDC_API_AUDIENCE, KUBRON_OIDC_API_TOKEN_MODE=jwt, KUBRON_OIDC_API_CLIENT_IDS and KUBRON_OIDC_API_SCOPES must be configured together")
	}
	seen := map[string]bool{}
	for _, id := range cfg.APIClientIDs {
		if !validConfigAtom(id, 256) || seen[id] {
			return invalidConfig("KUBRON_OIDC_API_CLIENT_IDS must contain unique non-empty client IDs")
		}
		seen[id] = true
	}
	seen = map[string]bool{}
	for _, scope := range cfg.APIScopes {
		if !validConfigAtom(scope, 128) || seen[scope] {
			return invalidConfig("KUBRON_OIDC_API_SCOPES must contain unique non-empty scope names")
		}
		seen[scope] = true
	}
	return nil
}

func validConfigAtom(value string, max int) bool {
	if value == "" || len(value) > max || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validRole(role string) bool { return role == "admin" || role == "operator" || role == "user" }

func validateIssuer(raw string, desktop bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return ErrInvalidConfig
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if !desktop || !strings.EqualFold(u.Scheme, "http") {
		return ErrInvalidConfig
	}
	host := strings.Trim(u.Hostname(), "[]")
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return ErrInvalidConfig
	}
	return nil
}

func splitList(raw string) []string {
	var out []string
	for _, v := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseEnvBool(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	return strconv.ParseBool(raw)
}

type Identity struct {
	Issuer        string
	Subject       string
	Username      string
	Email         string
	EmailVerified bool
	Name          string
	// Groups is nil when the identity provider sent no groups claim at all, and non-nil (possibly empty)
	// when the claim was present. Role mapping relies on this: an absent claim must not revoke a role.
	Groups []string
}

type FlowState struct {
	State       string    `json:"s"`
	Nonce       string    `json:"n"`
	Verifier    string    `json:"v"`
	RedirectURL string    `json:"r"`
	ReturnTo    string    `json:"return_to,omitempty"`
	CreatedAt   time.Time `json:"t"`
}

type flowPayload struct {
	Version int       `json:"v"`
	Flow    FlowState `json:"f"`
}

var processKeyOnce sync.Once
var processKey []byte
var processKeyErr error

// DeriveFlowKey derives the shared OIDC flow-cookie key from the server master secret.
// HKDF provides domain separation from other uses of the same master secret.
func DeriveFlowKey(key []byte) ([]byte, error) {
	if len(key) == 0 {
		return nil, ErrFlowInvalid
	}
	return flowEncryptionKey(key)
}

func flowEncryptionKey(key []byte) ([]byte, error) {
	if len(key) == 0 {
		processKeyOnce.Do(func() {
			processKey = make([]byte, 32)
			_, processKeyErr = rand.Read(processKey)
		})
		if processKeyErr != nil {
			return nil, ErrFlowInvalid
		}
		key = processKey
	}
	r := hkdf.New(sha256.New, key, []byte("kubron-oidc-flow-key"), []byte(flowKeyInfo))
	out := make([]byte, 32)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, ErrFlowInvalid
	}
	return out, nil
}

func (f FlowState) Seal(key []byte) (string, error) {
	if f.State == "" || f.Nonce == "" || f.Verifier == "" || f.RedirectURL == "" || f.CreatedAt.IsZero() {
		return "", ErrFlowInvalid
	}
	k, err := flowEncryptionKey(key)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return "", ErrFlowInvalid
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", ErrFlowInvalid
	}
	plain, err := json.Marshal(flowPayload{Version: 1, Flow: f})
	if err != nil {
		return "", ErrFlowInvalid
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", ErrFlowInvalid
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(flowKeyInfo))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func Open(key []byte, value string) (FlowState, error) {
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return FlowState{}, ErrFlowInvalid
	}
	k, err := flowEncryptionKey(key)
	if err != nil {
		return FlowState{}, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return FlowState{}, ErrFlowInvalid
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return FlowState{}, ErrFlowInvalid
	}
	if len(raw) < aead.NonceSize()+aead.Overhead() {
		return FlowState{}, ErrFlowInvalid
	}
	nonce, ciphertext := raw[:aead.NonceSize()], raw[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, ciphertext, []byte(flowKeyInfo))
	if err != nil {
		return FlowState{}, ErrFlowInvalid
	}
	var payload flowPayload
	if json.Unmarshal(plain, &payload) != nil || payload.Version != 1 {
		return FlowState{}, ErrFlowInvalid
	}
	f := payload.Flow
	if f.State == "" || f.Nonce == "" || f.Verifier == "" || f.RedirectURL == "" || f.CreatedAt.IsZero() {
		return FlowState{}, ErrFlowInvalid
	}
	age := time.Since(f.CreatedAt)
	if age < -time.Minute || age > flowLifetime {
		return FlowState{}, ErrFlowExpired
	}
	return f, nil
}

type Provider struct {
	cfg        Config
	httpClient *http.Client
	mu         sync.Mutex
	discovered *gooidc.Provider
}

func NewProvider(cfg Config) (*Provider, error) {
	if cfg.Issuer == "" {
		return nil, ErrDisabled
	}
	if err := validateIssuer(cfg.Issuer, cfg.Desktop); err != nil || cfg.ClientID == "" ||
		!validRole(defaultRole(cfg.DefaultRole)) || validateAPIAccessConfig(cfg) != nil {
		return nil, ErrInvalidConfig
	}
	var ca []byte
	if cfg.CAFile != "" {
		b, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, invalidConfig("KUBRON_OIDC_CA_FILE cannot be read")
		}
		ca = b
	}
	hc, err := idpnet.NewClient(idpnet.Options{Desktop: cfg.Desktop, CAData: ca})
	if err != nil {
		return nil, ErrInvalidConfig
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"openid", "profile", "email"}
	}
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "preferred_username"
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.DefaultRole == "" {
		cfg.DefaultRole = "user"
	}
	return &Provider{cfg: cfg, httpClient: hc}, nil
}

func defaultRole(role string) string {
	if role == "" {
		return "user"
	}
	return role
}

func (p *Provider) provider(ctx context.Context) (*gooidc.Provider, error) {
	p.mu.Lock()
	cached := p.discovered
	p.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Discovery runs without the lock: a slow identity provider must not queue every sign-in behind
	// one request. Concurrent cold-start callers may each discover once; every call is bounded by its
	// own context, and the first successful result is kept.
	providerCtx := gooidc.ClientContext(ctx, p.httpClient)
	provider, err := gooidc.NewProvider(providerCtx, p.cfg.Issuer)
	if err != nil {
		return nil, ErrProvider
	}
	endpoint := provider.Endpoint()
	if !validEndpoint(endpoint.AuthURL, p.cfg.Desktop) || !validEndpoint(endpoint.TokenURL, p.cfg.Desktop) {
		return nil, ErrProvider
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discovered == nil {
		p.discovered = provider
	}
	return p.discovered, nil
}

func validEndpoint(raw string, desktop bool) bool {
	u, err := url.Parse(raw)
	return err == nil && validRedirect(u, desktop)
}

func validRedirect(u *url.URL, desktop bool) bool {
	if u == nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if !desktop || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.Trim(u.Hostname(), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func randomToken(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", ErrFlowInvalid
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (p *Provider) Begin(redirectURL string) (string, FlowState, error) {
	return p.BeginContext(context.Background(), redirectURL)
}

// BeginContext starts an authorization flow and lets the caller cancel discovery with its operation context.
func (p *Provider) BeginContext(ctx context.Context, redirectURL string) (string, FlowState, error) {
	if p == nil || p.cfg.Issuer == "" {
		return "", FlowState{}, ErrDisabled
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentCtx := ctx
	discoveryCtx, cancel := context.WithTimeout(parentCtx, idpnet.DefaultTimeout)
	defer cancel()
	redirect, err := url.Parse(redirectURL)
	if err != nil || !validRedirect(redirect, p.cfg.Desktop) {
		return "", FlowState{}, ErrInvalidRedirect
	}
	provider, err := p.provider(discoveryCtx)
	if err != nil {
		if parentCtx.Err() != nil {
			return "", FlowState{}, parentCtx.Err()
		}
		return "", FlowState{}, err
	}
	if err := parentCtx.Err(); err != nil {
		return "", FlowState{}, err
	}
	state, err := randomToken(32)
	if err != nil {
		return "", FlowState{}, err
	}
	nonce, err := randomToken(32)
	if err != nil {
		return "", FlowState{}, err
	}
	verifier := oauth2.GenerateVerifier()
	flow := FlowState{State: state, Nonce: nonce, Verifier: verifier, RedirectURL: redirectURL, CreatedAt: time.Now().UTC()}
	oauth := oauth2.Config{ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: redirectURL, Scopes: p.cfg.Scopes}
	authURL := oauth.AuthCodeURL(state, gooidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	return authURL, flow, nil
}

func (p *Provider) Complete(ctx context.Context, flow FlowState, query url.Values) (Identity, error) {
	if p == nil || p.cfg.Issuer == "" {
		return Identity{}, ErrDisabled
	}
	if flow.State == "" || flow.Nonce == "" || flow.Verifier == "" || flow.RedirectURL == "" ||
		subtle.ConstantTimeCompare([]byte(flow.State), []byte(query.Get("state"))) != 1 {
		return Identity{}, ErrStateMismatch
	}
	age := time.Since(flow.CreatedAt)
	if flow.CreatedAt.IsZero() || age < -time.Minute || age > flowLifetime {
		return Identity{}, ErrFlowExpired
	}
	if responseIssuer := query.Get("iss"); responseIssuer != "" && responseIssuer != p.cfg.Issuer {
		return Identity{}, ErrIssuerMismatch
	}
	if query.Get("error") != "" {
		return Identity{}, ErrAuthorization
	}
	code := query.Get("code")
	if code == "" {
		return Identity{}, ErrMissingCode
	}
	if ctx == nil {
		ctx = context.Background()
	}
	provider, err := p.provider(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return Identity{}, ctx.Err()
		}
		return Identity{}, err
	}
	ctx = gooidc.ClientContext(ctx, p.httpClient)
	oauth := oauth2.Config{ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: flow.RedirectURL, Scopes: p.cfg.Scopes}
	token, err := oauth.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		if ctx.Err() != nil {
			return Identity{}, ctx.Err()
		}
		return Identity{}, ErrAuthorization
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return Identity{}, ErrIDToken
	}
	idToken, err := provider.Verifier(&gooidc.Config{ClientID: p.cfg.ClientID}).Verify(ctx, rawIDToken)
	if err != nil {
		if ctx.Err() != nil {
			return Identity{}, ctx.Err()
		}
		return Identity{}, ErrIDToken
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		return Identity{}, ErrIDToken
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, ErrIDToken
	}
	identity := Identity{Issuer: idToken.Issuer, Subject: idToken.Subject}
	if identity.Issuer == "" || identity.Subject == "" {
		return Identity{}, ErrIDToken
	}
	identity.Email = claimString(claims, "email")
	// Providers such as Entra ID do not send email_verified at all, so an absent claim is accepted;
	// an explicit false means the address is unconfirmed and must not name an account. When existing
	// local accounts may be linked by name, the name must come from the username claim itself: an
	// email local part is not an identifier the provider vouches for.
	emailUsable := !p.cfg.LinkExisting
	if raw, present := claims["email_verified"]; present {
		identity.EmailVerified = claimBool(raw)
		emailUsable = emailUsable && identity.EmailVerified
	}
	candidate := claimString(claims, p.cfg.UsernameClaim)
	fallbackEmail := ""
	if emailUsable {
		fallbackEmail = identity.Email
	}
	identity.Username = normalizeUsername(candidate, fallbackEmail)
	if identity.Username == "" {
		return Identity{}, ErrNoUsername
	}
	identity.Name = claimString(claims, "name")
	identity.Groups = claimStrings(claims[p.cfg.GroupsClaim])
	return identity, nil
}

func normalizeUsername(candidate, email string) string {
	candidate = strings.TrimSpace(candidate)
	if auth.ValidateUsername(candidate) == nil {
		return candidate
	}
	email = strings.TrimSpace(email)
	if local, _, ok := strings.Cut(email, "@"); ok && auth.ValidateUsername(local) == nil {
		return local
	}
	return ""
}

func claimString(claims map[string]any, key string) string {
	v, _ := claims[key].(string)
	return strings.TrimSpace(v)
}

func claimStrings(v any) []string {
	switch values := v.(type) {
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case []string:
		return append([]string{}, values...)
	case string:
		// Some providers send a single group as a plain string.
		out := splitList(values)
		if out == nil {
			out = []string{}
		}
		return out
	default:
		return nil
	}
}

func claimBool(v any) bool {
	switch value := v.(type) {
	case bool:
		return value
	case string:
		// Amazon Cognito and a few others serialize booleans as strings.
		return strings.EqualFold(strings.TrimSpace(value), "true")
	default:
		return false
	}
}

// RoleFor maps IdP groups to a Kubron role. The second result reports whether the identity provider is
// authoritative for the role on this sign-in: that holds whenever group mapping is configured and the
// groups claim was present, so a user removed from a privileged group is demoted to the default role.
// With no mapping configured, or with the claim absent (nil groups), the existing role is left alone.
// AccessTokenIdentity is the verified, non-authoritative identity envelope of an API access token.
// User roles and tenant membership are deliberately resolved separately from server-owned records.
type AccessTokenIdentity struct {
	Issuer    string
	Subject   string
	ClientID  string
	Scopes    []string
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// VerifyAccessToken validates an RFC 9068 JWT access token against the configured API audience,
// issuer JWKS, allowed native client IDs and required scopes. ID tokens and opaque tokens are rejected.
func (p *Provider) VerifyAccessToken(ctx context.Context, raw string) (AccessTokenIdentity, error) {
	if p == nil || p.cfg.Issuer == "" || p.cfg.APIAudience == "" || p.cfg.APITokenMode != "jwt" ||
		len(p.cfg.APIClientIDs) == 0 || len(p.cfg.APIScopes) == 0 || !validAccessTokenType(raw) {
		return AccessTokenIdentity{}, ErrAccessToken
	}
	if ctx == nil {
		ctx = context.Background()
	}
	provider, err := p.provider(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return AccessTokenIdentity{}, ctx.Err()
		}
		return AccessTokenIdentity{}, ErrProvider
	}
	verifyCtx := gooidc.ClientContext(ctx, p.httpClient)
	token, err := provider.Verifier(&gooidc.Config{SkipClientIDCheck: true}).Verify(verifyCtx, raw)
	if err != nil {
		if ctx.Err() != nil {
			return AccessTokenIdentity{}, ctx.Err()
		}
		// go-oidc wraps remote JWKS fetch/decode failures in its signature error.
		// Keep provider outages distinct from an invalid client token so callers return 503.
		message := strings.ToLower(err.Error())
		if strings.Contains(message, "fetching keys") || strings.Contains(message, "get keys failed") ||
			strings.Contains(message, "failed to decode keys") {
			return AccessTokenIdentity{}, ErrProvider
		}
		return AccessTokenIdentity{}, ErrAccessToken
	}
	var claims struct {
		ClientID  string   `json:"client_id"`
		JTI       string   `json:"jti"`
		Scope     string   `json:"scope"`
		SCP       []string `json:"scp"`
		NotBefore int64    `json:"nbf"`
	}
	if token.Claims(&claims) != nil || len(token.Audience) != 1 || token.Audience[0] != p.cfg.APIAudience ||
		!contains(p.cfg.APIClientIDs, claims.ClientID) || !validConfigAtom(token.Subject, 256) ||
		!validConfigAtom(claims.JTI, 256) || token.Issuer != p.cfg.Issuer {
		return AccessTokenIdentity{}, ErrAccessToken
	}
	now := time.Now().UTC()
	if token.IssuedAt.IsZero() || !token.Expiry.After(now) ||
		token.IssuedAt.After(now.Add(30*time.Second)) || token.Expiry.Before(token.IssuedAt) ||
		token.Expiry.Sub(token.IssuedAt) > 5*time.Minute ||
		(claims.NotBefore != 0 && time.Unix(claims.NotBefore, 0).After(now.Add(30*time.Second))) {
		return AccessTokenIdentity{}, ErrAccessToken
	}
	scopes := map[string]bool{}
	for _, scope := range strings.Fields(claims.Scope) {
		scopes[scope] = true
	}
	for _, scope := range claims.SCP {
		scopes[scope] = true
	}
	for _, required := range p.cfg.APIScopes {
		if !scopes[required] {
			return AccessTokenIdentity{}, ErrAccessToken
		}
	}
	outScopes := make([]string, 0, len(scopes))
	for scope := range scopes {
		outScopes = append(outScopes, scope)
	}
	sort.Strings(outScopes)
	return AccessTokenIdentity{
		Issuer: token.Issuer, Subject: token.Subject, ClientID: claims.ClientID,
		Scopes: outScopes, IssuedAt: token.IssuedAt, ExpiresAt: token.Expiry,
	}, nil
}

func validAccessTokenType(raw string) bool {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || len(raw) > 16<<10 {
		return false
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var parsed struct {
		Type string `json:"typ"`
	}
	return json.Unmarshal(header, &parsed) == nil && strings.EqualFold(parsed.Type, "at+jwt")
}

func (p *Provider) RoleFor(groups []string) (string, bool) {
	if p == nil {
		return "user", false
	}
	fallback := defaultRole(p.cfg.DefaultRole)
	if len(p.cfg.AdminGroups) == 0 && len(p.cfg.OperatorGroups) == 0 {
		return fallback, false
	}
	if groups == nil {
		return fallback, false
	}
	for _, group := range groups {
		if contains(p.cfg.AdminGroups, group) {
			return "admin", true
		}
	}
	for _, group := range groups {
		if contains(p.cfg.OperatorGroups, group) {
			return "operator", true
		}
	}
	return fallback, true
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
