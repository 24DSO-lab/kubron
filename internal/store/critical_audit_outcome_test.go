// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

// Fail-closed протокол ADR-0038 для ВСЕХ защищённых мутаций Target и Autonomy: ошибка intent запрещает мутацию,
// ошибка outcome не превращается в успех, исход остаётся pending, мутация не повторяется.

type auditedOp struct {
	name   string
	action string
	run    func(ctx context.Context) error
	// rev — текущая revision объекта во внутреннем хранилище (0 — объекта нет).
	rev func(ctx context.Context) uint64
	// isTarget выбирает ожидаемую категорию отказа до мутации.
	isTarget bool
	// created — операция создаёт объект (revision до неё 0).
	created bool
}

type auditedFixture struct {
	rec *flakyRecorder
	ops []auditedOp
}

func newAuditedFixture(t *testing.T) auditedFixture {
	t.Helper()
	ctx := context.Background()
	rec := newRecorder(t)

	// ---- Target ----
	innerT := newTargetBackend(t)
	for _, id := range []string{"g1", "g2"} {
		if _, err := innerT.CreateGroup(ctx, targettest.ValidGroup(id, orgA)); err != nil {
			t.Fatal(err)
		}
	}
	bt, err := NewAuditedTargetBackend(innerT, rec)
	if err != nil {
		t.Fatal(err)
	}
	actor := target.Actor{Kind: target.ActorUser, ID: "u1"}
	viewer := target.Viewer{Scopes: []target.OwnerScope{orgA}}
	groupRev := func(id string) func(context.Context) uint64 {
		return func(ctx context.Context) uint64 {
			g, err := innerT.GetGroup(ctx, viewer, id)
			if err != nil {
				return 0
			}
			return g.Revision
		}
	}

	// ---- Autonomy ----
	innerA := newAutonomy(t)
	for _, id := range []string{"pr1", "pr2", "pr4"} { // pr4 — цель смены профиля у binding b1
		if err := innerA.CreateProfile(ctx, auProfile(id)); err != nil {
			t.Fatal(err)
		}
	}
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-a"}
	binding := func(id, profile string) autonomy.Binding {
		return autonomy.Binding{ID: id, ProfileID: profile, Owner: auOrg, Scope: scope, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
	}
	policy := func(id string) autonomy.Policy {
		return autonomy.Policy{ID: id, Owner: auOrg, Scope: scope, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe}, Revision: 1, Lifecycle: autonomy.Active, Provenance: auProv()}
	}
	for _, id := range []string{"b1", "b2"} {
		if err := innerA.CreateBinding(ctx, binding(id, "pr1")); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"p1", "p2"} {
		if err := innerA.CreatePolicy(ctx, policy(id)); err != nil {
			t.Fatal(err)
		}
	}
	ra, err := NewAuditedAutonomyRepos(innerA, rec)
	if err != nil {
		t.Fatal(err)
	}
	profRev := func(id string) func(context.Context) uint64 {
		return func(ctx context.Context) uint64 { v, _ := innerA.GetProfile(ctx, auOrg, id); return v.Revision }
	}
	bndRev := func(id string) func(context.Context) uint64 {
		return func(ctx context.Context) uint64 { v, _ := innerA.GetBinding(ctx, auOrg, id); return v.Revision }
	}
	polRev := func(id string) func(context.Context) uint64 {
		return func(ctx context.Context) uint64 { v, _ := innerA.GetPolicy(ctx, auOrg, id); return v.Revision }
	}

	curProf, _ := innerA.GetProfile(ctx, auOrg, "pr1")
	nextProf := curProf
	nextProf.Constraints.RequireAudit = true
	updProf, err := autonomy.ApplyProfileUpdate(curProf, nextProf, auMeta(1))
	if err != nil {
		t.Fatal(err)
	}
	curBnd, _ := innerA.GetBinding(ctx, auOrg, "b1")
	nextBnd := curBnd
	nextBnd.ProfileID = "pr4"
	updBnd, err := autonomy.ApplyBindingUpdate(curBnd, nextBnd, auMeta(1))
	if err != nil {
		t.Fatal(err)
	}
	curPol, _ := innerA.GetPolicy(ctx, auOrg, "p1")
	nextPol := curPol
	nextPol.Constraints.RequireAudit = true
	updPol, err := autonomy.ApplyPolicyUpdate(curPol, nextPol, auMeta(1))
	if err != nil {
		t.Fatal(err)
	}

	newGroup := targettest.ValidGroup("g3", orgA)
	newGroup.CreatedBy = actor

	ops := []auditedOp{
		{name: "target create", action: string(target.AdminGroupCreate), isTarget: true, created: true, rev: groupRev("g3"),
			run: func(ctx context.Context) error { _, err := bt.CreateGroup(ctx, newGroup); return err }},
		{name: "target update", action: string(target.AdminGroupUpdate), isTarget: true, rev: groupRev("g1"),
			run: func(ctx context.Context) error {
				_, err := bt.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("renamed"), Actor: actor, At: when})
				return err
			}},
		{name: "target deactivate", action: string(target.AdminGroupDeactivate), isTarget: true, rev: groupRev("g2"),
			run: func(ctx context.Context) error {
				_, err := bt.DeactivateGroup(ctx, target.DeactivateGroupRequest{ID: "g2", ExpectedRevision: 1, Actor: actor, At: when})
				return err
			}},
		{name: "policy create", action: "autonomy-policy-create", created: true, rev: polRev("p3"),
			run: func(ctx context.Context) error { return ra.CreatePolicy(ctx, policy("p3")) }},
		{name: "policy update", action: "autonomy-policy-update", rev: polRev("p1"),
			run: func(ctx context.Context) error { _, err := ra.UpdatePolicy(ctx, auOrg, "p1", 1, updPol); return err }},
		{name: "policy deactivate", action: "autonomy-policy-deactivate", rev: polRev("p2"),
			run: func(ctx context.Context) error {
				_, err := ra.DeactivatePolicy(ctx, auOrg, "p2", 1, auMeta(1))
				return err
			}},
		{name: "profile create", action: "autonomy-profile-create", created: true, rev: profRev("pr3"),
			run: func(ctx context.Context) error { return ra.CreateProfile(ctx, auProfile("pr3")) }},
		{name: "profile update", action: "autonomy-profile-update", rev: profRev("pr1"),
			run: func(ctx context.Context) error { _, err := ra.UpdateProfile(ctx, auOrg, "pr1", 1, updProf); return err }},
		{name: "profile deactivate", action: "autonomy-profile-deactivate", rev: profRev("pr2"),
			run: func(ctx context.Context) error {
				_, err := ra.DeactivateProfile(ctx, auOrg, "pr2", 1, auMeta(1))
				return err
			}},
		{name: "binding create", action: "autonomy-binding-create", created: true, rev: bndRev("b3"),
			run: func(ctx context.Context) error { return ra.CreateBinding(ctx, binding("b3", "pr1")) }},
		{name: "binding update", action: "autonomy-binding-update", rev: bndRev("b1"),
			run: func(ctx context.Context) error { _, err := ra.UpdateBinding(ctx, auOrg, "b1", 1, updBnd); return err }},
		{name: "binding deactivate", action: "autonomy-binding-deactivate", rev: bndRev("b2"),
			run: func(ctx context.Context) error {
				_, err := ra.DeactivateBinding(ctx, auOrg, "b2", 1, auMeta(1))
				return err
			}},
	}
	return auditedFixture{rec: rec, ops: ops}
}

