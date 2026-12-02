// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/target"
)

// NewTargetService собирает target.Service поверх хранилища: backend с критичным аудитом мутаций, доверенный
// ownership resolver, Access поверх app-RBAC и переданный ClusterReader (в приложении — читатель поверх
// платформенного пути, internal/app). Порядок обращений внутри сервиса: форма → авторизация → [intent → мутация →
// outcome]; неавторизованный запрос до журнала и хранилища не доходит.
//
// Любая недостающая часть — ошибка: сервис без аудита или без resolver'а не создаётся.
func NewTargetService(st Store, reader target.ClusterReader, local LocalIdentity) (*target.Service, error) {
	backend, err := OpenTargetBackend(st)
	if err != nil {
		return nil, err
	}
	rec, err := OpenCriticalRecorder(st)
	if err != nil {
		return nil, target.ErrUnavailable
	}
	return buildTargetService(backend, rec, NewTargetOwnership(st), reader, NewTargetAccess(st, local))
}

func buildTargetService(backend target.Backend, rec audit.CriticalRecorder, owners target.OwnershipResolver, reader target.ClusterReader, access target.Access) (*target.Service, error) {
	audited, err := NewAuditedTargetBackend(backend, rec)
	if err != nil {
		return nil, err
	}
	return target.NewService(target.Deps{Backend: audited, Owners: owners, Reader: reader, Access: access})
}

// NewAuditedAutonomy возвращает репозитории Autonomy хранилища с критичным аудитом мутаций. Сервисного слоя
// Autonomy в Lane B нет, поэтому мутации (с авторизацией владельца) вызывает будущий слой над этими репозиториями;
// аудит и durability к этому моменту уже обеспечены.
func NewAuditedAutonomy(st Store) (AutonomyRepos, error) {
	repos, err := OpenAutonomyRepos(st)
	if err != nil {
		return nil, err
	}
	rec, err := OpenCriticalRecorder(st)
	if err != nil {
		return nil, err
	}
	return NewAuditedAutonomyRepos(repos, rec)
}
