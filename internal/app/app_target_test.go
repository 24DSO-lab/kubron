// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

// startedDesktop запускает ядро так же, как оболочка: NewApp → startup (хранилища открываются в startup).
func startedDesktop(t *testing.T) *App {
	t.Helper()
	k8s.SetKubronDir(t.TempDir())
	t.Cleanup(func() { k8s.SetKubronDir("") })
	a := NewApp(nil)
	a.startup(t.Context())
	t.Cleanup(func() { a.shutdown(context.Background()) })
	if a.authErr != nil {
		t.Fatal(a.authErr)
	}
	return a
}

func userActor(id string) target.Actor { return target.Actor{Kind: target.ActorUser, ID: id} }

func TestDesktopStartupWiresATargetServiceOnTheFileStoreInTheLocalScope(t *testing.T) {
	ctx := context.Background()
	a := startedDesktop(t)

	svc, err := a.targetService()
	if err != nil || svc == nil {
		t.Fatalf("the Target Service must be assembled at startup: %v, %v", svc, err)
	}
	admin, err := a.auth.Setup("admin", testPass) // единственный пользователь локальной области, сессия открыта
	if err != nil {
		t.Fatal(err)
	}
	me := userActor(admin.ID)
	local := target.OrganizationOwner(target.LocalOrgID)

	g, err := svc.CreateGroup(ctx, me, target.CreateGroupInput{Owner: local, Content: targettest.ValidContent("web")})
	if err != nil || g.Owner != local || g.Revision != 1 {
		t.Fatalf("create in the local scope: %+v, %v", g, err)
	}
	// Группа лежит в файловом хранилище, мутация прошла через критичный аудит: ничего не ожидает сверки.
	rec, err := store.OpenCriticalRecorder(a.store)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := rec.ListPending(ctx, target.LocalOrgID, 10); err != nil || len(p) != 0 {
		t.Fatalf("pending after an audited create: %+v, %v", p, err)
	}

	// Team ownership без доверенного Directory запрещён; чужая Organization — тоже; клиентский owner не доверяется.
	for name, owner := range map[string]target.OwnerScope{
		"team in the local scope": target.TeamOwner(target.LocalOrgID, "blue"),
		"foreign organization":    target.OrganizationOwner("org-1"),
		"team of a foreign org":   target.TeamOwner("org-1", "blue"),
	} {
		if _, err := svc.CreateGroup(ctx, me, target.CreateGroupInput{Owner: owner, Content: targettest.ValidContent("x")}); !errors.Is(err, target.ErrForbidden) && !errors.Is(err, target.ErrInvalid) {
			t.Errorf("%s: err = %v, want a refusal (fail closed)", name, err)
		}
	}
	page, err := svc.ListGroups(ctx, me, target.ListOptions{Limit: 10})
	if err != nil || len(page.Groups) != 1 {
		t.Fatalf("a refused create left data behind: %+v, %v", page, err)
	}

	// Вышедший пользователь полномочий не сохраняет: сервис смотрит на сессию вида, а не на прежний actor.
	a.auth.Logout()
	if _, err := svc.CreateGroup(ctx, me, target.CreateGroupInput{Owner: local, Content: targettest.ValidContent("late")}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("create after logout = %v, want forbidden", err)
	}
}

// brokenStore — хранилище, из которого Target backend собрать нельзя.
type brokenStore struct{ store.Store }

func TestAFailedTargetServiceIsNeverANilServiceWithoutAnError(t *testing.T) {
	k8s.SetKubronDir(t.TempDir())
	t.Cleanup(func() { k8s.SetKubronDir("") })
	a := NewApp(nil)
	t.Cleanup(func() { a.shutdown(context.Background()) })
	a.store = brokenStore{store.NewFile(k8s.GetKubronDir())}
	a.initTarget()
	svc, err := a.targetService()
	if svc != nil || !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("a missing service must fail closed: %v, %v", svc, err)
	}
	// Повторная сборка на исправном хранилище восстанавливает сервис и сбрасывает причину.
	a.store = store.NewFile(k8s.GetKubronDir())
	a.initTarget()
	if svc, err := a.targetService(); err != nil || svc == nil {
		t.Fatalf("recovery: %v, %v", svc, err)
	}
}

