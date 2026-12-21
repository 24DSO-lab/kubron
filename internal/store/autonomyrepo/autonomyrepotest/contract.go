// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package autonomyrepotest — общий контрактный набор репозиториев Autonomy. File и PostgreSQL реализации обязаны
// проходить его одинаково (ADR-0058 Lane C).
package autonomyrepotest

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// Repos — три репозитория одного хранилища.
type Repos interface {
	autonomy.PolicyRepository
	autonomy.ProfileRepository
	autonomy.BindingRepository
}

var (
	ctx   = context.Background()
	t0    = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	t1    = t0.Add(time.Hour)
	orgA  = autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-a"}
	orgB  = autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-b"}
	teamA = autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-a", TeamID: "t1"}
)

// OwnerOrgA и OwnerOrgB — owner'ы, которые использует набор (нужны PG-тестам для подготовки схемы).
func OwnerOrgA() autonomy.OwnerScope { return orgA }

// OwnerOrgB — второй tenant набора.
func OwnerOrgB() autonomy.OwnerScope { return orgB }

func prov(t *testing.T) autonomy.Provenance {
	t.Helper()
	p, err := autonomy.NewProvenance("user", "u1", t0)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func constraints() autonomy.Constraints {
	return autonomy.Constraints{
		ModeCeiling:    autonomy.Assisted,
		AllowedActions: []autonomy.ActionRef{{ID: "restart", Version: 1}},
		MaxRisk:        10,
	}
}

func scopeFor(o autonomy.OwnerScope) autonomy.ScopeRef {
	return autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: o.OrganizationID, TeamID: o.TeamID}
}

func policy(t *testing.T, id string, o autonomy.OwnerScope) autonomy.Policy {
	t.Helper()
	return autonomy.Policy{ID: id, Owner: o, Scope: scopeFor(o), Constraints: constraints(), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov(t)}
}

func profile(t *testing.T, id string, o autonomy.OwnerScope) autonomy.Profile {
	t.Helper()
	return autonomy.Profile{ID: id, Owner: o, Constraints: constraints(), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov(t)}
}

func binding(t *testing.T, id, profileID string, o autonomy.OwnerScope) autonomy.Binding {
	t.Helper()
	return autonomy.Binding{ID: id, ProfileID: profileID, Owner: o, Scope: scopeFor(o), Revision: 1, Lifecycle: autonomy.Active, Provenance: prov(t)}
}

func meta(exp uint64) autonomy.MutationMeta {
	return autonomy.MutationMeta{ExpectedRevision: exp, ActorKind: "user", ActorID: "u2", At: t1}
}

