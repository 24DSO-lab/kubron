// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomyrepo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

const (
	fileName    = "autonomy.json"
	fileVersion = 2
	maxFileSize = 64 << 20
)

// File — File (Desktop) реализация autonomy.PolicyRepository, ProfileRepository и BindingRepository.
//
// Все три вида живут в одном файле: это даёт атомарность между Binding и Profile без распределённых записей.
// Каждая revision неизменяема и хранится в истории агрегата (GetRevision). Чтение-изменение-запись выполняется под
// одним мьютексом процесса (многопроцессный доступ к каталогу не заявляется); запись — durable atomic replacement
// (atomicfile). Память меняется только после подтверждённой записи; неизвестный исход отравляет хранилище, и оно
// отвечает ErrUnavailable до переоткрытия. Повреждённый файл (неизвестные поля, нарушенные инварианты, разорванная
// цепочка revision, Binding без Profile) не лечится и не отбрасывается: OpenFile возвращает ErrUnavailable.
type File struct {
	mu    sync.Mutex
	coord *revisioncoord.Coordinator
	path  string
	w     atomicfile.Writer
	pol   table[autonomy.Policy]
	prof  table[autonomy.Profile]
	bind  table[autonomy.Binding]
}

var (
	_ autonomy.PolicyRepository  = (*File)(nil)
	_ autonomy.ProfileRepository = (*File)(nil)
	_ autonomy.BindingRepository = (*File)(nil)
)

// Option настраивает File (тесты подменяют файловые операции).
type Option func(*File)

// WithRevisionCoordinator injects the shared per-store revision fence.
func WithRevisionCoordinator(c *revisioncoord.Coordinator) Option {
	return func(f *File) { f.coord = c }
}

// WithFS подменяет файловые операции.
func WithFS(fs atomicfile.FS) Option { return func(f *File) { f.w.FS = fs } }

type key struct {
	owner autonomy.OwnerScope
	id    string
}

// table — история revision'ов агрегатов одного вида.
type table[T any] struct {
	ops  Ops[T]
	hist map[key][]T
}

func newTable[T any](ops Ops[T]) table[T] { return table[T]{ops: ops, hist: map[key][]T{}} }

func (t *table[T]) head(k key) (T, bool) {
	h := t.hist[k]
	if len(h) == 0 {
		var z T
		return z, false
	}
	return h[len(h)-1], true
}

// push добавляет revision и возвращает откат; применять после отката ничего не нужно.
func (t *table[T]) push(k key, v T) (undo func()) {
	prev, existed := t.hist[k]
	t.hist[k] = append(append(make([]T, 0, len(prev)+1), prev...), v)
	return func() {
		if existed {
			t.hist[k] = prev
		} else {
			delete(t.hist, k)
		}
	}
}

// flat возвращает истории в детерминированном порядке.
func (t *table[T]) flat() [][]T {
	keys := make([]key, 0, len(t.hist))
	for k := range t.hist {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.owner.OrganizationID != b.owner.OrganizationID {
			return a.owner.OrganizationID < b.owner.OrganizationID
		}
		if a.owner.Kind != b.owner.Kind {
			return a.owner.Kind < b.owner.Kind
		}
		if a.owner.TeamID != b.owner.TeamID {
			return a.owner.TeamID < b.owner.TeamID
		}
		return a.id < b.id
	})
	out := make([][]T, 0, len(keys))
	for _, k := range keys {
		out = append(out, t.hist[k])
	}
	return out
}

// load проверяет и принимает истории из файла.
func (t *table[T]) load(histories [][]T) bool {
	for _, h := range histories {
		if len(h) == 0 {
			return false
		}
		for i, v := range h {
			if t.ops.Validate(v) != nil || t.ops.Revision(v) != uint64(i+1) {
				return false
			}
			if i > 0 && !t.ops.CheckStep(h[i-1], v) {
				return false
			}
		}
		k := key{t.ops.Owner(h[0]), t.ops.ID(h[0])}
		if _, dup := t.hist[k]; dup {
			return false
		}
		cp := make([]T, len(h))
		for i, v := range h {
			cp[i] = t.ops.Clone(v)
		}
		t.hist[k] = cp
	}
	return true
}

