// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

var (
	auOrg1  = autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	auTeam1 = autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "t1"}
	auTeam2 = autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "t2"}
	auUser  = func(id string) autonomy.Actor { return autonomy.Actor{Kind: autonomy.ActorUser, ID: id} }
)

func auInput() autonomy.Constraints { return autonomy.Constraints{ModeCeiling: autonomy.Observe} }

// svcFixture — реальный сервис: файловые репозитории → критичный аудит → Access веб-области (webAccess).
type svcFixture struct {
	svc   *autonomy.Service
	rec   *flakyRecorder
	repos autonomyRepos // неаудируемые репозитории того же хранилища: для проверки, что дошло до записи
}

func newAutonomySvc(t *testing.T, access autonomy.Access) svcFixture {
	t.Helper()
	repos := newAutonomy(t)
	rec := newRecorder(t)
	audited, err := newAuditedAutonomyRepos(repos, rec)
	if err != nil {
		t.Fatal(err)
	}
	if access == nil {
		access = autonomyAccess{base: webAccess()}
	}
	svc, err := autonomy.NewService(autonomy.Deps{Repos: audited, Access: access})
	if err != nil {
		t.Fatal(err)
	}
	return svcFixture{svc: svc, rec: rec, repos: repos}
}

func TestAutonomyAccessUsesTheSameRulesAsTargetGroups(t *testing.T) {
	a := autonomyAccess{base: webAccess()}
	allow := map[string][]autonomy.OwnerScope{"orgadmin": {auOrg1}, "tadmin": {auTeam1}}
	deny := map[string][]autonomy.OwnerScope{
		"orgadmin": {auTeam1, auTeam2}, // администратор организации не получает Team-объекты
		"tadmin":   {auOrg1, auTeam2},  // админ Team не получает чужую Team и организацию
		"viewer":   {auOrg1, auTeam1},  // членство без права управления
		"stranger": {auOrg1, auTeam1},
		"multi":    {{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "gone"}}, // Team вне Directory
	}
	for u, owners := range allow {
		for _, o := range owners {
			if err := a.AuthorizeAdmin(bg, auUser(u), o, autonomy.AdminPolicyCreate); err != nil {
				t.Errorf("%s on %+v = %v, want allowed", u, o, err)
			}
		}
	}
	for u, owners := range deny {
		for _, o := range owners {
			if err := a.AuthorizeAdmin(bg, auUser(u), o, autonomy.AdminPolicyUpdate); !errors.Is(err, autonomy.ErrForbidden) {
				t.Errorf("%s on %+v = %v, want forbidden", u, o, err)
			}
		}
	}
}

func TestAutonomyAccessDoesNotRevealOwnershipAndFailsClosed(t *testing.T) {
	a := autonomyAccess{base: webAccess()}
	foreign := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-other"}
	ghost := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "ghost"}
	e1 := a.AuthorizeAdmin(bg, auUser("tadmin"), foreign, autonomy.AdminPolicyCreate)
	e2 := a.AuthorizeAdmin(bg, auUser("tadmin"), ghost, autonomy.AdminPolicyCreate)
	e3 := a.AuthorizeAdmin(bg, auUser("nobody"), auTeam1, autonomy.AdminPolicyCreate)
	for _, e := range []error{e1, e2, e3} {
		if !errors.Is(e, autonomy.ErrForbidden) || e.Error() != e1.Error() {
			t.Fatalf("answers differ: %v / %v / %v", e1, e2, e3)
		}
	}
	for name, actor := range map[string]autonomy.Actor{
		"service":   {Kind: "service", ID: "tadmin"},
		"scheduler": {Kind: "scheduler", ID: "tadmin"},
		"no id":     {Kind: autonomy.ActorUser},
	} {
		if err := a.AuthorizeAdmin(bg, actor, auTeam1, autonomy.AdminPolicyCreate); !errors.Is(err, autonomy.ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	if err := a.AuthorizeAdmin(bg, auUser("tadmin"), autonomy.OwnerScope{}, autonomy.AdminPolicyCreate); !errors.Is(err, autonomy.ErrForbidden) {
		t.Errorf("invalid owner = %v, want forbidden", err)
	}
	// Источник прав недоступен — сбой зависимости, а не «запрещено».
	broken := webAccess()
	broken.dir = fakeDir{err: errors.New("down")}
	if err := (autonomyAccess{base: broken}).AuthorizeAdmin(bg, auUser("tadmin"), auTeam1, autonomy.AdminPolicyCreate); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Errorf("directory down = %v, want unavailable", err)
	}
	noAccess := webAccess()
	noAccess.access = nil
	if err := (autonomyAccess{base: noAccess}).AuthorizeAdmin(bg, auUser("orgadmin"), auOrg1, autonomy.AdminPolicyCreate); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Errorf("no access source = %v, want unavailable", err)
	}
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if err := a.AuthorizeAdmin(canceled, auUser("orgadmin"), auOrg1, autonomy.AdminPolicyCreate); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Errorf("canceled = %v, want unavailable", err)
	}
}

