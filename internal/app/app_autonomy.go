// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"log/slog"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store"
)

// Autonomy Service (ADR-0056, ADR-0057, ADR-0058): единственный путь мутаций Policy, Profile и Binding. Здесь только
// сборка уже существующих частей, без нового хранилища и без второго стека авторизации:
//
//   - репозитории, критичный аудит и Access — store.NewAutonomyService; неаудируемые репозитории наружу не отдаются,
//     поэтому записать объект в обход проверки владельца и аудита из App нельзя;
//   - actor строится только из серверной сессии вида (autonomyActor), а не из аргументов клиента; Access дополнительно
//     сверяет его с той же сессией, поэтому actor чужой сессии или корня полномочий не получает;
//   - Kubernetes-мутаций, Plan/Approval/Run, leases и планировщика здесь нет: Phase 2 остаётся read-only относительно
//     кластера. Kill Switch и rollout (ADR-0073 Lane C) здесь НЕ принадлежат App и виду сессии: authoritative
//     в Web живёт в PostgreSQL, а standalone Desktop использует отдельный File-backed controlfile
//     под тем же Revision Coordinator и recoverable journal, что Run/Step/Budget. App предоставляет только
//     session-bound Wails facade: actor выводится из текущей сессии, а авторизация, Critical Audit, CAS,
//     durable state и enforcement остаются внутри internal/autonomy/controlfile. App не хранит authority state.
//
// Сервис принадлежит виду так же, как Target Service: корневой экземпляр (десктоп и общий процесс сервера) и каждый
// вид веб-сессии собирают свой сервис; это лёгкие обёртки над общими хранилищами.

// initAutonomy собирает Autonomy Service вида по его хранилищу. Вызывается при старте корня и при создании вида.
// Сбой не роняет приложение (как initTarget): причина логируется, сервис остаётся nil, а autonomyService() отвечает
// ошибкой — fail closed.
func (a *App) initAutonomy() {
	st := a.store
	if st == nil {
		st = store.NewFile(k8s.GetKubronDir())
	}
	svc, err := store.NewAutonomyService(st, store.LocalIdentity{
		CurrentUserID:    a.localUserID,
		CanManageTargets: a.localCanManageTargets,
	})
	if err != nil {
		slog.Error("autonomy service is unavailable", "error", err)
		a.autonomy, a.autonomyErr = nil, err
		return
	}
	a.autonomy, a.autonomyErr = svc, nil
}

// autonomyService возвращает Autonomy Service вида. Если сервис не собран (хранилище или журнал не открылись), это
// autonomy.ErrUnavailable: возможности Autonomy отвечают отказом, а не «пустым» результатом, и nil-сервис никогда не
// отдаётся без ошибки.
func (a *App) autonomyService() (*autonomy.Service, error) {
	if a.autonomy == nil {
		return nil, autonomy.ErrUnavailable
	}
	return a.autonomy, nil
}

// autonomyActor возвращает actor'а текущей сессии вида. Значение вычисляется сервером по сессии (localUserID), а не
// берётся из запроса: без входа или для отключённого пользователя actor'а нет, и вызывающий слой обязан отказать
// (autonomy.ErrForbidden — неотличимо от «нет прав»).
func (a *App) autonomyActor() (autonomy.Actor, error) {
	id := a.localUserID()
	if id == "" {
		return autonomy.Actor{}, autonomy.ErrForbidden
	}
	return autonomy.Actor{Kind: autonomy.ActorUser, ID: id}, nil
}
