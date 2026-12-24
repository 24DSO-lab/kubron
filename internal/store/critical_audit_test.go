// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

var (
	orgA = target.OrganizationOwner("org-a")
	when = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
)

// flakyRecorder позволяет ломать запись intent/outcome и подглядывать за журналом.
type flakyRecorder struct {
	audit.CriticalRecorder
	failIntent, failOutcome bool
	intents, outcomes       int
}

func (f *flakyRecorder) AppendIntent(ctx context.Context, in audit.CriticalIntent) error {
	if f.failIntent {
		return audit.ErrCriticalDurability
	}
	f.intents++
	return f.CriticalRecorder.AppendIntent(ctx, in)
}

func (f *flakyRecorder) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if f.failOutcome {
		return audit.ErrCriticalDurability
	}
	f.outcomes++
	return f.CriticalRecorder.AppendOutcome(ctx, out)
}

func newRecorder(t *testing.T) *flakyRecorder {
	t.Helper()
	rec, err := audit.OpenCriticalFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	return &flakyRecorder{CriticalRecorder: rec}
}

func TestCriticalWriterUsesCanonicalCommandDigestFromContext(t *testing.T) {
	rec := newRecorder(t)
	digest := strings.Repeat("a", 64)
	ctx := audit.WithCriticalRequestDigest(context.Background(), digest)
	writer := newCriticalWriter(rec)
	finish, err := writer.begin(ctx, mutation{
		actorKind: "user", actorID: "u1", orgID: "org-a", action: "autonomy-policy-update",
		resourceType: "autonomy_policy", resourceID: "policy-1", expected: 4,
		request: struct {
			Value string `json:\"value\"`
		}{Value: "domain aggregate"},
	})
	if err != nil {
		t.Fatal(err)
	}
	intents := pending(t, rec, "org-a")
	if len(intents) != 1 || intents[0].RequestDigest != digest {
		t.Fatalf("critical intent digest = %+v, want canonical command digest %s", intents, digest)
	}
	if err := finish(nil, 5); err != nil {
		t.Fatal(err)
	}
}

func TestCloseCriticalRecorderEvictsAndReleasesFileRecorder(t *testing.T) {
	st := NewFile(t.TempDir())
	first, err := OpenCriticalRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := CloseCriticalRecorder(st); err != nil {
		t.Fatalf("close cached recorder: %v", err)
	}
	second, err := OpenCriticalRecorder(st)
	if err != nil {
		t.Fatalf("reopen recorder after close: %v", err)
	}
	if first == second {
		t.Fatal("closed recorder remained cached")
	}
	if err := CloseCriticalRecorder(st); err != nil {
		t.Fatalf("close reopened recorder: %v", err)
	}
}

func newTargetBackend(t *testing.T) target.Backend {
	t.Helper()
	b, err := OpenTargetBackend(NewFile(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pending(t *testing.T, r audit.CriticalRecorder, org string) []audit.CriticalIntent {
	t.Helper()
	p, err := r.ListPending(context.Background(), org, 100)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAuditedTargetRecordsIntentThenMutationThenOutcome(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	b, err := NewAuditedTargetBackend(newTargetBackend(t), rec)
	if err != nil {
		t.Fatal(err)
	}
	g := targettest.ValidGroup("g1", orgA)
	g.CreatedBy = target.Actor{Kind: target.ActorUser, ID: "u1"}
	created, err := b.CreateGroup(ctx, g)
	if err != nil {
		t.Fatal(err)
	}
	if rec.intents != 1 || rec.outcomes != 1 || len(pending(t, rec, "org-a")) != 0 {
		t.Fatalf("create: intents=%d outcomes=%d", rec.intents, rec.outcomes)
	}
	upd, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: created.Revision, Content: targettest.ValidContent("renamed"), Actor: target.Actor{Kind: target.ActorUser, ID: "u2"}, At: when})
	if err != nil || upd.Revision != 2 {
		t.Fatalf("update: %+v, %v", upd, err)
	}
	if _, err := b.DeactivateGroup(ctx, target.DeactivateGroupRequest{ID: "g1", ExpectedRevision: 2, Actor: target.Actor{Kind: target.ActorUser, ID: "u2"}, At: when}); err != nil {
		t.Fatal(err)
	}
	if rec.intents != 3 || rec.outcomes != 3 || len(pending(t, rec, "org-a")) != 0 {
		t.Fatalf("after 3 mutations: intents=%d outcomes=%d", rec.intents, rec.outcomes)
	}
}

// Intent durable ДО мутации: в момент обращения к хранилищу он уже в журнале и ещё без outcome.
type spyBackend struct {
	target.Backend
	owners groupOwnerLookup
	check  func()
}

func (s spyBackend) GroupOwner(ctx context.Context, id string) (target.OwnerScope, error) {
	return s.owners.GroupOwner(ctx, id)
}

func (s spyBackend) UpdateGroup(ctx context.Context, r target.UpdateGroupRequest) (target.Group, error) {
	s.check()
	return s.Backend.UpdateGroup(ctx, r)
}

func TestAuditedTargetIntentIsDurableBeforeTheMutation(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	seen := false
	b, err := NewAuditedTargetBackend(spyBackend{Backend: inner, owners: inner.(groupOwnerLookup), check: func() {
		p := pending(t, rec, "org-a")
		seen = len(p) == 1 && p[0].Action == string(target.AdminGroupUpdate) && p[0].ResourceID == "g1" && p[0].ExpectedRevision == 1
	}}, rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: target.Actor{Kind: target.ActorUser, ID: "u1"}, At: when}); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("the intent was not durable when the mutation ran")
	}
}

