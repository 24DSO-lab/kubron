// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

// Решение по Kill Switch и rollout на границе dispatch (ADR-0073 §4 п.4–6, контракт Phase 6 §10.10).
//
// ЛИНЕЙНАЯ ТОЧКА ПРИНЯТИЯ РЕШЕНИЯ — не этот пакет. Это транзакция dispatch boundary в PostgreSQL: она берёт
// transaction-scoped advisory-блокировки на все применимые scope (включая scope без строки), читает состояние
// и коммитит fenced Step marker атомарно. Здесь определены (1) чистая функция решения по уже прочитанному под
// блокировками состоянию и (2) preflight-проверка для SecurityGate. Preflight НЕ является линеаризацией: между
// ней и dispatch состояние может измениться, поэтому одной её недостаточно. Её результат — ControlsProof,
// который не bearer-capability: граница dispatch обязана перечитать состояние заново и сверить ревизии.
//
// Эти проверки только запрещают. Отсутствие запрета не есть разрешение: все остальные gates остаются обязательными.

import (
	"context"
	"fmt"
	"sort"
)

// ObservedRevision — ревизия одного control-состояния, наблюдавшаяся при решении.
type ObservedRevision struct {
	Key      string // каноническая кодировка scope
	Revision uint64
}

// ControlsSnapshot — согласованный снимок всех применимых Kill Switch и rollout, прочитанный хранилищем
// ПОД блокировками этих scope (отсутствующая строка представлена записью с Revision 0).
type ControlsSnapshot struct {
	Switches []KillSwitchRecord
	Rollout  RolloutRecord
}

// ControlsProof — ревизии, на основании которых принято решение «не запрещено». Это не разрешение и не токен:
// получатель обязан перечитать авторитетное состояние (см. ErrKillSwitchStale).
type ControlsProof struct {
	Switches        []ObservedRevision // в порядке KillScopes
	RolloutRevision uint64
}

// ControlsReader читает согласованный снимок control-состояния для набора scope.
// Реализация обязана вернуть либо полный снимок под блокировками всех scope, либо ошибку; частичный результат
// запрещён. Любая ошибка хранилища — ErrUnavailable.
type ControlsReader interface {
	Observe(ctx context.Context, scopes []KillSwitchScope, rollout RolloutScope) (ControlsSnapshot, error)
}

// EvaluateDispatchControls принимает решение по уже прочитанному снимку. Порядок и семантика:
//
//  1. Контекст и снимок должны быть полными и однозначными: по одной записи на каждый применимый scope,
//     без лишних и повторяющихся; иначе ErrControlsUnproven (deny).
//  2. Любой активный Kill Switch любого применимого scope — ErrKillSwitchActive (логическое OR). Состояние
//     rollout на это решение не влияет: окно, стадия или список целей не отменяют переключатель.
//  3. Если ожидалась прежняя ревизия (expected != nil), любое расхождение ревизии — ErrKillSwitchStale, даже
//     если переключатель уже снова выключен: устаревшее решение использовать нельзя.
//  4. Rollout только ограничивает: стадия, не допускающая этот Action и цель, — ErrRolloutDenied.
//
// nil-ошибка означает «эти controls не запрещают» и не даёт права на dispatch.
func EvaluateDispatchControls(f DispatchFacts, snap ControlsSnapshot, expected *ControlsProof) (ControlsProof, error) {
	scopes, err := f.KillScopes()
	if err != nil {
		return ControlsProof{}, err
	}
	if len(snap.Switches) != len(scopes) {
		return ControlsProof{}, fmt.Errorf("%w: switch snapshot", ErrControlsUnproven)
	}
	rolloutScope := RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster}
	if snap.Rollout.Validate() != nil || snap.Rollout.Config.Scope != rolloutScope {
		return ControlsProof{}, fmt.Errorf("%w: rollout snapshot", ErrControlsUnproven)
	}
	bykey := make(map[string]KillSwitchRecord, len(snap.Switches))
	for _, rec := range snap.Switches {
		if rec.Validate() != nil {
			return ControlsProof{}, fmt.Errorf("%w: switch record", ErrControlsUnproven)
		}
		k := rec.Scope.Key()
		if _, dup := bykey[k]; dup {
			return ControlsProof{}, fmt.Errorf("%w: duplicate scope", ErrControlsUnproven)
		}
		bykey[k] = rec
	}
	proof := ControlsProof{Switches: make([]ObservedRevision, 0, len(scopes)), RolloutRevision: snap.Rollout.Revision}
	active := false
	for _, sc := range scopes {
		rec, ok := bykey[sc.Key()]
		if !ok {
			return ControlsProof{}, fmt.Errorf("%w: missing scope", ErrControlsUnproven)
		}
		proof.Switches = append(proof.Switches, ObservedRevision{Key: sc.Key(), Revision: rec.Revision})
		if rec.Active {
			active = true
		}
	}
	if active {
		return ControlsProof{}, ErrKillSwitchActive
	}
	if expected != nil && !sameProof(*expected, proof) {
		return ControlsProof{}, ErrKillSwitchStale
	}
	if err := snap.Rollout.Admits(f); err != nil {
		return ControlsProof{}, err
	}
	return proof, nil
}

