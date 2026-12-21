// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/sso"
)

const (
	desktopSSOTimeout = 5 * time.Minute
	desktopSSOFile    = "oidc.json"
	desktopSSOMaxFile = 64 << 10
)

var (
	// ErrDesktopSSODisabled indicates that no native OIDC provider is configured.
	ErrDesktopSSODisabled = errors.New("desktop OIDC sign-in is not configured")
	// ErrDesktopSSOTimeout indicates that the native browser flow exceeded its deadline.
	ErrDesktopSSOTimeout = errors.New("desktop OIDC sign-in timed out")
	// ErrDesktopSSOInProgress prevents overlapping native browser flows.
	ErrDesktopSSOInProgress = errors.New("a desktop OIDC sign-in is already in progress")
	// ErrDesktopSSOCallback indicates that the loopback callback was invalid or replayed.
	ErrDesktopSSOCallback = errors.New("desktop OIDC callback is invalid")
)

// DesktopSSOSettings contains the public OIDC client configuration for the native application.
type DesktopSSOSettings struct {
	Issuer         string   `json:"issuer"`
	ClientID       string   `json:"clientId"`
	UsernameClaim  string   `json:"usernameClaim"`
	GroupsClaim    string   `json:"groupsClaim"`
	AdminGroups    []string `json:"adminGroups,omitempty"`
	OperatorGroups []string `json:"operatorGroups,omitempty"`
	DefaultRole    string   `json:"defaultRole"`
	ButtonLabel    string   `json:"buttonLabel,omitempty"`
}

type desktopSSOState struct {
	mu       sync.Mutex
	settings DesktopSSOSettings
	provider *sso.Provider
	cancel   context.CancelFunc
	runID    uint64
}

func defaultDesktopSSOSettings() DesktopSSOSettings {
	return DesktopSSOSettings{
		UsernameClaim: "preferred_username",
		GroupsClaim:   "groups",
		DefaultRole:   "user",
	}
}

func (settings DesktopSSOSettings) normalized() (DesktopSSOSettings, error) {
	settings.Issuer = strings.TrimSpace(settings.Issuer)
	settings.ClientID = strings.TrimSpace(settings.ClientID)
	settings.UsernameClaim = strings.TrimSpace(settings.UsernameClaim)
	settings.GroupsClaim = strings.TrimSpace(settings.GroupsClaim)
	settings.DefaultRole = strings.TrimSpace(settings.DefaultRole)
	settings.ButtonLabel = strings.TrimSpace(settings.ButtonLabel)
	if settings.UsernameClaim == "" {
		settings.UsernameClaim = "preferred_username"
	}
	if settings.GroupsClaim == "" {
		settings.GroupsClaim = "groups"
	}
	if settings.DefaultRole == "" {
		settings.DefaultRole = "user"
	}
	if len(settings.Issuer) > 2048 || len(settings.ClientID) > 256 || len(settings.ButtonLabel) > 80 ||
		len(settings.UsernameClaim) > 128 || len(settings.GroupsClaim) > 128 ||
		containsDesktopSSOControl(settings.Issuer+settings.ClientID+settings.ButtonLabel) ||
		strings.IndexFunc(settings.ClientID, unicode.IsSpace) >= 0 ||
		containsDesktopSSOControl(settings.UsernameClaim+settings.GroupsClaim) ||
		strings.IndexFunc(settings.UsernameClaim+settings.GroupsClaim, unicode.IsSpace) >= 0 ||
		!validDesktopSSORole(settings.DefaultRole) {
		return DesktopSSOSettings{}, sso.ErrInvalidConfig
	}
	var err error
	settings.AdminGroups, err = normalizeDesktopSSOGroups(settings.AdminGroups)
	if err != nil {
		return DesktopSSOSettings{}, err
	}
	settings.OperatorGroups, err = normalizeDesktopSSOGroups(settings.OperatorGroups)
	if err != nil {
		return DesktopSSOSettings{}, err
	}
	if settings.Issuer == "" {
		if settings.ClientID != "" {
			return DesktopSSOSettings{}, sso.ErrInvalidConfig
		}
		return settings, nil
	}
	if settings.ClientID == "" {
		return DesktopSSOSettings{}, sso.ErrInvalidConfig
	}
	return settings, nil
}

func normalizeDesktopSSOGroups(groups []string) ([]string, error) {
	if len(groups) > 96 {
		return nil, sso.ErrInvalidConfig
	}
	seen := make(map[string]struct{}, len(groups))
	out := make([]string, 0, len(groups))
	for _, group := range groups {
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		if len(group) > 96 || containsDesktopSSOControl(group) {
			return nil, sso.ErrInvalidConfig
		}
		if _, ok := seen[group]; ok {
			continue
		}
		seen[group] = struct{}{}
		out = append(out, group)
	}
	return out, nil
}