func TestAuditedTargetDoesNotMutateWithoutADurableIntent(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	b, _ := NewAuditedTargetBackend(inner, rec)
	rec.failIntent = true
	actor := target.Actor{Kind: target.ActorUser, ID: "u1"}
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: actor, At: when}); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("update without an intent = %v, want unavailable", err)
	}
	if _, err := b.DeactivateGroup(ctx, target.DeactivateGroupRequest{ID: "g1", ExpectedRevision: 1, Actor: actor, At: when}); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("deactivate without an intent = %v, want unavailable", err)
	}
	g2 := targettest.ValidGroup("g2", orgA)
	g2.CreatedBy = actor
	if _, err := b.CreateGroup(ctx, g2); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("create without an intent = %v, want unavailable", err)
	}
	cur, err := inner.GetGroup(ctx, target.Viewer{Scopes: []target.OwnerScope{orgA}}, "g1")
	if err != nil || cur.Revision != 1 || cur.Name == "x" || cur.State != target.GroupActive {
		t.Fatalf("the group was mutated without an audit intent: %+v, %v", cur, err)
	}
	if _, err := inner.GetGroup(ctx, target.Viewer{Scopes: []target.OwnerScope{orgA}}, "g2"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("a group was created without an audit intent: %v", err)
	}
}

func TestAuditedTargetOutcomeFailureReturnsOutcomeUnknownAndLeavesPending(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	b, _ := NewAuditedTargetBackend(inner, rec)
	rec.failOutcome = true
	out, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: target.Actor{Kind: target.ActorUser, ID: "u1"}, At: when})
	// Мутация применилась, но исход не подтверждён: успехом это быть не может (ADR-0038 п.5, п.10).
	if !errors.Is(err, audit.ErrOutcomeUnknown) || !errors.Is(err, audit.ErrCriticalDurability) {
		t.Fatalf("an unconfirmed mutation must be reported as ErrOutcomeUnknown, got %+v, %v", out, err)
	}
	if out.ID != "" || out.Revision != 0 {
		t.Fatalf("the result of an unconfirmed mutation must not be returned as a success: %+v", out)
	}
	if errors.Is(err, target.ErrUnavailable) || errors.Is(err, target.ErrStaleRevision) {
		t.Fatalf("an unknown outcome must not look like an ordinary storage error or a conflict: %v", err)
	}
	// Сама мутация состоялась и не повторяется.
	cur, gerr := inner.GetGroup(ctx, target.Viewer{Scopes: []target.OwnerScope{orgA}}, "g1")
	if gerr != nil || cur.Revision != 2 {
		t.Fatalf("the mutation must have been applied exactly once: %+v, %v", cur, gerr)
	}
	if p := pending(t, rec, "org-a"); len(p) != 1 || p[0].ResourceID != "g1" {
		t.Fatalf("the unfinished intent must stay pending for reconciliation: %+v", p)
	}
}

func TestAuditedTargetRecordsDefiniteFailuresAndSkipsMissingGroups(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	b, _ := NewAuditedTargetBackend(inner, rec)
	actor := target.Actor{Kind: target.ActorUser, ID: "u1"}
	// Устаревшая revision: мутации нет, и это зафиксировано как failed, а не как «ожидает сверки».
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 9, Content: targettest.ValidContent("x"), Actor: actor, At: when}); !errors.Is(err, target.ErrStaleRevision) {
		t.Fatalf("stale update = %v", err)
	}
	if rec.intents != 1 || rec.outcomes != 1 || len(pending(t, rec, "org-a")) != 0 {
		t.Fatalf("a definite failure must be closed: intents=%d outcomes=%d", rec.intents, rec.outcomes)
	}
	// Группы нет: мутации не было, журнал не засоряется.
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "ghost", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: actor, At: when}); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("update of a missing group = %v", err)
	}
	if rec.intents != 1 {
		t.Fatalf("a missing group produced an audit record: intents=%d", rec.intents)
	}
}

