// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo/autonomyrepotest"
)

var (
	auOrgA = autonomyrepotest.OwnerOrgA()
	auAt   = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
)

func auProv() autonomy.Provenance {
	p, _ := autonomy.NewProvenance("user", "u1", auAt)
	return p
}

func auProfile(id string) autonomy.Profile {
	return autonomy.Profile{ID: id, Owner: auOrgA, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, AllowedActions: []autonomy.ActionRef{}}, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
}

func auBinding(id, profile string) autonomy.Binding {
	return autonomy.Binding{
		ID: id, ProfileID: profile, Owner: auOrgA, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv(),
		Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"},
	}
}

func auMeta(exp uint64) autonomy.MutationMeta {
	return autonomy.MutationMeta{ExpectedRevision: exp, ActorKind: "user", ActorID: "u2", At: auAt.Add(time.Hour)}
}

func TestAutonomyRepositoriesContract(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	autonomyrepotest.Run(t, func(t *testing.T) autonomyrepotest.Repos {
		resetEvidenceTables(t, s, `autonomy_revisions, autonomy_heads`)
		return s.AutonomyRepositories()
	})
}

// Данные переживают переоткрытие хранилища, включая историю и tombstone'ы.
func TestAutonomyRepositoriesSurviveReopen(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.AutonomyRepositories()
	if err := r.CreateProfile(ctx, auProfile("pr1")); err != nil {
		t.Fatal(err)
	}
	cur := auProfile("pr1")
	next := cur
	next.Constraints.RequireAudit = true
	applied, _ := autonomy.ApplyProfileUpdate(cur, next, auMeta(1))
	if _, err := r.UpdateProfile(ctx, auOrgA, "pr1", 1, applied); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeactivateProfile(ctx, auOrgA, "pr1", 2, auMeta(2)); err != nil {
		t.Fatal(err)
	}

	again, err := Open(ctx, os.Getenv("KUBRON_TEST_DATABASE_URL"), mustKeyring(t, keyString("k1")))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	r2 := again.AutonomyRepositories()
	head, err := r2.GetProfile(ctx, auOrgA, "pr1")
	if err != nil || head.Revision != 3 || head.Lifecycle != autonomy.Deactivated {
		t.Fatalf("head after reopen: %+v, %v", head, err)
	}
	rev1, err := r2.GetProfileRevision(ctx, auOrgA, "pr1", 1)
	if err != nil || rev1.Constraints.RequireAudit || rev1.Constraints.AllowedActions == nil {
		t.Fatalf("revision 1 after reopen: %+v, %v", rev1, err)
	}
}

func TestAutonomyRepositoriesCorruptionFailsClosed(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.AutonomyRepositories()
	seed := func(t *testing.T) {
		t.Helper()
		resetEvidenceTables(t, s, `autonomy_revisions, autonomy_heads`)
		if err := r.CreateProfile(ctx, auProfile("pr1")); err != nil {
			t.Fatal(err)
		}
	}
	for name, sql := range map[string]string{
		"head revision ahead of the document": `UPDATE autonomy_heads SET revision = 2`,
		"head lifecycle differs":              `UPDATE autonomy_heads SET lifecycle = 'deactivated'`,
		"unknown document field":              `UPDATE autonomy_revisions SET doc = doc || '{"Extra":1}'::jsonb`,
		"invalid document":                    `UPDATE autonomy_revisions SET doc = doc || '{"Revision":0}'::jsonb`,
		"document of another id":              `UPDATE autonomy_revisions SET doc = doc || '{"ID":"other"}'::jsonb`,
	} {
		t.Run(name, func(t *testing.T) {
			seed(t)
			withUserTriggersDisabled(t, s, "autonomy_revisions", func() {
				if _, err := s.pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := r.GetProfile(ctx, auOrgA, "pr1"); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("GetProfile on a corrupted row = %v, want unavailable", err)
			}
			if _, err := r.ListProfiles(ctx, auOrgA, true); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("ListProfiles over a corrupted row = %v, want unavailable", err)
			}
			cur := auProfile("pr1")
			next := cur
			next.Revision = 2
			if _, err := r.UpdateProfile(ctx, auOrgA, "pr1", 1, next); !errors.Is(err, autonomy.ErrUnavailable) {
				t.Fatalf("UpdateProfile on a corrupted row = %v, want unavailable", err)
			}
		})
	}
	t.Run("history document of another revision", func(t *testing.T) {
		seed(t)
		withUserTriggersDisabled(t, s, "autonomy_revisions", func() {
			if _, err := s.pool.Exec(ctx, `UPDATE autonomy_revisions SET doc = doc || '{"Revision":9}'::jsonb`); err != nil {
				t.Fatal(err)
			}
		})
		if _, err := r.GetProfileRevision(ctx, auOrgA, "pr1", 1); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("GetProfileRevision = %v, want unavailable", err)
		}
	})
}

