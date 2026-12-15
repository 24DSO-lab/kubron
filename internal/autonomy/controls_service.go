// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

// Сервис управления Kill Switch и rollout (ADR-0073 §4–5, ADR-0038). Единственный путь мутаций control-состояния:
//
//   - авторизация (ControlsAccess) ДО записи audit intent и ДО обращения к хранилищу; actor берётся только из
//     серверной сессии, deployment — из конфигурации композиции, время фиксирует хранилище;
//   - Critical Audit: intent durable → ровно одна CAS-мутация → outcome. Ошибка intent — состояние не менялось;
//   - неоднозначный результат записи НЕ объявляется ни успехом, ни неуспехом: он разрешается чтением по EventID;
//     если доказать исход нельзя, возвращается audit.ErrOutcomeUnknown, а в журнал пишется outcome unknown;
//   - сервис не является API: он не привязан к App, Wails и RPC. Открыть его клиентам можно только через защищённый
//     серверный API (Lane E/F) после готовности enforcement на границе dispatch.

// ControlsAccess решает, вправе ли actor менять control-состояние. Требования к реализации: ErrForbidden для
// чужой, неизвестной и недоступной actor'у зоны (ответы неразличимы); ErrUnavailable, если источник прав
// недоступен (fail closed). Права на deployment-wide scope — отдельное явное решение (контракт D-04).
type ControlsAccess interface {
	AuthorizeKillSwitch(ctx context.Context, actor Actor, scope KillSwitchScope, active bool) error
	AuthorizeRollout(ctx context.Context, actor Actor, scope RolloutScope) error
}

// ControlsDeps — зависимости ControlsService. Все обязательны.
type ControlsDeps struct {
	KillSwitches KillSwitchStore
	Rollouts     RolloutStore
	Access       ControlsAccess
	Audit        audit.CriticalRecorder
	Clock        Clock
	IDs          IDGenerator
	// DeploymentID — доверенный идентификатор deployment; scope с другим DeploymentID получают ErrForbidden.
	DeploymentID string
	// DeploymentAuditOrganizationID — Organization, под которой в Critical Audit пишутся мутации scope без
	// Organization (global, серверный Action). Пусто — такие мутации запрещены.
	DeploymentAuditOrganizationID string
}

// ControlsService — use cases изменения Kill Switch и rollout.
type ControlsService struct {
	d ControlsDeps
}