func is(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// Run запускает контрактный набор; newRepos возвращает чистое хранилище.
func Run(t *testing.T, newRepos func(t *testing.T) Repos) {
	t.Run("policy lifecycle", func(t *testing.T) { policyLifecycle(t, newRepos(t)) })
	t.Run("profile lifecycle", func(t *testing.T) { profileLifecycle(t, newRepos(t)) })
	t.Run("binding lifecycle and profile reference", func(t *testing.T) { bindingLifecycle(t, newRepos(t)) })
	t.Run("create validation", func(t *testing.T) { createValidation(t, newRepos(t)) })
	t.Run("update rejects untrusted next", func(t *testing.T) { updateRejectsUntrustedNext(t, newRepos(t)) })
	t.Run("nil and empty slices are preserved", func(t *testing.T) { nilVersusEmpty(t, newRepos(t)) })
	t.Run("returned values are copies", func(t *testing.T) { copies(t, newRepos(t)) })
	t.Run("tenant isolation", func(t *testing.T) { isolation(t, newRepos(t)) })
	t.Run("history is immutable", func(t *testing.T) { history(t, newRepos(t)) })
	t.Run("concurrent updates have one winner", func(t *testing.T) { concurrentCAS(t, newRepos(t)) })
	t.Run("concurrent creates have one winner", func(t *testing.T) { concurrentCreate(t, newRepos(t)) })
	t.Run("canceled context is unavailable", func(t *testing.T) { canceled(t, newRepos(t)) })
}

func policyLifecycle(t *testing.T, r Repos) {
	p := policy(t, "p1", orgA)
	if err := r.CreatePolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := r.GetPolicy(ctx, orgA, "p1")
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("get = %+v, %v", got, err)
	}
	is(t, "duplicate create", r.CreatePolicy(ctx, p), autonomy.ErrConflict)

	next := got
	next.Constraints.MaxRisk = 50
	applied, err := autonomy.ApplyPolicyUpdate(got, next, meta(1))
	if err != nil {
		t.Fatal(err)
	}
	upd, err := r.UpdatePolicy(ctx, orgA, "p1", 1, applied)
	if err != nil || upd.Revision != 2 || upd.Constraints.MaxRisk != 50 {
		t.Fatalf("update = %+v, %v", upd, err)
	}
	if _, err := r.UpdatePolicy(ctx, orgA, "p1", 1, applied); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale update = %v, want conflict", err)
	}
	if _, err := r.UpdatePolicy(ctx, orgA, "missing", 1, applied); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("update of a missing policy = %v, want not_found", err)
	}

	tomb, err := r.DeactivatePolicy(ctx, orgA, "p1", 2, meta(2))
	if err != nil || tomb.Lifecycle != autonomy.Deactivated || tomb.Revision != 3 {
		t.Fatalf("deactivate = %+v, %v", tomb, err)
	}
	if got, err := r.GetPolicy(ctx, orgA, "p1"); err != nil || got.Lifecycle != autonomy.Deactivated {
		t.Fatalf("tombstone must stay readable: %+v, %v", got, err)
	}
	if _, err := r.DeactivatePolicy(ctx, orgA, "p1", 2, meta(2)); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("deactivate with a stale revision = %v, want conflict", err)
	}
	if _, err := r.DeactivatePolicy(ctx, orgA, "p1", 3, meta(3)); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("deactivate of a tombstone = %v, want not_found", err)
	}
	again := tomb
	again.Revision = 4
	again.Lifecycle = autonomy.Active
	if _, err := r.UpdatePolicy(ctx, orgA, "p1", 3, again); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a tombstone must not be resurrected by update: %v", err)
	}
	if _, err := r.DeactivatePolicy(ctx, orgA, "missing", 1, meta(1)); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("deactivate of a missing policy = %v, want not_found", err)
	}
	// meta.ExpectedRevision обязан совпадать с CAS-предикатом.
	if err := r.CreatePolicy(ctx, policy(t, "p2", orgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeactivatePolicy(ctx, orgA, "p2", 1, meta(7)); !errors.Is(err, autonomy.ErrInvalid) {
		t.Fatalf("meta/expected mismatch = %v, want invalid", err)
	}
}

func profileLifecycle(t *testing.T, r Repos) {
	p := profile(t, "pr1", teamA)
	if err := r.CreateProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, err := r.GetProfile(ctx, teamA, "pr1")
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("get = %+v, %v", got, err)
	}
	next := got
	next.Constraints.RequireAudit = true
	applied, err := autonomy.ApplyProfileUpdate(got, next, meta(1))
	if err != nil {
		t.Fatal(err)
	}
	upd, err := r.UpdateProfile(ctx, teamA, "pr1", 1, applied)
	if err != nil || upd.Revision != 2 || !upd.Constraints.RequireAudit {
		t.Fatalf("update = %+v, %v", upd, err)
	}
	if _, err := r.UpdateProfile(ctx, teamA, "pr1", 1, applied); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale update = %v, want conflict", err)
	}
	tomb, err := r.DeactivateProfile(ctx, teamA, "pr1", 2, meta(2))
	if err != nil || tomb.Lifecycle != autonomy.Deactivated || tomb.Revision != 3 {
		t.Fatalf("deactivate = %+v, %v", tomb, err)
	}
	if _, err := r.GetProfile(ctx, orgA, "pr1"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a team-owned profile must not be visible under the organization owner: %v", err)
	}
}

