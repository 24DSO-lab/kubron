// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

// Kill Switch (ADR-0073 §4, Phase 6 Lane C).
//
// Kill Switch — отдельный deny-only control. Он никогда не создаёт разрешений и не ослабляет Policy, Grant,
// Approval, RBAC или Action allowlist: единственный результат его проверки — «запрещено» либо «этот control
// не запрещает». Второе НЕ является разрешением на dispatch.
//
// Источник истины — только authoritative durable хранилище (в Web: PostgreSQL), общее для всех пользователей,
// веб-сессий и реплик. Здесь описаны только типы и порты: процесс, App и вид сессии никогда не владеют состоянием
// и не кэшируют его как источник решения. Любая ошибка, таймаут, неоднозначный или неполный ответ хранилища —
// запрет (fail closed).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

var (
	// ErrKillSwitchActive — применимый к dispatch Kill Switch активен: dispatch запрещён.
	ErrKillSwitchActive = errors.New("autonomy: kill switch is active")
	// ErrKillSwitchStale — наблюдавшаяся ранее ревизия control-состояния уже не актуальна: решение устарело.
	ErrKillSwitchStale = errors.New("autonomy: kill switch revision is stale")
	// ErrControlsUnproven — применимость или актуальность control-состояния доказать нельзя
	// (неполный/неоднозначный ответ, неизвестный scope): dispatch запрещён.
	ErrControlsUnproven = errors.New("autonomy: dispatch controls could not be proven current")
)

// KillScopeKind — зона действия Kill Switch (обязательные scope ADR-0073 §4 п.2).
type KillScopeKind string

const (
	// KillScopeGlobal — весь deployment (control plane) целиком.
	KillScopeGlobal KillScopeKind = "global"
	// KillScopeOrganization — одна Organization.
	KillScopeOrganization KillScopeKind = "organization"
	// KillScopeCluster — один кластер одной Organization.
	KillScopeCluster KillScopeKind = "cluster"
	// KillScopeAction — точные Action ID + Version (в пределах deployment либо tenant-owned Action Organization).
	KillScopeAction KillScopeKind = "action"
)

// KillSwitchScope идентифицирует зону Kill Switch. Нулевое значение невалидно.
//
// DeploymentID — доверенный идентификатор deployment (его задаёт композиция сервера, а не клиент или trigger).
// Совпадение только точное: префиксов, wildcard и сопоставления по имени нет.
type KillSwitchScope struct {
	Kind           KillScopeKind
	DeploymentID   string
	OrganizationID string // organization, cluster; для action — владелец tenant-owned Action, пусто у серверного Action
	ClusterID      string // только cluster
	ActionID       string // только action
	ActionVersion  uint64 // только action; > 0
}

// Validate проверяет scope: обязательные поля вида заданы, лишние пусты.
func (s KillSwitchScope) Validate() error {
	if !validID(s.DeploymentID) {
		return invalid("KillSwitchScope.DeploymentID")
	}
	switch s.Kind {
	case KillScopeGlobal:
		if s.OrganizationID != "" || s.ClusterID != "" || s.ActionID != "" || s.ActionVersion != 0 {
			return invalid("KillSwitchScope.Global")
		}
	case KillScopeOrganization:
		if !validID(s.OrganizationID) || s.ClusterID != "" || s.ActionID != "" || s.ActionVersion != 0 {
			return invalid("KillSwitchScope.Organization")
		}
	case KillScopeCluster:
		if !validID(s.OrganizationID) || !validID(s.ClusterID) || s.ActionID != "" || s.ActionVersion != 0 {
			return invalid("KillSwitchScope.Cluster")
		}
	case KillScopeAction:
		if !validID(s.ActionID) || s.ActionVersion == 0 || s.ClusterID != "" ||
			(s.OrganizationID != "" && !validID(s.OrganizationID)) {
			return invalid("KillSwitchScope.Action")
		}
	default:
		return invalid("KillSwitchScope.Kind")
	}
	return nil
}

// rank — порядок захвата блокировок (ADR-0073/контракт §10.10.1): deployment → Organization → Cluster → Action.
func (s KillSwitchScope) rank() int {
	switch s.Kind {
	case KillScopeGlobal:
		return 0
	case KillScopeOrganization:
		return 1
	case KillScopeCluster:
		return 2
	default:
		return 3
	}
}

// Key — каноническая версионированная кодировка scope (v1). Длина-префикс исключает неоднозначность склейки.
func (s KillSwitchScope) Key() string {
	return canonicalKey("ks1", string(s.Kind), s.DeploymentID, s.OrganizationID, s.ClusterID, s.ActionID,
		strconv.FormatUint(s.ActionVersion, 10))
}

// LockRank возвращает порядок захвата блокировок для scope (deployment → Organization → Cluster → Action).
func (s KillSwitchScope) LockRank() int { return s.rank() }

func canonicalKey(parts ...string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "/"
		}
		out += strconv.Itoa(len(p)) + ":" + p
	}
	return out
}

