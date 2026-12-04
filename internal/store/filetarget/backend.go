// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filetarget — File (Desktop) реализация target.Backend (ADR-0054 п.9, ADR-0055).
//
// Гарантии:
//   - read-modify-write и проверка revision при публикации snapshot'а выполняются под одним мьютексом процесса;
//     многопроцессный доступ к одному каталогу не заявляется;
//   - переходы состояния выполняют только чистые функции домена (Group.Created, ApplyUpdate, ApplyDeactivate,
//     CheckSnapshotPublishable): правила идентичны PostgreSQL backend'у;
//   - запись — durable atomic replacement: временный файл (0600, O_EXCL) → полная запись с проверкой длины → fsync →
//     rename → fsync каталога. На диске всегда либо прежний, либо новый файл целиком;
//   - память меняется только после подтверждённой записи; если исход нельзя доказать (сбой fsync каталога после
//     rename), backend «отравляется» и отвечает ErrUnavailable до переоткрытия (fail closed);
//   - файлы читаются строго: неизвестные поля, хвост после документа, версия схемы и нарушенные инварианты — это
//     повреждение. Повреждённое состояние не «лечится» и не отбрасывается молча: Open возвращает ErrUnavailable.
//
// Группы лежат в одном файле target-groups.json, каждый snapshot — в собственном файле каталога target-snapshots
// (snapshot неизменяем и может быть большим). Имя файла snapshot'а — hex(sha256(ID)): ID допускает ':' и другие
// символы, недопустимые в именах файлов некоторых ОС. В файле хранится и сам ID, и он сверяется при чтении.
package filetarget

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"

	"github.com/24DSO-lab/kubron/internal/target"
)

const (
	groupsFileName   = "target-groups.json"
	snapshotsDirName = "target-snapshots"
	tempPrefix       = ".target-"
	tempSuffix       = ".tmp"
	fileVersion      = 2

	maxGroupsFileSize   = 64 << 20
	maxSnapshotFileSize = 16 << 20
)

// Backend — File реализация target.Backend. Безопасна для параллельных вызовов в одном процессе.
type Backend struct {
	mu     sync.Mutex
	coord  *revisioncoord.Coordinator
	dir    string
	fs     fileOps
	groups map[string]target.Group
	poison bool
}

var _ target.Backend = (*Backend)(nil)

// Option настраивает Backend (внутренние тесты подменяют файловые операции).
type Option func(*Backend)

// WithRevisionCoordinator injects the shared per-store revision fence.
func WithRevisionCoordinator(c *revisioncoord.Coordinator) Option {
	return func(b *Backend) { b.coord = c }
}

func withFS(fs fileOps) Option { return func(b *Backend) { b.fs = fs } }

// Open открывает (или создаёт пустое) хранилище в каталоге dir. Повреждённое состояние — ErrUnavailable.
func Open(dir string, opts ...Option) (*Backend, error) {
	b := &Backend{dir: dir, fs: osFS{}, groups: map[string]target.Group{}, coord: revisioncoord.New()}
	for _, o := range opts {
		o(b)
	}
	if err := b.fs.MkdirAll(b.snapshotsDir()); err != nil {
		return nil, target.ErrUnavailable
	}
	b.removeStaleTemps(b.dir)
	b.removeStaleTemps(b.snapshotsDir())
	if err := b.load(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Backend) withCoordinator(ctx context.Context, fn func(context.Context) error) error {
	err := b.coord.WithExclusive(ctx, fn)
	if errors.Is(err, context.Canceled) {
		return target.ErrUnavailable
	}
	return err
}

func (b *Backend) groupsPath() string   { return filepath.Join(b.dir, groupsFileName) }
func (b *Backend) snapshotsDir() string { return filepath.Join(b.dir, snapshotsDirName) }

func (b *Backend) snapshotPath(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(b.snapshotsDir(), hex.EncodeToString(sum[:])+".json")
}

func (b *Backend) removeStaleTemps(dir string) {
	names, err := b.fs.ReadDir(dir)
	if err != nil {
		return
	}
	for _, n := range names {
		if strings.HasPrefix(n, tempPrefix) && strings.HasSuffix(n, tempSuffix) {
			_ = b.fs.Remove(filepath.Join(dir, n))
		}
	}
}

// ---------- формат файлов ----------

func validFileVersion(version int) bool { return version == 1 || version == fileVersion }

type groupsDoc struct {
	Version int            `json:"version"`
	Groups  []target.Group `json:"groups"`
}

type snapshotDoc struct {
	Version  int                   `json:"version"`
	Snapshot target.TargetSnapshot `json:"snapshot"`
}

// decodeStrict разбирает ровно один JSON-документ без неизвестных полей и без хвоста. Причина отказа наружу не
// нужна: любое повреждение — ErrUnavailable.
func decodeStrict(data []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	var extra json.RawMessage
	return errors.Is(dec.Decode(&extra), io.EOF)
}

func (b *Backend) load() error {
	data, err := b.fs.ReadFile(b.groupsPath(), maxGroupsFileSize)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return target.ErrUnavailable
	}
	var doc groupsDoc
	if !decodeStrict(data, &doc) || !validFileVersion(doc.Version) {
		return target.ErrUnavailable
	}
	for _, g := range doc.Groups {
		if err := g.Validate(); err != nil {
			return target.ErrUnavailable
		}
		if _, dup := b.groups[g.ID]; dup {
			return target.ErrUnavailable
		}
		b.groups[g.ID] = g.Canonical()
	}
	return nil
}

