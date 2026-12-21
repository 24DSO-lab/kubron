// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

// fakeOwners — доверенный resolver: все кластеры принадлежат локальной области.
type fakeOwners struct{}

func (fakeOwners) ResolveClusterOwner(_ context.Context, id string) (target.ClusterOwner, error) {
	if id == "ghost" {
		return target.ClusterOwner{}, target.ErrNotFound
	}
	return target.ClusterOwner{OrgID: target.LocalOrgID}, nil
}

type fakeReader struct{}

func (fakeReader) GetObject(context.Context, target.GetObjectRequest) (target.ObservedObject, error) {
	return target.ObservedObject{}, target.ErrUnavailable
}

func (fakeReader) ListObjects(context.Context, target.ListObjectsRequest) (target.ListObjectsResult, error) {
	return target.ListObjectsResult{}, target.ErrUnavailable
}

type serviceFixture struct {
	svc *target.Service
	rec *flakyRecorder
	be  target.Backend
	me  target.Actor
}

func newService(t *testing.T, canManage bool) serviceFixture {
	t.Helper()
	rec := newRecorder(t)
	be := newTargetBackend(t)
	access := targetAccess{local: LocalIdentity{CurrentUserID: func() string { return "me" }, CanManageTargets: func() bool { return canManage }}}
	svc, err := buildTargetService(be, rec, fakeOwners{}, fakeReader{}, access)
	if err != nil {
		t.Fatal(err)
	}
	return serviceFixture{svc: svc, rec: rec, be: be, me: target.Actor{Kind: target.ActorUser, ID: "me"}}
}

var localOwner = target.OrganizationOwner(target.LocalOrgID)

func TestServiceEndToEndAuthorizesThenAuditsThenMutates(t *testing.T) {
	ctx := context.Background()
	f := newService(t, true)
	g, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("web")})
	if err != nil {
		t.Fatal(err)
	}
	if g.Owner != localOwner || g.Revision != 1 {
		t.Fatalf("created: %+v", g)
	}
	upd, err := f.svc.UpdateGroup(ctx, f.me, g.ID, 1, targettest.ValidContent("web-2"))
	if err != nil || upd.Revision != 2 || upd.Name != "web-2" {
		t.Fatalf("update: %+v, %v", upd, err)
	}
	if _, err := f.svc.UpdateGroup(ctx, f.me, g.ID, 1, targettest.ValidContent("stale")); !errors.Is(err, target.ErrStaleRevision) {
		t.Fatalf("stale update = %v", err)
	}
	if _, err := f.svc.DeactivateGroup(ctx, f.me, g.ID, 2); err != nil {
		t.Fatal(err)
	}
	// create + update + stale update + deactivate: у каждой мутации есть закрытая пара intent/outcome.
	if f.rec.intents != 4 || f.rec.outcomes != 4 || len(pending(t, f.rec, target.LocalOrgID)) != 0 {
		t.Fatalf("intents=%d outcomes=%d pending=%d", f.rec.intents, f.rec.outcomes, len(pending(t, f.rec, target.LocalOrgID)))
	}
	got, err := f.svc.GetGroup(ctx, f.me, g.ID)
	if err != nil || got.State != target.GroupDeactivated {
		t.Fatalf("read back: %+v, %v", got, err)
	}
}

func TestServiceUnauthorizedRequestReachesNeitherTheJournalNorTheStore(t *testing.T) {
	ctx := context.Background()
	f := newService(t, false) // у вошедшего пользователя нет права управлять группами
	if _, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("web")}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("create without the permission = %v, want forbidden", err)
	}
	stranger := target.Actor{Kind: target.ActorUser, ID: "someone-else"}
	if _, err := newServiceWithPermission(t, f).CreateGroup(ctx, stranger, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("web")}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("create by another user = %v, want forbidden", err)
	}
	// Чужой owner scope (серверная организация в локальной области) отклоняется так же.
	if _, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: target.OrganizationOwner("org-1"), Content: targettest.ValidContent("web")}); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("foreign owner scope = %v, want forbidden", err)
	}
	if f.rec.intents != 0 {
		t.Fatalf("an unauthorized request wrote %d audit intents", f.rec.intents)
	}
	page, err := f.be.ListGroups(ctx, target.Viewer{Scopes: []target.OwnerScope{localOwner}}, target.ListOptions{Limit: 10, IncludeDeactivated: true})
	if err != nil || len(page.Groups) != 0 {
		t.Fatalf("an unauthorized request created data: %+v, %v", page, err)
	}
}