func TestAutonomyRepositoriesDoNotLeakDriverErrors(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	r := s.AutonomyRepositories()
	s.Close()
	ctx := context.Background()
	cur := auProfile("pr1")
	next := cur
	next.Revision = 2
	for name, err := range map[string]error{
		"create":     r.CreateProfile(ctx, auProfile("pr1")),
		"get":        func() error { _, err := r.GetProfile(ctx, auOrgA, "pr1"); return err }(),
		"revision":   func() error { _, err := r.GetProfileRevision(ctx, auOrgA, "pr1", 1); return err }(),
		"update":     func() error { _, err := r.UpdateProfile(ctx, auOrgA, "pr1", 1, next); return err }(),
		"deactivate": func() error { _, err := r.DeactivateProfile(ctx, auOrgA, "pr1", 1, auMeta(1)); return err }(),
		"list":       func() error { _, err := r.ListPolicies(ctx, auOrgA, true); return err }(),
	} {
		if !errors.Is(err, autonomy.ErrUnavailable) {
			t.Errorf("%s = %v, want unavailable", name, err)
			continue
		}
		for _, bad := range []string{"pgx", "pool", "closed", "autonomy_heads", "sql", "postgres"} {
			if strings.Contains(strings.ToLower(err.Error()), bad) {
				t.Errorf("%s leaks %q: %v", name, bad, err)
			}
		}
	}
}

// Создание Binding и деактивация его Profile взаимно исключаются: после коммита деактивации новый Binding на этот
// Profile не появляется, а уже созданный остаётся читаемым и ссылается на существующий Profile.
func TestAutonomyBindingVersusProfileDeactivation(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.AutonomyRepositories()
	for round := 0; round < 15; round++ {
		resetEvidenceTables(t, s, `autonomy_revisions, autonomy_heads`)
		if err := r.CreateProfile(ctx, auProfile("pr1")); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		results := make([]error, 8)
		for i := range results {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				results[i] = r.CreateBinding(ctx, auBinding("b"+string(rune('a'+i)), "pr1"))
			}(i)
		}
		wg.Add(1)
		var deactErr error
		go func() {
			defer wg.Done()
			_, deactErr = r.DeactivateProfile(ctx, auOrgA, "pr1", 1, auMeta(1))
		}()
		wg.Wait()
		if deactErr != nil {
			t.Fatalf("round %d: deactivate: %v", round, deactErr)
		}
		for i, err := range results {
			if err != nil && !errors.Is(err, autonomy.ErrNotFound) {
				t.Fatalf("round %d: binding %d: %v", round, i, err)
			}
		}
		// После коммита деактивации новый Binding на Profile невозможен.
		if err := r.CreateBinding(ctx, auBinding("late", "pr1")); !errors.Is(err, autonomy.ErrNotFound) {
			t.Fatalf("round %d: late binding = %v, want not_found", round, err)
		}
		bs, err := r.ListBindings(ctx, auOrgA, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bs {
			if _, err := r.GetProfile(ctx, auOrgA, b.ProfileID); err != nil {
				t.Fatalf("round %d: binding %s references a missing profile: %v", round, b.ID, err)
			}
		}
	}
}
