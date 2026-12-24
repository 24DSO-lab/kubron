// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/target"
)

// Критичный аудит защищённых мутаций Target и Autonomy (ADR-0038, Lane C п.7).
//
// Порядок для каждой мутации: (1) intent записывается durable, (2) только после его подтверждения выполняется
// мутация, (3) записывается outcome. Если intent записать нельзя, мутация НЕ выполняется (fail closed). Если
// мутация выполнена, а outcome записать не удалось, вызывающий получает audit.ErrOutcomeUnknown, а не успех:
// откатить мутацию уже нельзя, повторять её вслепую запрещено (ADR-0038 п.5), intent остаётся «ожидающим» —
// его увидит ListPending и сверит владелец восстановления. То же для мутации, чей исход хранилище само
// классифицировало как неизвестный (недоступность после попытки): outcome записывается как unknown, а вызывающий
// получает audit.ErrOutcomeUnknown вместе с исходной причиной.
//
// Различаются четыре состояния: отказ до мутации (intent не записан, мутация не вызывалась — ошибка begin);
// мутация, которая точно не состоялась (failed подтверждён — исходная ошибка без изменений); мутация, которая могла
// состояться, но исход не подтверждён (audit.ErrOutcomeUnknown); мутация с подтверждённым outcome succeeded.
//
// Intent и outcome содержат только непрозрачные идентификаторы, вид действия, ожидаемую и итоговую revision и
// SHA-256 канонического запроса: ни имён, ни селекторов, ни ограничений, ни секретов в журнал не попадает.
//
// Обёртки стоят ПОД проверкой полномочий (target.Service авторизует до обращения к Backend) и над
// хранилищем: аудируются только запросы, прошедшие авторизацию. Публикация snapshot'а не
// аудируется: это производный неизменяемый результат разрешения, а не изменение защищённой конфигурации.

const outcomeTimeout = 5 * time.Second

type criticalWriter struct {
	rec   audit.CriticalRecorder
	now   func() time.Time
	newID func(prefix string) (string, error)
}

func newCriticalWriter(rec audit.CriticalRecorder) criticalWriter {
	return criticalWriter{rec: rec, now: time.Now, newID: randomID}
}

func randomID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

// mutation описывает защищаемую мутацию для intent.
type mutation struct {
	actorKind, actorID               string
	orgID, teamID                    string
	action, resourceType, resourceID string
	expected                         uint64
	request                          any // канонизируется и хэшируется; в журнал не попадает
}

// begin записывает intent. Возвращает finish, который обязан быть вызван ровно один раз после мутации.
// Любая ошибка begin — мутацию выполнять нельзя.
//
// finish записывает outcome и возвращает nil только когда исход подтверждён как succeeded или failed: тогда
// вызывающий возвращает результат мутации как есть. Любая иная ошибка finish — итоговая ошибка операции: она
// содержит audit.ErrOutcomeUnknown (и исходную ошибку мутации, если она была), а результат мутации
// вызывающий наружу не отдаёт. Ошибку finish нельзя игнорировать и нельзя превращать в успех.
func (w criticalWriter) begin(ctx context.Context, m mutation) (finish func(err error, revision uint64) error, err error) {
	raw, err := json.Marshal(m.request)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	requestDigest := hex.EncodeToString(sum[:])
	if supplied, ok := audit.CriticalRequestDigest(ctx); ok {
		requestDigest = supplied
	}
	eventID, err := w.newID("ev-")
	if err != nil {
		return nil, err
	}
	mutationID, err := w.newID("mut-")
	if err != nil {
		return nil, err
	}
	in := audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: requestDigest,
		ActorKind: m.actorKind, ActorID: m.actorID, OrgID: m.orgID, TeamID: m.teamID,
		Action: m.action, ResourceType: m.resourceType, ResourceID: m.resourceID,
		ExpectedRevision: m.expected, OccurredAt: w.now(),
	}
	if err := w.rec.AppendIntent(ctx, in); err != nil {
		return nil, err
	}
	return func(mutErr error, revision uint64) error {
		result, reason := classifyOutcome(mutErr)
		if result != audit.CriticalSucceeded {
			revision = 0
		}
		// Запрос мог быть отменён уже после мутации: исход всё равно нужно записать, но не бесконечно долго.
		octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcomeTimeout)
		defer cancel()
		aerr := w.rec.AppendOutcome(octx, audit.CriticalOutcome{
			EventID: eventID, Result: result, ResourceRevision: revision, ReasonCode: reason, CompletedAt: w.now(),
		})
		switch {
		case aerr != nil:
			// Outcome не подтверждён: мутация могла состояться. Intent остаётся pending для сверки; успех не
			// сообщаем, мутацию не повторяем.
			unknown := fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, aerr)
			if mutErr != nil {
				return errors.Join(unknown, mutErr)
			}
			return unknown
		case result == audit.CriticalUnknown:
			// Хранилище не доказало ни успех, ни неудачу: outcome unknown записан, но вызывающему он тоже
			// неизвестен — отдаём ErrOutcomeUnknown, а не обычную ошибку хранилища.
			return errors.Join(fmt.Errorf("%w: %s", audit.ErrOutcomeUnknown, reason), mutErr)
		}
		return nil
	}, nil
}

