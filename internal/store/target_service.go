// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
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
	return buildTargetService(backend, rec, NewTargetOwnership(st), reader, NewTargetAccess(st, local), targetConsistency(st))
}

func buildTargetService(backend target.Backend, rec audit.CriticalRecorder, owners target.OwnershipResolver, reader target.ClusterReader, access target.Access, boundaries ...target.ConsistencyBoundary) (*target.Service, error) {
	audited, err := NewAuditedTargetBackend(backend, rec)
	if err != nil {
		return nil, err
	}
	var consistency target.ConsistencyBoundary
	if len(boundaries) > 0 {
		consistency = boundaries[0]
	}
	return target.NewService(target.Deps{Backend: audited, Owners: owners, Reader: reader, Access: access, Consistency: consistency})
}

func targetConsistency(st Store) target.ConsistencyBoundary {
	graphStore, ok := st.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return nil
	}
	graph := graphStore.Phase3Graph()
	if graph == nil {
		return nil
	}
	return graph.Coord
}
