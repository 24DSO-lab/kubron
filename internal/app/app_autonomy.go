// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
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
//     кластера. Управление Kill Switch и окнами rollout (ADR-0073 Lane C) — authz-охраняемые методы KillSwitch,
//     EnableRollout, DisableRollout: они делегируют во вложенный Kill Switch вида, а актер и момент берутся
//     сервером из сессии, а не из аргументов клиента. Реплицированное хранилище не подключается на этом шаге
//     (состояние в памяти, см. App.killSwitch).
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

// KillSwitch включает (active == true) или выключает «красную кнопку» для scope (ADR-0073 §4 §2–3).
// Требуется право clusters.manage: переключатель действует на все цели, а не на одну сессию.
// Актор и момент берутся из сессии вида и серверных часов — клиент не может подменить их.
// Возвращает новую ревизию состояния scope.
func (a *App) KillSwitch(scope autonomy.KillSwitchScope, active bool, reason string) (uint64, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return 0, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return 0, err
	}
	return a.killSwitch.SetKillSwitch(a.baseContext(), scope, active, actor, time.Now(), reason)
}

// EnableRollout открывает временное окно отработки для scope (ADR-0073 §4 §4–5).
// expiresAtUnixMs ограничивает окно по времени (unix-миллисекунды, 0 — без ограничения по времени),
// maxInitiations — числом запусков (0 — без лимита count); хотя бы один из двух должен быть задан.
// Окно действует только пока переключатель включён. Возвращает новую ревизию состояния scope.
//
// Время передаётся числом, а не time.Time: тип из сигнатуры биндинга Wails попадает в KnownStructs
// генератора моделей, и все поля time.Time во всех моделях из any превращаются в класс time.Time —
// это ломает существующие приведения типов во фронтенде (vue-tsc). См. TestBoundAppMethodsDoNotExposeTimeTime.
func (a *App) EnableRollout(scope autonomy.KillSwitchScope, expiresAtUnixMs int64, maxInitiations uint64, reason string) (uint64, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return 0, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return 0, err
	}
	var expiresAt time.Time
	if expiresAtUnixMs != 0 {
		expiresAt = time.UnixMilli(expiresAtUnixMs)
	}
	return a.killSwitch.EnableRollout(a.baseContext(), scope, actor, time.Now(), expiresAt, maxInitiations, reason)
}

// DisableRollout закрывает окно отработки для scope (ADR-0073 §4 §5).
// Ошибка ErrRolloutNotActive, если для scope нет открытого окна.
// Возвращает новую ревизию состояния scope.
func (a *App) DisableRollout(scope autonomy.KillSwitchScope, reason string) (uint64, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return 0, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return 0, err
	}
	return a.killSwitch.DisableRollout(a.baseContext(), scope, actor, time.Now(), reason)
}