// ValidReasonCode проверяет безопасный код причины: a-z0-9._-, до 64 символов, без свободного текста.
func ValidReasonCode(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// KillSwitchRecord — версионированное состояние scope. Тот же тип описывает запись неудаляемой истории:
// запись N — состояние scope после перехода N. Revision == 0 — scope ни разу не менялся (строки нет): выключен.
type KillSwitchRecord struct {
	Scope        KillSwitchScope
	Active       bool
	Revision     uint64
	Actor        Actor
	At           time.Time // серверное время фиксации (часы БД), не клиента
	ReasonCode   string
	AuditEventID string // ссылка на Critical Audit intent/outcome этого перехода
}

// Validate проверяет запись. Revision == 0 допустим только для «ни разу не менялся».
func (r KillSwitchRecord) Validate() error {
	if err := r.Scope.Validate(); err != nil {
		return err
	}
	if r.Revision == 0 {
		if r.Active || r.Actor != (Actor{}) || !r.At.IsZero() || r.ReasonCode != "" || r.AuditEventID != "" {
			return invalid("KillSwitchRecord.Initial")
		}
		return nil
	}
	if !validID(r.Actor.Kind) || !validID(r.Actor.ID) || r.At.IsZero() || !ValidReasonCode(r.ReasonCode) ||
		!validID(r.AuditEventID) {
		return invalid("KillSwitchRecord")
	}
	return nil
}

// KillSwitchCommand — один переход состояния. Actor и EventID заполняет сервис из серверной сессии;
// время фиксирует хранилище.
type KillSwitchCommand struct {
	Scope            KillSwitchScope
	Active           bool
	ExpectedRevision uint64 // CAS: 0 — первое создание scope
	Actor            Actor
	ReasonCode       string
	EventID          string // ключ идемпотентности и ссылка на Critical Audit
}

// Validate проверяет команду до обращения к хранилищу.
func (c KillSwitchCommand) Validate() error {
	if err := c.Scope.Validate(); err != nil {
		return err
	}
	if c.Actor.Kind != ActorUser || !validID(c.Actor.ID) || !ValidReasonCode(c.ReasonCode) || !validID(c.EventID) {
		return invalid("KillSwitchCommand")
	}
	return nil
}

// KillSwitchStore — authoritative хранилище Kill Switch. Реализация обязана:
//   - быть общей для всех сессий и реплик и durable (рестарт состояние не сбрасывает);
//   - сериализовать записи и проверки dispatch одним порядком блокировок по scope, включая scope без строки;
//   - вести неудаляемую историю с монотонной ревизией, одинаковую транзакцию для head и записи истории;
//   - любую ошибку, таймаут и неподтверждённый commit возвращать как ErrUnavailable без текста драйвера.
type KillSwitchStore interface {
	// Apply применяет переход с CAS по ExpectedRevision. Повтор той же команды (тот же EventID и содержимое)
	// возвращает уже зафиксированную запись; тот же EventID с другим содержимым — ErrConflict.
	Apply(ctx context.Context, cmd KillSwitchCommand) (KillSwitchRecord, error)
	// Read возвращает актуальное состояние scope (Revision 0 — ни разу не менялся).
	Read(ctx context.Context, scope KillSwitchScope) (KillSwitchRecord, error)
	// ByEvent читает переход по EventID (ErrNotFound, если такого нет): так разрешается неоднозначный commit.
	ByEvent(ctx context.Context, scope KillSwitchScope, eventID string) (KillSwitchRecord, error)
	// History возвращает переходы с revision > after от старых к новым (limit 1..500).
	History(ctx context.Context, scope KillSwitchScope, after uint64, limit int) ([]KillSwitchRecord, error)
}

// DispatchFacts — ДОВЕРЕННЫЙ контекст конкретного Run/Step, по которому определяются применимые ограничители.
//
// Все поля обязаны браться из committed Plan и серверной записи Run/Step, а не из trigger payload, имени,
// метки или клиентского запроса. Поле, которое установить нельзя, не заполняется «по умолчанию»:
// такой контекст не проходит Validate, а значит dispatch запрещён.
type DispatchFacts struct {
	DeploymentID  string
	Organization  string
	Cluster       string
	ActionID      string
	ActionVersion uint64
	// ActionOwnerOrganization — владелец tenant-owned Action; пусто у Action серверного каталога.
	ActionOwnerOrganization string
	// Target — точная неизменяемая identity цели (для rollout).
	Target TargetRef
	// ProfileID/ProfileRevision — Profile и его ревизия, зафиксированные в committed Plan (для rollout).
	ProfileID       string
	ProfileRevision uint64
}

// Validate проверяет полноту контекста.
func (f DispatchFacts) Validate() error {
	if !validID(f.DeploymentID) || !validID(f.Organization) || !validID(f.Cluster) ||
		!validID(f.ActionID) || f.ActionVersion == 0 ||
		(f.ActionOwnerOrganization != "" && !validID(f.ActionOwnerOrganization)) ||
		!validID(f.ProfileID) || f.ProfileRevision == 0 {
		return fmt.Errorf("%w: DispatchFacts", ErrControlsUnproven)
	}
	if err := f.Target.Validate(); err != nil || f.Target.ClusterID != f.Cluster {
		return fmt.Errorf("%w: DispatchFacts.Target", ErrControlsUnproven)
	}
	return nil
}

// KillScopes возвращает ВСЕ применимые Kill Switch scope в детерминированном порядке блокировок:
// deployment, Organization, Cluster, Action. Решение по ним объединяется логическим OR.
func (f DispatchFacts) KillScopes() ([]KillSwitchScope, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return []KillSwitchScope{
		{Kind: KillScopeGlobal, DeploymentID: f.DeploymentID},
		{Kind: KillScopeOrganization, DeploymentID: f.DeploymentID, OrganizationID: f.Organization},
		{Kind: KillScopeCluster, DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster},
		{Kind: KillScopeAction, DeploymentID: f.DeploymentID, OrganizationID: f.ActionOwnerOrganization,
			ActionID: f.ActionID, ActionVersion: f.ActionVersion},
	}, nil
}