func TestEachWebSessionViewHasItsOwnTargetServiceBoundToItsSession(t *testing.T) {
	ctx := context.Background()
	root := startedDesktop(t)
	admin, err := root.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	rootSvc, err := root.targetService()
	if err != nil {
		t.Fatal(err)
	}

	v := NewSessionView(root, "test")
	t.Cleanup(func() { ReleaseView(v) })
	viewSvc, err := v.targetService()
	if err != nil || viewSvc == nil {
		t.Fatalf("a session view must assemble its own Target Service: %v, %v", viewSvc, err)
	}
	if viewSvc == rootSvc {
		t.Fatal("a view must not share the root's Target Service: its reader acts on the root's session")
	}

	// В виде нет входа пользователя: чужой actor (id админа корня) полномочий не получает.
	local := target.OrganizationOwner(target.LocalOrgID)
	if _, err := viewSvc.CreateGroup(ctx, userActor(admin.ID), target.CreateGroupInput{Owner: local, Content: targettest.ValidContent("x")}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a view without a session created a group as the root's user: %v", err)
	}
	if _, err := rootSvc.CreateGroup(ctx, userActor(admin.ID), target.CreateGroupInput{Owner: local, Content: targettest.ValidContent("y")}); err != nil {
		t.Fatalf("the root's own session must work: %v", err)
	}
}

func TestPreviewOfAGroupWithAnUnknownClusterFailsSafely(t *testing.T) {
	ctx := context.Background()
	a := startedDesktop(t)
	svc, err := a.targetService()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := a.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	me := userActor(admin.ID)
	g, err := svc.CreateGroup(ctx, me, target.CreateGroupInput{Owner: target.OrganizationOwner(target.LocalOrgID), Content: targettest.ValidContent("web")}) // кластера c1 нет в каталоге
	if err != nil {
		t.Fatal(err)
	}

	rep, err := svc.PreviewResolution(ctx, target.ResolveRequest{Actor: me, GroupID: g.ID, ExpectedRevision: g.Revision})
	if err == nil && rep.IsComplete() {
		t.Fatalf("a group with an unknown cluster must not resolve completely: %+v", rep)
	}
	snap, rep, err := svc.CreateSnapshot(ctx, target.ResolveRequest{Actor: me, GroupID: g.ID, ExpectedRevision: g.Revision})
	if snap.ID != "" {
		t.Fatalf("an incomplete resolution must not publish a snapshot: %+v (err=%v)", snap, err)
	}
	_ = rep
	// Ни наличие клиентского actor, ни отсутствие кластера не раскрывают состав каталога: ошибка — доменная.
	if err != nil {
		var te *target.Error
		if !errors.As(err, &te) {
			t.Fatalf("the failure must be a domain error, got %T: %v", err, err)
		}
	}
}

func TestTargetReaderRefusesWithoutASessionAndNeverBuildsAClient(t *testing.T) {
	ctx := context.Background()
	a := startedDesktop(t)
	r := newTargetClusterReader(a)

	// Нет сессии: beginOp отказывает до какого-либо подключения; отказ неотличим от «кластера нет».
	_, err := r.GetObject(ctx, target.GetObjectRequest{
		Requester: userActor("someone"),
		Ref:       target.ObjectRef{ClusterID: "ghost", Version: "v1", Kind: "ConfigMap", Namespace: "default", Name: "cm"},
	})
	if !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("read without a session = %v, want forbidden", err)
	}
	if a.k8sMgr.GetActiveContext() != "" {
		t.Fatal("a refused read must not connect to a cluster")
	}

	// Не-пользовательский requester не допускается.
	if _, err := r.GetObject(ctx, target.GetObjectRequest{Requester: target.Actor{Kind: "service", ID: "svc"}, Ref: target.ObjectRef{ClusterID: "c1", Version: "v1", Kind: "ConfigMap", Name: "cm"}}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("a non-user requester = %v, want forbidden", err)
	}

	// Отменённый контекст — недоступность, а не «пусто».
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.ListObjects(cctx, target.ListObjectsRequest{Requester: userActor("someone"), ClusterID: "c1", Version: "v1", Kind: "ConfigMap", Limit: 5}); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("a canceled read = %v, want unavailable", err)
	}
}
