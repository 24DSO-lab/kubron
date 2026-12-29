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
// ReconcilePendingKillSwitchDisables resolves pending disable intents only when durable
// control history proves that the corresponding disable transition committed.
func (s *ControlsService) ReconcilePendingKillSwitchDisables(ctx context.Context, limit int) (int, error) {
	if s == nil || s.d.Audit == nil || s.d.DeploymentAuditOrganizationID == "" || limit < 1 || limit > audit.CriticalMaxPending {
		return 0, ErrUnavailable
	}
	scopeReader, ok := s.d.KillSwitches.(interface {
		ScopeByAuditEvent(context.Context, string) (KillSwitchScope, error)
	})
	if !ok {
		return 0, ErrUnavailable
	}
	pending, err := s.d.Audit.ListPending(ctx, s.d.DeploymentAuditOrganizationID, limit)
	if err != nil {
		return 0, ErrUnavailable
	}
	reconciled := 0
	for _, intent := range pending {
		if intent.Action != "autonomy.killswitch.disable" || intent.ResourceType != auditResourceKillSwitch {
			continue
		}
		scope, err := scopeReader.ScopeByAuditEvent(ctx, intent.EventID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return reconciled, ErrUnavailable
		}
		if scope.DeploymentID != s.d.DeploymentID {
			return reconciled, ErrForbidden
		}
		if err := s.reconcileKillSwitchDisableEvent(ctx, scope, intent.EventID); err != nil {
			if errors.Is(err, ErrConflict) {
				continue
			}
			return reconciled, err
		}
		reconciled++
	}
	return reconciled, nil
}

// ReconcilePendingRollouts restores only Critical Audit outcomes whose exact durable
// rollout revision and request digest are proven by the append-only control history.
func (s *ControlsService) ReconcilePendingRollouts(ctx context.Context, limit int) (int, error) {
	if s == nil || s.d.Audit == nil || s.d.DeploymentAuditOrganizationID == "" || limit < 1 || limit > audit.CriticalMaxPending {
		return 0, ErrUnavailable
	}
	scopeReader, ok := s.d.Rollouts.(interface {
		ScopeByAuditEvent(context.Context, string) (RolloutScope, error)
	})
	if !ok {
		return 0, ErrUnavailable
	}
	pending, err := s.d.Audit.ListPending(ctx, s.d.DeploymentAuditOrganizationID, limit)
	if err != nil {
		return 0, ErrUnavailable
	}
	reconciled := 0
	for _, intent := range pending {
		if intent.Action != "autonomy.rollout.set" || intent.ResourceType != auditResourceRollout {
			continue
		}
		scope, err := scopeReader.ScopeByAuditEvent(ctx, intent.EventID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil || scope.DeploymentID != s.d.DeploymentID {
			return reconciled, ErrUnavailable
		}
		current, err := s.d.Rollouts.Read(ctx, scope)
		if err != nil {
			return reconciled, ErrUnavailable
		}
		record, err := s.d.Rollouts.ByEvent(ctx, scope, intent.EventID)
		if err != nil || record.Validate() != nil || record.Revision == 0 ||
			record.Revision > current.Revision || current.Validate() != nil {
			continue
		}
		cfg := record.Config.Canonical()
		wantDigest := digest(scope.Key(), string(cfg.Stage), strconv.FormatUint(record.Revision-1, 10), record.ReasonCode,
			fmt.Sprint(cfg.Actions), fmt.Sprint(cfg.Targets), fmt.Sprint(cfg.Basis), fmt.Sprint(cfg.Stop))
		wantResourceID := "ro-" + digest(scope.Key())[:32]
		if intent.EventID != record.AuditEventID || intent.MutationID != record.AuditEventID ||
			intent.RequestDigest != wantDigest || intent.ActorKind != record.Actor.Kind || intent.ActorID != record.Actor.ID ||
			intent.OrgID != scope.OrganizationID || intent.ClusterID != scope.ClusterID ||
			intent.Action != "autonomy.rollout.set" || intent.ResourceType != auditResourceRollout ||
			intent.ResourceID != wantResourceID || intent.ExpectedRevision != record.Revision-1 {
			return reconciled, audit.ErrOutcomeUnknown
		}
		if outcome, getErr := s.d.Audit.GetOutcome(ctx, scope.OrganizationID, intent.EventID); getErr == nil {
			if outcome.EventID == intent.EventID && outcome.Result == audit.CriticalSucceeded && outcome.ResourceRevision == record.Revision {
				continue
			}
			return reconciled, audit.ErrOutcomeUnknown
		} else if !errors.Is(getErr, audit.ErrCriticalNotFound) {
			return reconciled, audit.ErrOutcomeUnknown
		}
		outcome := audit.CriticalOutcome{EventID: intent.EventID, Result: audit.CriticalSucceeded,
			ResourceRevision: record.Revision, CompletedAt: s.d.Clock().UTC()}
		if err := s.d.Audit.AppendOutcome(context.WithoutCancel(ctx), outcome); err != nil {
			confirmed, confirmErr := s.d.Audit.GetOutcome(context.WithoutCancel(ctx), scope.OrganizationID, intent.EventID)
			if confirmErr != nil || confirmed.EventID != intent.EventID || confirmed.Result != audit.CriticalSucceeded ||
				confirmed.ResourceRevision != record.Revision {
				return reconciled, audit.ErrOutcomeUnknown
			}
		}
		reconciled++
	}
	return reconciled, nil
}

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
	return s.reconcileKillSwitchDisableEvent(ctx, scope, rec.AuditEventID)
}