// groupsBytes сериализует состояние с заменой одной группы; порядок — по ID (детерминированный файл).
func (b *Backend) groupsBytes(replace target.Group) ([]byte, error) {
	next := make([]target.Group, 0, len(b.groups)+1)
	found := false
	for id, g := range b.groups {
		if id == replace.ID {
			g, found = replace, true
		}
		next = append(next, g)
	}
	if !found {
		next = append(next, replace)
	}
	sort.Slice(next, func(i, j int) bool { return next[i].ID < next[j].ID })
	return json.Marshal(groupsDoc{Version: fileVersion, Groups: next})
}

// commitGroup durable-записывает состояние с группой g и только потом меняет память.
func (b *Backend) commitGroup(ctx context.Context, g target.Group) error {
	if _, err := b.coord.Advance(ctx); err != nil {
		return target.ErrUnavailable
	}
	data, err := b.groupsBytes(g)
	if err != nil {
		return target.ErrUnavailable
	}
	if err := b.writeAtomic(b.dir, b.groupsPath(), data); err != nil {
		return err
	}
	b.groups[g.ID] = g
	return nil
}

// writeAtomic — durable atomic replacement. Ошибка до rename оставляет прежний файл; ошибка fsync каталога
// после rename означает «исход неизвестен»: backend отравляется.
func (b *Backend) writeAtomic(dir, path string, data []byte) error {
	f, err := b.fs.CreateTemp(dir)
	if err != nil {
		return target.ErrUnavailable
	}
	tmp := f.Name()
	fail := func() error {
		_ = f.Close()
		_ = b.fs.Remove(tmp)
		return target.ErrUnavailable
	}
	n, err := f.Write(data)
	if err != nil || n != len(data) {
		return fail()
	}
	if err := f.Sync(); err != nil {
		return fail()
	}
	if err := f.Close(); err != nil {
		_ = b.fs.Remove(tmp)
		return target.ErrUnavailable
	}
	if err := b.fs.Rename(tmp, path); err != nil {
		_ = b.fs.Remove(tmp)
		return target.ErrUnavailable
	}
	if err := b.fs.SyncDir(filepath.Dir(path)); err != nil {
		b.poison = true // файл мог замениться, а запись каталога — нет: исход доказать нельзя
		return target.ErrUnavailable
	}
	return nil
}

// enter проверяет ctx и отравление; вызывается под b.mu.
func (b *Backend) enter(ctx context.Context) error {
	if ctx.Err() != nil || b.poison {
		return target.ErrUnavailable
	}
	return nil
}

// ---------- target.Backend ----------

// CreateGroup реализует target.Backend.
func (b *Backend) CreateGroup(ctx context.Context, in target.Group) (target.Group, error) {
	if b.coord == nil {
		return target.Group{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.Group
		err := b.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = b.CreateGroup(locked, in); return err })
		return out, err
	}
	stored, err := in.Created()
	if err != nil {
		return target.Group{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.Group{}, err
	}
	if _, ok := b.groups[stored.ID]; ok {
		return target.Group{}, target.ErrAlreadyExists
	}
	if err := b.commitGroup(ctx, stored); err != nil {
		return target.Group{}, err
	}
	return stored.Clone(), nil
}

// GetGroup реализует target.Backend.
func (b *Backend) GetGroup(ctx context.Context, v target.Viewer, id string) (target.Group, error) {
	if b.coord == nil {
		return target.Group{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.Group
		err := b.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = b.GetGroup(locked, v, id); return err })
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.Group{}, err
	}
	g, ok := b.groups[id]
	if !ok || !v.CanSee(g) {
		return target.Group{}, target.ErrNotFound
	}
	return g.Clone(), nil
}