// settle сводит результат мутации с результатом записи её outcome. Подтверждённый исход (finish вернул nil) —
// результат и ошибка мутации как есть. Иначе наружу уходит только ошибка finish (audit.ErrOutcomeUnknown): значение,
// которое вернула мутация, не отдаётся, чтобы неподтверждённая мутация не выглядела успешной.
func settle[T any](finish func(error, uint64) error, out T, mutErr error, revision uint64) (T, error) {
	if ferr := finish(mutErr, revision); ferr != nil {
		var zero T
		return zero, ferr
	}
	return out, mutErr
}

// classifyOutcome отделяет «точно не выполнено» от «исход неизвестен»: только Unknown требует сверки.
func classifyOutcome(err error) (audit.CriticalResult, string) {
	switch {
	case err == nil:
		return audit.CriticalSucceeded, "ok"
	case errors.Is(err, target.ErrNotFound), errors.Is(err, autonomy.ErrNotFound):
		return audit.CriticalFailed, "not_found"
	case errors.Is(err, target.ErrStaleRevision), errors.Is(err, target.ErrAlreadyExists), errors.Is(err, autonomy.ErrConflict):
		return audit.CriticalFailed, "conflict"
	case errors.Is(err, target.ErrInvalid), errors.Is(err, autonomy.ErrInvalid):
		return audit.CriticalFailed, "invalid"
	case errors.Is(err, target.ErrForbidden), errors.Is(err, autonomy.ErrForbidden):
		return audit.CriticalFailed, "forbidden"
	default:
		return audit.CriticalUnknown, "unavailable" // недоступность хранилища: мутация могла примениться
	}
}

// ---------- Target ----------

// groupOwnerLookup — возможность backend'а Target вернуть владельца группы без проверки видимости (запрос
// Update/Deactivate его не содержит, а intent обязан его записать). Её реализуют File и PostgreSQL backend'ы.
type groupOwnerLookup interface {
	GroupOwner(ctx context.Context, id string) (target.OwnerScope, error)
}

type auditedTarget struct {
	target.Backend
	owners groupOwnerLookup
	w      criticalWriter
}

// NewAuditedTargetBackend оборачивает target.Backend критичным аудитом мутаций групп (create/update/deactivate).
// Backend без GroupOwner отклоняется сразу: неаудируемую мутацию «по умолчанию» не допускаем.
func NewAuditedTargetBackend(inner target.Backend, rec audit.CriticalRecorder) (target.Backend, error) {
	owners, ok := inner.(groupOwnerLookup)
	if !ok || rec == nil {
		return nil, target.ErrUnavailable
	}
	return auditedTarget{Backend: inner, owners: owners, w: newCriticalWriter(rec)}, nil
}

func teamOf(o target.OwnerScope) string {
	if o.Kind == target.OwnerTeam {
		return o.TeamID
	}
	return ""
}

func (a auditedTarget) intent(owner target.OwnerScope, actor target.Actor, action target.AdminAction, id string, expected uint64, request any) mutation {
	return mutation{
		actorKind: string(actor.Kind), actorID: actor.ID, orgID: owner.OrgID, teamID: teamOf(owner),
		action: string(action), resourceType: "target_group", resourceID: id, expected: expected, request: request,
	}
}

// CreateGroup реализует target.Backend.
func (a auditedTarget) CreateGroup(ctx context.Context, g target.Group) (target.Group, error) {
	finish, err := a.w.begin(ctx, a.intent(g.Owner, g.CreatedBy, target.AdminGroupCreate, g.ID, 0, g))
	if err != nil {
		return target.Group{}, mapTargetAuditErr(err)
	}
	out, err := a.Backend.CreateGroup(ctx, g)
	return settle(finish, out, err, out.Revision)
}

// UpdateGroup реализует target.Backend.
func (a auditedTarget) UpdateGroup(ctx context.Context, req target.UpdateGroupRequest) (target.Group, error) {
	owner, err := a.owners.GroupOwner(ctx, req.ID)
	if err != nil {
		return target.Group{}, err // нет группы (или недоступно): мутации нет — аудировать нечего
	}
	finish, err := a.w.begin(ctx, a.intent(owner, req.Actor, target.AdminGroupUpdate, req.ID, req.ExpectedRevision, req))
	if err != nil {
		return target.Group{}, mapTargetAuditErr(err)
	}
	out, err := a.Backend.UpdateGroup(ctx, req)
	return settle(finish, out, err, out.Revision)
}