func bindingLifecycle(t *testing.T, r Repos) {
	b := binding(t, "b1", "pr1", orgA)
	is(t, "binding without a profile", r.CreateBinding(ctx, b), autonomy.ErrNotFound)

	if err := r.CreateProfile(ctx, profile(t, "pr1", orgA)); err != nil {
		t.Fatal(err)
	}
	if err := r.CreateProfile(ctx, profile(t, "pr-other", orgB)); err != nil {
		t.Fatal(err)
	}
	// Profile другого owner для Binding не существует: перекрёстное использование невозможно.
	is(t, "binding over a foreign owner's profile", r.CreateBinding(ctx, binding(t, "bx", "pr-other", orgA)), autonomy.ErrNotFound)

	if err := r.CreateBinding(ctx, b); err != nil {
		t.Fatal(err)
	}
	got, err := r.GetBinding(ctx, orgA, "b1")
	if err != nil || !reflect.DeepEqual(got, b) {
		t.Fatalf("get = %+v, %v", got, err)
	}

	// Перепривязка к другому Profile того же owner.
	if err := r.CreateProfile(ctx, profile(t, "pr2", orgA)); err != nil {
		t.Fatal(err)
	}
	next := got
	next.ProfileID = "pr2"
	applied, err := autonomy.ApplyBindingUpdate(got, next, meta(1))
	if err != nil {
		t.Fatal(err)
	}
	upd, err := r.UpdateBinding(ctx, orgA, "b1", 1, applied)
	if err != nil || upd.ProfileID != "pr2" || upd.Revision != 2 {
		t.Fatalf("rebind = %+v, %v", upd, err)
	}
	// Перепривязка к несуществующему Profile ничего не меняет.
	bad := upd
	bad.ProfileID = "ghost"
	badApplied, err := autonomy.ApplyBindingUpdate(upd, bad, meta(2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.UpdateBinding(ctx, orgA, "b1", 2, badApplied); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("rebind to a missing profile = %v, want not_found", err)
	}
	if cur, _ := r.GetBinding(ctx, orgA, "b1"); cur.Revision != 2 || cur.ProfileID != "pr2" {
		t.Fatalf("a rejected update changed the binding: %+v", cur)
	}

	// Tombstone Profile: существующий Binding остаётся читаемым, новый Binding на него не создаётся.
	if _, err := r.DeactivateProfile(ctx, orgA, "pr1", 1, meta(1)); err != nil {
		t.Fatal(err)
	}
	is(t, "binding over a deactivated profile", r.CreateBinding(ctx, binding(t, "b2", "pr1", orgA)), autonomy.ErrNotFound)
	if _, err := r.GetBinding(ctx, orgA, "b1"); err != nil {
		t.Fatal(err)
	}
	tomb, err := r.DeactivateBinding(ctx, orgA, "b1", 2, meta(2))
	if err != nil || tomb.Lifecycle != autonomy.Deactivated || tomb.Revision != 3 {
		t.Fatalf("deactivate binding = %+v, %v", tomb, err)
	}
}

func createValidation(t *testing.T, r Repos) {
	for name, mutate := range map[string]func(*autonomy.Policy){
		"revision 2":          func(p *autonomy.Policy) { p.Revision = 2 },
		"revision 0":          func(p *autonomy.Policy) { p.Revision = 0 },
		"created deactivated": func(p *autonomy.Policy) { p.Lifecycle = autonomy.Deactivated },
		"bad lifecycle":       func(p *autonomy.Policy) { p.Lifecycle = "zombie" },
		"empty id":            func(p *autonomy.Policy) { p.ID = "" },
		"scope outside owner": func(p *autonomy.Policy) { p.Scope.OrganizationID = "org-b" },
		"unknown mode":        func(p *autonomy.Policy) { p.Constraints.ModeCeiling = "root" },
		"zero provenance":     func(p *autonomy.Policy) { p.Provenance = autonomy.Provenance{} },
	} {
		p := policy(t, "pv", orgA)
		mutate(&p)
		if err := r.CreatePolicy(ctx, p); !errors.Is(err, autonomy.ErrInvalid) {
			t.Errorf("%s: create = %v, want invalid", name, err)
		}
	}
	if _, err := r.GetPolicy(ctx, orgA, "pv"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("an invalid create left a trace: %v", err)
	}
}

// next приходит от вызывающего, поэтому репозиторий не доверяет ему: проверяет всё заново.
func updateRejectsUntrustedNext(t *testing.T, r Repos) {
	base := policy(t, "p1", orgA)
	if err := r.CreatePolicy(ctx, base); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*autonomy.Policy){
		"revision not advanced":  func(p *autonomy.Policy) { p.Revision = 1 },
		"revision skipped":       func(p *autonomy.Policy) { p.Revision = 3 },
		"owner changed":          func(p *autonomy.Policy) { p.Owner = orgB; p.Scope = scopeFor(orgB) },
		"id changed":             func(p *autonomy.Policy) { p.ID = "other" },
		"deactivated via update": func(p *autonomy.Policy) { p.Lifecycle = autonomy.Deactivated },
		"creator rewritten":      func(p *autonomy.Policy) { p.Provenance.CreatedByID = "evil" },
		"created at rewritten":   func(p *autonomy.Policy) { p.Provenance.CreatedAt = t0.Add(-time.Hour) },
		"updated before created": func(p *autonomy.Policy) { p.Provenance.UpdatedAt = t0.Add(-time.Hour) },
		"invalid constraints":    func(p *autonomy.Policy) { p.Constraints.MaxRisk = 101 },
	} {
		next := base
		next.Revision = 2
		mutate(&next)
		if _, err := r.UpdatePolicy(ctx, orgA, "p1", 1, next); err == nil {
			t.Errorf("%s: update was accepted", name)
		} else if errors.Is(err, autonomy.ErrUnavailable) {
			t.Errorf("%s: update = %v, want a rejection", name, err)
		}
	}
	if cur, _ := r.GetPolicy(ctx, orgA, "p1"); !reflect.DeepEqual(cur, base) {
		t.Fatalf("a rejected update changed the policy: %+v", cur)
	}
}

