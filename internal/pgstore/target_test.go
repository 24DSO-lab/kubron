// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

var (
	tgOrgA = target.OrganizationOwner("org-a")
	tgOrgB = target.OrganizationOwner("org-b")
	tgUser = target.Actor{Kind: target.ActorUser, ID: "u1"}
	tgAt   = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
)

func tgViewer(s ...target.OwnerScope) target.Viewer { return target.Viewer{Scopes: s} }

// Каждый подтест получает чистую схему, поэтому контрактный набор запускается на одном Store по очереди.

func TestResolveSnapshotIsTenantBound(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	owner := target.OrganizationOwner(s.OrgID())
	group := targettest.ValidGroup("worker-snapshot-group", owner)
	createdGroup, err := s.TargetBackend().CreateGroup(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TargetBackend().PublishSnapshot(ctx, targettest.Snapshot("worker-snapshot", createdGroup)); err != nil {
		t.Fatal(err)
	}
	got, err := s.ResolveSnapshot(ctx, "worker-snapshot")
	if err != nil {
		t.Fatalf("ResolveSnapshot in owning tenant: %v", err)
	}
	if got.ID != "worker-snapshot" || got.Owner != owner {
		t.Fatalf("ResolveSnapshot returned unexpected snapshot: %+v", got)
	}

	foreign := target.OrganizationOwner("org-b")
	foreignGroup := targettest.ValidGroup("foreign-worker-group", foreign)
	createdForeignGroup, err := s.TargetBackend().CreateGroup(ctx, foreignGroup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TargetBackend().PublishSnapshot(ctx, targettest.Snapshot("foreign-worker-snapshot", createdForeignGroup)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveSnapshot(ctx, "foreign-worker-snapshot"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("cross-tenant snapshot = %v, want not_found", err)
	}
	if _, err := s.ResolveSnapshot(ctx, "missing-worker-snapshot"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("missing snapshot = %v, want not_found", err)
	}
}

func TestTargetBackendContract(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	targettest.Run(t, func(t *testing.T) target.Backend {
		resetEvidenceTables(t, s, `target_snapshots, target_groups`)
		return s.TargetBackend()
	})
}

func TestTargetBackendSharedWithVisibility(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	b := s.TargetBackend()
	team := target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-a", TeamID: "t1"}
	g := targettest.ValidGroup("g1", tgOrgA)
	g.Sharing = target.Sharing{SharedWith: []target.OwnerScope{team}}
	if _, err := b.CreateGroup(ctx, g); err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetGroup(ctx, tgViewer(team), "g1"); err != nil {
		t.Fatalf("shared team must see the group: %v", err)
	}
	other := target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-a", TeamID: "t2"}
	if _, err := b.GetGroup(ctx, tgViewer(other), "g1"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("unrelated team = %v, want not_found", err)
	}
	if _, err := b.GetGroup(ctx, tgViewer(tgOrgB), "g1"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("foreign organization = %v, want not_found", err)
	}
	// Снятие sharing обновляет индекс видимости вместе с документом.
	cur, _ := b.GetGroup(ctx, tgViewer(tgOrgA), "g1")
	content := cur.GroupContent
	content.Sharing = target.Sharing{}
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: content, Actor: tgUser, At: tgAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.GetGroup(ctx, tgViewer(team), "g1"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("after unshare = %v, want not_found", err)
	}
	page, err := b.ListGroups(ctx, tgViewer(team), target.ListOptions{Limit: 10, IncludeDeactivated: true})
	if err != nil || len(page.Groups) != 0 {
		t.Fatalf("list after unshare: %+v, %v", page, err)
	}
}

func withTargetSnapshotImmutabilityDisabled(t *testing.T, s *Store, fn func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `ALTER TABLE target_snapshots DISABLE TRIGGER target_snapshots_immutable`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := s.pool.Exec(context.Background(), `ALTER TABLE target_snapshots ENABLE TRIGGER target_snapshots_immutable`); err != nil {
			t.Errorf("restore Target Snapshot immutability trigger: %v", err)
		}
	}()
	fn()
}

func TestTargetBackendCorruptedRowsFailClosed(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	b := s.TargetBackend()
	seed := func(t *testing.T) {
		t.Helper()
		withTargetSnapshotImmutabilityDisabled(t, s, func() {
			if _, err := s.pool.Exec(ctx, `DELETE FROM target_snapshots`); err != nil {
				t.Fatal(err)
			}
		})
		if _, err := s.pool.Exec(ctx, `DELETE FROM target_groups`); err != nil {
			t.Fatal(err)
		}
		g, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", tgOrgA))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.PublishSnapshot(ctx, targettest.Snapshot("s1", g)); err != nil {
			t.Fatal(err)
		}
	}
	// viewer — тот, кто по колонкам строки должен её видеть: повреждение обязано дать unavailable, а не not_found.
	for name, c := range map[string]struct {
		sql    string
		viewer target.Viewer
	}{
		"revision column differs": {`UPDATE target_groups SET revision = 5 WHERE id = 'g1'`, tgViewer(tgOrgA)},
		"owner column differs":    {`UPDATE target_groups SET owner_org_id = 'org-b', visible_to = ARRAY['o|org-b|'] WHERE id = 'g1'`, tgViewer(tgOrgB)},
		"state column differs":    {`UPDATE target_groups SET state = 'deactivated' WHERE id = 'g1'`, tgViewer(tgOrgA)},
		"unknown document field":  {`UPDATE target_groups SET doc = doc || '{"Extra":1}'::jsonb WHERE id = 'g1'`, tgViewer(tgOrgA)},
		"invalid document":        {`UPDATE target_groups SET doc = doc || '{"Revision":0}'::jsonb WHERE id = 'g1'`, tgViewer(tgOrgA)},
	} {
		t.Run(name, func(t *testing.T) {
			seed(t)
			if _, err := s.pool.Exec(ctx, c.sql); err != nil {
				t.Fatal(err)
			}
			if _, err := b.GetGroup(ctx, c.viewer, "g1"); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("GetGroup on a corrupted row = %v, want unavailable", err)
			}
			if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: tgUser, At: tgAt}); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("UpdateGroup on a corrupted row = %v, want unavailable", err)
			}
			if _, err := b.ListGroups(ctx, c.viewer, target.ListOptions{Limit: 5, IncludeDeactivated: true}); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("ListGroups over a corrupted row = %v, want unavailable", err)
			}
		})
	}
	for name, sql := range map[string]string{
		"revision column differs": `UPDATE target_snapshots SET group_revision = 9 WHERE id = 's1'`,
		"group column differs":    `UPDATE target_snapshots SET group_id = 'g1', owner_org_id = 'org-b' WHERE id = 's1'`,
		"invalid document":        `UPDATE target_snapshots SET doc = doc || '{"UID":""}'::jsonb WHERE id = 's1'`,
	} {
		t.Run("snapshot "+name, func(t *testing.T) {
			seed(t)
			withTargetSnapshotImmutabilityDisabled(t, s, func() {
				if _, err := s.pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := b.GetSnapshot(ctx, tgViewer(tgOrgA, tgOrgB), "s1"); !errors.Is(err, target.ErrUnavailable) {
				t.Fatalf("GetSnapshot on a corrupted row = %v, want unavailable", err)
			}
		})
	}
}

func TestTargetBackendDoesNotLeakDriverErrors(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	b := s.TargetBackend()
	s.Close() // дальше любое обращение к БД завершается ошибкой драйвера
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"create":  func() error { _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", tgOrgA)); return err },
		"get":     func() error { _, err := b.GetGroup(ctx, tgViewer(tgOrgA), "g1"); return err },
		"list":    func() error { _, err := b.ListGroups(ctx, tgViewer(tgOrgA), target.ListOptions{Limit: 5}); return err },
		"snapget": func() error { _, err := b.GetSnapshot(ctx, tgViewer(tgOrgA), "s1"); return err },
		"update": func() error {
			_, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: tgUser, At: tgAt})
			return err
		},
	} {
		err := call()
		if !errors.Is(err, target.ErrUnavailable) {
			t.Errorf("%s = %v, want unavailable", name, err)
			continue
		}
		for _, bad := range []string{"pgx", "pool", "closed", "target_groups", "SQL", "postgres"} {
			if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(bad)) {
				t.Errorf("%s leaks %q: %v", name, bad, err)
			}
		}
	}
}

// Публикация и изменение группы взаимно исключаются: snapshot с устаревшей revision не появляется никогда.
func TestTargetBackendPublishVsUpdateNeverStale(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	b := s.TargetBackend()
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g1", tgOrgA)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			cur, err := b.GetGroup(ctx, tgViewer(tgOrgA), "g1")
			if err != nil {
				return
			}
			_, _ = b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: cur.Revision, Content: targettest.ValidContent("n"), Actor: tgUser, At: tgAt})
		}(i)
		go func(i int) {
			defer wg.Done()
			cur, err := b.GetGroup(ctx, tgViewer(tgOrgA), "g1")
			if err != nil {
				return
			}
			_, _ = b.PublishSnapshot(ctx, targettest.Snapshot("snap-"+string(rune('a'+i)), cur))
		}(i)
	}
	wg.Wait()
	final, _ := b.GetGroup(ctx, tgViewer(tgOrgA), "g1")
	rows, err := s.pool.Query(ctx, `SELECT group_revision FROM target_snapshots`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var rev int64
		_ = rows.Scan(&rev)
		if rev < 1 || uint64(rev) > final.Revision {
			t.Fatalf("snapshot for impossible revision %d (group at %d)", rev, final.Revision)
		}
	}
}