func TestLocalAutonomyAccess(t *testing.T) {
	can := true
	a := autonomyAccess{base: targetAccess{local: LocalIdentity{CurrentUserID: func() string { return "me" }, CanManageTargets: func() bool { return can }}}}
	local := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "local"}
	if err := a.AuthorizeAdmin(bg, auUser("me"), local, autonomy.AdminProfileCreate); err != nil {
		t.Fatalf("the signed-in user with the permission = %v", err)
	}
	for name, c := range map[string]struct {
		actor autonomy.Actor
		owner autonomy.OwnerScope
	}{
		"another user":         {auUser("someone-else"), local},
		"server organization":  {auUser("me"), auOrg1},
		"team in local scope":  {auUser("me"), autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "local", TeamID: "t"}},
		"non-user actor":       {autonomy.Actor{Kind: "service", ID: "me"}, local},
		"invalid actor":        {autonomy.Actor{}, local},
		"zero owner":           {auUser("me"), autonomy.OwnerScope{}},
		"unknown owner kind":   {auUser("me"), autonomy.OwnerScope{Kind: "x", OrganizationID: "local"}},
		"organization of team": {auUser("me"), autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "local", TeamID: "t"}},
	} {
		if err := a.AuthorizeAdmin(bg, c.actor, c.owner, autonomy.AdminProfileCreate); !errors.Is(err, autonomy.ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	can = false
	if err := a.AuthorizeAdmin(bg, auUser("me"), local, autonomy.AdminProfileCreate); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("a user without the permission = %v, want forbidden", err)
	}
	if err := (autonomyAccess{}).AuthorizeAdmin(bg, auUser("me"), local, autonomy.AdminProfileCreate); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("no local identity = %v, want forbidden", err)
	}
}

// opsOn возвращает все девять мутаций сервиса для владельца owner от имени actor. prep создаёт существующие
// агрегаты напрямую в репозитории (минуя сервис) и возвращает их ID.
type svcOp struct {
	name string
	run  func(f svcFixture, actor autonomy.Actor, owner autonomy.OwnerScope, ids seeded) error
}

type seeded struct{ pol, prf, bnd string }

// seed создаёт по одному агрегату в owner напрямую в репозитории (это не путь сервиса, а подготовка данных).
func (f svcFixture) seed(t *testing.T, owner autonomy.OwnerScope) seeded {
	t.Helper()
	prov, _ := autonomy.NewProvenance("user", "seed", when)
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	s := seeded{pol: "pol-seed", prf: "prf-seed", bnd: "bnd-seed"}
	if err := f.repos.CreateProfile(bg, autonomy.Profile{ID: s.prf, Owner: owner, Constraints: auInput(), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov}); err != nil {
		t.Fatal(err)
	}
	if err := f.repos.CreatePolicy(bg, autonomy.Policy{ID: s.pol, Owner: owner, Scope: scope, Constraints: auInput(), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov}); err != nil {
		t.Fatal(err)
	}
	if err := f.repos.CreateBinding(bg, autonomy.Binding{ID: s.bnd, ProfileID: s.prf, Owner: owner, Scope: scope, Revision: 1, Lifecycle: autonomy.Active, Provenance: prov}); err != nil {
		t.Fatal(err)
	}
	return s
}

