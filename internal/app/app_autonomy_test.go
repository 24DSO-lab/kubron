// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

var localAutonomyOwner = autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}

func localPolicyInput() autonomy.PolicyInput {
	return autonomy.PolicyInput{
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: target.LocalOrgID},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
	}
}

func TestDesktopStartupWiresAnAutonomyServiceInTheLocalScopeForTheSessionUser(t *testing.T) {
	ctx := context.Background()
	a := startedDesktop(t)

	svc, err := a.autonomyService()
	if err != nil || svc == nil {
		t.Fatalf("the Autonomy Service must be assembled at startup: %v, %v", svc, err)
	}
	// Без входа actor'а нет: отказ, а не actor «по умолчанию».
	if _, err := a.autonomyActor(); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("actor without a session = %v, want forbidden", err)
	}

	admin, err := a.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	me, err := a.autonomyActor()
	if err != nil || me.Kind != autonomy.ActorUser || me.ID != admin.ID {
		t.Fatalf("actor = %+v, %v; want the signed-in user %q", me, err, admin.ID)
	}

	p, err := svc.CreatePolicy(ctx, me, localAutonomyOwner, localPolicyInput())
	if err != nil || p.Owner != localAutonomyOwner || p.Revision != 1 {
		t.Fatalf("create in the local scope: %+v, %v", p, err)
	}
	// Мутация прошла через критичный аудит: ничего не ожидает сверки.
	rec, err := store.OpenCriticalRecorder(a.store)
	if err != nil {
		t.Fatal(err)
	}
	if pend, err := rec.ListPending(ctx, target.LocalOrgID, 10); err != nil || len(pend) != 0 {
		t.Fatalf("pending after an audited create: %+v, %v", pend, err)
	}

	// Чужие области не доверяются: ни организация сервера, ни Team без доверенного Directory.
	for name, owner := range map[string]autonomy.OwnerScope{
		"foreign organization": {Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
		"team in local scope":  {Kind: autonomy.OwnerTeam, OrganizationID: target.LocalOrgID, TeamID: "blue"},
	} {
		in := localPolicyInput()
		if _, err := svc.CreatePolicy(ctx, me, owner, in); !errors.Is(err, autonomy.ErrForbidden) && !errors.Is(err, autonomy.ErrInvalid) {
			t.Errorf("%s: err = %v, want a refusal (fail closed)", name, err)
		}
	}

	// Вышедший пользователь полномочий не сохраняет: Access смотрит на сессию вида, а не на прежний actor.
	a.auth.Logout()
	if _, err := svc.CreatePolicy(ctx, me, localAutonomyOwner, localPolicyInput()); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("create after logout = %v, want forbidden", err)
	}
	if _, err := a.autonomyActor(); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("actor after logout = %v, want forbidden", err)
	}
}

func TestEachWebSessionViewHasItsOwnAutonomyServiceBoundToItsSession(t *testing.T) {
	ctx := context.Background()
	root := startedDesktop(t)
	admin, err := root.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	rootSvc, err := root.autonomyService()
	if err != nil {
		t.Fatal(err)
	}

	v := NewSessionView(root, "test")
	t.Cleanup(func() { ReleaseView(v) })
	viewSvc, err := v.autonomyService()
	if err != nil || viewSvc == nil {
		t.Fatalf("a session view must assemble its own Autonomy Service: %v, %v", viewSvc, err)
	}
	if viewSvc == rootSvc {
		t.Fatal("a view must not share the root's Autonomy Service: its Access checks the root's session")
	}

	// У вида нет входа: actor'а нет, а actor корня (id админа) через сервис вида полномочий не получает.
	if _, err := v.autonomyActor(); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("a view without a session has an actor: %v", err)
	}
	rootActor := autonomy.Actor{Kind: autonomy.ActorUser, ID: admin.ID}
	if _, err := viewSvc.CreatePolicy(ctx, rootActor, localAutonomyOwner, localPolicyInput()); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("a view without a session mutated as the root's user: %v", err)
	}
	// Сессия корня при этом работает, и неудачная попытка вида ничего не записала.
	if _, err := rootSvc.CreatePolicy(ctx, rootActor, localAutonomyOwner, localPolicyInput()); err != nil {
		t.Fatalf("the root's own session must work: %v", err)
	}
}

