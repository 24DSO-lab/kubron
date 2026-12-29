// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomyrepo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo/autonomyrepotest"
)

var (
	ctx  = context.Background()
	t0   = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	orgA = autonomyrepotest.OwnerOrgA()
)

func prov() autonomy.Provenance {
	p, _ := autonomy.NewProvenance("user", "u1", t0)
	return p
}

func pol(id string) autonomy.Policy {
	return autonomy.Policy{
		ID: id, Owner: orgA, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: prov(),
	}
}

func prf(id string) autonomy.Profile {
	return autonomy.Profile{ID: id, Owner: orgA, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe}, Revision: 1, Lifecycle: autonomy.Active, Provenance: prov()}
}

func bnd(id, profile string) autonomy.Binding {
	return autonomy.Binding{
		ID: id, ProfileID: profile, Owner: orgA, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"},
		Revision: 1, Lifecycle: autonomy.Active, Provenance: prov(),
	}
}

func meta(exp uint64) autonomy.MutationMeta {
	return autonomy.MutationMeta{ExpectedRevision: exp, ActorKind: "user", ActorID: "u2", At: t0.Add(time.Hour)}
}

func open(t *testing.T, dir string, opts ...Option) *File {
	t.Helper()
	f, err := OpenFile(dir, opts...)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	return f
}

func TestContract(t *testing.T) {
	autonomyrepotest.Run(t, func(t *testing.T) autonomyrepotest.Repos { return open(t, t.TempDir()) })
}

func TestRestartKeepsEveryRevisionAndTombstones(t *testing.T) {
	dir := t.TempDir()
	f := open(t, dir)
	if err := f.CreateProfile(ctx, prf("pr1")); err != nil {
		t.Fatal(err)
	}
	if err := f.CreateBinding(ctx, bnd("b1", "pr1")); err != nil {
		t.Fatal(err)
	}
	if err := f.CreatePolicy(ctx, pol("p1")); err != nil {
		t.Fatal(err)
	}
	cur := pol("p1")
	next := cur
	next.Constraints.MaxRisk = 40
	applied, _ := autonomy.ApplyPolicyUpdate(cur, next, meta(1))
	if _, err := f.UpdatePolicy(ctx, orgA, "p1", 1, applied); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DeactivateProfile(ctx, orgA, "pr1", 1, meta(1)); err != nil {
		t.Fatal(err)
	}

	again := open(t, dir)
	r1, err := again.GetPolicyRevision(ctx, orgA, "p1", 1)
	if err != nil || r1.Constraints.MaxRisk != 10 || r1.Constraints.AllowedActions == nil {
		t.Fatalf("revision 1 after restart: %+v, %v", r1, err)
	}
	r2, err := again.GetPolicy(ctx, orgA, "p1")
	if err != nil || r2.Revision != 2 || r2.Constraints.MaxRisk != 40 {
		t.Fatalf("head after restart: %+v, %v", r2, err)
	}
	if p, err := again.GetProfile(ctx, orgA, "pr1"); err != nil || p.Lifecycle != autonomy.Deactivated {
		t.Fatalf("tombstone after restart: %+v, %v", p, err)
	}
	if _, err := again.GetBinding(ctx, orgA, "b1"); err != nil {
		t.Fatalf("binding after restart: %v", err)
	}
	if err := again.CreatePolicy(ctx, pol("p1")); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("recreate after restart = %v, want conflict", err)
	}
}

func TestList(t *testing.T) {
	f := open(t, t.TempDir())
	for _, id := range []string{"b", "a", "c"} {
		if err := f.CreatePolicy(ctx, pol(id)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.DeactivatePolicy(ctx, orgA, "b", 1, meta(1)); err != nil {
		t.Fatal(err)
	}
	ids := func(includeDeactivated bool) []string {
		ps, err := f.ListPolicies(ctx, orgA, includeDeactivated)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}
	if got := ids(false); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("active list = %v", got)
	}
	if got := ids(true); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("full list = %v", got)
	}
	other := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-b"}
	if ps, _ := f.ListPolicies(ctx, other, true); len(ps) != 0 {
		t.Fatal("list leaked another owner's policies")
	}
}