func svcOps() []svcOp {
	scopeOf := func(o autonomy.OwnerScope) autonomy.ScopeRef {
		return autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: o.OrganizationID, TeamID: o.TeamID}
	}
	strict := autonomy.Constraints{ModeCeiling: autonomy.Observe, RequireAudit: true}
	return []svcOp{
		{"policy create", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, _ seeded) error {
			_, err := f.svc.CreatePolicy(bg, a, o, autonomy.PolicyInput{Scope: scopeOf(o), Constraints: auInput()})
			return err
		}},
		{"policy update", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.UpdatePolicy(bg, a, o, s.pol, 1, autonomy.PolicyInput{Scope: scopeOf(o), Constraints: strict})
			return err
		}},
		{"policy deactivate", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.DeactivatePolicy(bg, a, o, s.pol, 1)
			return err
		}},
		{"profile create", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, _ seeded) error {
			_, err := f.svc.CreateProfile(bg, a, o, autonomy.ProfileInput{Constraints: auInput()})
			return err
		}},
		{"profile update", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.UpdateProfile(bg, a, o, s.prf, 1, autonomy.ProfileInput{Constraints: strict})
			return err
		}},
		{"profile deactivate", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.DeactivateProfile(bg, a, o, s.prf, 1)
			return err
		}},
		{"binding create", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.CreateBinding(bg, a, o, autonomy.BindingInput{ProfileID: s.prf, Scope: scopeOf(o)})
			return err
		}},
		{"binding update", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.UpdateBinding(bg, a, o, s.bnd, 1, autonomy.BindingInput{ProfileID: s.prf, Scope: scopeOf(o)})
			return err
		}},
		{"binding deactivate", func(f svcFixture, a autonomy.Actor, o autonomy.OwnerScope, s seeded) error {
			_, err := f.svc.DeactivateBinding(bg, a, o, s.bnd, 1)
			return err
		}},
	}
}

func TestEveryAutonomyMutationIsAuthorizedBeforeTheAuditIntentAndTheRepository(t *testing.T) {
	for _, op := range svcOps() {
		for name, c := range map[string]struct {
			actor autonomy.Actor
			owner autonomy.OwnerScope
			want  error
		}{
			"viewer without the permission": {auUser("viewer"), auTeam1, autonomy.ErrForbidden},
			"org admin on a team object":    {auUser("orgadmin"), auTeam1, autonomy.ErrForbidden},
			"admin of another team":         {auUser("tadmin"), auTeam2, autonomy.ErrForbidden},
			"foreign organization":          {auUser("orgadmin"), autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-other"}, autonomy.ErrForbidden},
			"spoofed actor kind":            {autonomy.Actor{Kind: "service", ID: "orgadmin"}, auOrg1, autonomy.ErrForbidden},
			"unknown user":                  {auUser("nobody"), auOrg1, autonomy.ErrForbidden},
		} {
			t.Run(op.name+"/"+name, func(t *testing.T) {
				f := newAutonomySvc(t, nil)
				s := f.seed(t, c.owner) // агрегаты существуют: отказ не должен зависеть от их наличия
				before := f.rec.intents
				err := op.run(f, c.actor, c.owner, s)
				if !errors.Is(err, c.want) {
					t.Fatalf("err = %v, want %v", err, c.want)
				}
				if f.rec.intents != before || f.rec.outcomes != 0 {
					t.Fatalf("a denied mutation must not touch the audit journal: intents %d→%d outcomes=%d", before, f.rec.intents, f.rec.outcomes)
				}
				if p, _ := f.repos.GetPolicy(bg, c.owner, s.pol); p.Revision != 1 || p.Lifecycle != autonomy.Active {
					t.Fatalf("a denied mutation changed the repository: %+v", p)
				}
			})
		}
	}
}

func TestAnUnavailableAccessSourceFailsClosedWithoutAnIntent(t *testing.T) {
	broken := webAccess()
	broken.dir = fakeDir{err: errors.New("down")}
	for _, op := range svcOps() {
		f := newAutonomySvc(t, autonomyAccess{base: broken})
		s := f.seed(t, auTeam1)
		if err := op.run(f, auUser("tadmin"), auTeam1, s); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", op.name, err)
		}
		if f.rec.intents != 0 {
			t.Errorf("%s: an intent was written although authorization could not be decided", op.name)
		}
	}
}