func TestAClientCannotSubstituteTheActorOrTheOwnerOfAnAutonomyMutation(t *testing.T) {
	ctx := context.Background()
	a := startedDesktop(t)
	svc, err := a.autonomyService()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.auth.Setup("admin", testPass); err != nil {
		t.Fatal(err)
	}
	for name, actor := range map[string]autonomy.Actor{
		"another user id":      {Kind: autonomy.ActorUser, ID: "someone-else"},
		"service actor":        {Kind: "service", ID: "svc"},
		"empty actor":          {},
		"user kind without id": {Kind: autonomy.ActorUser},
	} {
		if _, err := svc.CreatePolicy(ctx, actor, localAutonomyOwner, localPolicyInput()); !errors.Is(err, autonomy.ErrForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
}

func TestAFailedAutonomyServiceIsNeverANilServiceWithoutAnError(t *testing.T) {
	k8s.SetKubronDir(t.TempDir())
	t.Cleanup(func() { k8s.SetKubronDir("") })
	a := NewApp(nil)
	t.Cleanup(func() { a.shutdown(context.Background()) })
	a.store = brokenStore{store.NewFile(k8s.GetKubronDir())}
	a.initAutonomy()
	svc, err := a.autonomyService()
	if svc != nil || !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("a missing service must fail closed: %v, %v", svc, err)
	}
	// Повторная сборка на исправном хранилище восстанавливает сервис и сбрасывает причину.
	a.store = store.NewFile(k8s.GetKubronDir())
	a.initAutonomy()
	if svc, err := a.autonomyService(); err != nil || svc == nil {
		t.Fatalf("recovery: %v, %v", svc, err)
	}
	// Незаполненное приложение (сервис не собирался) тоже отвечает отказом.
	if _, err := (&App{}).autonomyService(); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("an App without the service = %v, want unavailable", err)
	}
}

// Phase 2 не пишет в Kubernetes и не строит Plan/Approval/Run (ADR-0058): файл сборки Autonomy не импортирует ни
// клиент Kubernetes, ни пакеты исполнения, ни неаудируемые репозитории.
func TestAutonomyWiringHasNoKubernetesWriteOrExecutionPath(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "app_autonomy.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		for _, bad := range []string{"k8s.io/", "internal/store/autonomyrepo", "internal/pgstore", "/plan", "/approval", "/run", "/scheduler"} {
			if strings.Contains(path, bad) {
				t.Errorf("app_autonomy.go imports %q: Phase 2 wiring must not reach it", path)
			}
		}
	}
}

// Wails превращает каждый struct из сигнатур биндингов в «известный» тип: если там встретился time.Time,
// все поля time.Time во всех моделях получают тип time.Time вместо any, и vue-tsc падает на существующих
// приведениях типов. Время в публичных методах App передаётся числом или строкой.
func TestBoundAppMethodsDoNotExposeTimeTime(t *testing.T) {
	timeType := reflect.TypeOf(time.Time{})
	var contains func(reflect.Type, int) bool
	contains = func(typ reflect.Type, depth int) bool {
		if typ == timeType {
			return true
		}
		if depth > 4 {
			return false
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
			return contains(typ.Elem(), depth+1)
		case reflect.Map:
			return contains(typ.Key(), depth+1) || contains(typ.Elem(), depth+1)
		}
		return false
	}
	typ := reflect.TypeOf(&App{})
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		for j := 1; j < m.Type.NumIn(); j++ { // 0 — получатель
			if contains(m.Type.In(j), 0) {
				t.Errorf("%s: parameter %d exposes time.Time in the Wails binding", m.Name, j)
			}
		}
		for j := 0; j < m.Type.NumOut(); j++ {
			if contains(m.Type.Out(j), 0) {
				t.Errorf("%s: result %d exposes time.Time in the Wails binding", m.Name, j)
			}
		}
	}
}

// ---- Desktop exposes only a session-bound facade; durable control authority remains in Autonomy. -------------------

