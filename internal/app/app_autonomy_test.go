// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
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

func localKillScope() autonomy.KillSwitchScope {
	return autonomy.KillSwitchScope{Kind: autonomy.KillScopeOrganization, OrganizationID: target.LocalOrgID}
}

func appLoggedInAsAdmin(t *testing.T) *App {
	t.Helper()
	a := startedDesktop(t)
	if _, err := a.auth.Setup("admin", testPass); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login("admin", testPass); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAppKillSwitchRequiresSessionAndAuthz(t *testing.T) {
	a := startedDesktop(t) // без входа: authz отказывает до любой работы с переключателем
	calls := map[string]func() (uint64, error){
		"KillSwitch": func() (uint64, error) { return a.KillSwitch(localKillScope(), true, "reason") },
		"EnableRollout": func() (uint64, error) {
			return a.EnableRollout(localKillScope(), time.Now().Add(time.Hour).UnixMilli(), 0, "reason")
		},
		"DisableRollout": func() (uint64, error) { return a.DisableRollout(localKillScope(), "reason") },
	}
	for name, call := range calls {
		rev, err := call()
		if rev != 0 || err == nil || !errors.Is(err, auth.ErrNotAuthenticated) {
			t.Errorf("%s без сессии = %d, %v; want revision 0 and auth.ErrNotAuthenticated", name, rev, err)
		}
	}
}

func TestAppKillSwitchLifecycle(t *testing.T) {
	a := appLoggedInAsAdmin(t)
	scope := localKillScope()

	st, rev, err := a.killSwitch.State(scope)
	if err != nil || rev != 0 || st.Active || st.Rollout.Enabled {
		t.Fatalf("default state = %+v, rev %d, err %v; want off and closed", st, rev, err)
	}

	revOn, err := a.KillSwitch(scope, true, "incident response")
	if err != nil || revOn != 1 {
		t.Fatalf("KillSwitch on = %d, %v; want revision 1", revOn, err)
	}
	st, rev, err = a.killSwitch.State(scope)
	if err != nil || rev != 1 || !st.Active || st.Actor.ID == "" || st.Reason != "incident response" {
		t.Fatalf("state after on = %+v, rev %d, err %v", st, rev, err)
	}

	if revOff, err := a.KillSwitch(scope, false, "resolved"); err != nil || revOff != 2 {
		t.Fatalf("KillSwitch off = %d, %v; want revision 2", revOff, err)
	}

	expires := time.Now().Add(24 * time.Hour)
	revRollout, err := a.EnableRollout(scope, expires.UnixMilli(), 10, "forced execution window")
	if err != nil || revRollout != 3 {
		t.Fatalf("EnableRollout = %d, %v; want revision 3", revRollout, err)
	}
	st, _, err = a.killSwitch.State(scope)
	if err != nil || !st.Rollout.Enabled || st.Rollout.MaxInitiations != 10 {
		t.Fatalf("rollout state = %+v, err %v", st, err)
	}
	if _, err := a.DisableRollout(scope, "window closed"); err != nil {
		t.Fatalf("DisableRollout = %v", err)
	}
	if _, err := a.DisableRollout(scope, "again"); !errors.Is(err, autonomy.ErrRolloutNotActive) {
		t.Fatalf("DisableRollout twice = %v; want ErrRolloutNotActive", err)
	}
}

func TestAppRolloutRejectsUnboundedAndExpiredWindows(t *testing.T) {
	a := appLoggedInAsAdmin(t)
	scope := localKillScope()

	if _, err := a.EnableRollout(scope, 0, 0, "unbounded"); err == nil {
		t.Fatal("unbounded rollout window must be rejected")
	}
	if _, err := a.EnableRollout(scope, time.Now().Add(-time.Hour).UnixMilli(), 5, "past"); err == nil || err.Error() != "rollout expires_at must be in the future" {
		t.Fatalf("past expires_at = %v; want domain message", err)
	}
	// Ограничение только по числу запусков — допустимо.
	if rev, err := a.EnableRollout(scope, 0, 3, "count-limited"); err != nil || rev == 0 {
		t.Fatalf("count-limited rollout = %d, %v; want success", rev, err)
	}
}

func TestAppKillSwitchRejectsInvalidScope(t *testing.T) {
	a := appLoggedInAsAdmin(t)
	for name, scope := range map[string]autonomy.KillSwitchScope{
		"zero scope":              {},
		"unknown kind":            {Kind: autonomy.KillScopeKind("nope")},
		"organization without id": {Kind: autonomy.KillScopeOrganization},
	} {
		if _, err := a.KillSwitch(scope, true, "reason"); err == nil {
			t.Errorf("%s: KillSwitch accepted invalid scope", name)
		}
		if _, err := a.EnableRollout(scope, time.Now().Add(time.Hour).UnixMilli(), 1, "reason"); err == nil {
			t.Errorf("%s: EnableRollout accepted invalid scope", name)
		}
		if _, err := a.DisableRollout(scope, "reason"); err == nil {
			t.Errorf("%s: DisableRollout accepted invalid scope", name)
		}
	}
}

func TestAppKillSwitchViewsOwnIndependentState(t *testing.T) {
	root := appLoggedInAsAdmin(t)
	v1 := openSessionViewT(t, root, "198.51.100.1")
	v2 := openSessionViewT(t, root, "198.51.100.2")
	scope := localKillScope()
	for _, v := range []*App{v1, v2} {
		if _, err := v.Login("admin", testPass); err != nil {
			t.Fatalf("view login = %v", err)
		}
	}

	if rev, err := v1.KillSwitch(scope, true, "view-only block"); err != nil || rev != 1 {
		t.Fatalf("v1 KillSwitch on = %d, %v; want revision 1", rev, err)
	}
	st, rev, err := v1.killSwitch.State(scope)
	if err != nil || rev != 1 || !st.Active {
		t.Fatalf("v1 state = %+v, rev %d, err %v", st, rev, err)
	}
	if st, _, err := v2.killSwitch.State(scope); err != nil || st.Active {
		t.Fatalf("v2 state must stay off: %+v, %v", st, err)
	}
	if st, _, err := root.killSwitch.State(scope); err != nil || st.Active {
		t.Fatalf("root state must stay off: %+v, %v", st, err)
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
