// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/target"
)

var bg = context.Background()

// ---------- fakes ----------

type fakeCatalog struct {
	clusters map[string]k8s.ClusterMeta
	err      error
}

func (f fakeCatalog) Get(id string) (*k8s.ClusterMeta, error) {
	if f.err != nil {
		return nil, f.err
	}
	m, ok := f.clusters[id]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return &m, nil
}

type fakeDir struct {
	teams []auth.Team
	err   error
}

func (f fakeDir) DefaultTeam() string                     { return "" }
func (f fakeDir) Teams() ([]auth.Team, error)             { return f.teams, f.err }
func (fakeDir) CreateTeam(string) (*auth.Team, error)     { return nil, errors.New("unused") }
func (fakeDir) RenameTeam(string, string) error           { return errors.New("unused") }
func (fakeDir) DeleteTeam(string) error                   { return errors.New("unused") }
func (fakeDir) Members(string) ([]auth.Member, error)     { return nil, errors.New("unused") }
func (fakeDir) SetMember(string, string, auth.Role) error { return errors.New("unused") }
func (fakeDir) RemoveMember(string, string) error         { return errors.New("unused") }
func (fakeDir) MoveCluster(string, string) error          { return errors.New("unused") }

type fakeAccess struct {
	roles  map[string]map[string]auth.Role // user → team → role
	admins map[string]bool
}

func (fakeAccess) ClusterTeam(string) (string, bool) { return "", false }
func (f fakeAccess) TeamRole(u, t string) (auth.Role, bool) {
	r, ok := f.roles[u][t]
	return r, ok
}
func (f fakeAccess) TeamRoles(u string) map[string]auth.Role { return f.roles[u] }
func (f fakeAccess) IsOrgAdmin(u string) bool                { return f.admins[u] }

func user(id string) target.Actor { return target.Actor{Kind: target.ActorUser, ID: id} }

// ---------- ownership ----------

func webOwnership(c fakeCatalog, d fakeDir) targetOwnership {
	return targetOwnership{clusters: c, orgID: "org-1", dir: d}
}

func TestOwnershipWebModeResolvesFromTrustedCatalog(t *testing.T) {
	cat := fakeCatalog{clusters: map[string]k8s.ClusterMeta{
		"c-team": {ID: "c-team", TeamID: "t1"},
		"c-org":  {ID: "c-org"},
	}}
	r := webOwnership(cat, fakeDir{teams: []auth.Team{{ID: "t1"}}})

	got, err := r.ResolveClusterOwner(bg, "c-team")
	if err != nil || got != (target.ClusterOwner{OrgID: "org-1", TeamID: "t1"}) {
		t.Fatalf("team-owned cluster: %+v, %v", got, err)
	}
	// Пустой TeamID — Organization-owned кластер, а не wildcard и не «первая Team».
	got, err = r.ResolveClusterOwner(bg, "c-org")
	if err != nil || got != (target.ClusterOwner{OrgID: "org-1"}) {
		t.Fatalf("organization-owned cluster: %+v, %v", got, err)
	}
}

