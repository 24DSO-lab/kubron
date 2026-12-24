// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/target"
)

// NewAutonomyService собирает сервис мутаций Autonomy поверх хранилища: репозитории File/PostgreSQL, критичный
// аудит (intent → мутация → outcome, fail closed) и авторизация владельца по существующему app-RBAC.
//
// Это ЕДИНСТВЕННЫЙ экспортируемый путь к мутациям Policy/Profile/Binding: неаудируемые и аудируемые репозитории
// наружу не отдаются (см. TestNoBypassOfTheAutonomyService), поэтому записать их в обход проверки владельца
// нельзя. Сервис проверяет доступ до чтения агрегата и до записи audit intent.
func NewAutonomyService(st Store, local LocalIdentity) (*autonomy.Service, error) {
	return NewAutonomyServiceWithIDsAndClock(st, local, nil, nil)
}

func NewAutonomyServiceWithIDs(st Store, local LocalIdentity, ids autonomy.IDGenerator) (*autonomy.Service, error) {
	return NewAutonomyServiceWithIDsAndClock(st, local, ids, nil)
}

// NewAutonomyServiceWithIDsAndClock constructs the audited service with request-scoped retry identity.
func NewAutonomyServiceWithIDsAndClock(st Store, local LocalIdentity, ids autonomy.IDGenerator, clock autonomy.Clock) (*autonomy.Service, error) {
	repos, err := openAutonomyRepos(st)
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	rec, err := OpenCriticalRecorder(st)
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	audited, err := newAuditedAutonomyReposWithIDsAndClock(repos, rec, ids, clock)
	if err != nil {
		return nil, err
	}
	return autonomy.NewService(autonomy.Deps{Repos: audited, Reader: repos, Access: NewAutonomyAccess(st, local), IDs: ids, Clock: clock})
}

// autonomyAccess — autonomy.Access поверх той же модели авторизации, что и у групп Target (ADR-0053): правило
// authorizeOwnerAdmin общее, нового permission и отдельной роли нет.
type autonomyAccess struct{ base targetAccess }

// NewAutonomyAccess возвращает autonomy.Access.
//
// Правила: управлять объектами Organization вправе администратор организации; объектами Team — участник этой
// Team с ролью, имеющей auth.PermClusterManage (администратор организации Team-объекты не открывает). В
// локальной области (File/Desktop) — вошедший пользователь с auth.PermClusterManage. Для неизвестной и чужой
// Organization/Team ответ одинаков (ErrForbidden). Только пользователи: служебные actor'ы и делегирование между
// Team (ADR-0037) права изменять Autonomy-объекты не дают.
func NewAutonomyAccess(st Store, local LocalIdentity) autonomy.Access {
	return autonomyAccess{base: targetAccess{orgID: storeOrg(st), access: storeAccess(st), dir: storeDirectory(st), local: local}}
}

// AuthorizeAdmin реализует autonomy.Access.
func (a autonomyAccess) AuthorizeAdmin(ctx context.Context, actor autonomy.Actor, owner autonomy.OwnerScope, _ autonomy.AdminAction) error {
	if ctx.Err() != nil {
		return autonomy.ErrUnavailable
	}
	if actor.Kind != autonomy.ActorUser || actor.ID == "" || owner.Validate() != nil {
		return autonomy.ErrForbidden
	}
	var o target.OwnerScope
	switch owner.Kind {
	case autonomy.OwnerOrganization:
		o = target.OrganizationOwner(owner.OrganizationID)
	case autonomy.OwnerTeam:
		o = target.TeamOwner(owner.OrganizationID, owner.TeamID)
	default:
		return autonomy.ErrForbidden
	}
	switch err := a.base.authorizeOwnerAdmin(actor.ID, o); err {
	case nil:
		return nil
	case target.ErrUnavailable:
		return autonomy.ErrUnavailable
	default:
		return autonomy.ErrForbidden
	}
}