// newServiceWithPermission возвращает сервис с тем же журналом/хранилищем, но с правом у «me» (для проверки
// другого пользователя при выданном праве).
func newServiceWithPermission(t *testing.T, f serviceFixture) *target.Service {
	t.Helper()
	access := targetAccess{local: LocalIdentity{CurrentUserID: func() string { return "me" }, CanManageTargets: func() bool { return true }}}
	svc, err := buildTargetService(f.be, f.rec, fakeOwners{}, fakeReader{}, access)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestServiceRefusesToMutateWhenTheJournalIsDown(t *testing.T) {
	ctx := context.Background()
	f := newService(t, true)
	g, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("web")})
	if err != nil {
		t.Fatal(err)
	}
	f.rec.failIntent = true
	if _, err := f.svc.UpdateGroup(ctx, f.me, g.ID, 1, targettest.ValidContent("renamed")); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("update with the journal down = %v, want unavailable", err)
	}
	if _, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("second")}); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("create with the journal down = %v, want unavailable", err)
	}
	if _, err := f.svc.DeactivateGroup(ctx, f.me, g.ID, 1); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("deactivate with the journal down = %v, want unavailable", err)
	}
	cur, err := f.svc.GetGroup(ctx, f.me, g.ID)
	if err != nil || cur.Revision != 1 || cur.Name != "web" || cur.State != target.GroupActive {
		t.Fatalf("the group changed while the journal was down: %+v, %v", cur, err)
	}
	page, _ := f.svc.ListGroups(ctx, f.me, target.ListOptions{Limit: 10, IncludeDeactivated: true})
	if len(page.Groups) != 1 {
		t.Fatalf("a group was created while the journal was down: %+v", page)
	}
}

func TestBuildTargetServiceRefusesIncompleteWiring(t *testing.T) {
	be := newTargetBackend(t)
	rec := newRecorder(t)
	if _, err := buildTargetService(be, nil, fakeOwners{}, fakeReader{}, targetAccess{}); err == nil {
		t.Fatal("a service without a journal must not be built")
	}
	type plain struct{ target.Backend }
	if _, err := buildTargetService(plain{}, rec, fakeOwners{}, fakeReader{}, targetAccess{}); err == nil {
		t.Fatal("a backend that cannot report owners must not be accepted")
	}
	if _, err := buildTargetService(be, rec, nil, fakeReader{}, targetAccess{}); err == nil {
		t.Fatal("a service without an ownership resolver must not be built")
	}
}

func TestNewTargetServiceFromAFileStore(t *testing.T) {
	st := NewFile(t.TempDir())
	t.Cleanup(closeCriticalRecordersForTesting)
	if _, err := NewTargetService(st, fakeReader{}, LocalIdentity{}); err != nil {
		t.Fatalf("file store: %v", err)
	}
	if _, err := NewTargetService(unknownStore{}, fakeReader{}, LocalIdentity{}); err == nil {
		t.Fatal("an unknown store must be refused")
	}
	if _, err := NewAutonomyService(st, LocalIdentity{}); err != nil {
		t.Fatalf("autonomy on a file store: %v", err)
	}
	if _, err := NewAutonomyService(unknownStore{}, LocalIdentity{}); err == nil {
		t.Fatal("autonomy on an unknown store must be refused")
	}
}

func TestALostCriticalOutcomeReachesTheServiceCallerAsUnknown(t *testing.T) {
	ctx := context.Background()
	f := newService(t, true)
	f.rec.failOutcome = true
	g, err := f.svc.CreateGroup(ctx, f.me, target.CreateGroupInput{Owner: localOwner, Content: targettest.ValidContent("web")})
	if !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want audit.ErrOutcomeUnknown through the real service", err)
	}
	if errors.Is(err, target.ErrUnavailable) || g.ID != "" {
		t.Fatalf("an unknown outcome must not look like a storage error or return a group: %+v, %v", g, err)
	}
}