// EvaluateKillSwitchControls validates the complete Kill Switch scope set without
// requiring a Rollout. Assisted/manual dispatches must remain protected by every
// applicable switch even when no Autonomous Rollout is configured.
func EvaluateKillSwitchControls(f DispatchFacts, snap ControlsSnapshot, expected *ControlsProof) (ControlsProof, error) {
	scopes, err := f.KillScopes()
	if err != nil {
		return ControlsProof{}, err
	}
	if len(snap.Switches) != len(scopes) {
		return ControlsProof{}, fmt.Errorf("%w: switch snapshot", ErrControlsUnproven)
	}
	byKey := make(map[string]KillSwitchRecord, len(snap.Switches))
	for _, record := range snap.Switches {
		if record.Validate() != nil {
			return ControlsProof{}, fmt.Errorf("%w: switch record", ErrControlsUnproven)
		}
		key := record.Scope.Key()
		if _, exists := byKey[key]; exists {
			return ControlsProof{}, fmt.Errorf("%w: duplicate scope", ErrControlsUnproven)
		}
		byKey[key] = record
	}
	proof := ControlsProof{Switches: make([]ObservedRevision, 0, len(scopes))}
	active := false
	for _, scope := range scopes {
		record, ok := byKey[scope.Key()]
		if !ok {
			return ControlsProof{}, fmt.Errorf("%w: missing scope", ErrControlsUnproven)
		}
		proof.Switches = append(proof.Switches, ObservedRevision{Key: scope.Key(), Revision: record.Revision})
		active = active || record.Active
	}
	if active {
		return ControlsProof{}, ErrKillSwitchActive
	}
	if expected != nil && (expected.RolloutRevision != 0 || !sameProof(*expected, proof)) {
		return ControlsProof{}, ErrKillSwitchStale
	}
	return proof, nil
}

func sameProof(a, b ControlsProof) bool {
	if a.RolloutRevision != b.RolloutRevision || len(a.Switches) != len(b.Switches) {
		return false
	}
	x := append([]ObservedRevision(nil), a.Switches...)
	y := append([]ObservedRevision(nil), b.Switches...)
	sort.Slice(x, func(i, j int) bool { return x[i].Key < x[j].Key })
	sort.Slice(y, func(i, j int) bool { return y[i].Key < y[j].Key })
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// TrustedDispatch — доверенный контекст Run/Step без DeploymentID: идентификатор deployment guard подставляет из
// конфигурации композиции. Значения берутся только из committed Plan и серверной записи Run/Step.
type TrustedDispatch struct {
	Organization            string
	Cluster                 string
	ActionID                string
	ActionVersion           uint64
	ActionOwnerOrganization string
	Target                  TargetRef
	ProfileID               string
	ProfileRevision         uint64
}

// DispatchGuard — preflight-проверка для SecurityGate. Состояния не хранит и не кэширует: каждый вызов читает
// авторитетное хранилище. Единственная линейная точка — транзакция dispatch boundary (Lane D), см. пакет-комментарий.
type DispatchGuard struct {
	deployment string
	reader     ControlsReader
}

// NewDispatchGuard создаёт guard. deploymentID — доверенный идентификатор deployment из конфигурации сервера.
func NewDispatchGuard(deploymentID string, reader ControlsReader) (*DispatchGuard, error) {
	if !validID(deploymentID) || reader == nil {
		return nil, invalid("DispatchGuard")
	}
	return &DispatchGuard{deployment: deploymentID, reader: reader}, nil
}

func (g *DispatchGuard) facts(d TrustedDispatch) DispatchFacts {
	return DispatchFacts{
		DeploymentID: g.deployment, Organization: d.Organization, Cluster: d.Cluster,
		ActionID: d.ActionID, ActionVersion: d.ActionVersion, ActionOwnerOrganization: d.ActionOwnerOrganization,
		Target: d.Target, ProfileID: d.ProfileID, ProfileRevision: d.ProfileRevision,
	}
}

// Check — preflight: читает все применимые scope одним согласованным снимком и принимает решение. Любая ошибка
// хранилища — запрет (ErrUnavailable). Результат нельзя использовать как разрешение: см. VerifyAtBoundary.
func (g *DispatchGuard) Check(ctx context.Context, d TrustedDispatch) (ControlsProof, error) {
	return g.decide(ctx, d, nil)
}

// VerifyAtBoundary перечитывает состояние и сверяет его с ранее наблюдавшейся ревизией. Это та же логика, которую
// транзакция dispatch boundary обязана выполнить под блокировками (см. pgstore.GuardDispatchTx); вне транзакции
// она линеаризацию не даёт.
func (g *DispatchGuard) VerifyAtBoundary(ctx context.Context, d TrustedDispatch, observed ControlsProof) (ControlsProof, error) {
	return g.decide(ctx, d, &observed)
}

func (g *DispatchGuard) decide(ctx context.Context, d TrustedDispatch, expected *ControlsProof) (ControlsProof, error) {
	f := g.facts(d)
	scopes, err := f.KillScopes()
	if err != nil {
		return ControlsProof{}, err
	}
	if err := ctx.Err(); err != nil {
		return ControlsProof{}, ErrUnavailable
	}
	snap, err := g.reader.Observe(ctx, scopes, RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster})
	if err != nil {
		return ControlsProof{}, ErrUnavailable
	}
	return EvaluateDispatchControls(f, snap, expected)
}
