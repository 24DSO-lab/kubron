// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

// Сервисный слой Autonomy: единственный путь мутаций Policy, Profile и Binding. Он добавляет к репозиториям то,
// чего они сами не знают:
//
//   - авторизацию владельца (Access) ДО чтения агрегата, ДО записи audit intent и ДО репозитория: чужой или
//     неизвестный владелец получает ErrForbidden, и ни существование агрегата, ни его содержимое не раскрываются;
//   - серверное происхождение: actor берётся только из аргумента, который вызывающий слой заполняет из серверной
//     сессии (как в Target), а ID, Revision, Lifecycle и Provenance строит сервис — значения клиента игнорируются;
//   - единую границу ошибок: текст чужих ошибок наружу не передаётся, а audit.ErrOutcomeUnknown не маскируется
//     (мутация могла состояться, её нельзя повторять вслепую, ADR-0038 п.5).
//
// CAS по ExpectedRevision, tombstone-деактивация, неизменяемость owner и tenant-изоляция остаются на
// lifecycle-функциях и репозиториях. Сервис не даёт прав на выполнение действий: Autonomy-политика только
// ограничивает, а не разрешает (ADR-0056/0057).

// ActorUser — единственный вид actor'а, который вправе изменять Autonomy-объекты.
const ActorUser = "user"

// Actor — действующий субъект. Заполняется вызывающим слоем из серверной сессии, а не из тела запроса.
type Actor struct {
	Kind string
	ID   string
}

// AdminAction — защищаемое действие; нужно журналу и адаптерам Access, чтобы различать причины отказа.
type AdminAction string

const (
	AdminPolicyCreate      AdminAction = "autonomy-policy-create"
	AdminPolicyUpdate      AdminAction = "autonomy-policy-update"
	AdminPolicyDeactivate  AdminAction = "autonomy-policy-deactivate"
	AdminProfileCreate     AdminAction = "autonomy-profile-create"
	AdminProfileUpdate     AdminAction = "autonomy-profile-update"
	AdminProfileDeactivate AdminAction = "autonomy-profile-deactivate"
	AdminBindingCreate     AdminAction = "autonomy-binding-create"
	AdminBindingUpdate     AdminAction = "autonomy-binding-update"
	AdminBindingDeactivate AdminAction = "autonomy-binding-deactivate"
)

// Access решает, вправе ли actor изменять Autonomy-объекты данного владельца. Требования к реализации:
// ErrForbidden для чужой, неизвестной и недоступной actor'у Organization/Team (ответы неразличимы);
// ErrUnavailable, если источник прав недоступен (fail closed). Owner в запросе — предмет проверки, а не доказательство.
type Access interface {
	AuthorizeAdmin(ctx context.Context, actor Actor, owner OwnerScope, action AdminAction) error
}

// Repos — репозитории, через которые сервис пишет. В production это обёртки с критичным аудитом.
type Repos interface {
	PolicyRepository
	ProfileRepository
	BindingRepository
}

// Clock возвращает текущее время.
type Clock func() time.Time

// IDGenerator выдаёт идентификаторы новых агрегатов: prefix-<hex>.
type IDGenerator interface {
	NewID(prefix string) (string, error)
}

// RandomIDs — IDGenerator на crypto/rand.
type RandomIDs struct{}

// NewID реализует IDGenerator.
func (RandomIDs) NewID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrUnavailable
	}
	return prefix + "-" + hex.EncodeToString(b[:]), nil
}

// Deps — зависимости Service. Repos и Access обязательны.
type Reader interface {
	PolicyLister
	ProfileLister
	BindingLister
}

// BoundedReader is implemented by stores that can limit work before decoding
// persisted configuration. Application reads that require strict response caps
// must use this interface instead of loading an unbounded list first.
type BoundedReader interface {
	ListPoliciesBounded(context.Context, OwnerScope, bool, int) ([]Policy, bool, error)
	ListProfilesBounded(context.Context, OwnerScope, bool, int) ([]Profile, bool, error)
	ListBindingsBounded(context.Context, OwnerScope, bool, int) ([]Binding, bool, error)
}

type Deps struct {
	Repos  Repos
	Reader Reader
	Access Access
	Clock  Clock
	IDs    IDGenerator
}

// Service — use cases изменения Autonomy-объектов.
type Service struct {
	repos  Repos
	reader Reader
	access Access
	clock  Clock
	ids    IDGenerator
}

// NewService проверяет зависимости.
func NewService(d Deps) (*Service, error) {
	if d.Repos == nil || d.Access == nil {
		return nil, invalid("Deps")
	}
	s := &Service{repos: d.Repos, reader: d.Reader, access: d.Access, clock: d.Clock, ids: d.IDs}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.ids == nil {
		s.ids = RandomIDs{}
	}
	return s, nil
}