// nil AllowedActions — «нет allow-листа», пустой не-nil — «запрещено всё». Потеря различия ослабила бы политику.
func nilVersusEmpty(t *testing.T, r Repos) {
	allowAll := profile(t, "nil-lists", orgA)
	allowAll.Constraints = autonomy.Constraints{ModeCeiling: autonomy.Observe}
	denyAll := profile(t, "empty-lists", orgA)
	denyAll.Constraints = autonomy.Constraints{
		ModeCeiling:        autonomy.Observe,
		AllowedActions:     []autonomy.ActionRef{},
		DeniedActions:      []autonomy.ActionRef{},
		RequiredApprovals:  []string{},
		Budgets:            []autonomy.Budget{},
		AllowedTimeWindows: []autonomy.TimeWindow{{StartMinute: 60, EndMinute: 120, Days: []time.Weekday{}}, {StartMinute: 0, EndMinute: 30}},
	}
	for _, p := range []autonomy.Profile{allowAll, denyAll} {
		if err := r.CreateProfile(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.GetProfile(ctx, orgA, "nil-lists")
	if err != nil {
		t.Fatal(err)
	}
	c := got.Constraints
	if c.AllowedActions != nil || c.DeniedActions != nil || c.RequiredApprovals != nil || c.Budgets != nil || c.AllowedTimeWindows != nil {
		t.Fatalf("nil slices came back non-nil: %#v", c)
	}
	got, err = r.GetProfile(ctx, orgA, "empty-lists")
	if err != nil {
		t.Fatal(err)
	}
	c = got.Constraints
	if c.AllowedActions == nil || c.DeniedActions == nil || c.RequiredApprovals == nil || c.Budgets == nil || c.AllowedTimeWindows == nil {
		t.Fatalf("empty (restrictive) slices came back nil: %#v", c)
	}
	if c.AllowedTimeWindows[0].Days == nil || c.AllowedTimeWindows[1].Days != nil {
		t.Fatalf("TimeWindow.Days nil/empty distinction lost: %#v", c.AllowedTimeWindows)
	}
	// Различие переживает и update.
	next := got
	next.Constraints.RequireAudit = true
	applied, err := autonomy.ApplyProfileUpdate(got, next, meta(1))
	if err != nil {
		t.Fatal(err)
	}
	upd, err := r.UpdateProfile(ctx, orgA, "empty-lists", 1, applied)
	if err != nil || upd.Constraints.AllowedActions == nil {
		t.Fatalf("update lost the empty allow-list: %+v, %v", upd, err)
	}
	rev1, err := r.GetProfileRevision(ctx, orgA, "empty-lists", 1)
	if err != nil || rev1.Constraints.AllowedActions == nil {
		t.Fatalf("history lost the empty allow-list: %+v, %v", rev1, err)
	}
}

func copies(t *testing.T, r Repos) {
	p := policy(t, "p1", orgA)
	if err := r.CreatePolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Constraints.AllowedActions[0].ID = "mutated-after-create" // изменение исходного значения хранилище не затрагивает
	got, _ := r.GetPolicy(ctx, orgA, "p1")
	if got.Constraints.AllowedActions[0].ID != "restart" {
		t.Fatal("the stored policy aliases the caller's slice")
	}
	got.Constraints.AllowedActions[0].ID = "mutated-after-get"
	again, _ := r.GetPolicy(ctx, orgA, "p1")
	if again.Constraints.AllowedActions[0].ID != "restart" {
		t.Fatal("Get returns an alias of the stored slice")
	}
}

func isolation(t *testing.T, r Repos) {
	if err := r.CreatePolicy(ctx, policy(t, "same", orgA)); err != nil {
		t.Fatal(err)
	}
	// Тот же ID у другого owner — независимый агрегат, а не конфликт и не перезапись.
	other := policy(t, "same", orgB)
	other.Constraints.MaxRisk = 77
	if err := r.CreatePolicy(ctx, other); err != nil {
		t.Fatalf("same id under another owner = %v", err)
	}
	a, _ := r.GetPolicy(ctx, orgA, "same")
	b, _ := r.GetPolicy(ctx, orgB, "same")
	if a.Constraints.MaxRisk != 10 || b.Constraints.MaxRisk != 77 {
		t.Fatalf("owners share state: a=%d b=%d", a.Constraints.MaxRisk, b.Constraints.MaxRisk)
	}
	if _, err := r.GetPolicy(ctx, teamA, "same"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a team must not see its organization's policy: %v", err)
	}
	if _, err := r.GetPolicyRevision(ctx, orgB, "same", 2); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("revision lookup: %v", err)
	}
	// Update/Deactivate чужого агрегата — как отсутствующего.
	next := a
	next.Revision = 2
	if _, err := r.UpdatePolicy(ctx, teamA, "same", 1, next); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("cross-owner update = %v, want not_found", err)
	}
	if _, err := r.DeactivatePolicy(ctx, teamA, "same", 1, meta(1)); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("cross-owner deactivate = %v, want not_found", err)
	}
}