func TestAnAuthorizedAutonomyMutationIsAuditedOnceWithItsOutcome(t *testing.T) {
	for _, op := range svcOps() {
		t.Run(op.name, func(t *testing.T) {
			f := newAutonomySvc(t, nil)
			s := f.seed(t, auTeam1)
			if err := op.run(f, auUser("tadmin"), auTeam1, s); err != nil {
				t.Fatal(err)
			}
			if f.rec.intents != 1 || f.rec.outcomes != 1 {
				t.Fatalf("intents=%d outcomes=%d, want 1/1", f.rec.intents, f.rec.outcomes)
			}
			if p := pending(t, f.rec, "org-1"); len(p) != 0 {
				t.Fatalf("the outcome must be recorded: %+v", p)
			}
		})
	}
}

func TestServerStampsProvenanceAndIdentityNotTheClient(t *testing.T) {
	f := newAutonomySvc(t, nil)
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1", TeamID: "t1"}
	p, err := f.svc.CreatePolicy(bg, auUser("tadmin"), auTeam1, autonomy.PolicyInput{Scope: scope, Constraints: auInput()})
	if err != nil {
		t.Fatal(err)
	}
	if p.Revision != 1 || p.Lifecycle != autonomy.Active || p.Owner != auTeam1 || p.ID == "" ||
		p.Provenance.CreatedByKind != autonomy.ActorUser || p.Provenance.CreatedByID != "tadmin" || p.Provenance.UpdatedByID != "tadmin" {
		t.Fatalf("created: %+v", p)
	}
	stored, err := f.repos.GetPolicy(bg, auTeam1, p.ID)
	if err != nil || stored.Provenance != p.Provenance {
		t.Fatalf("stored: %+v, %v", stored, err)
	}
	u, err := f.svc.UpdatePolicy(bg, auUser("tadmin"), auTeam1, p.ID, 1, autonomy.PolicyInput{Scope: scope, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, RequireAudit: true}})
	if err != nil || u.Revision != 2 || u.Provenance.CreatedByID != "tadmin" || u.Provenance.UpdatedByID != "tadmin" || u.Owner != auTeam1 || u.ID != p.ID {
		t.Fatalf("updated: %+v, %v", u, err)
	}
}