func TestOwnershipFailsClosed(t *testing.T) {
	boom := errors.New("catalog down")
	cases := map[string]struct {
		r    targetOwnership
		id   string
		want error
	}{
		"unknown cluster (file)":   {webOwnership(fakeCatalog{}, fakeDir{}), "ghost", target.ErrNotFound},
		"unknown cluster (pg)":     {webOwnership(fakeCatalog{err: pgstore.ErrClusterNotFound}, fakeDir{}), "ghost", target.ErrNotFound},
		"catalog unavailable":      {webOwnership(fakeCatalog{err: boom}, fakeDir{}), "c1", target.ErrUnavailable},
		"nil catalog":              {targetOwnership{orgID: "org-1"}, "c1", target.ErrUnavailable},
		"catalog id mismatch":      {webOwnership(fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "other"}}}, fakeDir{}), "c1", target.ErrUnavailable},
		"stale team not in dir":    {webOwnership(fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "c1", TeamID: "gone"}}}, fakeDir{teams: []auth.Team{{ID: "t1"}}}), "c1", target.ErrUnavailable},
		"directory unavailable":    {webOwnership(fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "c1", TeamID: "t1"}}}, fakeDir{err: boom}), "c1", target.ErrUnavailable},
		"team without a directory": {targetOwnership{clusters: fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "c1", TeamID: "t1"}}}, orgID: "org-1"}, "c1", target.ErrUnavailable},
		"invalid team id":          {webOwnership(fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "c1", TeamID: "bad|team"}}}, fakeDir{teams: []auth.Team{{ID: "bad|team"}}}), "c1", target.ErrUnavailable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := c.r.ResolveClusterOwner(bg, c.id)
			if !errors.Is(err, c.want) {
				t.Fatalf("= %+v, %v; want %v", got, err, c.want)
			}
			if got != (target.ClusterOwner{}) {
				t.Fatalf("a refusal must carry no owner: %+v", got)
			}
		})
	}
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if _, err := webOwnership(fakeCatalog{clusters: map[string]k8s.ClusterMeta{"c1": {ID: "c1"}}}, fakeDir{}).ResolveClusterOwner(canceled, "c1"); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("canceled context = %v, want unavailable", err)
	}
}

func TestOwnershipLocalMode(t *testing.T) {
	local := func(m k8s.ClusterMeta) targetOwnership {
		return targetOwnership{clusters: fakeCatalog{clusters: map[string]k8s.ClusterMeta{m.ID: m}}}
	}
	got, err := local(k8s.ClusterMeta{ID: "c1"}).ResolveClusterOwner(bg, "c1")
	if err != nil || got != (target.ClusterOwner{OrgID: target.LocalOrgID}) {
		t.Fatalf("local cluster: %+v, %v", got, err)
	}
	// Team в локальной области не поддерживается: непустой TeamID без доверенного Directory — отказ.
	if _, err := local(k8s.ClusterMeta{ID: "c1", TeamID: "t1"}).ResolveClusterOwner(bg, "c1"); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("team id in the local scope = %v, want unavailable", err)
	}
	// Directory без OrgID — противоречивая конфигурация, а не «локальная область с командами».
	r := local(k8s.ClusterMeta{ID: "c1"})
	r.dir = fakeDir{}
	if _, err := r.ResolveClusterOwner(bg, "c1"); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("directory without an organization = %v, want unavailable", err)
	}
}

// ---------- access ----------

func webAccess() targetAccess {
	return targetAccess{
		orgID: "org-1",
		dir:   fakeDir{teams: []auth.Team{{ID: "t1"}, {ID: "t2"}}},
		access: fakeAccess{
			roles: map[string]map[string]auth.Role{
				"tadmin": {"t1": auth.RoleAdmin},
				"viewer": {"t1": auth.RoleUser},
				"multi":  {"t1": auth.RoleUser, "t2": auth.RoleUser, "gone": auth.RoleAdmin},
			},
			admins: map[string]bool{"orgadmin": true},
		},
	}
}

func TestAuthorizeGroupAdminRules(t *testing.T) {
	a := webAccess()
	orgOwner, t1, t2 := target.OrganizationOwner("org-1"), target.TeamOwner("org-1", "t1"), target.TeamOwner("org-1", "t2")
	allow := map[string][]target.OwnerScope{"orgadmin": {orgOwner}, "tadmin": {t1}}
	deny := map[string][]target.OwnerScope{
		"orgadmin": {t1, t2},                            // администратор организации не получает Team-группы
		"tadmin":   {orgOwner, t2},                      // админ Team не получает чужую Team и организацию
		"viewer":   {orgOwner, t1, t2},                  // членство без права управления
		"stranger": {orgOwner, t1},                      // не участник
		"multi":    {target.TeamOwner("org-1", "gone")}, // Team вне Directory
	}
	for u, owners := range allow {
		for _, o := range owners {
			if err := a.AuthorizeGroupAdmin(bg, user(u), o, target.AdminGroupCreate); err != nil {
				t.Errorf("%s on %+v = %v, want allowed", u, o, err)
			}
		}
	}
	for u, owners := range deny {
		for _, o := range owners {
			if err := a.AuthorizeGroupAdmin(bg, user(u), o, target.AdminGroupUpdate); !errors.Is(err, target.ErrForbidden) {
				t.Errorf("%s on %+v = %v, want forbidden", u, o, err)
			}
		}
	}
}

