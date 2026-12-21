// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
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