func containsDesktopSSOControl(value string) bool {
	return strings.IndexFunc(value, unicode.IsControl) >= 0
}

func validDesktopSSORole(role string) bool {
	return role == "admin" || role == "operator" || role == "user"
}

func desktopSSOProvider(settings DesktopSSOSettings) (*sso.Provider, error) {
	if settings.Issuer == "" {
		return nil, nil
	}
	return sso.NewProvider(sso.Config{
		Issuer:         settings.Issuer,
		ClientID:       settings.ClientID,
		Scopes:         []string{"openid", "profile", "email"},
		UsernameClaim:  settings.UsernameClaim,
		GroupsClaim:    settings.GroupsClaim,
		AdminGroups:    settings.AdminGroups,
		OperatorGroups: settings.OperatorGroups,
		DefaultRole:    settings.DefaultRole,
		AutoCreate:     true,
		Desktop:        true,
	})
}

// InitDesktopSSO loads the public OIDC client settings before the Wails app starts.
// Desktop SSO deliberately has no client secret and never reads server environment variables.
func InitDesktopSSO(a *App) error {
	if a == nil {
		return errors.New("application is nil")
	}
	settings, err := loadDesktopSSOSettings(k8s.GetKubronDir())
	if err != nil {
		return err
	}
	provider, err := desktopSSOProvider(settings)
	if err != nil {
		return err
	}
	if a.desktopSSO == nil {
		a.desktopSSO = &desktopSSOState{}
	}
	a.desktopSSO.mu.Lock()
	a.desktopSSO.settings = settings
	a.desktopSSO.provider = provider
	a.desktopSSO.mu.Unlock()
	return nil
}

func loadDesktopSSOSettings(dir string) (DesktopSSOSettings, error) {
	settings := defaultDesktopSSOSettings()
	data, err := os.ReadFile(filepath.Join(dir, desktopSSOFile))
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return DesktopSSOSettings{}, fmt.Errorf("read desktop OIDC settings: %w", err)
	}
	if len(data) > desktopSSOMaxFile {
		return DesktopSSOSettings{}, sso.ErrInvalidConfig
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return DesktopSSOSettings{}, sso.ErrInvalidConfig
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return DesktopSSOSettings{}, sso.ErrInvalidConfig
	}
	return settings.normalized()
}

func saveDesktopSSOSettings(dir string, settings DesktopSSOSettings) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create desktop settings directory: %w", err)
	}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > desktopSSOMaxFile {
		return sso.ErrInvalidConfig
	}
	tmp, err := os.CreateTemp(dir, ".oidc-*.tmp")
	if err != nil {
		return fmt.Errorf("create desktop OIDC settings: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("secure desktop OIDC settings: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write desktop OIDC settings: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync desktop OIDC settings: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close desktop OIDC settings: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, desktopSSOFile)); err != nil {
		return fmt.Errorf("replace desktop OIDC settings: %w", err)
	}
	return nil
}

func (a *App) desktopSSOStatus() *auth.SSOStatus {
	if a.desktopSSO == nil {
		return nil
	}
	a.desktopSSO.mu.Lock()
	defer a.desktopSSO.mu.Unlock()
	if a.desktopSSO.provider == nil {
		return nil
	}
	return &auth.SSOStatus{
		Enabled: true,
		Label:   a.desktopSSO.settings.ButtonLabel,
	}
}

func (a *App) desktopSSOEnabled() bool {
	return a.desktopSSOStatus() != nil
}

// GetDesktopSSOSettings returns the non-secret desktop OIDC settings to administrators.
func (a *App) GetDesktopSSOSettings() (DesktopSSOSettings, error) {
	if err := a.authz(auth.PermUsersManage); err != nil {
		return DesktopSSOSettings{}, err
	}
	if a.desktopSSO == nil {
		return defaultDesktopSSOSettings(), nil
	}
	a.desktopSSO.mu.Lock()
	defer a.desktopSSO.mu.Unlock()
	return a.desktopSSO.settings, nil
}

// SaveDesktopSSOSettings validates and atomically stores the public native OIDC client settings.
func (a *App) SaveDesktopSSOSettings(settings DesktopSSOSettings) error {
	if err := a.authz(auth.PermUsersManage); err != nil {
		return err
	}
	normalized, err := settings.normalized()
	if err != nil {
		return err
	}
	provider, err := desktopSSOProvider(normalized)
	if err != nil {
		return err
	}
	if a.desktopSSO == nil {
		a.desktopSSO = &desktopSSOState{}
	}
	state := a.desktopSSO
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := saveDesktopSSOSettings(k8s.GetKubronDir(), normalized); err != nil {
		return err
	}
	if state.cancel != nil {
		state.cancel()
	}
	state.settings = normalized
	state.provider = provider
	return nil
}

