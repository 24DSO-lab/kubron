// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

// Staged rollout (ADR-0073 §5, Phase 6 Lane C).
//
// Rollout — deny-by-default ОГРАНИЧИТЕЛЬ, а не разрешение. Он может только сузить уже разрешённое другими gates
// (Policy, Grant, Approval, Action allowlist, SecurityGate) и никогда не создаёт разрешения, не включает Action
// и не меняет production allowlist. Он также не может отменить или ослабить активный Kill Switch: решение
// Kill Switch применяется первым и независимо от стадии.
//
// Стадии: observe_only (Autonomous dispatch выключен), canary (только явно перечисленные exact Targets и
// exact Action versions), controlled_expansion (то же, но привязано к явной ревизии Profile). Процентного или
// случайного выбора целей нет: типа, способного его выразить, не существует. Откат — смена конфигурации (например,
// возврат в observe_only), а не компенсация Kubernetes side effects.

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	targetidentity "github.com/24DSO-lab/kubron/internal/target"
)

// ErrRolloutDenied — стадия rollout не допускает данный dispatch (ограничение, не отказ в правах).
var ErrRolloutDenied = errors.New("autonomy: rollout stage does not admit this dispatch")

// RolloutStage — стадия rollout.
type RolloutStage string

const (
	// RolloutObserveOnly — оценка и audit без Autonomous side effects. Стадия по умолчанию.
	RolloutObserveOnly RolloutStage = "observe_only"
	// RolloutCanary — только exact Targets и exact Action versions из списков.
	RolloutCanary RolloutStage = "canary"
	// RolloutControlledExpansion — canary-списки, расширенные явной ревизией Profile.
	RolloutControlledExpansion RolloutStage = "controlled_expansion"
)

const (
	maxRolloutActions = 100
	maxRolloutTargets = 500
)

// TargetRef — полная неизменяемая identity Kubernetes-цели. ResourceVersion сюда не входит:
// это наблюдаемая версия, а не идентичность. Пустая APIGroup допустима только для core API.
type TargetRef struct {
	ClusterID   string
	APIGroup    string
	APIVersion  string
	Kind        string
	APIResource string
	Namespace   string // пусто для cluster-scoped объектов
	Name        string
	UID         string
}

// Validate проверяет полноту identity цели.
func (t TargetRef) Validate() error {
	identity := targetidentity.TargetIdentity{
		ClusterID: t.ClusterID, Group: t.APIGroup, Version: t.APIVersion, Kind: t.Kind,
		Resource: t.APIResource, Namespace: t.Namespace, Name: t.Name, UID: t.UID,
	}
	if t.APIResource == "" || identity.Validate() != nil {
		return invalid("TargetRef")
	}
	return nil
}

// StopCriteria — измеримые критерии остановки стадии. Все значения > 0 и обязательны для canary/expansion;
// подсчёт и срабатывание — задача enforcement-слоя (Lane B/D), здесь они часть версионированной конфигурации.
type StopCriteria struct {
	MaxFailedSteps     uint32
	MaxUnknownOutcomes uint32
	WindowSeconds      uint32
}

// RolloutTerminalOutcome is the only Step outcome counted by StopCriteria.
type RolloutTerminalOutcome string

const (
	RolloutStepFailed   RolloutTerminalOutcome = "failed"
	RolloutStepUnknown  RolloutTerminalOutcome = "unknown"
	RolloutStepResolved RolloutTerminalOutcome = "resolved" // success, blocked, or an intermediate retry/lease state
)

// RolloutStopState is the durable, revision-bound result of StopCriteria evaluation.
// A stopped state is monotonic for one rollout revision.
type RolloutStopState struct {
	Scope           RolloutScope
	RolloutRevision uint64
	Stopped         bool
	ReasonCode      string
	FailedSteps     uint64
	UnknownOutcomes uint64
	At              time.Time
}

// RolloutBinding is server-owned provenance copied from the committed Plan. It is
// carried into every Step outcome write so the outcome is serialized against the
// exact rollout revision used for admission.
type RolloutBinding struct {
	Scope                 RolloutScope
	Revision              uint64
	PlanDigest            string
	StepID                string
	Action                ActionRef
	Target                TargetRef
	TargetBindingRef      string
	TargetBindingDigest   string
	IdentityBindingRef    string
	IdentityBindingDigest string
}