type fileDoc struct {
	Version  int                  `json:"version"`
	Policies [][]autonomy.Policy  `json:"policies"`
	Profiles [][]autonomy.Profile `json:"profiles"`
	Bindings [][]autonomy.Binding `json:"bindings"`
}

// OpenFile открывает (или создаёт пустое) хранилище в каталоге dir.
func OpenFile(dir string, opts ...Option) (*File, error) {
	f := &File{
		path:  filepath.Join(dir, fileName),
		w:     atomicfile.Writer{FS: atomicfile.OS{}},
		coord: revisioncoord.New(),
		pol:   newTable(PolicyOps),
		prof:  newTable(ProfileOps),
		bind:  newTable(BindingOps),
	}
	for _, o := range opts {
		o(f)
	}
	if f.w.FS.MkdirAll(dir) != nil {
		return nil, autonomy.ErrUnavailable
	}
	atomicfile.CleanTemps(f.w.FS, dir)
	data, err := f.w.FS.ReadFile(f.path, maxFileSize)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	var doc fileDoc
	if !atomicfile.DecodeStrict(data, &doc) || doc.Version != 1 && doc.Version != fileVersion ||
		!f.pol.load(doc.Policies) || !f.prof.load(doc.Profiles) || !f.bind.load(doc.Bindings) {
		return nil, autonomy.ErrUnavailable
	}
	// Binding обязан ссылаться на существующий Profile того же owner (tombstone допустим: Binding пережил его).
	for k, h := range f.bind.hist {
		b := h[len(h)-1]
		p, ok := f.prof.head(key{k.owner, b.ProfileID})
		if !ok || autonomy.ValidateBindingProfile(b, p) != nil {
			return nil, autonomy.ErrUnavailable
		}
	}
	return f, nil
}

// persist записывает состояние; при неудаче откатывает память.
func (f *File) withCoordinator(ctx context.Context, fn func(context.Context) error) error {
	err := f.coord.WithExclusive(ctx, fn)
	if errors.Is(err, context.Canceled) {
		return autonomy.ErrUnavailable
	}
	return err
}

func (f *File) persist(ctx context.Context, undo func()) error {
	if _, err := f.coord.Advance(ctx); err != nil {
		undo()
		return autonomy.ErrUnavailable
	}
	data, err := json.Marshal(fileDoc{
		Version: fileVersion, Policies: f.pol.flat(), Profiles: f.prof.flat(), Bindings: f.bind.flat(),
	})
	if err != nil || !f.w.Replace(f.path, data) {
		undo()
		return autonomy.ErrUnavailable
	}
	return nil
}

func (f *File) enter(ctx context.Context) error {
	if ctx.Err() != nil || f.w.Poisoned() {
		return autonomy.ErrUnavailable
	}
	return nil
}

// ---------- общие операции над таблицей ----------

func create[T any](ctx context.Context, f *File, t *table[T], v T, extra func(T) error) error {
	if f.coord == nil {
		return autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		return f.withCoordinator(ctx, func(locked context.Context) error { return create(locked, f, t, v, extra) })
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter(ctx); err != nil {
		return err
	}
	if err := t.ops.CheckCreate(v); err != nil {
		return err
	}
	k := key{t.ops.Owner(v), t.ops.ID(v)}
	if _, ok := t.head(k); ok {
		return autonomy.ErrConflict
	}
	if extra != nil {
		if err := extra(v); err != nil {
			return err
		}
	}
	return f.persist(ctx, t.push(k, t.ops.Clone(v)))
}

func get[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, id string) (T, error) {
	if f.coord == nil {
		var zero T
		return zero, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out T
		err := f.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = get(locked, f, t, owner, id); return err })
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var zero T
	if err := f.enter(ctx); err != nil {
		return zero, err
	}
	v, ok := t.head(key{owner, id})
	if !ok {
		return zero, autonomy.ErrNotFound
	}
	return t.ops.Clone(v), nil
}

func getRevision[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, id string, rev uint64) (T, error) {
	if f.coord == nil {
		var zero T
		return zero, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out T
		err := f.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = getRevision(locked, f, t, owner, id, rev)
			return err
		})
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var zero T
	if err := f.enter(ctx); err != nil {
		return zero, err
	}
	h := t.hist[key{owner, id}]
	if rev == 0 || rev > uint64(len(h)) {
		return zero, autonomy.ErrNotFound
	}
	return t.ops.Clone(h[rev-1]), nil
}

