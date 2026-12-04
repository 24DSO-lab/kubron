// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filetarget

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

var (
	ctx  = context.Background()
	orgA = target.OrganizationOwner("org-a")
	orgB = target.OrganizationOwner("org-b")
	user = target.Actor{Kind: target.ActorUser, ID: "u1"}
	at   = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
)

func viewer(s ...target.OwnerScope) target.Viewer { return target.Viewer{Scopes: s} }

func open(t *testing.T, dir string, opts ...Option) *Backend {
	t.Helper()
	b, err := Open(dir, opts...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return b
}

func TestContract(t *testing.T) {
	targettest.Run(t, func(t *testing.T) target.Backend { return open(t, t.TempDir()) })
}

func TestRestartKeepsGroupsAndSnapshots(t *testing.T) {
	dir := t.TempDir()
	b := open(t, dir)
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("renamed"), Actor: user, At: at}); err != nil {
		t.Fatal(err)
	}
	cur, _ := b.GetGroup(ctx, viewer(orgA), "g1")
	snap := targettest.Snapshot("s:1", cur) // ':' допустим в ID, но не в имени файла: имя — hash ID
	if _, err := b.PublishSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}

	again := open(t, dir)
	got, err := again.GetGroup(ctx, viewer(orgA), "g1")
	if err != nil || got.Name != "renamed" || got.Revision != 2 {
		t.Fatalf("group after restart: %+v, %v", got, err)
	}
	gs, err := again.GetSnapshot(ctx, viewer(orgA), "s:1")
	if err != nil || gs.GroupRevision != 2 || len(gs.Targets) != 1 {
		t.Fatalf("snapshot after restart: %+v, %v", gs, err)
	}
	if _, err := again.PublishSnapshot(ctx, snap); !errors.Is(err, target.ErrAlreadyExists) {
		t.Fatalf("republish after restart = %v, want already_exists", err)
	}
	if _, err := again.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: user, At: at}); !errors.Is(err, target.ErrStaleRevision) {
		t.Fatalf("stale update after restart = %v", err)
	}
}

func TestFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	dir := filepath.Join(t.TempDir(), "data") // каталог создаёт сам Open
	b := open(t, dir)
	g, _ := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA))
	if _, err := b.PublishSnapshot(ctx, targettest.Snapshot("s1", g)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, snapshotsDirName), filepath.Join(dir, groupsFileName), b.snapshotPath("s1")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, want no group/other bits", p, fi.Mode().Perm())
		}
	}
}

func TestStaleTempFilesAreRemoved(t *testing.T) {
	dir := t.TempDir()
	open(t, dir)
	stale := filepath.Join(dir, tempPrefix+"123"+tempSuffix)
	staleSnap := filepath.Join(dir, snapshotsDirName, tempPrefix+"456"+tempSuffix)
	for _, p := range []string{stale, staleSnap} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open(t, dir)
	for _, p := range []string{stale, staleSnap} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("stale temp %s was not removed", p)
		}
	}
}

// ---------- повреждённое хранилище ----------

func writeState(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, groupsFileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCorruptedGroupsFileFailsClosed(t *testing.T) {
	// Исходное валидное состояние для мутаций.
	seed := t.TempDir()
	b := open(t, seed)
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(filepath.Join(seed, groupsFileName))
	if err != nil {
		t.Fatal(err)
	}
	s := string(valid)

	cases := map[string]string{
		"empty file":         "",
		"not json":           "garbage",
		"truncated":          s[:len(s)/2],
		"trailing document":  s + s,
		"trailing garbage":   s + "x",
		"unknown field":      strings.Replace(s, `"version":1`, `"version":1,"extra":true`, 1),
		"unknown version":    strings.Replace(s, `"version":1`, `"version":3`, 1),
		"zero revision":      strings.Replace(s, `"Revision":1`, `"Revision":0`, 1),
		"bad state":          strings.Replace(s, `"State":"active"`, `"State":"zombie"`, 1),
		"empty id":           strings.Replace(s, `"ID":"g1"`, `"ID":""`, 1),
		"team in local org":  strings.Replace(s, `"Kind":"organization","OrgID":"org-a"`, `"Kind":"team","OrgID":"local","TeamID":"t1"`, 1),
		"duplicate group id": strings.Replace(s, `"groups":[`, `"groups":[`+groupJSON(t, s)+`,`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeState(t, dir, body)
			if _, err := Open(dir); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("Open on corrupted state = %v, want unavailable", err)
			}
		})
	}
}

