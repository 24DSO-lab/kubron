// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// Состояния подключения, которые видит интерфейс.
const (
	StateNotConfigured  = "not_configured"
	StateSignedOut      = "signed_out"
	StateSigningIn      = "signing_in"
	StateSignedIn       = "signed_in"
	StateReauthRequired = "reauth_required"
)

// Где хранится вход.
const (
	PersistenceVault  = "vault"
	PersistenceMemory = "memory"
)

// Options — зависимости моста, которые даёт Desktop-композиция.
type Options struct {
	Dir             func() string                                          // каталог настроек Kubron
	CurrentUser     func() (string, bool)                                  // ID локального пользователя Desktop
	OpenURL         func(string)                                           // системный браузер
	CallbackHandler func(state string, out chan<- url.Values) http.Handler // loopback callback (ADR-0059)
}

// session — всё, что относится к одному локальному пользователю и одному подключению.
type pendingCommand struct {
	Key         string `json:"key"`
	Fingerprint string `json:"fingerprint"`
}

// Pending mutation keys are persisted only in the OS credential vault, scoped to the local
// user and exact server connection. Request bodies and credentials are never persisted here.
type session struct {
	owner      string
	conn       Connection
	configured bool
	token      token
	reauth     bool
	verified   bool // сервер хотя бы раз принял Bearer token этой сессии
	signing    context.CancelFunc
	pending    map[string]pendingCommand
}

// Bridge — Wails-привязка. Все экспортированные методы вызываются из локального интерфейса.
type Bridge struct {
	opts  Options
	http  *http.Client
	vault vault
	ctx   context.Context
	stop  context.CancelFunc

	mu      sync.Mutex
	session *session // заменяется целиком: ответы для прежней сессии отбрасываются по указателю
	refresh sync.Mutex
}

// New создаёт мост. Сеть не используется, пока пользователь не обратится к серверу.
func New(opts Options) *Bridge {
	ctx, stop := context.WithCancel(context.Background())
	return &Bridge{opts: opts, http: newHTTPClient(nil), vault: osVault{}, ctx: ctx, stop: stop}
}

// Shutdown отменяет запросы и забывает access token. Функция, а не метод, чтобы Wails её не биндил.
func Shutdown(b *Bridge) {
	b.stop()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.session = nil
	b.http.CloseIdleConnections()
}

// current возвращает сессию локального пользователя; смена или выход пользователя сбрасывает токены.
func (b *Bridge) current() (*session, error) {
	owner, ok := b.opts.CurrentUser()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !ok || owner == "" {
		b.drop()
		return nil, ErrNoLocalUser
	}
	if b.session != nil && b.session.owner == owner {
		return b.session, nil
	}
	b.drop()
	// Повреждённый файл настроек означает «не настроено»: пользователь может сохранить подключение заново.
	conn, configured, err := loadConnection(b.opts.Dir(), owner)
	if err != nil {
		conn, configured = Connection{}, false
	}
	b.session = &session{owner: owner, conn: conn, configured: configured}
	return b.session, nil
}

// drop вызывается под b.mu.
func (b *Bridge) drop() {
	if b.session != nil && b.session.signing != nil {
		b.session.signing()
	}
	b.session = nil
}

// Status — состояние подключения без секретов.
type Status struct {
	State       string     `json:"state"`
	Persistence string     `json:"persistence"`
	Verified    bool       `json:"verified"`
	Connection  Connection `json:"connection"`
}

// Status возвращает состояние подключения текущего локального пользователя.
func (b *Bridge) Status() (Status, error) {
	s, err := b.current()
	if err != nil {
		return Status{}, err
	}
	b.mu.Lock()
	conn, configured, t, signing, reauth, verified := s.conn, s.configured, s.token, s.signing != nil, s.reauth, s.verified
	b.mu.Unlock()
	out := Status{State: StateNotConfigured, Connection: conn, Verified: verified}
	if !configured {
		return out, nil
	}
	_, stored := b.vault.Get(conn.bindingKey(s.owner))
	switch {
	case signing:
		out.State = StateSigningIn
	case reauth:
		out.State = StateReauthRequired
	case stored:
		out.State, out.Persistence = StateSignedIn, PersistenceVault
	case t.access != "" && time.Now().Before(t.expiry):
		out.State, out.Persistence = StateSignedIn, PersistenceMemory
	default:
		out.State = StateSignedOut
	}
	return out, nil
}

// CanonicalOrigin показывает адрес, который пользователь должен подтвердить перед сохранением.
func (b *Bridge) CanonicalOrigin(serverURL string) (string, error) { return canonicalOrigin(serverURL) }