func TestAuditedTargetJournalContainsNoPayload(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	b, _ := NewAuditedTargetBackend(newTargetBackend(t), rec)
	g := targettest.ValidGroup("g1", orgA)
	g.Name = "super-secret-group-name"
	g.CreatedBy = target.Actor{Kind: target.ActorUser, ID: "u1"}
	rec.failOutcome = true // оставляем intent в ListPending, чтобы прочитать его
	if _, err := b.CreateGroup(ctx, g); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("create with a lost outcome = %v, want ErrOutcomeUnknown", err)
	}
	p := pending(t, rec, "org-a")
	if len(p) != 1 {
		t.Fatalf("pending: %+v", p)
	}
	raw, _ := json.Marshal(p[0])
	if strings.Contains(string(raw), "super-secret-group-name") {
		t.Fatalf("the journal leaks the group name: %s", raw)
	}
	if len(p[0].RequestDigest) != 64 || p[0].ActorID != "u1" || p[0].OrgID != "org-a" || p[0].Action != string(target.AdminGroupCreate) {
		t.Fatalf("unexpected intent: %+v", p[0])
	}
}

func TestAuditedTargetRefusesBackendsWithoutOwnerLookup(t *testing.T) {
	type plain struct{ target.Backend }
	if _, err := NewAuditedTargetBackend(plain{}, newRecorder(t)); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("a backend that cannot report owners = %v, want unavailable", err)
	}
	if _, err := NewAuditedTargetBackend(newTargetBackend(t), nil); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("no recorder = %v, want unavailable", err)
	}
}

// ---------- Autonomy ----------