// groupJSON возвращает JSON единственной группы из документа s (для проверки дубликатов).
func groupJSON(t *testing.T, s string) string {
	t.Helper()
	i := strings.Index(s, `"groups":[`)
	j := strings.LastIndex(s, `]`)
	if i < 0 || j < 0 {
		t.Fatal("unexpected state format")
	}
	return s[i+len(`"groups":[`) : j]
}

func TestCorruptedSnapshotIsUnavailableNotMissing(t *testing.T) {
	dir := t.TempDir()
	b := open(t, dir)
	g, _ := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA))
	if _, err := b.PublishSnapshot(ctx, targettest.Snapshot("s1", g)); err != nil {
		t.Fatal(err)
	}
	path := b.snapshotPath("s1")
	good, _ := os.ReadFile(path)

	for name, body := range map[string][]byte{
		"truncated":   good[:len(good)/2],
		"empty":       {},
		"trailing":    append(append([]byte{}, good...), 'x'),
		"wrong id":    []byte(strings.Replace(string(good), `"ID":"s1"`, `"ID":"s2"`, 1)),
		"no uid":      []byte(strings.Replace(string(good), `"UID":"uid-1"`, `"UID":""`, 1)),
		"unknown key": []byte(strings.Replace(string(good), `"version":1`, `"version":1,"x":1`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := open(t, dir).GetSnapshot(ctx, viewer(orgA), "s1")
			if !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("GetSnapshot on corrupted file = %v, want unavailable", err)
			}
		})
	}
	// Повреждённый snapshot блокирует и повторную публикацию того же ID: затирать его молча нельзя.
	if _, err := open(t, dir).PublishSnapshot(ctx, targettest.Snapshot("s1", g)); !errors.Is(err, target.ErrAlreadyExists) {
		t.Fatalf("publish over a corrupted snapshot = %v, want already_exists", err)
	}
}

// ---------- сбои файловой системы ----------

type faultFS struct {
	osFS
	failWrite   bool
	shortWrite  bool
	failSync    bool
	failRename  bool
	failSyncDir bool
	failTemp    bool
}

type faultFile struct {
	tempFile
	fs *faultFS
}

func (f faultFile) Write(p []byte) (int, error) {
	if f.fs.failWrite {
		return 0, errors.New("disk full")
	}
	if f.fs.shortWrite {
		n, _ := f.tempFile.Write(p[:len(p)/2])
		return n, nil
	}
	return f.tempFile.Write(p)
}

func (f faultFile) Sync() error {
	if f.fs.failSync {
		return errors.New("fsync")
	}
	return f.tempFile.Sync()
}

func (fs *faultFS) CreateTemp(dir string) (tempFile, error) {
	if fs.failTemp {
		return nil, errors.New("create temp")
	}
	f, err := fs.osFS.CreateTemp(dir)
	return faultFile{f, fs}, err
}

func (fs *faultFS) Rename(a, b string) error {
	if fs.failRename {
		return errors.New("rename")
	}
	return fs.osFS.Rename(a, b)
}

func (fs *faultFS) SyncDir(d string) error {
	if fs.failSyncDir {
		return errors.New("fsync dir")
	}
	return fs.osFS.SyncDir(d)
}

func tempsIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestWriteFailureLeavesStateAndDiskUntouched(t *testing.T) {
	for name, set := range map[string]func(*faultFS){
		"create temp": func(f *faultFS) { f.failTemp = true },
		"write":       func(f *faultFS) { f.failWrite = true },
		"short write": func(f *faultFS) { f.shortWrite = true },
		"fsync":       func(f *faultFS) { f.failSync = true },
		"rename":      func(f *faultFS) { f.failRename = true },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			fs := &faultFS{}
			b := open(t, dir, withFS(fs))
			if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(dir, groupsFileName))

			set(fs)
			_, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("n2"), Actor: user, At: at})
			if !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("update = %v, want unavailable", err)
			}
			if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g2", orgA)); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("create = %v, want unavailable", err)
			}
			g, _ := b.GetGroup(ctx, viewer(orgA), "g1")
			if g.Revision != 1 || g.Name == "n2" {
				t.Fatalf("memory changed after a failed write: %+v", g)
			}
			after, _ := os.ReadFile(filepath.Join(dir, groupsFileName))
			if string(before) != string(after) {
				t.Fatal("state file changed after a failed write")
			}
			if left := tempsIn(t, dir); len(left) != 0 {
				t.Fatalf("temp files left behind: %v", left)
			}

			*fs = faultFS{} // диск восстановился: тот же ExpectedRevision снова применим, ничего не потеряно
			if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("n2"), Actor: user, At: at}); err != nil {
				t.Fatalf("retry after recovery: %v", err)
			}
		})
	}
}

func TestSnapshotWriteFailureLeavesNoSnapshot(t *testing.T) {
	dir := t.TempDir()
	fs := &faultFS{}
	b := open(t, dir, withFS(fs))
	g, _ := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA))
	fs.failRename = true
	if _, err := b.PublishSnapshot(ctx, targettest.Snapshot("s1", g)); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("publish = %v, want unavailable", err)
	}
	fs.failRename = false
	if _, err := b.GetSnapshot(ctx, viewer(orgA), "s1"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("snapshot exists after failed publish: %v", err)
	}
	if _, err := b.PublishSnapshot(ctx, targettest.Snapshot("s1", g)); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestUnprovableOutcomePoisonsBackend(t *testing.T) {
	dir := t.TempDir()
	fs := &faultFS{}
	b := open(t, dir, withFS(fs))
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	fs.failSyncDir = true // rename прошёл, запись каталога не подтверждена: исход неизвестен
	_, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("n2"), Actor: user, At: at})
	if !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("update = %v, want unavailable", err)
	}
	fs.failSyncDir = false
	// Отравлен целиком: ни чтение, ни запись не отвечают «как будто ничего не было».
	if _, err := b.GetGroup(ctx, viewer(orgA), "g1"); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("read after unprovable outcome = %v, want unavailable", err)
	}
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g2", orgA)); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("write after unprovable outcome = %v, want unavailable", err)
	}
	// Переоткрытие читает то, что действительно лежит на диске.
	g, err := open(t, dir).GetGroup(ctx, viewer(orgA), "g1")
	if err != nil || g.Revision != 2 {
		t.Fatalf("after reopen: %+v, %v", g, err)
	}
}

func TestTenantIsolationAndSpoofedOwner(t *testing.T) {
	b := open(t, t.TempDir())
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	// Чужой tenant не видит группу и не отличает её от отсутствующей.
	_, errForeign := b.GetGroup(ctx, viewer(orgB), "g1")
	_, errMissing := b.GetGroup(ctx, viewer(orgB), "nope")
	if !errors.Is(errForeign, target.ErrNotFound) || errForeign.Error() != errMissing.Error() {
		t.Fatalf("foreign=%v missing=%v: must be indistinguishable", errForeign, errMissing)
	}
	page, _ := b.ListGroups(ctx, viewer(orgB), target.ListOptions{Limit: 10, IncludeDeactivated: true})
	if len(page.Groups) != 0 {
		t.Fatal("list leaked a foreign group")
	}
	// Повторное создание с чужим owner не перезаписывает владельца и не раскрывает, чья группа.
	_, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", orgB))
	if !errors.Is(err, target.ErrAlreadyExists) {
		t.Fatalf("spoofed create = %v", err)
	}
	g, _ := b.GetGroup(ctx, viewer(orgA), "g1")
	if g.Owner != orgA {
		t.Fatal("owner was overwritten")
	}
	// Local-scope: Team в локальной Organization не существует.
	bad := targettest.ValidGroup("g2", target.OwnerScope{Kind: target.OwnerTeam, OrgID: target.LocalOrgID, TeamID: "t1"})
	if _, err := b.CreateGroup(ctx, bad); !errors.Is(err, target.ErrInvalid) {
		t.Fatalf("team owner in the local scope = %v, want invalid", err)
	}
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g3", target.OrganizationOwner(target.LocalOrgID))); err != nil {
		t.Fatalf("local organization owner: %v", err)
	}
}
