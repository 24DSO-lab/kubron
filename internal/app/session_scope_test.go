// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

type fieldOwner int

const (
	ownerProcess fieldOwner = iota // processDeps: общие для корня и видов
	ownerRoot                      // только корень, вид не получает
	ownerView                      // у каждого вида своё
)

// appFieldOwners — владелец каждого прямого поля App. Новое поле нельзя добавить, не решив, чьё оно: иначе тест
// падает, и вид не наследует его молча, как это было при копировании *root.
var appFieldOwners = map[string]fieldOwner{
	"processDeps": ownerProcess,

	"fileProcessLock": ownerRoot, "fileOwnershipErr": ownerRoot, "runRuntime": ownerRoot,
	"triggerLifecycleMu": ownerRoot, "triggerRuntime": ownerRoot, "triggerStopping": ownerRoot, "triggerProcessorConfiguredID": ownerRoot, "triggerProcessorActiveID": ownerRoot,
	"triggerProcessorConfigLoaded": ownerRoot, "triggerProcessorReason": ownerRoot,
	"scheduleCancel": ownerRoot, "scheduleDone": ownerRoot,
	"planTrustedIdentity": ownerRoot, "planGrantEvaluator": ownerRoot,

	"k8sMgr": ownerView, "pfMgr": ownerView, "auth": ownerView, "conn": ownerView, "desktopSSO": ownerView,
	"sessionID": ownerView, "base": ownerView, "cancel": ownerView,
	"target": ownerView, "targetErr": ownerView, "autonomy": ownerView, "autonomyErr": ownerView,
	"planService": ownerView, "planErr": ownerView, "webPlan": ownerView, "sessionView": ownerView,
	"planCtx": ownerView, "planCancel": ownerView,
}

// processDepsFields — поля processDeps, общие для процесса. Тоже перечислены явно: в общую группу изменяемое
// состояние пользователя не добавляют.
var processDepsFields = map[string]bool{
	"platform": true, "audit": true, "authErr": true, "dir": true, "store": true, "webOIDCRedirectURL": true,
	"updates": true, "incidents": true, "pfMode": true, "pfService": true, "publish": true, "health": true,
	"replicaID": true, "interactive": true, "broker": true, "readiness": true, "readinessErr": true,
	"gkeOAuth": true, "gkeOAuthActive": true, "bugReport": true, "rev": true, "limitUser": true, "limitIDP": true,
	"finish": true, "planCatalog": true, "criticalAudit": true,
}

func TestAppFieldOwnershipIsExplicit(t *testing.T) {
	at := reflect.TypeOf(App{})
	for i := 0; i < at.NumField(); i++ {
		if _, ok := appFieldOwners[at.Field(i).Name]; !ok {
			t.Errorf("App.%s не отнесено ни к одной группе владения: добавьте его в processDeps, в корневые или в поля вида (и сюда)", at.Field(i).Name)
		}
	}
	for name := range appFieldOwners {
		if _, ok := at.FieldByName(name); !ok {
			t.Errorf("в таблице владения есть несуществующее поле App.%s", name)
		}
	}
	pt := reflect.TypeOf(processDeps{})
	for i := 0; i < pt.NumField(); i++ {
		f := pt.Field(i)
		if !processDepsFields[f.Name] {
			t.Errorf("processDeps.%s не подтверждено как общее для процесса", f.Name)
		}
		// Мьютекс или канал по значению в общей группе означал бы копию состояния при создании вида.
		if k := f.Type.Kind(); k == reflect.Chan || (k == reflect.Struct && f.Type.PkgPath() == "sync") {
			t.Errorf("processDeps.%s: изменяемое состояние по значению не может быть общим", f.Name)
		}
	}
	for name := range processDepsFields {
		if _, ok := pt.FieldByName(name); !ok {
			t.Errorf("в списке общих есть несуществующее поле processDeps.%s", name)
		}
	}
}

// admin — корень в режиме с пользователями: вход администратора открыт на корне, как при первом запуске.
func rootWithAdmin(t *testing.T) *App {
	t.Helper()
	root := startedDesktop(t)
	if _, err := root.auth.Setup("admin", testPass); err != nil {
		t.Fatal(err)
	}
	return root
}

func openSessionViewT(t *testing.T, root *App, source string) *App {
	t.Helper()
	v, err := OpenSessionView(root, source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ReleaseView(v) })
	return v
}

func ptrOf(v reflect.Value) uintptr {
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice:
		return v.Pointer()
	}
	return 0
}