func TestAuthorizeGroupAdminDoesNotRevealOwnershipAndFailsClosed(t *testing.T) {
	a := webAccess()
	// Чужая Organization, несуществующая Team и неизвестный пользователь неотличимы.
	e1 := a.AuthorizeGroupAdmin(bg, user("tadmin"), target.OrganizationOwner("org-other"), target.AdminGroupCreate)
	e2 := a.AuthorizeGroupAdmin(bg, user("tadmin"), target.TeamOwner("org-1", "ghost"), target.AdminGroupCreate)
	e3 := a.AuthorizeGroupAdmin(bg, user("nobody"), target.TeamOwner("org-1", "t1"), target.AdminGroupCreate)
	for _, e := range []error{e1, e2, e3} {
		if !errors.Is(e, target.ErrForbidden) || e.Error() != e1.Error() {
			t.Fatalf("answers differ: %v / %v / %v", e1, e2, e3)
		}
	}
	for name, actor := range map[string]target.Actor{
		"system":    {Kind: target.ActorSystem, ID: "tadmin"},
		"scheduler": {Kind: target.ActorScheduler, ID: "tadmin"},
		"no id":     {Kind: target.ActorUser},
	} {
		if err := a.AuthorizeGroupAdmin(bg, actor, target.TeamOwner("org-1", "t1"), target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	if err := a.AuthorizeGroupAdmin(bg, user("tadmin"), target.OwnerScope{}, target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Errorf("invalid owner = %v, want forbidden", err)
	}
	// Источник прав недоступен — отказ, но не «запрещено»: вызывающий отличает сбой зависимости.
	broken := a
	broken.dir = fakeDir{err: errors.New("down")}
	if err := broken.AuthorizeGroupAdmin(bg, user("tadmin"), target.TeamOwner("org-1", "t1"), target.AdminGroupCreate); !errors.Is(err, target.ErrUnavailable) {
		t.Errorf("directory down = %v, want unavailable", err)
	}
	noAccess := a
	noAccess.access = nil
	if err := noAccess.AuthorizeGroupAdmin(bg, user("orgadmin"), target.OrganizationOwner("org-1"), target.AdminGroupCreate); !errors.Is(err, target.ErrUnavailable) {
		t.Errorf("no access source = %v, want unavailable", err)
	}
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if err := a.AuthorizeGroupAdmin(canceled, user("orgadmin"), target.OrganizationOwner("org-1"), target.AdminGroupCreate); !errors.Is(err, target.ErrUnavailable) {
		t.Errorf("canceled = %v, want unavailable", err)
	}
}

func TestViewerFor(t *testing.T) {
	a := webAccess()
	scopes := func(u string) []target.OwnerScope {
		t.Helper()
		v, err := a.ViewerFor(bg, user(u))
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		return v.Scopes
	}
	org, t1, t2 := target.OrganizationOwner("org-1"), target.TeamOwner("org-1", "t1"), target.TeamOwner("org-1", "t2")
	if got := scopes("multi"); len(got) != 3 || got[0] != org || got[1] != t1 || got[2] != t2 {
		t.Fatalf("member of two teams (and a deleted one): %+v", got) // удалённая Team видимости не даёт
	}
	if got := scopes("viewer"); len(got) != 2 || got[0] != org || got[1] != t1 {
		t.Fatalf("viewer: %+v", got)
	}
	if got := scopes("orgadmin"); len(got) != 1 || got[0] != org {
		t.Fatalf("organization admin sees organization groups only: %+v", got)
	}
	if got := scopes("stranger"); len(got) != 0 {
		t.Fatalf("a stranger sees nothing: %+v", got)
	}
	if _, err := a.ViewerFor(bg, target.Actor{Kind: target.ActorSystem, ID: "multi"}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("system actor = %v, want forbidden", err)
	}
	a.dir = fakeDir{err: errors.New("down")}
	if _, err := a.ViewerFor(bg, user("multi")); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("directory down = %v, want unavailable", err)
	}
}

func TestLocalAccess(t *testing.T) {
	can := true
	a := targetAccess{local: LocalIdentity{CurrentUserID: func() string { return "me" }, CanManageTargets: func() bool { return can }}}
	local := target.OrganizationOwner(target.LocalOrgID)
	if err := a.AuthorizeGroupAdmin(bg, user("me"), local, target.AdminGroupCreate); err != nil {
		t.Fatalf("the signed-in user with the permission = %v", err)
	}
	if err := a.AuthorizeGroupAdmin(bg, user("someone-else"), local, target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a user who is not signed in = %v, want forbidden", err)
	}
	if err := a.AuthorizeGroupAdmin(bg, user("me"), target.OrganizationOwner("org-1"), target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a server organization in the local scope = %v, want forbidden", err)
	}
	if err := a.AuthorizeGroupAdmin(bg, user("me"), target.TeamOwner(target.LocalOrgID, "t"), target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a team in the local scope = %v, want forbidden", err)
	}
	can = false
	if err := a.AuthorizeGroupAdmin(bg, user("me"), local, target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a user without the permission = %v, want forbidden", err)
	}
	v, err := a.ViewerFor(bg, user("me"))
	if err != nil || len(v.Scopes) != 1 || v.Scopes[0] != local {
		t.Fatalf("local viewer: %+v, %v", v, err)
	}
	if _, err := a.ViewerFor(bg, user("someone-else")); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("local viewer of another user = %v, want forbidden", err)
	}
	if err := (targetAccess{}).AuthorizeGroupAdmin(bg, user("me"), local, target.AdminGroupCreate); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("no local identity = %v, want forbidden", err)
	}
}