// SaveConnection сохраняет подключение. Смена любого параметра привязки удаляет прежний вход.
func (b *Bridge) SaveConnection(input Connection, confirmedOrigin string) error {
	s, err := b.current()
	if err != nil {
		return err
	}
	conn, err := input.normalized()
	if err != nil {
		return err
	}
	if confirmedOrigin != conn.ServerURL {
		return ErrNotConfirmed
	}
	if s.configured && s.conn.bindingKey(s.owner) != conn.bindingKey(s.owner) {
		b.forget(s)
	}
	if err := saveConnection(b.opts.Dir(), s.owner, conn); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.drop()
	return nil
}

// SignIn открывает системный браузер и ждёт loopback callback.
func (b *Bridge) SignIn() error {
	s, err := b.current()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(b.ctx, signInTimeout)
	defer cancel()
	b.mu.Lock()
	switch {
	case !s.configured:
		b.mu.Unlock()
		return ErrNotConfigured
	case s.signing != nil:
		b.mu.Unlock()
		return ErrSignInInProgress
	}
	s.signing = cancel
	conn := s.conn
	b.mu.Unlock()

	t, err := b.signIn(ctx, conn)

	b.mu.Lock()
	defer b.mu.Unlock()
	s.signing = nil
	if err != nil {
		return ErrSignInFailed
	}
	if owner, ok := b.opts.CurrentUser(); b.session != s || ctx.Err() != nil || !ok || owner != s.owner {
		return ErrSignInFailed
	}
	// Прежний credential этой привязки (возможно другой учётной записи) не должен пережить новый вход.
	key := conn.bindingKey(s.owner)
	b.vault.Delete(key)
	if t.refresh != "" {
		if b.vault.Set(key, t.refresh) {
			t.refresh = ""
		} else {
			// An access token may remain usable in memory, but refresh credentials never do.
			t.refresh = ""
		}
	}
	s.token, s.reauth, s.verified = t, false, false
	return nil
}

// CancelSignIn прерывает вход, если он идёт.
func (b *Bridge) CancelSignIn() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != nil && b.session.signing != nil {
		b.session.signing()
	}
}

// SignOut отзывает и удаляет вход; настройки подключения остаются.
func (b *Bridge) SignOut() error {
	s, err := b.current()
	if err != nil {
		return err
	}
	b.forget(s)
	return nil
}

// forget удаляет локальные credentials до удалённого отзыва.
func (b *Bridge) forget(s *session) {
	b.refresh.Lock()
	defer b.refresh.Unlock()
	b.mu.Lock()
	conn, configured, secret := s.conn, s.configured, s.token.refresh
	b.drop()
	b.mu.Unlock()
	if !configured {
		return
	}
	key := conn.bindingKey(s.owner)
	if stored, ok := b.vault.Get(key); ok {
		secret = stored
	}
	b.vault.Delete(key)
	if secret != "" {
		ctx, cancel := context.WithTimeout(b.ctx, requestTimeout)
		defer cancel()
		revoke(ctx, b.http, conn, secret)
	}
}

// accessToken возвращает действующий token; обновление выполняется single-flight.
// rejected — token, который сервер только что отклонил: он считается просроченным.
func (b *Bridge) accessToken(ctx context.Context, s *session, rejected string) (string, error) {
	b.refresh.Lock()
	defer b.refresh.Unlock()
	b.mu.Lock()
	conn, t, live, reauth := s.conn, s.token, b.session == s, s.reauth
	b.mu.Unlock()
	if !live || reauth {
		return "", errReauth
	}
	if t.access != "" && t.access != rejected && time.Now().Add(expirySkew).Before(t.expiry) {
		return t.access, nil
	}
	key := conn.bindingKey(s.owner)
	secret, stored := b.vault.Get(key)
	if !stored {
		secret = ""
	}
	if secret == "" {
		if t.access == "" {
			return "", errReauth
		}
		// Действующий token, отклонённый сервером, не повод для повторного входа: причина видна вызывающему.
		if time.Now().After(t.expiry) {
			b.requireReauth(s)
		}
		return "", errReauth
	}
	next, err := refresh(ctx, b.http, conn, secret)
	if err == errUnavailable {
		return "", errUnavailable
	}
	if err != nil {
		b.vault.Delete(key)
		b.requireReauth(s)
		return "", errReauth
	}
	if next.refresh == "" {
		next.refresh = secret
	}
	if b.vault.Set(key, next.refresh) {
		next.refresh = ""
	} else {
		b.vault.Delete(key) // старый credential после rotation непригоден
		next = token{}
		b.requireReauth(s)
		return "", errReauth
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != s {
		b.vault.Delete(key)
		return "", errReauth
	}
	s.token = next
	return next.access, nil
}

func (b *Bridge) requireReauth(s *session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.token, s.reauth, s.verified = token{}, true, false
}
