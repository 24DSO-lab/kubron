// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	vaultService = "kubron-server-api"
	vaultTimeout = 5 * time.Second // Secret Service без графической сессии может зависнуть
)

// vault — системное хранилище refresh credential. Файлового fallback нет намеренно (ADR-0075).
type vault interface {
	Get(key string) (string, bool)
	Set(key, secret string) bool
	Delete(key string)
}

type osVault struct{}

// pendingVault stores only the idempotency key and command fingerprint. It never stores
// request bodies, access tokens, or refresh tokens. A failed read is distinct from absence.
type pendingVault interface {
	LoadPending(key string) (pendingCommand, bool, bool)
	SavePending(key string, value pendingCommand) bool
	DeletePending(key string) bool
}

func bounded[T any](fallback T, fn func() T) T {
	ch := make(chan T, 1)
	go func() { ch <- fn() }()
	select {
	case v := <-ch:
		return v
	case <-time.After(vaultTimeout):
		return fallback
	}
}

func (osVault) Get(key string) (string, bool) {
	v := bounded("", func() string {
		s, err := keyring.Get(vaultService, key)
		if err != nil {
			return ""
		}
		return s
	})
	return v, v != ""
}

func (osVault) Set(key, secret string) bool {
	return bounded(false, func() bool { return keyring.Set(vaultService, key, secret) == nil })
}

func (osVault) Delete(key string) {
	bounded(false, func() bool { return keyring.Delete(vaultService, key) == nil })
}


func (osVault) LoadPending(key string) (pendingCommand, bool, bool) {
	type result struct {
		value string
		err   error
	}
	r := bounded(result{err: errVaultUnavailable}, func() result {
		v, err := keyring.Get(vaultService, key)
		return result{value: v, err: err}
	})
	if r.err == keyring.ErrNotFound {
		return pendingCommand{}, false, true
	}
	if r.err != nil {
		return pendingCommand{}, false, false
	}
	var value pendingCommand
	if json.Unmarshal([]byte(r.value), &value) != nil || value.Key == "" || value.Fingerprint == "" {
		return pendingCommand{}, false, false
	}
	return value, true, true
}

func (osVault) SavePending(key string, value pendingCommand) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	return bounded(false, func() bool { return keyring.Set(vaultService, key, string(data)) == nil })
}

func (osVault) DeletePending(key string) bool {
	return bounded(false, func() bool {
		err := keyring.Delete(vaultService, key)
		return err == nil || err == keyring.ErrNotFound
	})
}

var errVaultUnavailable = errors.New("OS credential vault unavailable")