// LoginSSO starts a native OIDC authorization flow in the system browser and waits for its loopback callback.
func (a *App) LoginSSO() (*auth.UserInfo, error) {
	if a.auth == nil {
		return nil, a.authUnavailable()
	}
	if a.desktopSSO == nil {
		return nil, ErrDesktopSSODisabled
	}
	state := a.desktopSSO
	state.mu.Lock()
	if state.provider == nil {
		state.mu.Unlock()
		return nil, ErrDesktopSSODisabled
	}
	if state.cancel != nil {
		state.mu.Unlock()
		return nil, ErrDesktopSSOInProgress
	}
	ctx, cancel := context.WithTimeout(a.baseContext(), desktopSSOTimeout)
	state.runID++
	runID := state.runID
	state.cancel = cancel
	provider := state.provider
	settings := state.settings
	state.mu.Unlock()

	defer func() {
		cancel()
		state.mu.Lock()
		if state.runID == runID {
			state.cancel = nil
		}
		state.mu.Unlock()
	}()

	return a.runDesktopSSO(ctx, provider, settings)
}

// CancelSSOLogin cancels the active native OIDC flow, if any.
func (a *App) CancelSSOLogin() {
	if a.desktopSSO == nil {
		return
	}
	a.desktopSSO.mu.Lock()
	cancel := a.desktopSSO.cancel
	a.desktopSSO.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) runDesktopSSO(ctx context.Context, provider *sso.Provider, settings DesktopSSOSettings) (*auth.UserInfo, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start desktop OIDC callback: %w", err)
	}
	defer listener.Close()

	redirectURL := "http://" + listener.Addr().String() + "/callback"
	authorizationURL, flow, err := provider.BeginContext(ctx, redirectURL)
	if err != nil {
		return nil, desktopSSOContextError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, desktopSSOContextError(err)
	}

	callback := make(chan url.Values, 1)
	server := &http.Server{
		Handler:           desktopSSOCallbackHandler(flow.State, callback),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	defer server.Close()

	if err := ctx.Err(); err != nil {
		return nil, desktopSSOContextError(err)
	}
	a.platform.OpenURL(authorizationURL)

	var query url.Values
	select {
	case query = <-callback:
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return nil, fmt.Errorf("desktop OIDC callback server stopped: %w", err)
		}
		return nil, ErrDesktopSSOCallback
	case <-ctx.Done():
		return nil, desktopSSOContextError(ctx.Err())
	}
	_ = server.Close()

	identity, err := provider.Complete(ctx, flow, query)
	if err != nil {
		return nil, desktopSSOContextError(err)
	}
	role, mapped := provider.RoleFor(identity.Groups)
	user, err := a.auth.LoginExternal(ctx, auth.ExternalIdentity{
		Issuer: identity.Issuer, Subject: identity.Subject, Username: identity.Username,
		Email: identity.Email, Role: role, RoleMapped: mapped,
	}, auth.ExternalPolicy{
		AutoCreate: true, LinkExisting: false, DefaultRole: auth.Role(settings.DefaultRole),
	})
	if err != nil {
		return nil, desktopSSOContextError(err)
	}
	return user, nil
}

func desktopSSOContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrDesktopSSOTimeout
	}
	return err
}

// DesktopLoopbackCallbackHandler отдаёт проверенный loopback callback ADR-0059 другим Desktop-only входам
// (подключение к Kubron Server, ADR-0075). Функция, а не метод, чтобы Wails её не биндил.
func DesktopLoopbackCallbackHandler(state string, callback chan<- url.Values) http.Handler {
	return desktopSSOCallbackHandler(state, callback)
}

func desktopSSOCallbackHandler(expectedState string, callback chan<- url.Values) http.Handler {
	var accepted sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/callback" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if len(r.URL.RawQuery) == 0 || len(r.URL.RawQuery) > 8<<10 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "invalid callback", http.StatusBadRequest)
			return
		}
		allowed := map[string]bool{
			"state": true, "code": true, "error": true, "iss": true,
			"error_description": true, "error_uri": true, "session_state": true,
		}
		for key, values := range query {
			if !allowed[key] || len(values) != 1 {
				http.Error(w, "invalid callback", http.StatusBadRequest)
				return
			}
		}
		states := query["state"]
		if len(states) != 1 || subtle.ConstantTimeCompare([]byte(expectedState), []byte(states[0])) != 1 {
			http.Error(w, "invalid callback", http.StatusBadRequest)
			return
		}
		codes, hasCode := query["code"]
		errorsFromIDP, hasError := query["error"]
		if hasCode == hasError || (hasCode && codes[0] == "") || (hasError && errorsFromIDP[0] == "") {
			http.Error(w, "invalid callback", http.StatusBadRequest)
			return
		}

		first := false
		accepted.Do(func() { first = true })
		if !first {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><title>Kubron</title></head><body><p>Authentication response received. Return to Kubron.</p></body></html>"))
		callback <- query
	})
}