func (b RolloutBinding) Validate() error {
	if b.Scope.Validate() != nil || b.Revision == 0 || b.Revision > uint64(^uint64(0)>>1) || !validDigestString(b.PlanDigest) ||
		!validID(b.StepID) || b.Action.Validate() != nil || b.Target.Validate() != nil ||
		b.Target.ClusterID != b.Scope.ClusterID || !validID(b.TargetBindingRef) || !validDigestString(b.TargetBindingDigest) ||
		((b.IdentityBindingRef == "") != (b.IdentityBindingDigest == "")) ||
		(b.IdentityBindingRef != "" && (!validID(b.IdentityBindingRef) || !validDigestString(b.IdentityBindingDigest))) {
		return invalid("RolloutBinding")
	}
	return nil
}

// RolloutScope — зона rollout: один кластер одной Organization в одном deployment.
type RolloutScope struct {
	DeploymentID   string
	OrganizationID string
	ClusterID      string
}

// Validate проверяет scope.
func (s RolloutScope) Validate() error {
	if !validID(s.DeploymentID) || !validID(s.OrganizationID) || !validID(s.ClusterID) {
		return invalid("RolloutScope")
	}
	return nil
}

// Key — каноническая версионированная кодировка scope rollout (v1).
func (s RolloutScope) Key() string {
	return canonicalKey("ro1", s.DeploymentID, s.OrganizationID, s.ClusterID)
}

// Basis — явная ревизия Profile, на которую опирается controlled_expansion.
type Basis struct {
	ProfileID       string
	ProfileRevision uint64
}

// RolloutConfig — версионируемое содержимое rollout. Списки хранятся отсортированными без дубликатов.
type RolloutConfig struct {
	Scope   RolloutScope
	Stage   RolloutStage
	Actions []ActionRef
	Targets []TargetRef
	Basis   Basis
	Stop    StopCriteria
}

// Validate проверяет конфигурацию и каноничность списков.
func (c RolloutConfig) Validate() error {
	if err := c.Scope.Validate(); err != nil {
		return err
	}
	switch c.Stage {
	case RolloutObserveOnly:
		if len(c.Actions) != 0 || len(c.Targets) != 0 || c.Basis != (Basis{}) || c.Stop != (StopCriteria{}) {
			return invalid("RolloutConfig.ObserveOnly")
		}
		return nil
	case RolloutCanary, RolloutControlledExpansion:
	default:
		return invalid("RolloutConfig.Stage")
	}
	if len(c.Actions) == 0 || len(c.Actions) > maxRolloutActions || len(c.Targets) == 0 || len(c.Targets) > maxRolloutTargets {
		return invalid("RolloutConfig.Lists")
	}
	if c.Stop.MaxFailedSteps == 0 || c.Stop.MaxUnknownOutcomes == 0 || c.Stop.WindowSeconds == 0 {
		return invalid("RolloutConfig.Stop")
	}
	for i, a := range c.Actions {
		if !validID(a.ID) || a.Version == 0 || (i > 0 && !actionLess(c.Actions[i-1], a)) {
			return invalid("RolloutConfig.Actions")
		}
	}
	for i, t := range c.Targets {
		if t.Validate() != nil || (i > 0 && !targetLess(c.Targets[i-1], t)) {
			return invalid("RolloutConfig.Targets")
		}
	}
	if c.Stage == RolloutControlledExpansion {
		if !validID(c.Basis.ProfileID) || c.Basis.ProfileRevision == 0 {
			return invalid("RolloutConfig.Basis")
		}
	} else if c.Basis != (Basis{}) {
		return invalid("RolloutConfig.Basis")
	}
	return nil
}

// Canonical возвращает копию с отсортированными списками (дубликаты Validate отвергает).
func (c RolloutConfig) Canonical() RolloutConfig {
	out := c
	out.Actions = append([]ActionRef(nil), c.Actions...)
	out.Targets = append([]TargetRef(nil), c.Targets...)
	sort.Slice(out.Actions, func(i, j int) bool { return actionLess(out.Actions[i], out.Actions[j]) })
	sort.Slice(out.Targets, func(i, j int) bool { return targetLess(out.Targets[i], out.Targets[j]) })
	return out
}

func actionLess(a, b ActionRef) bool {
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Version < b.Version
}

