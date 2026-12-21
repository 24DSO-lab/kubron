// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package autonomyrepo — общие правила и File-реализация репозиториев Autonomy (autonomy.PolicyRepository,
// ProfileRepository, BindingRepository; ADR-0057, ADR-0058 Lane C).
//
// Правила здесь — единственный источник истины для File и PostgreSQL реализаций: обе вызывают одни и те же
// функции над текущей версией агрегата, поэтому семантика CAS, tombstone'ов и инвариантов не расходится.
//
// Контракт, который Lane B оставила неявным, зафиксирован так:
//   - Create: Revision == 1, Lifecycle == Active, агрегат валиден; занятый ID (в том же owner) — ErrConflict.
//   - Update: next — результат autonomy.Apply*Update (Revision == expected+1, обновлённая Provenance). Репозиторий
//     не доверяет этому: заново проверяет CAS, неизменяемость ID/owner/Created*, Revision, Lifecycle == Active.
//     Нет агрегата — ErrNotFound; не совпала revision — ErrConflict; tombstone — ErrNotFound.
//   - Deactivate: репозиторий сам вызывает autonomy.Deactivate* над текущей версией; tombstone — новая revision.
//   - Get* возвращает и tombstone (evaluator проверяет Lifecycle); GetRevision отдаёт любую историческую revision.
//   - Каждая revision неизменяема и хранится; физического удаления нет.
//   - Binding ссылается на Profile того же owner: create/update проверяют это и Active-состояние Profile в той же
//     атомарной операции (autonomy.ValidateBindingProfile). Нет Profile — ErrNotFound; не Active — ErrNotFound.
//   - Хранилище не авторизует и не вычисляет ownership: owner приходит из доверенного источника (ADR-0053).
package autonomyrepo

import (
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// Ops описывает агрегат для общих правил.
type Ops[T any] struct {
	ID         func(T) string
	Owner      func(T) autonomy.OwnerScope
	Revision   func(T) uint64
	Lifecycle  func(T) autonomy.Lifecycle
	Provenance func(T) autonomy.Provenance
	Validate   func(T) error
	Deactivate func(T, autonomy.MutationMeta) (T, error)
	Clone      func(T) T
}

// PolicyOps — правила Policy.
var PolicyOps = Ops[autonomy.Policy]{
	ID:         func(v autonomy.Policy) string { return v.ID },
	Owner:      func(v autonomy.Policy) autonomy.OwnerScope { return v.Owner },
	Revision:   func(v autonomy.Policy) uint64 { return v.Revision },
	Lifecycle:  func(v autonomy.Policy) autonomy.Lifecycle { return v.Lifecycle },
	Provenance: func(v autonomy.Policy) autonomy.Provenance { return v.Provenance },
	Validate:   autonomy.Policy.Validate,
	Deactivate: autonomy.DeactivatePolicy,
	Clone:      clonePolicy,
}

// ProfileOps — правила Profile.
var ProfileOps = Ops[autonomy.Profile]{
	ID:         func(v autonomy.Profile) string { return v.ID },
	Owner:      func(v autonomy.Profile) autonomy.OwnerScope { return v.Owner },
	Revision:   func(v autonomy.Profile) uint64 { return v.Revision },
	Lifecycle:  func(v autonomy.Profile) autonomy.Lifecycle { return v.Lifecycle },
	Provenance: func(v autonomy.Profile) autonomy.Provenance { return v.Provenance },
	Validate:   autonomy.Profile.Validate,
	Deactivate: autonomy.DeactivateProfile,
	Clone:      cloneProfile,
}

// BindingOps — правила Binding.
var BindingOps = Ops[autonomy.Binding]{
	ID:         func(v autonomy.Binding) string { return v.ID },
	Owner:      func(v autonomy.Binding) autonomy.OwnerScope { return v.Owner },
	Revision:   func(v autonomy.Binding) uint64 { return v.Revision },
	Lifecycle:  func(v autonomy.Binding) autonomy.Lifecycle { return v.Lifecycle },
	Provenance: func(v autonomy.Binding) autonomy.Provenance { return v.Provenance },
	Validate:   autonomy.Binding.Validate,
	Deactivate: autonomy.DeactivateBinding,
	Clone:      func(v autonomy.Binding) autonomy.Binding { return v },
}

// CheckCreate проверяет новый агрегат.
func (o Ops[T]) CheckCreate(v T) error {
	if err := o.Validate(v); err != nil {
		return err
	}
	if o.Revision(v) != 1 || o.Lifecycle(v) != autonomy.Active {
		return autonomy.ErrInvalid
	}
	return nil
}

// CheckUpdate проверяет переход cur → next под CAS по expected. cur — текущая версия, прочитанная под блокировкой
// (или под мьютексом) в той же атомарной операции, что и запись next.
func (o Ops[T]) CheckUpdate(cur T, expected uint64, next T) error {
	if o.Revision(cur) != expected {
		return autonomy.ErrConflict
	}
	if o.Lifecycle(cur) != autonomy.Active {
		return autonomy.ErrNotFound
	}
	if expected == ^uint64(0) {
		return autonomy.ErrConflict
	}
	if err := o.Validate(next); err != nil {
		return err
	}
	if o.ID(next) != o.ID(cur) || o.Owner(next) != o.Owner(cur) {
		return autonomy.ErrInvalid
	}
	if o.Revision(next) != expected+1 || o.Lifecycle(next) != autonomy.Active {
		return autonomy.ErrInvalid
	}
	cp, np := o.Provenance(cur), o.Provenance(next)
	if np.CreatedByKind != cp.CreatedByKind || np.CreatedByID != cp.CreatedByID || !np.CreatedAt.Equal(cp.CreatedAt) ||
		np.UpdatedAt.Before(cp.UpdatedAt) {
		return autonomy.ErrInvalid
	}
	return nil
}

// ApplyDeactivate строит tombstone: expected — CAS-предикат репозитория, meta.ExpectedRevision обязан с ним
// совпадать.
func (o Ops[T]) ApplyDeactivate(cur T, expected uint64, meta autonomy.MutationMeta) (T, error) {
	var zero T
	if meta.ExpectedRevision != expected {
		return zero, autonomy.ErrInvalid
	}
	return o.Deactivate(cur, meta)
}

// CheckBindingProfile проверяет ссылку Binding на Profile того же owner; profile — текущая версия.
func CheckBindingProfile(b autonomy.Binding, profile autonomy.Profile) error {
	if err := autonomy.ValidateBindingProfile(b, profile); err != nil {
		return err
	}
	if profile.Lifecycle != autonomy.Active {
		return autonomy.ErrNotFound
	}
	return nil
}

// CheckStep проверяет шаг истории prev → next при загрузке: tombstone терминален, ID/owner/Created* неизменны,
// revision растёт ровно на 1.
func (o Ops[T]) CheckStep(prev, next T) bool {
	pp, np := o.Provenance(prev), o.Provenance(next)
	return o.Lifecycle(prev) == autonomy.Active &&
		o.ID(next) == o.ID(prev) && o.Owner(next) == o.Owner(prev) &&
		o.Revision(next) == o.Revision(prev)+1 &&
		np.CreatedByKind == pp.CreatedByKind && np.CreatedByID == pp.CreatedByID && np.CreatedAt.Equal(pp.CreatedAt) &&
		!np.UpdatedAt.Before(pp.UpdatedAt)
}