// DeactivateGroup реализует target.Backend.
func (a auditedTarget) DeactivateGroup(ctx context.Context, req target.DeactivateGroupRequest) (target.Group, error) {
	owner, err := a.owners.GroupOwner(ctx, req.ID)
	if err != nil {
		return target.Group{}, err
	}
	finish, err := a.w.begin(ctx, a.intent(owner, req.Actor, target.AdminGroupDeactivate, req.ID, req.ExpectedRevision, req))
	if err != nil {
		return target.Group{}, mapTargetAuditErr(err)
	}
	out, err := a.Backend.DeactivateGroup(ctx, req)
	return settle(finish, out, err, out.Revision)
}

// mapTargetAuditErr: некорректный intent (значения не проходят правила журнала) — ErrInvalid, любой сбой записи
// — ErrUnavailable. Текст причины наружу не уходит.
func mapTargetAuditErr(err error) error {
	if errors.Is(err, audit.ErrCriticalInvalid) {
		return target.ErrInvalid
	}
	return target.ErrUnavailable
}

// ---------- Autonomy ----------

type auditedAutonomy struct {
	autonomyRepos
	w          criticalWriter
	idempotent bool
}

// newAuditedAutonomyRepos оборачивает репозитории Autonomy критичным аудитом мутаций Policy/Profile/Binding.
func newAuditedAutonomyRepos(inner autonomyRepos, rec audit.CriticalRecorder) (autonomyRepos, error) {
	return newAuditedAutonomyReposWithIDsAndClock(inner, rec, nil, nil)
}

func newAuditedAutonomyReposWithIDsAndClock(inner autonomyRepos, rec audit.CriticalRecorder, ids autonomy.IDGenerator, clock func() time.Time) (autonomyRepos, error) {
	if inner == nil || rec == nil {
		return nil, autonomy.ErrUnavailable
	}
	writer := newCriticalWriter(rec)
	if ids != nil {
		writer.newID = ids.NewID
	}
	if clock != nil {
		writer.now = clock
	}
	return auditedAutonomy{autonomyRepos: inner, w: writer, idempotent: ids != nil}, nil
}

func autonomyIntent(o autonomy.OwnerScope, actorKind, actorID, action, resourceType, id string, expected uint64, request any) mutation {
	return mutation{
		actorKind: actorKind, actorID: actorID, orgID: o.OrganizationID, teamID: o.TeamID,
		action: action, resourceType: resourceType, resourceID: id, expected: expected, request: request,
	}
}

func mapAutonomyAuditErr(err error) error {
	switch {
	case errors.Is(err, audit.ErrCriticalInvalid):
		return autonomy.ErrInvalid
	case errors.Is(err, audit.ErrCriticalConflict):
		return autonomy.ErrConflict
	default:
		return autonomy.ErrUnavailable
	}
}

func normalizeAutonomyProvenance(p autonomy.Provenance) autonomy.Provenance {
	p.CreatedAt = p.CreatedAt.UTC().Round(0)
	p.UpdatedAt = p.UpdatedAt.UTC().Round(0)
	return p
}

func sameAutonomyPolicy(a, b autonomy.Policy) bool {
	a.Provenance = normalizeAutonomyProvenance(a.Provenance)
	b.Provenance = normalizeAutonomyProvenance(b.Provenance)
	return reflect.DeepEqual(a, b)
}

func sameAutonomyProfile(a, b autonomy.Profile) bool {
	a.Provenance = normalizeAutonomyProvenance(a.Provenance)
	b.Provenance = normalizeAutonomyProvenance(b.Provenance)
	return reflect.DeepEqual(a, b)
}

func sameAutonomyBinding(a, b autonomy.Binding) bool {
	a.Provenance = normalizeAutonomyProvenance(a.Provenance)
	b.Provenance = normalizeAutonomyProvenance(b.Provenance)
	return reflect.DeepEqual(a, b)
}

// Policy

func (a auditedAutonomy) CreatePolicy(ctx context.Context, v autonomy.Policy) error {
	finish, err := a.w.begin(ctx, autonomyIntent(v.Owner, v.Provenance.CreatedByKind, v.Provenance.CreatedByID, "autonomy-policy-create", "autonomy_policy", v.ID, 0, v))
	if err != nil {
		return mapAutonomyAuditErr(err)
	}
	err = a.autonomyRepos.CreatePolicy(ctx, v)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetPolicy(ctx, v.Owner, v.ID); readErr == nil && sameAutonomyPolicy(current, v) {
			err = nil
		}
	}
	_, err = settle(finish, struct{}{}, err, v.Revision)
	return err
}