func update[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, id string, expected uint64, next T, extra func(T) error) (T, error) {
	if f.coord == nil {
		var zero T
		return zero, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out T
		err := f.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = update(locked, f, t, owner, id, expected, next, extra)
			return err
		})
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var zero T
	if err := f.enter(ctx); err != nil {
		return zero, err
	}
	k := key{owner, id}
	cur, ok := t.head(k)
	if !ok {
		return zero, autonomy.ErrNotFound
	}
	if err := t.ops.CheckUpdate(cur, expected, next); err != nil {
		return zero, err
	}
	if extra != nil {
		if err := extra(next); err != nil {
			return zero, err
		}
	}
	if err := f.persist(ctx, t.push(k, t.ops.Clone(next))); err != nil {
		return zero, err
	}
	return t.ops.Clone(next), nil
}

func deactivate[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (T, error) {
	if f.coord == nil {
		var zero T
		return zero, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out T
		err := f.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = deactivate(locked, f, t, owner, id, expected, meta)
			return err
		})
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var zero T
	if err := f.enter(ctx); err != nil {
		return zero, err
	}
	k := key{owner, id}
	cur, ok := t.head(k)
	if !ok {
		return zero, autonomy.ErrNotFound
	}
	next, err := t.ops.ApplyDeactivate(cur, expected, meta)
	if err != nil {
		return zero, err
	}
	if err := f.persist(ctx, t.push(k, t.ops.Clone(next))); err != nil {
		return zero, err
	}
	return t.ops.Clone(next), nil
}

func list[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, includeDeactivated bool) ([]T, error) {
	if f.coord == nil {
		return nil, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out []T
		err := f.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = list(locked, f, t, owner, includeDeactivated)
			return err
		})
		return out, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter(ctx); err != nil {
		return nil, err
	}
	var out []T
	for _, h := range t.flat() {
		v := h[len(h)-1]
		if t.ops.Owner(v) != owner || (!includeDeactivated && t.ops.Lifecycle(v) != autonomy.Active) {
			continue
		}
		out = append(out, t.ops.Clone(v))
	}
	return out, nil
}

// bindingProfileCheck проверяет ссылку Binding на Profile под тем же мьютексом (вызывается из create/update).
func (f *File) bindingProfileCheck(b autonomy.Binding) error {
	p, ok := f.prof.head(key{b.Owner, b.ProfileID})
	if !ok {
		return autonomy.ErrNotFound
	}
	return CheckBindingProfile(b, p)
}

// listBounded returns a complete owner-scoped collection only when it fits within limit.
// The File backend is already decoded and held in memory; it stops cloning as soon as the
// extra row proves the response would exceed the public API cap.
func listBounded[T any](ctx context.Context, f *File, t *table[T], owner autonomy.OwnerScope, includeDeactivated bool, limit int) ([]T, bool, error) {
	if limit < 1 {
		return nil, false, autonomy.ErrInvalid
	}
	if f.coord == nil {
		return nil, false, autonomy.ErrUnavailable
	}
	if !f.coord.Held(ctx) {
		var out []T
		var complete bool
		err := f.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, complete, err = listBounded(locked, f, t, owner, includeDeactivated, limit)
			return err
		})
		return out, complete, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.enter(ctx); err != nil {
		return nil, false, err
	}
	out := make([]T, 0, min(limit, len(t.hist)))
	for _, history := range t.flat() {
		value := history[len(history)-1]
		if t.ops.Owner(value) != owner || (!includeDeactivated && t.ops.Lifecycle(value) != autonomy.Active) {
			continue
		}
		if len(out) == limit {
			return nil, false, nil
		}
		out = append(out, t.ops.Clone(value))
	}
	return out, true, nil
}

// ---------- PolicyRepository ----------

// CreatePolicy реализует autonomy.PolicyRepository.
func (f *File) CreatePolicy(ctx context.Context, v autonomy.Policy) error {
	return create(ctx, f, &f.pol, v, nil)
}