// ---------- фабрики ----------

func TestFactoriesReuseOneFileInstancePerDirectory(t *testing.T) {
	st := NewFile(t.TempDir())
	t.Cleanup(closeCriticalRecordersForTesting)
	b1, err := OpenTargetBackend(st)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := OpenTargetBackend(st)
	if b1 != b2 {
		t.Fatal("two file backends on one directory: one would lose the other's writes")
	}
	r1, err := openAutonomyRepos(st)
	if err != nil {
		t.Fatal(err)
	}
	if r2, _ := openAutonomyRepos(st); r1 != r2 {
		t.Fatal("two autonomy repositories on one directory")
	}
	c1, err := OpenCriticalRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := OpenCriticalRecorder(st); c1 != c2 {
		t.Fatal("two critical recorders on one directory")
	}
	if other, _ := OpenTargetBackend(NewFile(t.TempDir())); other == b1 {
		t.Fatal("different directories share a backend")
	}
}

type unknownStore struct{ Store }

func TestFactoriesRejectUnknownStores(t *testing.T) {
	if _, err := OpenTargetBackend(unknownStore{}); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("target = %v, want unavailable", err)
	}
	if _, err := openAutonomyRepos(unknownStore{}); err == nil {
		t.Fatal("autonomy: an unknown store must be refused")
	}
	if _, err := OpenCriticalRecorder(unknownStore{}); err == nil {
		t.Fatal("critical audit: an unknown store must be refused")
	}
}