func TestAutonomyCASTombstoneAndTenantIsolationSurviveTheService(t *testing.T) {
	f := newAutonomySvc(t, nil)
	s := f.seed(t, auTeam1)
	in := autonomy.PolicyInput{Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1", TeamID: "t1"}, Constraints: auInput()}

	if _, err := f.svc.UpdatePolicy(bg, auUser("tadmin"), auTeam1, s.pol, 9, in); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("a stale revision = %v, want conflict", err)
	}
	if _, err := f.svc.DeactivatePolicy(bg, auUser("tadmin"), auTeam1, s.pol, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UpdatePolicy(bg, auUser("tadmin"), auTeam1, s.pol, 2, in); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("an update of a tombstone = %v, want not found (no reactivation)", err)
	}
	if _, err := f.svc.DeactivatePolicy(bg, auUser("tadmin"), auTeam1, s.pol, 2); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a repeated deactivation = %v, want not found", err)
	}
	// Админ другой Team: отказ одинаков для существующего и несуществующего агрегата — наличие не раскрывается.
	other := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "t2"}
	_, e1 := f.svc.UpdatePolicy(bg, auUser("tadmin"), other, s.pol, 1, in)
	_, e2 := f.svc.UpdatePolicy(bg, auUser("tadmin"), other, "pol-does-not-exist", 1, in)
	if !errors.Is(e1, autonomy.ErrForbidden) || e1.Error() != e2.Error() {
		t.Fatalf("existence leaked across tenants: %v / %v", e1, e2)
	}
	// Binding на профиль другого владельца репозиторий отвергает, а сервис не превращает это в успех.
	prfOther := f.seedProfile(t, autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}, "prf-org")
	if _, err := f.svc.CreateBinding(bg, auUser("tadmin"), auTeam1, autonomy.BindingInput{ProfileID: prfOther, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1", TeamID: "t1"}}); err == nil {
		t.Fatal("a cross-owner profile binding must be refused")
	}
}