func TestEveryAuditedMutationFailsClosedWithoutADurableIntent(t *testing.T) {
	ctx := context.Background()
	f := newAuditedFixture(t)
	f.rec.failIntent = true
	for _, op := range f.ops {
		before := op.rev(ctx)
		err := op.run(ctx)
		if err == nil {
			t.Errorf("%s: succeeded without a durable intent", op.name)
			continue
		}
		if errors.Is(err, audit.ErrOutcomeUnknown) {
			t.Errorf("%s: a refusal before the mutation must not be reported as an unknown outcome: %v", op.name, err)
		}
		want := error(autonomy.ErrUnavailable)
		if op.isTarget {
			want = target.ErrUnavailable
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want unavailable", op.name, err)
		}
		if after := op.rev(ctx); after != before {
			t.Errorf("%s: the mutation ran without an intent (revision %d -> %d)", op.name, before, after)
		}
	}
	if f.rec.intents != 0 || f.rec.outcomes != 0 {
		t.Fatalf("nothing may be recorded: intents=%d outcomes=%d", f.rec.intents, f.rec.outcomes)
	}
}

func TestEveryAuditedMutationReportsAnUnknownOutcomeAndKeepsItPending(t *testing.T) {
	ctx := context.Background()
	f := newAuditedFixture(t)
	f.rec.failOutcome = true
	for _, op := range f.ops {
		before := op.rev(ctx)
		err := op.run(ctx)
		if !errors.Is(err, audit.ErrOutcomeUnknown) {
			t.Errorf("%s: err = %v, want audit.ErrOutcomeUnknown", op.name, err)
			continue
		}
		if !errors.Is(err, audit.ErrCriticalDurability) {
			t.Errorf("%s: the cause of the lost outcome must stay visible: %v", op.name, err)
		}
		// Мутация могла состояться (и здесь состоялась ровно один раз): это не отказ до неё и не обычный сбой.
		if after := op.rev(ctx); (op.created && after != 1) || (!op.created && after != before+1) {
			t.Errorf("%s: the mutation must have been applied exactly once (revision %d -> %d)", op.name, before, after)
		}
		if errors.Is(err, target.ErrUnavailable) || errors.Is(err, autonomy.ErrUnavailable) {
			t.Errorf("%s: an unknown outcome must not look like an ordinary storage error: %v", op.name, err)
		}
	}
	p := pending(t, f.rec, "org-a")
	if len(p) != len(f.ops) {
		t.Fatalf("every intent must stay pending for reconciliation: %d of %d", len(p), len(f.ops))
	}
	seen := map[string]bool{}
	for _, in := range p {
		seen[in.Action] = true
	}
	for _, op := range f.ops {
		if !seen[op.action] {
			t.Errorf("%s: no pending intent with action %q", op.name, op.action)
		}
	}
}