func TestListBounded(t *testing.T) {
	f := open(t, t.TempDir())
	for _, id := range []string{"p1", "p2"} {
		if err := f.CreatePolicy(ctx, pol(id)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"pr1", "pr2"} {
		if err := f.CreateProfile(ctx, prf(id)); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct{ id, profile string }{{"b1", "pr1"}, {"b2", "pr2"}} {
		if err := f.CreateBinding(ctx, bnd(item.id, item.profile)); err != nil {
			t.Fatal(err)
		}
	}
	assertBounded := func(name string, got int, complete bool, err error, want int, wantComplete bool) {
		t.Helper()
		if err != nil || got != want || complete != wantComplete {
			t.Fatalf("%s: got count=%d complete=%v err=%v; want count=%d complete=%v", name, got, complete, err, want, wantComplete)
		}
	}
	policies, complete, err := f.ListPoliciesBounded(ctx, orgA, false, 1)
	assertBounded("policies over limit", len(policies), complete, err, 0, false)
	policies, complete, err = f.ListPoliciesBounded(ctx, orgA, false, 2)
	assertBounded("policies exact limit", len(policies), complete, err, 2, true)
	profiles, complete, err := f.ListProfilesBounded(ctx, orgA, false, 1)
	assertBounded("profiles over limit", len(profiles), complete, err, 0, false)
	profiles, complete, err = f.ListProfilesBounded(ctx, orgA, false, 2)
	assertBounded("profiles exact limit", len(profiles), complete, err, 2, true)
	bindings, complete, err := f.ListBindingsBounded(ctx, orgA, false, 1)
	assertBounded("bindings over limit", len(bindings), complete, err, 0, false)
	bindings, complete, err = f.ListBindingsBounded(ctx, orgA, false, 2)
	assertBounded("bindings exact limit", len(bindings), complete, err, 2, true)
}

func TestFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	dir := filepath.Join(t.TempDir(), "data")
	f := open(t, dir)
	if err := f.CreatePolicy(ctx, pol("p1")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, filepath.Join(dir, fileName)} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, want no group/other bits", p, fi.Mode().Perm())
		}
	}
}

// ---------- повреждённое хранилище ----------

func seedFile(t *testing.T) (valid string) {
	t.Helper()
	dir := t.TempDir()
	g := open(t, dir)
	if err := g.CreateProfile(ctx, prf("pr1")); err != nil {
		t.Fatal(err)
	}
	if err := g.CreateBinding(ctx, bnd("b1", "pr1")); err != nil {
		t.Fatal(err)
	}
	if err := g.CreatePolicy(ctx, pol("p1")); err != nil {
		t.Fatal(err)
	}
	cur := pol("p1")
	next := cur
	next.Constraints.MaxRisk = 40
	applied, _ := autonomy.ApplyPolicyUpdate(cur, next, meta(1))
	if _, err := g.UpdatePolicy(ctx, orgA, "p1", 1, applied); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCorruptedFileFailsClosed(t *testing.T) {
	s := seedFile(t)
	cases := map[string]string{
		"empty":                     "",
		"garbage":                   "garbage",
		"truncated":                 s[:len(s)/2],
		"trailing document":         s + s,
		"trailing garbage":          s + "x",
		"unknown field":             strings.Replace(s, `"version":2`, `"version":2,"extra":1`, 1),
		"unknown version":           strings.Replace(s, `"version":2`, `"version":3`, 1),
		"revision gap":              strings.Replace(s, `"Revision":2`, `"Revision":3`, 1),
		"revision restart":          strings.Replace(s, `"Revision":2`, `"Revision":1`, 1),
		"invalid aggregate":         strings.Replace(s, `"MaxRisk":40`, `"MaxRisk":200`, 1),
		"creator rewritten":         strings.Replace(s, `"UpdatedByID":"u2"`, `"UpdatedByID":"u2","CreatedByID":"evil"`, 1),
		"binding without a profile": strings.Replace(s, `"ProfileID":"pr1"`, `"ProfileID":"ghost"`, 1),
		"empty history":             strings.Replace(s, `"policies":[[`, `"policies":[[],[`, 1),
		"duplicate history":         strings.Replace(s, `"policies":[`, `"policies":[`+policiesJSON(t, s)+`,`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, fileName), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenFile(dir); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("OpenFile on corrupted state = %v, want unavailable", err)
			}
		})
	}
}

// policiesJSON возвращает первую историю policies из документа (для проверки дубликатов).
func policiesJSON(t *testing.T, s string) string {
	t.Helper()
	i := strings.Index(s, `"policies":[`) + len(`"policies":[`)
	j := strings.Index(s, `],"profiles"`)
	if i < len(`"policies":[`) || j < 0 {
		t.Fatal("unexpected format")
	}
	return s[i:j]
}