// PolicyInput — изменяемое содержимое Policy. Остальное (ID, Owner после создания, Revision, Lifecycle,
// Provenance) клиент задать не может.
type PolicyInput struct {
	Scope       ScopeRef
	Constraints Constraints
}

// ProfileInput — изменяемое содержимое Profile.
type ProfileInput struct {
	Constraints Constraints
}

// BindingInput — изменяемое содержимое Binding.
type BindingInput struct {
	ProfileID string
	Scope     ScopeRef
}

// begin выполняет общую часть: actor → владелец → авторизация. Вызывается первой, до любого чтения и записи.
func (s *Service) begin(ctx context.Context, actor Actor, owner OwnerScope, action AdminAction) error {
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	if actor.Kind != ActorUser || !validID(actor.ID) {
		return ErrForbidden
	}
	if owner.Validate() != nil {
		return ErrForbidden // некорректный владелец неотличим от чужого
	}
	return normalizeAccess(s.access.AuthorizeAdmin(ctx, actor, owner, action))
}

func (s *Service) meta(actor Actor, expected uint64) MutationMeta {
	return MutationMeta{ExpectedRevision: expected, ActorKind: actor.Kind, ActorID: actor.ID, At: s.clock().UTC().Round(0)}
}

func (s *Service) newID(prefix string) (string, error) {
	id, err := s.ids.NewID(prefix)
	if err != nil || !validID(id) {
		return "", ErrUnavailable
	}
	return id, nil
}

// ListPolicies reads the server-owned Policy facts used by trusted Plan discovery.
// Callers must authorize the concrete Target/Cluster before requesting these facts; this is
// an internal read surface and is not exposed as an application or RPC method.
func (s *Service) ListPolicies(ctx context.Context, owner OwnerScope, includeDeactivated bool) ([]Policy, error) {
	if s == nil || s.reader == nil || ctx.Err() != nil || owner.Validate() != nil {
		return nil, ErrUnavailable
	}
	return s.reader.ListPolicies(ctx, owner, includeDeactivated)
}

func (s *Service) ListProfiles(ctx context.Context, owner OwnerScope, includeDeactivated bool) ([]Profile, error) {
	if s == nil || s.reader == nil || ctx.Err() != nil || owner.Validate() != nil {
		return nil, ErrUnavailable
	}
	return s.reader.ListProfiles(ctx, owner, includeDeactivated)
}

func (s *Service) ListBindings(ctx context.Context, owner OwnerScope, includeDeactivated bool) ([]Binding, error) {
	if s == nil || s.reader == nil || ctx.Err() != nil || owner.Validate() != nil {
		return nil, ErrUnavailable
	}
	return s.reader.ListBindings(ctx, owner, includeDeactivated)
}

// ListPoliciesBounded returns a complete collection only when its size is within limit.
func (s *Service) ListPoliciesBounded(ctx context.Context, owner OwnerScope, includeDeactivated bool, limit int) ([]Policy, bool, error) {
	reader, ok := s.boundedReader(ctx, owner, limit)
	if !ok {
		return nil, false, ErrUnavailable
	}
	return reader.ListPoliciesBounded(ctx, owner, includeDeactivated, limit)
}

// ListProfilesBounded returns a complete collection only when its size is within limit.
func (s *Service) ListProfilesBounded(ctx context.Context, owner OwnerScope, includeDeactivated bool, limit int) ([]Profile, bool, error) {
	reader, ok := s.boundedReader(ctx, owner, limit)
	if !ok {
		return nil, false, ErrUnavailable
	}
	return reader.ListProfilesBounded(ctx, owner, includeDeactivated, limit)
}

// ListBindingsBounded returns a complete collection only when its size is within limit.
func (s *Service) ListBindingsBounded(ctx context.Context, owner OwnerScope, includeDeactivated bool, limit int) ([]Binding, bool, error) {
	reader, ok := s.boundedReader(ctx, owner, limit)
	if !ok {
		return nil, false, ErrUnavailable
	}
	return reader.ListBindingsBounded(ctx, owner, includeDeactivated, limit)
}

func (s *Service) boundedReader(ctx context.Context, owner OwnerScope, limit int) (BoundedReader, bool) {
	if s == nil || s.reader == nil || ctx.Err() != nil || owner.Validate() != nil || limit < 1 {
		return nil, false
	}
	reader, ok := s.reader.(BoundedReader)
	return reader, ok
}

// ---------- Policy ----------