// NewControlsService проверяет зависимости.
func NewControlsService(d ControlsDeps) (*ControlsService, error) {
	if d.KillSwitches == nil || d.Rollouts == nil || d.Access == nil || d.Audit == nil || !validID(d.DeploymentID) ||
		(d.DeploymentAuditOrganizationID != "" && !validID(d.DeploymentAuditOrganizationID)) {
		return nil, invalid("ControlsDeps")
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.IDs == nil {
		d.IDs = RandomIDs{}
	}
	return &ControlsService{d: d}, nil
}

const (
	auditResourceKillSwitch = "autonomy_kill_switch"
	auditResourceRollout    = "autonomy_rollout"
	readbackTimeout         = 10 * time.Second
)

// SetKillSwitch включает (active) или выключает Kill Switch scope. expectedRevision — CAS (0 — первое создание).
// Возвращает новую запись состояния.
func (s *ControlsService) SetKillSwitch(ctx context.Context, actor Actor, scope KillSwitchScope, active bool,
	expectedRevision uint64, reasonCode string) (KillSwitchRecord, error) {
	if actor.Kind != ActorUser || !validID(actor.ID) {
		return KillSwitchRecord{}, ErrForbidden
	}
	if err := scope.Validate(); err != nil {
		return KillSwitchRecord{}, err
	}
	if scope.DeploymentID != s.d.DeploymentID || !ValidReasonCode(reasonCode) {
		return KillSwitchRecord{}, ErrForbidden
	}
	if err := s.authorize(s.d.Access.AuthorizeKillSwitch(ctx, actor, scope, active)); err != nil {
		return KillSwitchRecord{}, err
	}
	auditOrg := scope.OrganizationID
	if auditOrg == "" {
		auditOrg = s.d.DeploymentAuditOrganizationID
	}
	if auditOrg == "" {
		return KillSwitchRecord{}, ErrForbidden
	}
	eventID, err := s.d.IDs.NewID("ks")
	if err != nil {
		return KillSwitchRecord{}, ErrUnavailable
	}
	action := "autonomy.killswitch.disable"
	if active {
		action = "autonomy.killswitch.enable"
	}
	cmd := KillSwitchCommand{Scope: scope, Active: active, ExpectedRevision: expectedRevision, Actor: actor, ReasonCode: reasonCode, EventID: eventID}
	if err := cmd.Validate(); err != nil {
		return KillSwitchRecord{}, err
	}
	intent := audit.CriticalIntent{
		EventID: eventID, MutationID: eventID,
		RequestDigest: digest(scope.Key(), strconv.FormatBool(active), strconv.FormatUint(expectedRevision, 10), reasonCode),
		ActorKind:     actor.Kind, ActorID: actor.ID, OrgID: auditOrg, ClusterID: scope.ClusterID,
		Action: action, ResourceType: auditResourceKillSwitch, ResourceID: "ks-" + digest(scope.Key())[:32],
		ExpectedRevision: expectedRevision, OccurredAt: s.d.Clock().UTC(),
	}
	return runAudited(ctx, s, intent, func(c context.Context) (KillSwitchRecord, error) {
		return s.d.KillSwitches.Apply(c, cmd)
	}, func(c context.Context) (KillSwitchRecord, error) {
		return s.d.KillSwitches.ByEvent(c, scope, eventID)
	}, func(r KillSwitchRecord) uint64 { return r.Revision })
}

// SetRollout заменяет конфигурацию rollout (в том числе откат в observe_only). Конфигурация приводится к
// каноническому виду (отсортированные списки), затем проверяется.
func (s *ControlsService) SetRollout(ctx context.Context, actor Actor, cfg RolloutConfig, expectedRevision uint64,
	reasonCode string) (RolloutRecord, error) {
	if actor.Kind != ActorUser || !validID(actor.ID) {
		return RolloutRecord{}, ErrForbidden
	}
	cfg = cfg.Canonical()
	if err := cfg.Validate(); err != nil {
		return RolloutRecord{}, err
	}
	if cfg.Scope.DeploymentID != s.d.DeploymentID || !ValidReasonCode(reasonCode) {
		return RolloutRecord{}, ErrForbidden
	}
	if err := s.authorize(s.d.Access.AuthorizeRollout(ctx, actor, cfg.Scope)); err != nil {
		return RolloutRecord{}, err
	}
	eventID, err := s.d.IDs.NewID("ro")
	if err != nil {
		return RolloutRecord{}, ErrUnavailable
	}
	cmd := RolloutCommand{Config: cfg, ExpectedRevision: expectedRevision, Actor: actor, ReasonCode: reasonCode, EventID: eventID}
	if err := cmd.Validate(); err != nil {
		return RolloutRecord{}, err
	}
	intent := audit.CriticalIntent{
		EventID: eventID, MutationID: eventID,
		RequestDigest: digest(cfg.Scope.Key(), string(cfg.Stage), strconv.FormatUint(expectedRevision, 10), reasonCode,
			fmt.Sprint(cfg.Actions), fmt.Sprint(cfg.Targets), fmt.Sprint(cfg.Basis), fmt.Sprint(cfg.Stop)),
		ActorKind: actor.Kind, ActorID: actor.ID, OrgID: cfg.Scope.OrganizationID, ClusterID: cfg.Scope.ClusterID,
		Action: "autonomy.rollout.set", ResourceType: auditResourceRollout, ResourceID: "ro-" + digest(cfg.Scope.Key())[:32],
		ExpectedRevision: expectedRevision, OccurredAt: s.d.Clock().UTC(),
	}
	return runAudited(ctx, s, intent, func(c context.Context) (RolloutRecord, error) {
		return s.d.Rollouts.Apply(c, cmd)
	}, func(c context.Context) (RolloutRecord, error) {
		return s.d.Rollouts.ByEvent(c, cfg.Scope, eventID)
	}, func(r RolloutRecord) uint64 { return r.Revision })
}

// ReconcileKillSwitchDisable восстанавливает только outcome уже применённого disable-перехода.
// Метод не меняет Kill Switch: он читает текущую запись и доказывает её связь с исходным Critical Audit intent,
// после чего идемпотентно дописывает CriticalSucceeded. Вызывать его можно только из доверенного recovery path.
func (s *ControlsService) ReconcileKillSwitchDisable(ctx context.Context, scope KillSwitchScope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope.DeploymentID != s.d.DeploymentID {
		return ErrForbidden
	}
	rec, err := s.d.KillSwitches.Read(ctx, scope)
	if err != nil {
		return ErrUnavailable
	}
	if rec.Revision == 0 || rec.Active || rec.Validate() != nil {
		return ErrConflict
	}
	byEvent, err := s.d.KillSwitches.ByEvent(ctx, scope, rec.AuditEventID)
	if err != nil || byEvent.Scope != rec.Scope || byEvent.Active != rec.Active || byEvent.Revision != rec.Revision ||
		byEvent.Actor != rec.Actor || !byEvent.At.Equal(rec.At) || byEvent.ReasonCode != rec.ReasonCode ||
		byEvent.AuditEventID != rec.AuditEventID {
		return ErrUnavailable
	}
	intentReader, ok := s.d.Audit.(audit.CriticalIntentReader)
	if !ok {
		return ErrUnavailable
	}
	auditOrg := scope.OrganizationID
	if auditOrg == "" {
		auditOrg = s.d.DeploymentAuditOrganizationID
	}
	if auditOrg == "" {
		return ErrForbidden
	}
	intent, err := intentReader.GetIntent(ctx, auditOrg, rec.AuditEventID)
	if err != nil {
		return ErrUnavailable
	}
	wantResourceID := "ks-" + digest(scope.Key())[:32]
	wantDigest := digest(scope.Key(), "false", strconv.FormatUint(rec.Revision-1, 10), rec.ReasonCode)
	if intent.EventID != rec.AuditEventID || intent.MutationID != rec.AuditEventID || intent.RequestDigest != wantDigest ||
		intent.ActorKind != rec.Actor.Kind || intent.ActorID != rec.Actor.ID || intent.OrgID != auditOrg ||
		intent.ClusterID != scope.ClusterID || intent.Action != "autonomy.killswitch.disable" ||
		intent.ResourceType != auditResourceKillSwitch || intent.ResourceID != wantResourceID ||
		intent.ExpectedRevision != rec.Revision-1 {
		return audit.ErrOutcomeUnknown
	}
	if outcome, getErr := s.d.Audit.GetOutcome(ctx, auditOrg, rec.AuditEventID); getErr == nil {
		if outcome.EventID == rec.AuditEventID && outcome.Result == audit.CriticalSucceeded && outcome.ResourceRevision == rec.Revision {
			return nil
		}
		return audit.ErrOutcomeUnknown
	} else if !errors.Is(getErr, audit.ErrCriticalNotFound) {
		return audit.ErrOutcomeUnknown
	}
	out := audit.CriticalOutcome{EventID: rec.AuditEventID, Result: audit.CriticalSucceeded,
		ResourceRevision: rec.Revision, CompletedAt: s.d.Clock().UTC()}
	if err := s.d.Audit.AppendOutcome(context.WithoutCancel(ctx), out); err == nil {
		return nil
	}
	// AppendOutcome идемпотентен: потерянный ответ не исключает commit. Подтверждаем по EventID;
	// сама ошибка записи никогда не считается доказательством успеха.
	confirm, confirmErr := s.d.Audit.GetOutcome(context.WithoutCancel(ctx), auditOrg, rec.AuditEventID)
	if confirmErr == nil && confirm.EventID == rec.AuditEventID && confirm.Result == audit.CriticalSucceeded && confirm.ResourceRevision == rec.Revision {
		return nil
	}
	return audit.ErrOutcomeUnknown
}

// authorize сводит ответ Access к ErrForbidden / ErrUnavailable: чужие ошибки наружу не передаются.
func (s *ControlsService) authorize(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnavailable):
		return ErrUnavailable
	default:
		return ErrForbidden
	}
}