func TestSessionViewGetsAllProcessDependencies(t *testing.T) {
	root := rootWithAdmin(t)
	root.pfMode, root.replicaID, root.webOIDCRedirectURL = "proxy", "replica-7", "https://kubron.example/callback"
	root.interactive = InteractivePolicy{DisableExec: true}
	v := openSessionViewT(t, root, "203.0.113.7")

	rv, vv := reflect.ValueOf(root).Elem().FieldByName("processDeps"), reflect.ValueOf(v).Elem().FieldByName("processDeps")
	for i := 0; i < rv.NumField(); i++ {
		name := rv.Type().Field(i).Name
		a, b := rv.Field(i), vv.Field(i)
		switch a.Kind() {
		case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice:
			if ptrOf(a) != ptrOf(b) { // общая зависимость — тот же объект, а не его копия
				t.Errorf("processDeps.%s: вид получил другой объект", name)
			}
		case reflect.Interface:
			if a.IsNil() != b.IsNil() || (!a.IsNil() && ptrOf(a.Elem()) != ptrOf(b.Elem())) {
				t.Errorf("processDeps.%s: вид получил другой объект", name)
			}
		case reflect.String:
			if a.String() != b.String() {
				t.Errorf("processDeps.%s: %q != %q", name, a.String(), b.String())
			}
		}
		// Структурные значения (interactive) проверяются ниже по полям, чтобы не лезть в неэкспортируемое.
	}
	if v.store == nil || v.audit == nil || v.rev == nil || v.platform == nil {
		t.Fatalf("вид без обязательных общих зависимостей: store=%v audit=%v rev=%v platform=%v", v.store, v.audit, v.rev, v.platform)
	}
	if v.pfMode != "proxy" || v.replicaID != "replica-7" || !v.interactive.DisableExec {
		t.Fatalf("настройки процесса не дошли до вида: %q %q %+v", v.pfMode, v.replicaID, v.interactive)
	}
	if !v.sessionView || v.auth == nil || v.base == nil || v.cancel == nil || v.k8sMgr == nil || v.pfMgr == nil || v.conn == nil {
		t.Fatal("у вида не хватает собственных зависимостей")
	}
}

func TestSessionOwnedStateIsNeverSharedWithTheRootOrOtherViews(t *testing.T) {
	root := rootWithAdmin(t)
	v1, v2 := openSessionViewT(t, root, "198.51.100.1"), openSessionViewT(t, root, "198.51.100.2")

	rt, v1t, v2t := reflect.ValueOf(root).Elem(), reflect.ValueOf(v1).Elem(), reflect.ValueOf(v2).Elem()
	for name, owner := range appFieldOwners {
		if owner != ownerView {
			continue
		}
		f1, f2, fr := v1t.FieldByName(name), v2t.FieldByName(name), rt.FieldByName(name)
		if f1.Kind() != reflect.Pointer { // функции (cancel) и интерфейсы (base) сравниваем отдельно: у замыканий общий код
			continue
		}
		p1, p2, pr := ptrOf(f1), ptrOf(f2), ptrOf(fr)
		if p1 != 0 && (p1 == pr || p1 == p2) {
			t.Errorf("App.%s разделено между видом и корнем или другим видом", name)
		}
	}
	if v1.base == root.base || v1.base == v2.base {
		t.Error("контекст вида должен быть собственным")
	}

	// Изменяемое состояние Desktop SSO не утекает между видами и в корень.
	v1.desktopSSO.mu.Lock()
	v1.desktopSSO.settings.DefaultRole = "admin"
	v1.desktopSSO.runID++
	v1.desktopSSO.mu.Unlock()
	if v2.desktopSSO.settings.DefaultRole == "admin" || root.desktopSSO.settings.DefaultRole == "admin" || v2.desktopSSO.runID != 0 {
		t.Error("состояние Desktop SSO одного вида видно другим")
	}

	// Вход пользователя принадлежит виду.
	if _, err := v1.Login("admin", testPass); err != nil {
		t.Fatal(err)
	}
	if _, err := v2.CurrentUser(); err == nil {
		t.Fatal("вход на одном виде открыл сессию на другом")
	}
}