func newAutonomy(t *testing.T) autonomyRepos {
	t.Helper()
	r, err := openAutonomyRepos(NewFile(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var auOrg = autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-a"}

func auProv() autonomy.Provenance {
	p, _ := autonomy.NewProvenance("user", "u1", when)
	return p
}

func auProfile(id string) autonomy.Profile {
	return autonomy.Profile{ID: id, Owner: auOrg, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe}, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
}

func auMeta(exp uint64) autonomy.MutationMeta {
	return autonomy.MutationMeta{ExpectedRevision: exp, ActorKind: "user", ActorID: "u2", At: when.Add(time.Hour)}
}

func TestAuditedAutonomyRecordsEveryMutationKind(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	r, err := newAuditedAutonomyRepos(newAutonomy(t), rec)
	if err != nil {
		t.Fatal(err)
	}
	p := auProfile("pr1")
	if err := r.CreateProfile(ctx, p); err != nil {
		t.Fatal(err)
	}
	next := p
	next.Constraints.RequireAudit = true
	applied, _ := autonomy.ApplyProfileUpdate(p, next, auMeta(1))
	if _, err := r.UpdateProfile(ctx, auOrg, "pr1", 1, applied); err != nil {
		t.Fatal(err)
	}
	bnd := autonomy.Binding{ID: "b1", ProfileID: "pr1", Owner: auOrg, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"}, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
	if err := r.CreateBinding(ctx, bnd); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeactivateBinding(ctx, auOrg, "b1", 1, auMeta(1)); err != nil {
		t.Fatal(err)
	}
	pol := autonomy.Policy{ID: "p1", Owner: auOrg, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"}, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe}, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
	if err := r.CreatePolicy(ctx, pol); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DeactivatePolicy(ctx, auOrg, "p1", 1, auMeta(1)); err != nil {
		t.Fatal(err)
	}
	if rec.intents != 6 || rec.outcomes != 6 || len(pending(t, rec, "org-a")) != 0 {
		t.Fatalf("intents=%d outcomes=%d, want 6/6 and nothing pending", rec.intents, rec.outcomes)
	}
	// Чтение не аудируется и работает через обёртку (в том числе выборки).
	if got, err := r.GetProfile(ctx, auOrg, "pr1"); err != nil || got.Revision != 2 {
		t.Fatalf("read through the wrapper: %+v, %v", got, err)
	}
	if ps, err := r.ListPolicies(ctx, auOrg, true); err != nil || len(ps) != 1 {
		t.Fatalf("list through the wrapper: %+v, %v", ps, err)
	}
	if rec.intents != 6 {
		t.Fatal("reads must not be audited as mutations")
	}
}

func TestAuditedAutonomyDoesNotMutateWithoutADurableIntent(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newAutonomy(t)
	r, _ := newAuditedAutonomyRepos(inner, rec)
	rec.failIntent = true
	if err := r.CreateProfile(ctx, auProfile("pr1")); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("create without an intent = %v, want unavailable", err)
	}
	if _, err := inner.GetProfile(ctx, auOrg, "pr1"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("a profile was created without an audit intent: %v", err)
	}
	rec.failIntent = false
	if err := r.CreateProfile(ctx, auProfile("pr1")); err != nil {
		t.Fatal(err)
	}
	rec.failIntent = true
	if _, err := r.DeactivateProfile(ctx, auOrg, "pr1", 1, auMeta(1)); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("deactivate without an intent = %v, want unavailable", err)
	}
	if got, _ := inner.GetProfile(ctx, auOrg, "pr1"); got.Lifecycle != autonomy.Active {
		t.Fatal("a profile was deactivated without an audit intent")
	}
}

func TestAuditedAutonomyClosesDefiniteFailuresAndKeepsUnknownOnesPending(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	r, _ := newAuditedAutonomyRepos(newAutonomy(t), rec)
	if err := r.CreateProfile(ctx, auProfile("pr1")); err != nil {
		t.Fatal(err)
	}
	if err := r.CreateProfile(ctx, auProfile("pr1")); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("duplicate = %v", err)
	}
	if _, err := r.DeactivateProfile(ctx, auOrg, "pr1", 7, auMeta(7)); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale deactivate = %v", err)
	}
	if len(pending(t, rec, "org-a")) != 0 || rec.intents != 3 || rec.outcomes != 3 {
		t.Fatalf("definite failures must be closed: intents=%d outcomes=%d", rec.intents, rec.outcomes)
	}
	rec.failOutcome = true
	if _, err := r.DeactivateProfile(ctx, auOrg, "pr1", 1, auMeta(1)); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("deactivate with a lost outcome = %v, want ErrOutcomeUnknown", err)
	}
	if p := pending(t, rec, "org-a"); len(p) != 1 || p[0].Action != "autonomy-profile-deactivate" {
		t.Fatalf("an unrecorded outcome must stay pending: %+v", p)
	}
}

func TestClassifyOutcome(t *testing.T) {
	cases := []struct {
		err    error
		result audit.CriticalResult
		reason string
	}{
		{nil, audit.CriticalSucceeded, "ok"},
		{target.ErrNotFound, audit.CriticalFailed, "not_found"},
		{target.ErrStaleRevision, audit.CriticalFailed, "conflict"},
		{target.ErrAlreadyExists, audit.CriticalFailed, "conflict"},
		{target.ErrInvalid, audit.CriticalFailed, "invalid"},
		{target.ErrForbidden, audit.CriticalFailed, "forbidden"},
		{autonomy.ErrNotFound, audit.CriticalFailed, "not_found"},
		{autonomy.ErrConflict, audit.CriticalFailed, "conflict"},
		{autonomy.ErrInvalid, audit.CriticalFailed, "invalid"},
		{target.ErrUnavailable, audit.CriticalUnknown, "unavailable"}, // могло примениться
		{autonomy.ErrUnavailable, audit.CriticalUnknown, "unavailable"},
		{context.DeadlineExceeded, audit.CriticalUnknown, "unavailable"},
	}
	for _, c := range cases {
		if res, reason := classifyOutcome(c.err); res != c.result || reason != c.reason {
			t.Errorf("classify(%v) = %s/%s, want %s/%s", c.err, res, reason, c.result, c.reason)
		}
	}
}

func TestAutonomyReplayComparisonIgnoresDatabaseTimestampRepresentation(t *testing.T) {
	created := time.Now().UTC()
	updated := created.Add(time.Second)
	original := autonomy.Policy{ID: "policy-1", Provenance: autonomy.Provenance{CreatedAt: created, UpdatedAt: updated}}
	persisted := original
	persisted.Provenance.CreatedAt = persisted.Provenance.CreatedAt.UTC().Round(0)
	persisted.Provenance.UpdatedAt = persisted.Provenance.UpdatedAt.UTC().Round(0)
	if !sameAutonomyPolicy(original, persisted) {
		t.Fatal("same policy must compare equal after database timestamp normalization")
	}
}
