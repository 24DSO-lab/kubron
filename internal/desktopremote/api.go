// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
)

// Исход обращения к серверу. Интерфейс различает их по коду, а не по тексту.
const (
	ResultOK             = "ok"
	ResultSignInRequired = "sign_in_required"
	ResultRejected       = "rejected" // сервер отклонил Desktop access token
	ResultForbidden      = "forbidden"
	ResultNotFound       = "not_found"
	ResultInvalid        = "invalid"
	ResultConflict       = "conflict"
	ResultRateLimited    = "rate_limited"
	ResultUnavailable    = "unavailable"
	ResultUnknown        = "unknown"    // изменение могло примениться
	ResultUnverified     = "unverified" // изменения закрыты до первого принятого чтения
)

const maxResponse = 4 << 20

// newIdempotencyKey creates an opaque key for one logical mutation command.
// The key is durably retained in the OS credential vault until same-key readback proves an outcome.
func newIdempotencyKey() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// commandFingerprint binds a pending key to the complete logical command without storing its
// potentially sensitive body in logs or in any persistent Desktop settings.
func commandFingerprint(command any) string {
	data, err := json.Marshal(command)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// beginCommand returns the existing key for an unresolved identical command. A different
// command against the same resource is blocked until the previous command is resolved.
func (b *Bridge) beginCommand(s *session, scope, fingerprint string) (string, bool, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != s {
		return "", false, ResultUnavailable
	}
	if s.pending == nil {
		s.pending = make(map[string]pendingCommand)
	}
	vault, ok := b.vault.(pendingVault)
	if !ok {
		return "", false, ResultUnavailable
	}
	vaultKey := pendingVaultKey(s, scope)
	pending, exists, available := vault.LoadPending(vaultKey)
	if !available {
		return "", false, ResultUnavailable
	}
	if cached, ok := s.pending[scope]; ok {
		pending, exists = cached, true
	}
	if exists {
		s.pending[scope] = pending
		if pending.Fingerprint != fingerprint {
			return "", true, ResultUnknown
		}
		return pending.Key, true, ""
	}
	key, err := newIdempotencyKey()
	if err != nil {
		return "", false, ResultUnavailable
	}
	pending = pendingCommand{Key: key, Fingerprint: fingerprint}
	// Persist before any mutation can be sent. If the OS vault is unavailable, fail closed.
	if !vault.SavePending(vaultKey, pending) {
		return "", false, ResultUnavailable
	}
	s.pending[scope] = pending
	return key, false, ""
}

func (b *Bridge) pendingCommandKey(s *session, scope, fingerprint string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != s {
		return "", false
	}
	pending, ok := s.pending[scope]
	if !ok {
		vault, supported := b.vault.(pendingVault)
		if !supported {
			return "", false
		}
		var available bool
		pending, ok, available = vault.LoadPending(pendingVaultKey(s, scope))
		if !available || !ok {
			return "", false
		}
		if s.pending == nil {
			s.pending = make(map[string]pendingCommand)
		}
		s.pending[scope] = pending
	}
	return pending.Key, ok && pending.Fingerprint == fingerprint
}

func (b *Bridge) resolveCommand(s *session, scope, key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session != s {
		return
	}
	if pending, ok := s.pending[scope]; ok && pending.Key == key {
		vault, supported := b.vault.(pendingVault)
		if !supported || !vault.DeletePending(pendingVaultKey(s, scope)) {
			return // retain the durable unresolved record if cleanup cannot be confirmed
		}
		delete(s.pending, scope)
	}
}

func pendingVaultKey(s *session, scope string) string {
	return "pending:" + digest(s.owner, s.conn.bindingKey(s.owner), scope)
}

// call выполняет один запрос к документированному маршруту Lane E.
//
// Чтение после 401 повторяется один раз с обновлённым token. Изменение не повторяется никогда:
// сбой после возможной отправки даёт ResultUnknown.
func (b *Bridge) call(method, path string, query url.Values, in, out any) (string, error) {
	return b.callWithKey(method, path, query, in, out, "")
}

// callWithKey performs exactly one HTTP request. A mutation key is supplied by its logical
// command owner; this transport helper never invents or rotates idempotency keys.
func (b *Bridge) callWithKey(method, path string, query url.Values, in, out any, idempotencyKey string) (string, error) {
	s, err := b.current()
	if err != nil {
		return "", err
	}
	b.mu.Lock()
	conn, configured, verified := s.conn, s.configured, s.verified
	b.mu.Unlock()
	if !configured {
		return "", ErrNotConfigured
	}
	mutation := method != http.MethodGet
	if mutation && !verified {
		return ResultUnverified, nil
	}
	if mutation && idempotencyKey == "" {
		return ResultInvalid, nil
	}
	var body []byte
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return ResultInvalid, nil
		}
	}
	target := conn.ServerURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	ctx, cancel := context.WithTimeout(b.ctx, requestTimeout)
	defer cancel()

	rejected := ""
	for attempt := 0; ; attempt++ {
		access, err := b.accessToken(ctx, s, rejected)
		if err == errUnavailable {
			return ResultUnavailable, nil
		}
		if err != nil {
			if rejected != "" {
				return ResultRejected, nil
			}
			return ResultSignInRequired, nil
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
		if err != nil {
			return ResultInvalid, nil
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Accept", "application/json")
		if idempotencyKey != "" {
			req.Header.Set("Idempotency-Key", idempotencyKey)
		}
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		failed := ResultUnavailable
		if mutation {
			failed = ResultUnknown
		}
		resp, err := b.http.Do(req)
		if err != nil {
			if idempotencyKey != "" && !mutation {
				return ResultUnknown, nil
			}
			return failed, nil
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
			if readErr != nil || len(data) > maxResponse || json.Unmarshal(data, out) != nil {
				return failed, nil
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.session != s { // подключение или пользователь сменились, пока шёл запрос
				return failed, nil
			}
			s.verified = true
			return ResultOK, nil
		case http.StatusUnauthorized:
			if !mutation && attempt == 0 {
				rejected = access
				continue
			}
			return ResultRejected, nil
		case http.StatusForbidden:
			if idempotencyKey != "" && !mutation {
				return ResultUnknown, nil
			}
			return ResultForbidden, nil
		case http.StatusNotFound:
			if idempotencyKey != "" && !mutation {
				return ResultUnknown, nil
			}
			return ResultNotFound, nil
		case http.StatusBadRequest, http.StatusMethodNotAllowed:
			if idempotencyKey != "" && !mutation {
				return ResultUnknown, nil
			}
			return ResultInvalid, nil
		case http.StatusConflict:
			return ResultConflict, nil
		case http.StatusTooManyRequests:
			return ResultRateLimited, nil
		case http.StatusAccepted, http.StatusServiceUnavailable:
			if idempotencyKey != "" && !mutation {
				return ResultUnknown, nil
			}
			return failed, nil
		default: // 5xx, redirects and unknown codes
			if idempotencyKey != "" && !mutation && (resp.StatusCode >= 500 || resp.StatusCode >= 300) {
				return ResultUnknown, nil
			}
			return failed, nil
		}
	}
}