func TestRootOnlyResourcesAreNotHandedToViews(t *testing.T) {
	root := rootWithAdmin(t)
	var cancelled []string
	var mu sync.Mutex
	note := func(s string) { mu.Lock(); cancelled = append(cancelled, s); mu.Unlock() }
	root.fileProcessLock = closerFunc(func() error { note("lock"); return nil })
	root.fileOwnershipErr = errors.New("file root busy")
	root.runRuntime = &RunRuntime{}
	rootPlanCtx, rootPlanCancel := context.WithCancel(context.Background())
	root.planCtx, root.planCancel = rootPlanCtx, func() { note("root plan"); rootPlanCancel() }

	v := openSessionViewT(t, root, "203.0.113.7")

	if v.fileProcessLock != nil || v.fileOwnershipErr != nil || v.runRuntime != nil {
		t.Fatalf("вид получил ресурсы корня: lock=%v err=%v run=%v", v.fileProcessLock, v.fileOwnershipErr, v.runRuntime)
	}
	if v.planCtx != nil && v.planCtx == root.planCtx {
		t.Fatal("вид разделяет контекст планов с корнем")
	}
	ReleaseView(v) // останавливает ресурсы вида: корневые остаются нетронутыми
	if len(cancelled) != 0 || rootPlanCtx.Err() != nil {
		t.Fatalf("освобождение вида затронуло ресурсы корня: %v, plan ctx err: %v", cancelled, rootPlanCtx.Err())
	}
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

func TestEndingOneSessionDoesNotHurtAnotherOrTheRoot(t *testing.T) {
	root := rootWithAdmin(t)
	v1, v2 := openSessionViewT(t, root, "198.51.100.1"), openSessionViewT(t, root, "198.51.100.2")
	for _, v := range []*App{v1, v2} {
		if _, err := v.Login("admin", testPass); err != nil {
			t.Fatal(err)
		}
	}
	ctx2, done2 := v2.opCtx(time.Minute)
	defer done2()
	rootCtx, rootDone := root.opCtx(time.Minute)
	defer rootDone()

	ReleaseView(v1)

	if err := v1.base.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("контекст освобождённого вида должен быть отменён: %v", err)
	}
	if err := ctx2.Err(); err != nil {
		t.Fatalf("освобождение одного вида отменило операции другого: %v", err)
	}
	if err := rootCtx.Err(); err != nil {
		t.Fatalf("освобождение вида отменило операции корня: %v", err)
	}
	if u, err := v2.CurrentUser(); err != nil || u == nil {
		t.Fatalf("сессия второго вида повреждена: %v, %v", u, err)
	}
	if u, err := root.CurrentUser(); err != nil || u == nil {
		t.Fatalf("корень потерял сессию: %v, %v", u, err)
	}
	if _, err := root.targetService(); err != nil {
		t.Fatalf("корень без Target Service после освобождения вида: %v", err)
	}
	// Корень по-прежнему порождает новые виды, а освобождение идемпотентно.
	v3 := openSessionViewT(t, root, "198.51.100.3")
	if _, err := v3.Login("admin", testPass); err != nil {
		t.Fatalf("новый вид после освобождения другого: %v", err)
	}
	ReleaseView(v1)
	ReleaseView(nil)
}

func TestReleaseViewStopsResourcesInOrder(t *testing.T) {
	root := rootWithAdmin(t)
	v := openSessionViewT(t, root, "203.0.113.7")
	if _, err := v.Login("admin", testPass); err != nil {
		t.Fatal(err)
	}

	// endSessionResources вызывается в середине ReleaseView: к этому моменту операции вида уже отменены,
	// а сессия пользователя ещё не закрыта (её закрывает последний шаг).
	var sawCancelled, sawSessionOpen, sawViewFlagCleared bool
	var calls int
	v.planCancel = func() {
		calls++
		sawCancelled = v.base.Err() != nil
		sawViewFlagCleared = !v.sessionView
		_, err := v.CurrentUser()
		sawSessionOpen = err == nil
	}
	ReleaseView(v)

	if calls != 1 {
		t.Fatalf("ресурсы сессии остановлены %d раз", calls)
	}
	if !sawCancelled || !sawViewFlagCleared || !sawSessionOpen {
		t.Fatalf("порядок: отмена контекста=%v, снят признак вида=%v, сессия ещё открыта=%v", sawCancelled, sawViewFlagCleared, sawSessionOpen)
	}
	if _, err := v.CurrentUser(); err == nil {
		t.Fatal("сессия пользователя должна быть закрыта последним шагом")
	}
}

func TestOpenSessionViewReportsErrors(t *testing.T) {
	t.Run("nil root", func(t *testing.T) {
		v, err := OpenSessionView(nil, "x")
		if v != nil || !errors.Is(err, errSessionRoot) {
			t.Fatalf("%v, %v", v, err)
		}
		if NewSessionView(nil, "x") != nil {
			t.Fatal("NewSessionView must return nil on error, not a half-built view")
		}
	})
	t.Run("root without cluster manager", func(t *testing.T) {
		v, err := OpenSessionView(&App{}, "x")
		if v != nil || !errors.Is(err, errSessionNoCore) {
			t.Fatalf("%v, %v", v, err)
		}
	})
	t.Run("core already stopped", func(t *testing.T) {
		root := NewApp(nil)
		root.base, root.cancel = context.WithCancel(context.Background())
		root.cancel()
		v, err := OpenSessionView(root, "x")
		if v != nil || !errors.Is(err, errSessionStopped) {
			t.Fatalf("%v, %v", v, err)
		}
		if NewSessionView(root, "x") != nil {
			t.Fatal("NewSessionView must return nil for a stopped core")
		}
	})
	t.Run("a failed attempt leaves the root usable", func(t *testing.T) {
		root := rootWithAdmin(t)
		if _, err := OpenSessionView(nil, "x"); err == nil {
			t.Fatal("expected an error")
		}
		if v := openSessionViewT(t, root, "x"); v == nil || v.auth == nil {
			t.Fatal("корень не создаёт вид после неудачной попытки")
		}
	})
}

func TestSessionViewWithoutUserStoreKeepsRootAuthError(t *testing.T) {
	root := NewApp(nil) // без startup: хранилище пользователей не открывалось
	root.authErr = errors.New("users file is corrupted")
	v, err := OpenSessionView(root, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseView(v)
	if v.auth != nil || v.sessionView || v.authErr == nil {
		t.Fatalf("вид без пользователей: auth=%v sessionView=%v authErr=%v", v.auth, v.sessionView, v.authErr)
	}
}