func (a auditedAutonomy) UpdatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Policy) (autonomy.Policy, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, next.Provenance.UpdatedByKind, next.Provenance.UpdatedByID, "autonomy-policy-update", "autonomy_policy", id, expected, next))
	if err != nil {
		return autonomy.Policy{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.UpdatePolicy(ctx, o, id, expected, next)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetPolicy(ctx, o, id); readErr == nil && sameAutonomyPolicy(current, next) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}

func (a auditedAutonomy) DeactivatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Policy, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, meta.ActorKind, meta.ActorID, "autonomy-policy-deactivate", "autonomy_policy", id, expected, meta))
	if err != nil {
		return autonomy.Policy{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.DeactivatePolicy(ctx, o, id, expected, meta)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetPolicy(ctx, o, id); readErr == nil && current.Revision == expected+1 && current.Lifecycle == autonomy.Deactivated && current.Provenance.UpdatedByKind == meta.ActorKind && current.Provenance.UpdatedByID == meta.ActorID && current.Provenance.UpdatedAt.Equal(meta.At) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}

// Profile

func (a auditedAutonomy) CreateProfile(ctx context.Context, v autonomy.Profile) error {
	finish, err := a.w.begin(ctx, autonomyIntent(v.Owner, v.Provenance.CreatedByKind, v.Provenance.CreatedByID, "autonomy-profile-create", "autonomy_profile", v.ID, 0, v))
	if err != nil {
		return mapAutonomyAuditErr(err)
	}
	err = a.autonomyRepos.CreateProfile(ctx, v)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetProfile(ctx, v.Owner, v.ID); readErr == nil && sameAutonomyProfile(current, v) {
			err = nil
		}
	}
	_, err = settle(finish, struct{}{}, err, v.Revision)
	return err
}

func (a auditedAutonomy) UpdateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Profile) (autonomy.Profile, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, next.Provenance.UpdatedByKind, next.Provenance.UpdatedByID, "autonomy-profile-update", "autonomy_profile", id, expected, next))
	if err != nil {
		return autonomy.Profile{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.UpdateProfile(ctx, o, id, expected, next)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetProfile(ctx, o, id); readErr == nil && sameAutonomyProfile(current, next) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}

func (a auditedAutonomy) DeactivateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Profile, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, meta.ActorKind, meta.ActorID, "autonomy-profile-deactivate", "autonomy_profile", id, expected, meta))
	if err != nil {
		return autonomy.Profile{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.DeactivateProfile(ctx, o, id, expected, meta)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetProfile(ctx, o, id); readErr == nil && current.Revision == expected+1 && current.Lifecycle == autonomy.Deactivated && current.Provenance.UpdatedByKind == meta.ActorKind && current.Provenance.UpdatedByID == meta.ActorID && current.Provenance.UpdatedAt.Equal(meta.At) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}

// Binding

func (a auditedAutonomy) CreateBinding(ctx context.Context, v autonomy.Binding) error {
	finish, err := a.w.begin(ctx, autonomyIntent(v.Owner, v.Provenance.CreatedByKind, v.Provenance.CreatedByID, "autonomy-binding-create", "autonomy_binding", v.ID, 0, v))
	if err != nil {
		return mapAutonomyAuditErr(err)
	}
	err = a.autonomyRepos.CreateBinding(ctx, v)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetBinding(ctx, v.Owner, v.ID); readErr == nil && sameAutonomyBinding(current, v) {
			err = nil
		}
	}
	_, err = settle(finish, struct{}{}, err, v.Revision)
	return err
}

func (a auditedAutonomy) UpdateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Binding) (autonomy.Binding, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, next.Provenance.UpdatedByKind, next.Provenance.UpdatedByID, "autonomy-binding-update", "autonomy_binding", id, expected, next))
	if err != nil {
		return autonomy.Binding{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.UpdateBinding(ctx, o, id, expected, next)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetBinding(ctx, o, id); readErr == nil && sameAutonomyBinding(current, next) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}

func (a auditedAutonomy) DeactivateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Binding, error) {
	finish, err := a.w.begin(ctx, autonomyIntent(o, meta.ActorKind, meta.ActorID, "autonomy-binding-deactivate", "autonomy_binding", id, expected, meta))
	if err != nil {
		return autonomy.Binding{}, mapAutonomyAuditErr(err)
	}
	out, err := a.autonomyRepos.DeactivateBinding(ctx, o, id, expected, meta)
	if a.idempotent && errors.Is(err, autonomy.ErrConflict) {
		if current, readErr := a.GetBinding(ctx, o, id); readErr == nil && current.Revision == expected+1 && current.Lifecycle == autonomy.Deactivated && current.Provenance.UpdatedByKind == meta.ActorKind && current.Provenance.UpdatedByID == meta.ActorID && current.Provenance.UpdatedAt.Equal(meta.At) {
			out, err = current, nil
		}
	}
	return settle(finish, out, err, out.Revision)
}
