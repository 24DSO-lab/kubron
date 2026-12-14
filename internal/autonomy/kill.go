// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package autonomy — ограничители Autonomous Execution. kill.go реализует «красную кнопку»
// (Kill Switch) и окна принудительной отработки (rollout) ADR-0073 §4.
//
// Kill Switch — отдельный deny-only control: он никогда не создаёт разрешений и не ослабляет
// Policy, Grant, Approval или Action allowlist. Любой активный переключатель, чей scope
// подходит к вызываемому действию, запрещает Guard.
//
// Окно rollout — временное исключение: пока оно открыто и внутри бюджета запусков,
// Guard пропускает действие даже при активном переключателе и учитывает один запуск
// в бюджете.
//
// Все изменения версионированы: ревизия растёт на 1 за переход, актер, момент и причина
// хранятся в неудаляемой истории (§4 §3). Guard — линейная точка принятия решения
// (§4 §6): все операции защищены одним мьютексом, поэтому одновременные Guard и
// изменения состояния не могут наблюдать промежуточное состояние.
package autonomy

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrKillSwitchActive — переключатель активен для scope: любой dispatch запрещён.
	ErrKillSwitchActive = errors.New("autonomy: kill switch is active")
	// ErrRolloutExpired — окно rollout закрыто: время истекло.
	ErrRolloutExpired = errors.New("autonomy: rollout window has expired")
	// ErrRolloutLimitExceeded — бюджет запусков в окне rollout исчерпан.
	ErrRolloutLimitExceeded = errors.New("autonomy: rollout initiation limit exceeded")
	// ErrRolloutNotActive — для scope нет открытого окна rollout.
	ErrRolloutNotActive = errors.New("autonomy: rollout is not active for the scope")
)

// KillScopeKind — зона действия Kill Switch (обязательные scope ADR-0073 §4 §2):
// глобальная, организация, кластер или точное действие.
type KillScopeKind string

const (
	KillScopeGlobal       KillScopeKind = "global"
	KillScopeOrganization KillScopeKind = "organization"
	KillScopeCluster      KillScopeKind = "cluster"
	KillScopeAction       KillScopeKind = "action"
)

// KillSwitchScope identifies the scope of a Kill Switch or rollout.
// Zero value is invalid; Validate checks the mandatory ADR-0073 scopes.
type KillSwitchScope struct {
	Kind           KillScopeKind
	OrganizationID string
	ClusterID      string
	ActionID       string
	ActionVersion  uint64
}

// Validate проверяет scope по правилам ADR-0073 §4 §2.
func (s KillSwitchScope) Validate() error {
	switch s.Kind {
	case KillScopeGlobal:
	case KillScopeOrganization:
		if !validID(s.OrganizationID) {
			return invalid("KillSwitchScope.OrganizationID")
		}
	case KillScopeCluster:
		if !validID(s.ClusterID) {
			return invalid("KillSwitchScope.ClusterID")
		}
	case KillScopeAction:
		if !validID(s.ActionID) || s.ActionVersion == 0 {
			return invalid("KillSwitchScope.Action")
		}
	default:
		return invalid("KillSwitchScope.Kind")
	}
	return nil
}

func (s KillSwitchScope) key() scopeKey {
	return scopeKey{kind: string(s.Kind), org: s.OrganizationID, cluster: s.ClusterID, action: s.ActionID, version: s.ActionVersion}
}

type scopeKey struct {
	kind, org, cluster, action string
	version                    uint64
}

// RolloutState — окно исключения: пока открыто и внутри бюджета, Guard не блокирует запуск.
type RolloutState struct {
	Enabled        bool      `json:"enabled"`
	Since          time.Time `json:"since"`
	ExpiresAt      time.Time `json:"expires_at,omitempty"`
	MaxInitiations uint64    `json:"max_initiations,omitempty"`
	Started        uint64    `json:"started"`
}