func targetLess(a, b TargetRef) bool {
	for _, pair := range [][2]string{
		{a.ClusterID, b.ClusterID}, {a.APIGroup, b.APIGroup}, {a.APIVersion, b.APIVersion},
		{a.Kind, b.Kind}, {a.APIResource, b.APIResource}, {a.Namespace, b.Namespace},
		{a.Name, b.Name}, {a.UID, b.UID},
	} {
		if cmp := strings.Compare(pair[0], pair[1]); cmp != 0 {
			return cmp < 0
		}
	}
	return false
}

// admits сообщает, не запрещает ли конфигурация dispatch. nil — «rollout не запрещает», это НЕ разрешение.
// Отсутствие конфигурации (Revision 0) обрабатывает RolloutRecord.Admits как observe_only.
func (c RolloutConfig) admits(f DispatchFacts) error {
	switch c.Stage {
	case RolloutCanary, RolloutControlledExpansion:
	default:
		return ErrRolloutDenied
	}
	if c.Scope.DeploymentID != f.DeploymentID || c.Scope.OrganizationID != f.Organization || c.Scope.ClusterID != f.Cluster {
		return ErrRolloutDenied
	}
	if c.Stage == RolloutControlledExpansion && (c.Basis.ProfileID != f.ProfileID || c.Basis.ProfileRevision != f.ProfileRevision) {
		return ErrRolloutDenied
	}
	actionOK := false
	for _, a := range c.Actions {
		if a.ID == f.ActionID && a.Version == f.ActionVersion {
			actionOK = true
			break
		}
	}
	if !actionOK {
		return ErrRolloutDenied
	}
	for _, t := range c.Targets {
		if t == f.Target {
			return nil
		}
	}
	return ErrRolloutDenied
}

// RolloutRecord — версионированное состояние rollout и запись его неудаляемой истории.
// Revision == 0 — конфигурации нет: действует observe_only (запрет).
type RolloutRecord struct {
	Config       RolloutConfig
	Revision     uint64
	Actor        Actor
	At           time.Time
	ReasonCode   string
	AuditEventID string
}

// Validate проверяет запись.
func (r RolloutRecord) Validate() error {
	if r.Revision == 0 {
		if r.Actor != (Actor{}) || !r.At.IsZero() || r.ReasonCode != "" || r.AuditEventID != "" ||
			r.Config.Stage != "" || r.Config.Actions != nil || r.Config.Targets != nil {
			return invalid("RolloutRecord.Initial")
		}
		return r.Config.Scope.Validate()
	}
	if err := r.Config.Validate(); err != nil {
		return err
	}
	if !validID(r.Actor.Kind) || !validID(r.Actor.ID) || r.At.IsZero() || !ValidReasonCode(r.ReasonCode) || !validID(r.AuditEventID) {
		return invalid("RolloutRecord")
	}
	return nil
}

// Admits — решение rollout для dispatch: только ограничение. Нет конфигурации — запрет (observe_only).
func (r RolloutRecord) Admits(f DispatchFacts) error {
	if r.Revision == 0 {
		return ErrRolloutDenied
	}
	return r.Config.admits(f)
}

// RolloutCommand — смена конфигурации rollout (в том числе откат: возврат в observe_only).
type RolloutCommand struct {
	Config           RolloutConfig
	ExpectedRevision uint64
	Actor            Actor
	ReasonCode       string
	EventID          string
}

// Validate проверяет команду до обращения к хранилищу.
func (c RolloutCommand) Validate() error {
	if err := c.Config.Validate(); err != nil {
		return err
	}
	if c.Actor.Kind != ActorUser || !validID(c.Actor.ID) || !ValidReasonCode(c.ReasonCode) || !validID(c.EventID) {
		return invalid("RolloutCommand")
	}
	return nil
}

// RolloutStore — authoritative хранилище rollout; требования к реализации те же, что у KillSwitchStore.
// RolloutEvidenceReader is the narrow read-only contract used when resolving immutable Plan
// provenance. It deliberately does not expose control mutation or history-management operations.
type RolloutEvidenceReader interface {
	Read(ctx context.Context, scope RolloutScope) (RolloutRecord, error)
}

// RolloutStore — authoritative хранилище rollout; требования к реализации те же, что у KillSwitchStore.
type RolloutStore interface {
	Apply(ctx context.Context, cmd RolloutCommand) (RolloutRecord, error)
	Read(ctx context.Context, scope RolloutScope) (RolloutRecord, error)
	ByEvent(ctx context.Context, scope RolloutScope, eventID string) (RolloutRecord, error)
	History(ctx context.Context, scope RolloutScope, after uint64, limit int) ([]RolloutRecord, error)
}