// runAudited выполняет протокол Critical Audit вокруг одной CAS-мутации (ADR-0038 §7).
func runAudited[T any](ctx context.Context, s *ControlsService, intent audit.CriticalIntent,
	apply func(context.Context) (T, error), readback func(context.Context) (T, error), revision func(T) uint64) (T, error) {
	var zero T
	if err := s.d.Audit.AppendIntent(ctx, intent); err != nil {
		return zero, ErrUnavailable // intent не durable: состояние не менялось
	}
	rec, err := apply(ctx)
	if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalid) {
		// Неоднозначный результат (недоступность, таймаут, неподтверждённый commit): запись могла состояться.
		// Читаем по EventID на свежем контексте; доказать исход нельзя — unknown, повторять вслепую нельзя.
		rb, cancel := context.WithTimeout(context.WithoutCancel(ctx), readbackTimeout)
		defer cancel()
		if got, rerr := readback(rb); rerr == nil {
			rec, err = got, nil
		} else {
			_ = s.d.Audit.AppendOutcome(rb, audit.CriticalOutcome{EventID: intent.EventID, Result: audit.CriticalUnknown,
				ReasonCode: "write_outcome_unknown", CompletedAt: s.d.Clock().UTC()})
			return zero, fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, ErrUnavailable)
		}
	}
	if err != nil {
		// Определённый отказ (конфликт ревизии, нет записи, невалидно): состояние не менялось.
		if oerr := s.d.Audit.AppendOutcome(context.WithoutCancel(ctx), audit.CriticalOutcome{EventID: intent.EventID,
			Result: audit.CriticalFailed, ReasonCode: failureCode(err), CompletedAt: s.d.Clock().UTC()}); oerr != nil {
			return zero, fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, oerr)
		}
		return zero, err
	}
	if oerr := s.d.Audit.AppendOutcome(context.WithoutCancel(ctx), audit.CriticalOutcome{EventID: intent.EventID,
		Result: audit.CriticalSucceeded, ResourceRevision: revision(rec), CompletedAt: s.d.Clock().UTC()}); oerr != nil {
		// Состояние уже применено (для включения это безопасное направление), но исход аудита неизвестен.
		return zero, fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, oerr)
	}
	return rec, nil
}

func failureCode(err error) string {
	switch {
	case errors.Is(err, ErrConflict):
		return "revision_conflict"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	default:
		return "invalid"
	}
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(strconv.Itoa(len(p)) + ":" + p))
	}
	return hex.EncodeToString(h.Sum(nil))
}
