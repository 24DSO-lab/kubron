// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package desktopremote — нативный клиент Desktop к Kubron Server API (ADR-0075, Phase 6 Lane F).
//
// Пакет только настраивает и наблюдает server-owned состояние. Он не исполняет Actions, не хранит
// авторитетную копию Kill Switch, Rollout или Trigger Source и не запускает фоновых процессов.
// Access token живёт в памяти, refresh credential — только в системном хранилище секретов.
// Wails-привязка — Bridge: локальный мост интерфейса, а не сетевой транспорт.
package desktopremote

import "errors"

var (
	// ErrInvalidConnection — настройки подключения к серверу непригодны.
	ErrInvalidConnection = errors.New("server connection settings are invalid")
	// ErrNotConfirmed — пользователь не подтвердил канонический адрес сервера.
	ErrNotConfirmed = errors.New("server address is not confirmed")
	// ErrNoLocalUser — нет локального входа в Desktop.
	ErrNoLocalUser = errors.New("sign in to Kubron before using a server connection")
	// ErrNotConfigured — подключение к серверу не настроено.
	ErrNotConfigured = errors.New("server connection is not configured")
	// ErrSignInInProgress — вход на сервер уже идёт.
	ErrSignInInProgress = errors.New("a server sign-in is already in progress")
	// ErrSignInFailed — вход на сервер не удался; подробности провайдера не раскрываются.
	ErrSignInFailed = errors.New("server sign-in failed")
)

// errReauth — access token недоступен без повторного интерактивного входа.
var errReauth = errors.New("server sign-in is required")

// errUnavailable — поставщик входа или сервер сейчас недоступен.
var errUnavailable = errors.New("server or identity provider is unavailable")