// ---------- сбои файловой системы ----------

type faultFS struct {
	atomicfile.OS
	failTemp, failWrite, shortWrite, failSync, failRename, failSyncDir bool
}

type faultFile struct {
	atomicfile.TempFile
	fs *faultFS
}

func (f faultFile) Write(p []byte) (int, error) {
	switch {
	case f.fs.failWrite:
		return 0, errors.New("disk full")
	case f.fs.shortWrite:
		n, _ := f.TempFile.Write(p[:len(p)/2])
		return n, nil
	}
	return f.TempFile.Write(p)
}

func (f faultFile) Sync() error {
	if f.fs.failSync {
		return errors.New("fsync")
	}
	return f.TempFile.Sync()
}

func (fs *faultFS) CreateTemp(dir string) (atomicfile.TempFile, error) {
	if fs.failTemp {
		return nil, errors.New("create temp")
	}
	f, err := fs.OS.CreateTemp(dir)
	return faultFile{f, fs}, err
}

func (fs *faultFS) Rename(a, b string) error {
	if fs.failRename {
		return errors.New("rename")
	}
	return fs.OS.Rename(a, b)
}

func (fs *faultFS) SyncDir(d string) error {
	if fs.failSyncDir {
		return errors.New("fsync dir")
	}
	return fs.OS.SyncDir(d)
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
			f := open(t, dir, WithFS(fs))
			if err := f.CreatePolicy(ctx, pol("p1")); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(filepath.Join(dir, fileName))

			set(fs)
			cur := pol("p1")
			next := cur
			next.Constraints.MaxRisk = 40
			applied, _ := autonomy.ApplyPolicyUpdate(cur, next, meta(1))
			if _, err := f.UpdatePolicy(ctx, orgA, "p1", 1, applied); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("update = %v, want unavailable", err)
			}
			if err := f.CreatePolicy(ctx, pol("p2")); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("create = %v, want unavailable", err)
			}
			got, _ := f.GetPolicy(ctx, orgA, "p1")
			if got.Revision != 1 || got.Constraints.MaxRisk != 10 {
				t.Fatalf("memory changed after a failed write: %+v", got)
			}
			if _, err := f.GetPolicy(ctx, orgA, "p2"); !errors.Is(err, autonomy.ErrNotFound) {
				t.Fatalf("a failed create left p2 in memory: %v", err)
			}
			after, _ := os.ReadFile(filepath.Join(dir, fileName))
			if string(before) != string(after) {
				t.Fatal("state file changed after a failed write")
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if atomicfile.IsTemp(e.Name()) {
					t.Fatalf("temp file left behind: %s", e.Name())
				}
			}
			*fs = faultFS{} // диск восстановился: тот же CAS применим, ничего не потеряно
			if _, err := f.UpdatePolicy(ctx, orgA, "p1", 1, applied); err != nil {
				t.Fatalf("retry after recovery: %v", err)
			}
		})
	}
}

func TestUnprovableOutcomePoisonsStore(t *testing.T) {
	dir := t.TempDir()
	fs := &faultFS{}
	f := open(t, dir, WithFS(fs))
	if err := f.CreatePolicy(ctx, pol("p1")); err != nil {
		t.Fatal(err)
	}
	fs.failSyncDir = true // rename прошёл, запись каталога не подтверждена
	if err := f.CreatePolicy(ctx, pol("p2")); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("create = %v, want unavailable", err)
	}
	fs.failSyncDir = false
	if _, err := f.GetPolicy(ctx, orgA, "p1"); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("read after an unprovable outcome = %v, want unavailable", err)
	}
	if err := f.CreatePolicy(ctx, pol("p3")); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("write after an unprovable outcome = %v, want unavailable", err)
	}
	// Переоткрытие читает то, что действительно лежит на диске.
	if _, err := open(t, dir).GetPolicy(ctx, orgA, "p2"); err != nil {
		t.Fatalf("after reopen: %v", err)
	}
}

func TestStaleTempFilesAreRemoved(t *testing.T) {
	dir := t.TempDir()
	open(t, dir)
	stale := filepath.Join(dir, ".atomic-123.tmp")
	if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	open(t, dir)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale temp was not removed")
	}
}
