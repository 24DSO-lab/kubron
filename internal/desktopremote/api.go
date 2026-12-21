// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"bytes"
	"context"
	"crypto/rand"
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

// newIdempotencyKey creates a fresh opaque key for each mutation. Lane E requires
// this header for every POST; the raw key is never logged or persisted.
func newIdempotencyKey() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// call выполняет один запрос к документированному маршруту Lane E.
//
// Чтение после 401 повторяется один раз с обновлённым token. Изменение не повторяется никогда:
// сбой после возможной отправки даёт ResultUnknown.
func (b *Bridge) call(method, path string, query url.Values, in, out any) (string, error) {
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
	idempotencyKey := ""
	if mutation {
		idempotencyKey, err = newIdempotencyKey()
		if err != nil {
			return ResultUnavailable, nil
		}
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
		if mutation {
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
			return ResultForbidden, nil
		case http.StatusNotFound:
			return ResultNotFound, nil
		case http.StatusBadRequest, http.StatusMethodNotAllowed:
			return ResultInvalid, nil
		case http.StatusConflict:
			return ResultConflict, nil
		case http.StatusTooManyRequests:
			return ResultRateLimited, nil
		default: // 5xx, редиректы и неизвестные коды
			return failed, nil
		}
	}
}