func TestADefiniteFailureWithALostOutcomeStaysPendingAndKeepsItsCause(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	b, _ := NewAuditedTargetBackend(inner, rec)
	rec.failOutcome = true
	_, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 9, Content: targettest.ValidContent("x"), Actor: target.Actor{Kind: target.ActorUser, ID: "u1"}, At: when})
	if !errors.Is(err, audit.ErrOutcomeUnknown) || !errors.Is(err, target.ErrStaleRevision) {
		t.Fatalf("err = %v, want both ErrOutcomeUnknown and the conflict", err)
	}
	if len(pending(t, rec, "org-a")) != 1 {
		t.Fatal("an unrecorded outcome must stay pending even for a mutation that did not happen")
	}
}

// failingTarget имитирует хранилище, которое после попытки мутации не может доказать её результат.
type failingTarget struct {
	target.Backend
	owners groupOwnerLookup
	err    error
}

func (f failingTarget) GroupOwner(ctx context.Context, id string) (target.OwnerScope, error) {
	return f.owners.GroupOwner(ctx, id)
}

func (f failingTarget) CreateGroup(context.Context, target.Group) (target.Group, error) {
	return target.Group{ID: "leak", Revision: 7}, f.err
}

func TestAMutationWithAnUnprovableResultReturnsAnUnknownOutcome(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	b, _ := NewAuditedTargetBackend(failingTarget{Backend: inner, owners: inner.(groupOwnerLookup), err: target.ErrUnavailable}, rec)
	g := targettest.ValidGroup("g1", orgA)
	g.CreatedBy = target.Actor{Kind: target.ActorUser, ID: "u1"}
	out, err := b.CreateGroup(ctx, g)
	if !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want ErrOutcomeUnknown: the storage may have applied the mutation", err)
	}
	if !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("the original cause must stay visible: %v", err)
	}
	if out.ID != "" {
		t.Fatalf("no value may be returned with an unknown outcome: %+v", out)
	}
	// Outcome unknown записан durable: intent закрыт и сверка ищет его по GetOutcome, а не в pending.
	if rec.intents != 1 || rec.outcomes != 1 {
		t.Fatalf("intents=%d outcomes=%d", rec.intents, rec.outcomes)
	}
}

func TestReconcilingALostOutcomeIsIdempotentAndDoesNotRepeatTheMutation(t *testing.T) {
	ctx := context.Background()
	rec := newRecorder(t)
	inner := newTargetBackend(t)
	if _, err := inner.CreateGroup(ctx, targettest.ValidGroup("g1", orgA)); err != nil {
		t.Fatal(err)
	}
	b, _ := NewAuditedTargetBackend(inner, rec)
	rec.failOutcome = true
	if _, err := b.UpdateGroup(ctx, target.UpdateGroupRequest{ID: "g1", ExpectedRevision: 1, Content: targettest.ValidContent("x"), Actor: target.Actor{Kind: target.ActorUser, ID: "u1"}, At: when}); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("err = %v", err)
	}
	p := pending(t, rec, "org-a")
	if len(p) != 1 {
		t.Fatalf("pending: %+v", p)
	}
	rec.failOutcome = false

	out := audit.CriticalOutcome{EventID: p[0].EventID, Result: audit.CriticalSucceeded, ResourceRevision: 2, ReasonCode: "ok", CompletedAt: when}
	if err := rec.AppendOutcome(ctx, out); err != nil {
		t.Fatalf("reconciliation: %v", err)
	}
	if err := rec.AppendOutcome(ctx, out); err != nil {
		t.Fatalf("a repeated identical outcome must be idempotent: %v", err)
	}
	// Другой исход для того же события не перезаписывает подтверждённый.
	other := out
	other.Result, other.ReasonCode, other.ResourceRevision = audit.CriticalFailed, "conflict", 0
	if err := rec.AppendOutcome(ctx, other); !errors.Is(err, audit.ErrCriticalConflict) {
		t.Fatalf("a contradicting outcome = %v, want ErrCriticalConflict", err)
	}
	got, err := rec.GetOutcome(ctx, "org-a", p[0].EventID)
	if err != nil || got.Result != audit.CriticalSucceeded || got.ResourceRevision != 2 {
		t.Fatalf("the confirmed outcome was damaged: %+v, %v", got, err)
	}
	if len(pending(t, rec, "org-a")) != 0 {
		t.Fatal("a reconciled intent must leave the pending list")
	}
	// Бизнес-мутация не повторялась: revision выросла ровно на 1.
	cur, err := inner.GetGroup(ctx, target.Viewer{Scopes: []target.OwnerScope{orgA}}, "g1")
	if err != nil || cur.Revision != 2 {
		t.Fatalf("the mutation must not be repeated: %+v, %v", cur, err)
	}
}