// EnableRollout открывает окно rollout для scope, ограниченное временем (expiresAt)
// и/или числом запусков (maxInitiations; 0 — без лимита count). Окно не требует
// активного переключателя: оно действует только пока переключатель включён.
// Возвращает новую ревизию состояния scope.
func (ks *KillSwitch) EnableRollout(ctx context.Context, scope KillSwitchScope, actor Actor, at time.Time, expiresAt time.Time, maxInitiations uint64, reason string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	if actor.Kind == "" || actor.ID == "" {
		return 0, invalid("KillSwitch actor")
	}
	if at.IsZero() {
		return 0, invalid("KillSwitch at")
	}
	if reason == "" {
		return 0, invalid("KillSwitch reason")
	}
	if expiresAt.IsZero() && maxInitiations == 0 {
		return 0, errors.New("rollout window must be bounded by expires_at or max_initiations")
	}
	if !expiresAt.IsZero() && !expiresAt.After(at) {
		return 0, errors.New("rollout expires_at must be in the future")
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	key := scope.key()
	st := ks.states[key]
	if st == nil {
		st = &KillSwitchState{}
		ks.states[key] = st
	}
	next := st.Revision + 1
	st.Rollout = RolloutState{
		Enabled:        true,
		Since:          at,
		ExpiresAt:      expiresAt,
		MaxInitiations: maxInitiations,
	}
	st.Actor = actor
	st.At = at
	st.Reason = reason
	st.Revision = next
	ks.history[key] = append(ks.history[key], KillSwitchTransition{
		Revision: next,
		Active:   st.Active,
		Actor:    actor,
		At:       at,
		Reason:   reason,
		Rollout:  st.Rollout,
	})
	return next, nil
}

// DisableRollout закрывает окно rollout для scope. Ошибка ErrRolloutNotActive,
// если окно не открыто. Возвращает новую ревизию состояния scope.
func (ks *KillSwitch) DisableRollout(ctx context.Context, scope KillSwitchScope, actor Actor, at time.Time, reason string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	if actor.Kind == "" || actor.ID == "" {
		return 0, invalid("KillSwitch actor")
	}
	if at.IsZero() {
		return 0, invalid("KillSwitch at")
	}
	if reason == "" {
		return 0, invalid("KillSwitch reason")
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	key := scope.key()
	st := ks.states[key]
	if st == nil || !st.Rollout.Enabled {
		return 0, ErrRolloutNotActive
	}
	next := st.Revision + 1
	st.Rollout.Enabled = false
	st.Actor = actor
	st.At = at
	st.Reason = reason
	st.Revision = next
	ks.history[key] = append(ks.history[key], KillSwitchTransition{
		Revision: next,
		Active:   st.Active,
		Actor:    actor,
		At:       at,
		Reason:   reason,
		Rollout:  st.Rollout,
	})
	return next, nil
}

// Guard — линейная точка принятия решения непосредственно перед side effect (§4 §6).
// allowed == true и err == nil означают, что действие разрешено (и при открытом окне
// rollout один запуск учтён в бюджете). В остальных случаях err содержит причину отказа:
// ErrKillSwitchActive, ErrRolloutExpired или ErrRolloutLimitExceeded.
// revision — ревизия состояния на момент решения; вызывающий может сверить её со State,
// чтобы заметить устаревшее решение (§4 §5).
func (ks *KillSwitch) Guard(scope KillSwitchScope) (allowed bool, revision uint64, err error) {
	if err := scope.Validate(); err != nil {
		return false, 0, err
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	key := scope.key()
	st := ks.states[key]
	if st == nil {
		return true, 0, nil
	}
	if !st.Active {
		return true, st.Revision, nil
	}
	r := st.Rollout
	if r.Enabled {
		now := time.Now()
		if !r.ExpiresAt.IsZero() && !r.ExpiresAt.After(now) {
			// Окно само закрывается по истечении: состояние сохраняется, следующее Guard
			// увидит переключатель без окна (ErrKillSwitchActive).
			r.Enabled = false
			st.Rollout = r
			return false, st.Revision, ErrRolloutExpired
		}
		if r.MaxInitiations > 0 && r.Started >= r.MaxInitiations {
			return false, st.Revision, ErrRolloutLimitExceeded
		}
		r.Started++
		st.Rollout = r
		return true, st.Revision, nil
	}
	return false, st.Revision, ErrKillSwitchActive
}

// SetKillSwitch включает (active == true) или выключает переключатель для scope:
// новая ревизия, актер сессии, момент и причина (§4 §3). Возвращает новую ревизию.
func (ks *KillSwitch) SetKillSwitch(ctx context.Context, scope KillSwitchScope, active bool, actor Actor, at time.Time, reason string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	if actor.Kind == "" || actor.ID == "" {
		return 0, invalid("KillSwitch actor")
	}
	if at.IsZero() {
		return 0, invalid("KillSwitch at")
	}
	if reason == "" {
		return 0, invalid("KillSwitch reason")
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	key := scope.key()
	st := ks.states[key]
	if st == nil {
		st = &KillSwitchState{}
		ks.states[key] = st
	}
	next := st.Revision + 1
	st.Active = active
	st.Actor = actor
	st.At = at
	st.Reason = reason
	st.Revision = next
	ks.history[key] = append(ks.history[key], KillSwitchTransition{
		Revision: next,
		Active:   active,
		Actor:    actor,
		At:       at,
		Reason:   reason,
		Rollout:  st.Rollout,
	})
	return next, nil
}

// KillSwitchState — копия актуального состояния scope и его ревизия.
type KillSwitchState struct {
	Active   bool         `json:"active"`
	Revision uint64       `json:"revision"`
	Actor    Actor        `json:"actor"`
	At       time.Time    `json:"at"`
	Reason   string       `json:"reason"`
	Rollout  RolloutState `json:"rollout"`
}

// KillSwitchTransition — неудаляемая запись перехода состояния (история не удаляется тихо).
type KillSwitchTransition struct {
	Revision uint64       `json:"revision"`
	Active   bool         `json:"active"`
	Actor    Actor        `json:"actor"`
	At       time.Time    `json:"at"`
	Reason   string       `json:"reason"`
	Rollout  RolloutState `json:"rollout"`
}

// KillSwitch — версия guarded состояние «красной кнопки» и окон rollout для всех scope.
// Нулевое значение невалидно; используйте NewKillSwitch.
type KillSwitch struct {
	mu      sync.RWMutex
	states  map[scopeKey]*KillSwitchState
	history map[scopeKey][]KillSwitchTransition
}

// NewKillSwitch создаёт пустой Kill Switch без активных scope.
func NewKillSwitch() *KillSwitch {
	return &KillSwitch{
		states:  make(map[scopeKey]*KillSwitchState),
		history: make(map[scopeKey][]KillSwitchTransition),
	}
}

// State возвращает копию актуального состояния scope и его ревизию. Отсутствие состояния
// означает выключенный переключатель и закрытое окно rollout (ревизия 0).
func (ks *KillSwitch) State(scope KillSwitchScope) (KillSwitchState, uint64, error) {
	if err := scope.Validate(); err != nil {
		return KillSwitchState{}, 0, err
	}
	ks.mu.RLock()
	defer ks.mu.RUnlock()
	st := ks.states[scope.key()]
	if st == nil {
		return KillSwitchState{}, 0, nil
	}
	return *st, st.Revision, nil
}

// Transitions возвращает историю переходов scope от старых к новым (не удаляется).
func (ks *KillSwitch) Transitions(scope KillSwitchScope) ([]KillSwitchTransition, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	ks.mu.RLock()
	defer ks.mu.RUnlock()
	out := make([]KillSwitchTransition, 0, len(ks.history[scope.key()]))
	out = append(out, ks.history[scope.key()]...)
	return out, nil
}