func (f svcFixture) seedProfile(t *testing.T, owner autonomy.OwnerScope, id string) string {
	t.Helper()
	prov, _ := autonomy.NewProvenance("user", "seed", when)
	if err := f.repos.CreateProfile(bg, autonomy.Profile{ID: id, Owner: owner, Constraints: auInput(), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestEveryAutonomyMutationReportsAnUnknownOutcome(t *testing.T) {
	for _, op := range svcOps() {
		t.Run(op.name, func(t *testing.T) {
			f := newAutonomySvc(t, nil)
			s := f.seed(t, auTeam1)
			f.rec.failOutcome = true
			err := op.run(f, auUser("tadmin"), auTeam1, s)
			if !errors.Is(err, audit.ErrOutcomeUnknown) {
				t.Fatalf("err = %v, want audit.ErrOutcomeUnknown through the service", err)
			}
			if errors.Is(err, autonomy.ErrUnavailable) || errors.Is(err, autonomy.ErrConflict) {
				t.Fatalf("an unknown outcome must not look like unavailable/conflict: %v", err)
			}
			if len(pending(t, f.rec, "org-1")) != 1 {
				t.Fatal("the intent must stay pending for reconciliation")
			}
		})
	}
}

func TestNewAutonomyServiceOnAFileStore(t *testing.T) {
	st := NewFile(t.TempDir())
	t.Cleanup(closeCriticalRecordersForTesting)
	if _, err := NewAutonomyService(st, LocalIdentity{}); err != nil {
		t.Fatalf("file store: %v", err)
	}
	if _, err := NewAutonomyService(unknownStore{}, LocalIdentity{}); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("an unknown store = %v, want unavailable", err)
	}
	// Локальный пользователь без входа ничего не меняет, даже если сервис собран.
	svc, err := NewAutonomyService(NewFile(t.TempDir()), LocalIdentity{CurrentUserID: func() string { return "" }, CanManageTargets: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	local := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "local"}
	if _, err := svc.CreateProfile(bg, auUser("me"), local, autonomy.ProfileInput{Constraints: auInput()}); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("create without a session = %v, want forbidden", err)
	}
	ok, err := NewAutonomyService(NewFile(t.TempDir()), LocalIdentity{CurrentUserID: func() string { return "me" }, CanManageTargets: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ok.CreateProfile(bg, auUser("me"), local, autonomy.ProfileInput{Constraints: auInput()})
	if err != nil || got.Owner != local || got.Provenance.CreatedByID != "me" {
		t.Fatalf("create with a session: %+v, %v", got, err)
	}
}

// TestNoBypassOfTheAutonomyService: мутирующие репозитории Autonomy не должны быть доступны вне хранилища.
// Production-код вне internal/store и internal/pgstore не вправе ни получать репозитории Autonomy хранилища, ни
// импортировать файловую реализацию: единственный путь — store.NewAutonomyService.
func TestNoBypassOfTheAutonomyService(t *testing.T) {
	root := filepath.Join("..", "..")
	forbiddenIdents := map[string]bool{"AutonomyRepositories": true, "OpenAutonomyRepos": true, "NewAuditedAutonomy": true, "NewAuditedAutonomyRepos": true}
	allowedDirs := []string{"internal/store", "internal/pgstore"}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "node_modules", ".git", "frontend", "wailsjs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		for _, dir := range allowedDirs {
			if strings.HasPrefix(rel, dir+"/") {
				return nil
			}
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return nil
		}
		for _, imp := range f.Imports {
			if strings.HasSuffix(strings.Trim(imp.Path.Value, `"`), "internal/store/autonomyrepo") {
				t.Errorf("%s imports the file Autonomy repositories directly: use store.NewAutonomyService", rel)
			}
		}
		full, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(full, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && forbiddenIdents[id.Name] {
				t.Errorf("%s references %s: Autonomy repositories must stay behind store.NewAutonomyService", rel, id.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type commandIDs string

func (g commandIDs) NewID(prefix string) (string, error) { return prefix + string(g), nil }

func TestAutonomyServiceSameKeyRetriesAreIdempotentAcrossLifecycle(t *testing.T) {
	ctx := context.Background()
	repos := newAutonomy(t)
	rec := newRecorder(t)
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return at }
	makeService := func(key commandIDs) *autonomy.Service {
		t.Helper()
		audited, err := newAuditedAutonomyReposWithIDsAndClock(repos, rec, key, clock)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := autonomy.NewService(autonomy.Deps{Repos: audited, Reader: repos, Access: autonomyAccess{base: webAccess()}, Clock: clock, IDs: key})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	actor := auUser("orgadmin")
	input := autonomy.PolicyInput{Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe}}
	create := makeService("create-command")
	first, err := create.CreatePolicy(ctx, actor, auOrg1, input)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := create.CreatePolicy(ctx, actor, auOrg1, input)
	if err != nil || replayed.ID != first.ID || replayed.Revision != first.Revision {
		t.Fatalf("create replay = %+v, %v", replayed, err)
	}
	changedCreate := input
	changedCreate.Constraints.MaxRisk = 1
	if _, err := create.CreatePolicy(ctx, actor, auOrg1, changedCreate); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("same key with changed create payload = %v, want conflict", err)
	}

	updatedInput := input
	updatedInput.Constraints.MaxRisk = 50
	update := makeService("update-command")
	firstUpdate, err := update.UpdatePolicy(ctx, actor, auOrg1, first.ID, 1, updatedInput)
	if err != nil {
		t.Fatal(err)
	}
	replayedUpdate, err := update.UpdatePolicy(ctx, actor, auOrg1, first.ID, 1, updatedInput)
	if err != nil || replayedUpdate.Revision != firstUpdate.Revision {
		t.Fatalf("update replay = %+v, %v", replayedUpdate, err)
	}
	changedUpdate := updatedInput
	changedUpdate.Constraints.MaxRisk = 51
	if _, err := update.UpdatePolicy(ctx, actor, auOrg1, first.ID, 1, changedUpdate); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("same key with changed update payload = %v, want conflict", err)
	}

	deactivate := makeService("deactivate-command")
	firstDeactivation, err := deactivate.DeactivatePolicy(ctx, actor, auOrg1, first.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	replayedDeactivation, err := deactivate.DeactivatePolicy(ctx, actor, auOrg1, first.ID, 2)
	if err != nil || replayedDeactivation.Revision != firstDeactivation.Revision || replayedDeactivation.Lifecycle != autonomy.Deactivated {
		t.Fatalf("deactivate replay = %+v, %v", replayedDeactivation, err)
	}
}