func history(t *testing.T, r Repos) {
	p := policy(t, "p1", orgA)
	if err := r.CreatePolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	cur := p
	for i, risk := range []uint8{20, 30} {
		next := cur
		next.Constraints.MaxRisk = risk
		applied, err := autonomy.ApplyPolicyUpdate(cur, next, meta(uint64(i+1)))
		if err != nil {
			t.Fatal(err)
		}
		if cur, err = r.UpdatePolicy(ctx, orgA, "p1", uint64(i+1), applied); err != nil {
			t.Fatal(err)
		}
	}
	for rev, risk := range map[uint64]uint8{1: 10, 2: 20, 3: 30} {
		got, err := r.GetPolicyRevision(ctx, orgA, "p1", rev)
		if err != nil || got.Revision != rev || got.Constraints.MaxRisk != risk {
			t.Fatalf("revision %d = %+v, %v", rev, got, err)
		}
	}
	for _, rev := range []uint64{0, 4, 99} {
		if _, err := r.GetPolicyRevision(ctx, orgA, "p1", rev); !errors.Is(err, autonomy.ErrNotFound) {
			t.Fatalf("revision %d = %v, want not_found", rev, err)
		}
	}
}

func concurrentCAS(t *testing.T, r Repos) {
	p := policy(t, "p1", orgA)
	if err := r.CreatePolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	const n = 16
	var ok, conflict, other atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			next := p
			next.Constraints.MaxRisk = uint8(20 + i)
			applied, err := autonomy.ApplyPolicyUpdate(p, next, meta(1))
			if err != nil {
				other.Add(1)
				return
			}
			switch _, err := r.UpdatePolicy(ctx, orgA, "p1", 1, applied); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, autonomy.ErrConflict):
				conflict.Add(1)
			default:
				other.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 1 || conflict.Load() != n-1 || other.Load() != 0 {
		t.Fatalf("ok=%d conflict=%d other=%d, want 1/%d/0", ok.Load(), conflict.Load(), other.Load(), n-1)
	}
	if got, _ := r.GetPolicy(ctx, orgA, "p1"); got.Revision != 2 {
		t.Fatalf("revision = %d, want exactly 2", got.Revision)
	}
}

func concurrentCreate(t *testing.T, r Repos) {
	const n = 16
	var ok, conflict, other atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := policy(t, "p1", orgA)
			p.Constraints.MaxRisk = uint8(i)
			switch err := r.CreatePolicy(ctx, p); {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, autonomy.ErrConflict):
				conflict.Add(1)
			default:
				other.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 1 || conflict.Load() != n-1 || other.Load() != 0 {
		t.Fatalf("ok=%d conflict=%d other=%d, want 1/%d/0", ok.Load(), conflict.Load(), other.Load(), n-1)
	}
}

func canceled(t *testing.T, r Repos) {
	c, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.CreatePolicy(c, policy(t, "p1", orgA)); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("create = %v, want unavailable", err)
	}
	if _, err := r.GetPolicy(c, orgA, "p1"); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("get = %v, want unavailable", err)
	}
	if _, err := r.GetPolicy(ctx, orgA, "p1"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a canceled create must leave no trace: %v", err)
	}
}