// CreatePolicy создаёт Policy в области owner. Возвращает созданный агрегат (Revision 1, Active).
func (s *Service) CreatePolicy(ctx context.Context, actor Actor, owner OwnerScope, in PolicyInput) (Policy, error) {
	if err := s.begin(ctx, actor, owner, AdminPolicyCreate); err != nil {
		return Policy{}, err
	}
	id, err := s.newID("pol")
	if err != nil {
		return Policy{}, err
	}
	prov, err := NewProvenance(actor.Kind, actor.ID, s.clock())
	if err != nil {
		return Policy{}, normalize(err)
	}
	v := Policy{ID: id, Owner: owner, Scope: in.Scope, Constraints: in.Constraints, Revision: 1, Lifecycle: Active, Provenance: prov}
	if err := v.Validate(); err != nil {
		return Policy{}, normalize(err)
	}
	if err := s.repos.CreatePolicy(ctx, v); err != nil {
		return Policy{}, normalize(err)
	}
	return v, nil
}

// UpdatePolicy меняет Scope и Constraints по CAS. Owner, ID и Provenance.Created* неизменяемы.
func (s *Service) UpdatePolicy(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64, in PolicyInput) (Policy, error) {
	if err := s.begin(ctx, actor, owner, AdminPolicyUpdate); err != nil {
		return Policy{}, err
	}
	cur, err := s.repos.GetPolicy(ctx, owner, id)
	if err != nil {
		return Policy{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Active && cur.Scope == in.Scope && reflect.DeepEqual(cur.Constraints, in.Constraints) && sameMutationActor(cur.Provenance, actor, s.clock()) {
		return cur, nil // exact same-key retry after a confirmed update
	}
	next := cur
	next.Scope, next.Constraints = in.Scope, in.Constraints
	upd, err := ApplyPolicyUpdate(cur, next, s.meta(actor, expected))
	if err != nil {
		return Policy{}, normalize(err)
	}
	out, err := s.repos.UpdatePolicy(ctx, owner, id, expected, upd)
	if err != nil {
		return Policy{}, normalize(err)
	}
	return out, nil
}

// DeactivatePolicy выполняет tombstone-деактивацию по CAS.
func (s *Service) DeactivatePolicy(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64) (Policy, error) {
	if err := s.begin(ctx, actor, owner, AdminPolicyDeactivate); err != nil {
		return Policy{}, err
	}
	meta := s.meta(actor, expected)
	cur, err := s.repos.GetPolicy(ctx, owner, id)
	if err != nil {
		return Policy{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Deactivated && sameMutationMeta(cur.Provenance, meta) {
		return cur, nil // exact same-key retry after a confirmed deactivation
	}
	if _, err := DeactivatePolicy(cur, meta); err != nil {
		return Policy{}, normalize(err)
	}
	out, err := s.repos.DeactivatePolicy(ctx, owner, id, expected, meta)
	if err != nil {
		return Policy{}, normalize(err)
	}
	return out, nil
}

// ---------- Profile ----------

// CreateProfile создаёт Profile в области owner.
func (s *Service) CreateProfile(ctx context.Context, actor Actor, owner OwnerScope, in ProfileInput) (Profile, error) {
	if err := s.begin(ctx, actor, owner, AdminProfileCreate); err != nil {
		return Profile{}, err
	}
	id, err := s.newID("prf")
	if err != nil {
		return Profile{}, err
	}
	prov, err := NewProvenance(actor.Kind, actor.ID, s.clock())
	if err != nil {
		return Profile{}, normalize(err)
	}
	v := Profile{ID: id, Owner: owner, Constraints: in.Constraints, Revision: 1, Lifecycle: Active, Provenance: prov}
	if err := v.Validate(); err != nil {
		return Profile{}, normalize(err)
	}
	if err := s.repos.CreateProfile(ctx, v); err != nil {
		return Profile{}, normalize(err)
	}
	return v, nil
}

// UpdateProfile меняет Constraints по CAS.
func (s *Service) UpdateProfile(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64, in ProfileInput) (Profile, error) {
	if err := s.begin(ctx, actor, owner, AdminProfileUpdate); err != nil {
		return Profile{}, err
	}
	cur, err := s.repos.GetProfile(ctx, owner, id)
	if err != nil {
		return Profile{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Active && reflect.DeepEqual(cur.Constraints, in.Constraints) && sameMutationActor(cur.Provenance, actor, s.clock()) {
		return cur, nil
	}
	next := cur
	next.Constraints = in.Constraints
	upd, err := ApplyProfileUpdate(cur, next, s.meta(actor, expected))
	if err != nil {
		return Profile{}, normalize(err)
	}
	out, err := s.repos.UpdateProfile(ctx, owner, id, expected, upd)
	if err != nil {
		return Profile{}, normalize(err)
	}
	return out, nil
}

// DeactivateProfile выполняет tombstone-деактивацию по CAS.
func (s *Service) DeactivateProfile(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64) (Profile, error) {
	if err := s.begin(ctx, actor, owner, AdminProfileDeactivate); err != nil {
		return Profile{}, err
	}
	meta := s.meta(actor, expected)
	cur, err := s.repos.GetProfile(ctx, owner, id)
	if err != nil {
		return Profile{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Deactivated && sameMutationMeta(cur.Provenance, meta) {
		return cur, nil
	}
	if _, err := DeactivateProfile(cur, meta); err != nil {
		return Profile{}, normalize(err)
	}
	out, err := s.repos.DeactivateProfile(ctx, owner, id, expected, meta)
	if err != nil {
		return Profile{}, normalize(err)
	}
	return out, nil
}

// ---------- Binding ----------

// CreateBinding создаёт Binding профиля в области owner. Профиль другого владельца репозиторий отвергает.
func (s *Service) CreateBinding(ctx context.Context, actor Actor, owner OwnerScope, in BindingInput) (Binding, error) {
	if err := s.begin(ctx, actor, owner, AdminBindingCreate); err != nil {
		return Binding{}, err
	}
	id, err := s.newID("bnd")
	if err != nil {
		return Binding{}, err
	}
	prov, err := NewProvenance(actor.Kind, actor.ID, s.clock())
	if err != nil {
		return Binding{}, normalize(err)
	}
	v := Binding{ID: id, ProfileID: in.ProfileID, Owner: owner, Scope: in.Scope, Revision: 1, Lifecycle: Active, Provenance: prov}
	if err := v.Validate(); err != nil {
		return Binding{}, normalize(err)
	}
	if err := s.repos.CreateBinding(ctx, v); err != nil {
		return Binding{}, normalize(err)
	}
	return v, nil
}

// UpdateBinding меняет профиль и область по CAS.
func (s *Service) UpdateBinding(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64, in BindingInput) (Binding, error) {
	if err := s.begin(ctx, actor, owner, AdminBindingUpdate); err != nil {
		return Binding{}, err
	}
	cur, err := s.repos.GetBinding(ctx, owner, id)
	if err != nil {
		return Binding{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Active && cur.ProfileID == in.ProfileID && cur.Scope == in.Scope && sameMutationActor(cur.Provenance, actor, s.clock()) {
		return cur, nil
	}
	next := cur
	next.ProfileID, next.Scope = in.ProfileID, in.Scope
	upd, err := ApplyBindingUpdate(cur, next, s.meta(actor, expected))
	if err != nil {
		return Binding{}, normalize(err)
	}
	out, err := s.repos.UpdateBinding(ctx, owner, id, expected, upd)
	if err != nil {
		return Binding{}, normalize(err)
	}
	return out, nil
}

// DeactivateBinding выполняет tombstone-деактивацию по CAS.
func (s *Service) DeactivateBinding(ctx context.Context, actor Actor, owner OwnerScope, id string, expected uint64) (Binding, error) {
	if err := s.begin(ctx, actor, owner, AdminBindingDeactivate); err != nil {
		return Binding{}, err
	}
	meta := s.meta(actor, expected)
	cur, err := s.repos.GetBinding(ctx, owner, id)
	if err != nil {
		return Binding{}, normalize(err)
	}
	if cur.Revision == expected+1 && cur.Lifecycle == Deactivated && sameMutationMeta(cur.Provenance, meta) {
		return cur, nil
	}
	if _, err := DeactivateBinding(cur, meta); err != nil {
		return Binding{}, normalize(err)
	}
	out, err := s.repos.DeactivateBinding(ctx, owner, id, expected, meta)
	if err != nil {
		return Binding{}, normalize(err)
	}
	return out, nil
}

// sameMutationActor and sameMutationMeta recognize only the exact command replay.
func sameMutationActor(p Provenance, actor Actor, at time.Time) bool {
	return p.UpdatedByKind == actor.Kind && p.UpdatedByID == actor.ID && p.UpdatedAt.Equal(at.UTC().Round(0))
}

func sameMutationMeta(p Provenance, meta MutationMeta) bool {
	return p.UpdatedByKind == meta.ActorKind && p.UpdatedByID == meta.ActorID && p.UpdatedAt.Equal(meta.At.UTC().Round(0))
}

// ---------- ошибки ----------

// normalize приводит ошибку зависимости к доменной. Доменные ошибки (в том числе с уточнением поля) сохраняются;
// audit.ErrOutcomeUnknown отдаётся как есть (мутация могла состояться); всё прочее — ErrUnavailable без чужого
// текста (он может содержать данные другого tenant'а).
func normalize(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, audit.ErrOutcomeUnknown):
		return audit.ErrOutcomeUnknown
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict),
		errors.Is(err, ErrForbidden), errors.Is(err, ErrUnavailable):
		return err
	}
	return ErrUnavailable
}

// normalizeAccess сводит ответ Access к ErrForbidden/ErrUnavailable: причина отказа наружу не раскрывается.
func normalizeAccess(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnavailable):
		return ErrUnavailable
	}
	return ErrForbidden
}