// GetPolicy реализует autonomy.PolicyRepository.
func (f *File) GetPolicy(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Policy, error) {
	return get(ctx, f, &f.pol, o, id)
}

// GetPolicyRevision реализует autonomy.PolicyRepository.
func (f *File) GetPolicyRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Policy, error) {
	return getRevision(ctx, f, &f.pol, o, id, rev)
}

// UpdatePolicy реализует autonomy.PolicyRepository.
func (f *File) UpdatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Policy) (autonomy.Policy, error) {
	return update(ctx, f, &f.pol, o, id, expected, next, nil)
}

// DeactivatePolicy реализует autonomy.PolicyRepository.
func (f *File) DeactivatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Policy, error) {
	return deactivate(ctx, f, &f.pol, o, id, expected, meta)
}

// ListPolicies возвращает текущие версии Policy owner'а, упорядоченные по ID.
func (f *File) ListPolicies(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Policy, error) {
	return list(ctx, f, &f.pol, o, includeDeactivated)
}

// ---------- ProfileRepository ----------

// CreateProfile реализует autonomy.ProfileRepository.
func (f *File) CreateProfile(ctx context.Context, v autonomy.Profile) error {
	return create(ctx, f, &f.prof, v, nil)
}

// GetProfile реализует autonomy.ProfileRepository.
func (f *File) GetProfile(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Profile, error) {
	return get(ctx, f, &f.prof, o, id)
}

// GetProfileRevision реализует autonomy.ProfileRepository.
func (f *File) GetProfileRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Profile, error) {
	return getRevision(ctx, f, &f.prof, o, id, rev)
}

// UpdateProfile реализует autonomy.ProfileRepository.
func (f *File) UpdateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Profile) (autonomy.Profile, error) {
	return update(ctx, f, &f.prof, o, id, expected, next, nil)
}

// DeactivateProfile реализует autonomy.ProfileRepository.
func (f *File) DeactivateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Profile, error) {
	return deactivate(ctx, f, &f.prof, o, id, expected, meta)
}

// ListProfiles возвращает текущие версии Profile owner'а, упорядоченные по ID.
func (f *File) ListProfiles(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Profile, error) {
	return list(ctx, f, &f.prof, o, includeDeactivated)
}

// ---------- BindingRepository ----------

// CreateBinding реализует autonomy.BindingRepository.
func (f *File) CreateBinding(ctx context.Context, v autonomy.Binding) error {
	return create(ctx, f, &f.bind, v, f.bindingProfileCheck)
}

// GetBinding реализует autonomy.BindingRepository.
func (f *File) GetBinding(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Binding, error) {
	return get(ctx, f, &f.bind, o, id)
}

// GetBindingRevision реализует autonomy.BindingRepository.
func (f *File) GetBindingRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Binding, error) {
	return getRevision(ctx, f, &f.bind, o, id, rev)
}

// UpdateBinding реализует autonomy.BindingRepository.
func (f *File) UpdateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Binding) (autonomy.Binding, error) {
	return update(ctx, f, &f.bind, o, id, expected, next, f.bindingProfileCheck)
}

// DeactivateBinding реализует autonomy.BindingRepository.
func (f *File) DeactivateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Binding, error) {
	return deactivate(ctx, f, &f.bind, o, id, expected, meta)
}

// ListBindings возвращает текущие версии Binding owner'а, упорядоченные по ID.
func (f *File) ListBindings(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Binding, error) {
	return list(ctx, f, &f.bind, o, includeDeactivated)
}

// ListPoliciesBounded implements autonomy.BoundedReader without returning partial collections.
func (f *File) ListPoliciesBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Policy, bool, error) {
	return listBounded(ctx, f, &f.pol, o, includeDeactivated, limit)
}

// ListProfilesBounded implements autonomy.BoundedReader without returning partial collections.
func (f *File) ListProfilesBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Profile, bool, error) {
	return listBounded(ctx, f, &f.prof, o, includeDeactivated, limit)
}

// ListBindingsBounded implements autonomy.BoundedReader without returning partial collections.
func (f *File) ListBindingsBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Binding, bool, error) {
	return listBounded(ctx, f, &f.bind, o, includeDeactivated, limit)
}