func (s *ControlsService) reconcileKillSwitchDisableEvent(ctx context.Context, scope KillSwitchScope, eventID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope.DeploymentID != s.d.DeploymentID {
		return ErrForbidden
	}
	current, err := s.d.KillSwitches.Read(ctx, scope)
	if err != nil {
		return ErrUnavailable
	}
	if current.Revision == 0 || current.Active || current.Validate() != nil {
		return ErrConflict
	}
	byEvent, err := s.d.KillSwitches.ByEvent(ctx, scope, eventID)
	if err != nil || byEvent.Scope != scope || byEvent.Active || byEvent.Revision == 0 ||
		byEvent.Revision > current.Revision || byEvent.Validate() != nil {
		return ErrConflict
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
	intent, err := intentReader.GetIntent(ctx, auditOrg, eventID)
	if err != nil {
		return ErrUnavailable
	}
	wantResourceID := "ks-" + digest(scope.Key())[:32]
	wantDigest := digest(scope.Key(), "false", strconv.FormatUint(byEvent.Revision-1, 10), byEvent.ReasonCode)
	if intent.EventID != eventID || intent.MutationID != eventID || intent.RequestDigest != wantDigest ||
		intent.ActorKind != byEvent.Actor.Kind || intent.ActorID != byEvent.Actor.ID || intent.OrgID != auditOrg ||
		intent.ClusterID != scope.ClusterID || intent.Action != "autonomy.killswitch.disable" ||
		intent.ResourceType != auditResourceKillSwitch || intent.ResourceID != wantResourceID ||
		intent.ExpectedRevision != byEvent.Revision-1 {
		return audit.ErrOutcomeUnknown
	}
	if outcome, getErr := s.d.Audit.GetOutcome(ctx, auditOrg, eventID); getErr == nil {
		if outcome.EventID == eventID && outcome.Result == audit.CriticalSucceeded && outcome.ResourceRevision == byEvent.Revision {
			return nil
		}
		return audit.ErrOutcomeUnknown
	} else if !errors.Is(getErr, audit.ErrCriticalNotFound) {
		return audit.ErrOutcomeUnknown
	}
	out := audit.CriticalOutcome{EventID: eventID, Result: audit.CriticalSucceeded,
		ResourceRevision: byEvent.Revision, CompletedAt: s.d.Clock().UTC()}
	if err := s.d.Audit.AppendOutcome(context.WithoutCancel(ctx), out); err == nil {
		return nil
	}
	confirm, confirmErr := s.d.Audit.GetOutcome(context.WithoutCancel(ctx), auditOrg, eventID)
	if confirmErr == nil && confirm.EventID == eventID && confirm.Result == audit.CriticalSucceeded && confirm.ResourceRevision == byEvent.Revision {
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