func controlsNameForbidden(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "killswitch") || strings.Contains(n, "rollout") || strings.Contains(n, "dispatchguard") ||
		strings.Contains(n, "autonomycontrols")
}

// App не владеет control state и не хранит authority object. Узкие Wails facade methods are session-bound;
// the File control store, CAS, Critical Audit and dispatch enforcement remain inside internal/autonomy.
func TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls(t *testing.T) {
	typ := reflect.TypeOf(&App{})
	for i := 0; i < typ.NumMethod(); i++ {
		if controlsNameForbidden(typ.Method(i).Name) {
			t.Errorf("App exposes the control method %s: Kill Switch/rollout enforcement belongs to the Web Runtime", typ.Method(i).Name)
		}
	}
	st := typ.Elem()
	for i := 0; i < st.NumField(); i++ {
		f := st.Field(i)
		ts := f.Type.String()
		if controlsNameForbidden(f.Name) || controlsNameForbidden(ts) {
			t.Errorf("App has a control-state field %s (%s): per-view or per-process authority is forbidden", f.Name, ts)
		}
	}
}

// Статическая проверка: control-хранилища и сервис управления доступны только пакетам autonomy и pgstore.
// Desktop File store, App, cmd и остальные пакеты на них не ссылаются, пока защищённый серверный API
// (Lane E/F) не подключён отдельным рецензируемым изменением (тогда этот список обновляется сознательно).
func TestNoLocalAuthorityOrBypassForAutonomyControls(t *testing.T) {
	root := filepath.Join("..", "..")
	forbidden := map[string]bool{
		"KillSwitchStore": true, "RolloutStore": true, "ControlsService": true, "NewControlsService": true, "ControlsReader": true,
		"AutonomyControls": true, "KillSwitchRepository": true, "RolloutRepository": true, "GuardDispatchTx": true,
		"NewDispatchGuard": true, "DispatchGuard": true, "KillSwitchCommand": true, "RolloutCommand": true,
	}
	allowed := []string{"internal/autonomy/", "internal/pgstore/", "internal/webphase6/"}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "node_modules", ".git", "frontend", "wailsjs", "docs", "docs-site":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		for _, a := range allowed {
			if strings.HasPrefix(rel, a) {
				return nil
			}
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && forbidden[id.Name] {
				t.Errorf("%s references %s: control-state enforcement/management must stay in internal/autonomy + internal/pgstore + the dedicated Web Runtime package + the dedicated Web Runtime package", rel, id.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDesktopSafetySwitchFacadeIsSessionBoundAndAudited(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	k8s.SetKubronDir(root)
	t.Cleanup(func() { k8s.SetKubronDir("") })

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "desktop-controls-test-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	sealer := credential.NewSealer(envelope)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	fixture := openProductionPlanApp(t, root, sealer, catalog, "", "desktop-controls-test-password")
	a := fixture.app

	scope := autonomy.KillSwitchScope{Kind: autonomy.KillScopeGlobal, DeploymentID: desktopDeploymentID}
	created, err := a.SetSafetySwitch(ctx, scope, true, 0, "incident.test")
	if err != nil || !created.Active || created.Revision != 1 {
		t.Fatalf("session-bound Desktop safety switch: %+v %v", created, err)
	}
	read, err := a.ReadSafetySwitch(ctx, scope)
	if err != nil || !read.Active || read.Revision != created.Revision {
		t.Fatalf("read Desktop safety switch: %+v %v", read, err)
	}
	recorder := a.criticalAudit
	if recorder == nil {
		t.Fatal("Desktop controls facade must bind the Critical Audit recorder")
	}
	pending, err := recorder.ListPending(ctx, target.LocalOrgID, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("safety switch mutation must have a confirmed Critical Audit outcome: %+v %v", pending, err)
	}
	a.auth.Logout()
	if _, err := a.SetSafetySwitch(ctx, scope, false, created.Revision, "incident.resolved"); err == nil {
		t.Fatal("a logged-out Desktop session must not mutate controls")
	}
	if _, err := a.ReadSafetySwitch(ctx, scope); err == nil {
		t.Fatal("a logged-out Desktop session must not read protected controls")
	}
}