// UpdateGroup реализует target.Backend.
func (b *Backend) UpdateGroup(ctx context.Context, req target.UpdateGroupRequest) (target.Group, error) {
	if b.coord == nil {
		return target.Group{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.Group
		err := b.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = b.UpdateGroup(locked, req); return err })
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.Group{}, err
	}
	cur, ok := b.groups[req.ID]
	if !ok {
		return target.Group{}, target.ErrNotFound
	}
	next, err := cur.ApplyUpdate(req)
	if err != nil {
		return target.Group{}, err
	}
	if err := b.commitGroup(ctx, next); err != nil {
		return target.Group{}, err
	}
	return next.Clone(), nil
}

// DeactivateGroup реализует target.Backend.
func (b *Backend) DeactivateGroup(ctx context.Context, req target.DeactivateGroupRequest) (target.Group, error) {
	if b.coord == nil {
		return target.Group{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.Group
		err := b.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = b.DeactivateGroup(locked, req)
			return err
		})
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.Group{}, err
	}
	cur, ok := b.groups[req.ID]
	if !ok {
		return target.Group{}, target.ErrNotFound
	}
	next, err := cur.ApplyDeactivate(req)
	if err != nil {
		return target.Group{}, err
	}
	if err := b.commitGroup(ctx, next); err != nil {
		return target.Group{}, err
	}
	return next.Clone(), nil
}

// ListGroups реализует target.Backend.
func (b *Backend) ListGroups(ctx context.Context, v target.Viewer, opts target.ListOptions) (target.GroupPage, error) {
	if b.coord == nil {
		return target.GroupPage{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.GroupPage
		err := b.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = b.ListGroups(locked, v, opts)
			return err
		})
		return out, err
	}
	if opts.Limit <= 0 {
		return target.GroupPage{}, &target.Error{Kind: target.KindInvalid, Reason: target.ReasonRequestInvalid, Field: "ListOptions.Limit"}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.GroupPage{}, err
	}
	ids := make([]string, 0, len(b.groups))
	for id := range b.groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var page target.GroupPage
	for _, id := range ids {
		if opts.After != "" && id <= opts.After {
			continue
		}
		g := b.groups[id]
		if !v.CanSee(g) || (g.State == target.GroupDeactivated && !opts.IncludeDeactivated) {
			continue
		}
		if len(page.Groups) == opts.Limit {
			page.NextAfter = page.Groups[len(page.Groups)-1].ID
			return page, nil
		}
		page.Groups = append(page.Groups, g.Clone())
	}
	return page, nil
}

// PublishSnapshot реализует target.Backend: проверка revision группы и запись snapshot'а выполняются под одной
// блокировкой, а Update/Deactivate берут ту же блокировку — между проверкой и записью группа измениться не может.
func (b *Backend) PublishSnapshot(ctx context.Context, s target.TargetSnapshot) (target.TargetSnapshot, error) {
	if b.coord == nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.TargetSnapshot
		err := b.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = b.PublishSnapshot(locked, s); return err })
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.TargetSnapshot{}, err
	}
	g, ok := b.groups[s.GroupID]
	if !ok {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	if err := g.CheckSnapshotPublishable(s); err != nil {
		return target.TargetSnapshot{}, err
	}
	path := b.snapshotPath(s.ID)
	switch _, err := b.fs.Stat(path); {
	case err == nil:
		return target.TargetSnapshot{}, target.ErrAlreadyExists
	case !errors.Is(err, os.ErrNotExist):
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	canon := s.Clone()
	data, err := json.Marshal(snapshotDoc{Version: fileVersion, Snapshot: canon})
	if err != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if _, err := b.coord.Advance(ctx); err != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if err := b.writeAtomic(b.snapshotsDir(), path, data); err != nil {
		return target.TargetSnapshot{}, err
	}
	return canon.Clone(), nil
}

// GetSnapshot реализует target.Backend. Повреждённый snapshot — ErrUnavailable, а не «нет такого».
func (b *Backend) GetSnapshot(ctx context.Context, v target.Viewer, id string) (target.TargetSnapshot, error) {
	if b.coord == nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if !b.coord.Held(ctx) {
		var out target.TargetSnapshot
		err := b.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = b.GetSnapshot(locked, v, id); return err })
		return out, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.TargetSnapshot{}, err
	}
	data, err := b.fs.ReadFile(b.snapshotPath(id), maxSnapshotFileSize)
	if errors.Is(err, os.ErrNotExist) {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	if err != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	var doc snapshotDoc
	if !decodeStrict(data, &doc) || !validFileVersion(doc.Version) {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if doc.Snapshot.ID != id || doc.Snapshot.Validate() != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if !v.CanSeeOwner(doc.Snapshot.Owner) {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	return doc.Snapshot.Clone(), nil
}
