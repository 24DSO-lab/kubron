// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"log/slog"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

// Target Service (ADR-0053…0055, ADR-0058): группы целей, доверенное разрешение владельца, неизменяемые snapshot'ы
// и безопасный read-only preview. Здесь только сборка уже существующих частей, без нового пути к кластеру:
//
//   - хранилище и критичный аудит — store.NewTargetService (File в десктопе и без PostgreSQL, PostgreSQL в сервисном
//     режиме); владельца определяет доверенный каталог, а не запрос;
//   - чтение Kubernetes — targetClusterReader поверх beginOp: Broker/PlanFor/ConfigFor остаются единственным местом
//     построения подключения, subject-aware credential resolution и проверки прав платформы не обходятся;
//   - Kubernetes-мутаций, Plan/Approval/Run, leases и планировщика здесь нет.
//
// Сервис принадлежит виду: читатель вызывает beginOp именно этого вида, то есть действует от сессии его владельца.
// Поэтому корневой экземпляр (десктоп и общий процесс сервера) и каждый вид веб-сессии собирают свой сервис; это
// лёгкие обёртки над общими хранилищами.

// initTarget собирает Target Service вида по его хранилищу. Вызывается при старте корня и при создании вида.
// Сбой не роняет приложение (как initReadiness): причина логируется, сервис остаётся nil, а targetService() отвечает
// ошибкой — fail closed.
func (a *App) initTarget() {
	st := a.store
	if st == nil {
		st = store.NewFile(k8s.GetKubronDir())
	}
	svc, err := store.NewTargetService(st, newTargetClusterReader(a), store.LocalIdentity{
		CurrentUserID:    a.localUserID,
		CanManageTargets: a.localCanManageTargets,
	})
	if err != nil {
		slog.Error("target service is unavailable", "error", err)
		a.target, a.targetErr = nil, err
		return
	}
	a.target, a.targetErr = svc, nil
}

// targetService возвращает Target Service вида. Если сервис не собран (хранилище или журнал не открылись), это
// target.ErrUnavailable: возможности Target отвечают отказом, а не «пустым» результатом, и nil-сервис никогда не
// отдаётся без ошибки.
func (a *App) targetService() (*target.Service, error) {
	if a.target == nil {
		return nil, target.ErrUnavailable
	}
	return a.target, nil
}

// localUserID — идентификатор вошедшего пользователя вида; пусто, если сессии нет или пользователь отключён.
// Значение вычисляется сервером по сессии, а не берётся из запроса.
func (a *App) localUserID() string {
	if a.auth == nil {
		return ""
	}
	u, err := a.auth.Current()
	if err != nil || u == nil || u.Disabled {
		return ""
	}
	return u.ID
}

// localCanManageTargets — вправе ли вошедший пользователь управлять группами в локальной области: глобальная роль
// пользователя имеет auth.PermClusterManage. Проверка не пишет в журнал привилегий: это не действие над кластером.
func (a *App) localCanManageTargets() bool {
	if a.auth == nil {
		return false
	}
	u, err := a.auth.Current()
	if err != nil || u == nil || u.Disabled {
		return false
	}
	return u.Role.Has(auth.PermClusterManage)
}
