// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// These tests call PlanRepository.CommitAutonomousPlan directly. The AutonomousService is used only
// once, to obtain a fully valid commit request (including its durable Critical Audit intent); no
// check of the service is ever on the path of the assertions, so they prove that the repository
// guarantees the provenance on its own.

// captureAutoRepo records the request the service would commit and aborts before anything is written.
type captureAutoRepo struct {
	req      plan.AutonomousCommitRequest
	captured bool
}

func (c *captureAutoRepo) CommitAutonomousPlan(_ context.Context, req plan.AutonomousCommitRequest) (plan.CommitReceipt, error) {
	c.req, c.captured = req, true
	return plan.CommitReceipt{}, plan.ErrUnavailable
}

type directEnv struct {
	*autoEnv
	req plan.AutonomousCommitRequest
}

func newDirectEnv(t *testing.T, id string, lease time.Duration) *directEnv {
	t.Helper()
	e := newAutoEnvLease(t, id, lease)
	drafts, err := e.s.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	capture := &captureAutoRepo{}
	svc, err := plan.NewAutonomousService(plan.AutonomousServiceDeps{Drafts: drafts, Commits: e.repo, AutonomousCommits: capture,
		Catalog: autoCatalog{version: e.facts.base.CatalogVersion}, Targets: e.targets,
		Facts: e.facts, ProcessingAuthorization: allowProcessingEvaluator{},
		ProcessorPrincipals: map[string]string{e.owner.OrganizationID: e.command.Processor.ID}, Audit: e.s.CriticalRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc.CreateAutonomousPlan(context.Background(), e.command)
	if !capture.captured {
		t.Fatal("the service did not reach the repository commit")
	}
	if committedPlanCount(t, e.s) != 0 {
		t.Fatal("capturing the request must not commit anything")
	}
	return &directEnv{autoEnv: e, req: capture.req}
}

// tampered returns the captured request with one provenance field changed. The Plan digest is
// recomputed, so the Plan is internally consistent and only the binding to the context is wrong.
func (d *directEnv) tampered(mutate func(*plan.Payload, *plan.AutonomousProvenance)) plan.AutonomousCommitRequest {
	req := d.req
	payload := req.Plan.Payload
	auto := *payload.Autonomous
	payload.Autonomous = &auto
	mutate(&payload, &auto)
	// A payload the domain itself refuses has no digest: the stale one is kept and the
	// repository must refuse the Plan as invalid.
	if digest, err := plan.PayloadDigest(payload); err == nil {
		req.Plan.Digest = digest
	}
	req.Plan.Payload = payload
	return req
}

type dbSnapshot struct {
	plans, idempotency, outcomes, intents int
	fence                                 uint64
	inbox                                 string
}

func snapshotDB(t *testing.T, s *Store) dbSnapshot {
	t.Helper()
	var d dbSnapshot
	ctx := context.Background()
	for query, dst := range map[string]*int{
		`SELECT count(*) FROM committed_plans`:   &d.plans,
		`SELECT count(*) FROM plan_idempotency`:  &d.idempotency,
		`SELECT count(*) FROM critical_outcomes`: &d.outcomes,
		`SELECT count(*) FROM critical_intents`:  &d.intents,
	} {
		if err := s.pool.QueryRow(ctx, query).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&d.fence); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT md5(coalesce(string_agg(document::text, '' ORDER BY trigger_id), '')) FROM trigger_inbox`).Scan(&d.inbox); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRepositoryCommitAutonomousPlanBindsEveryImmutableProvenanceField(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "prov-fields", time.Minute)
	ctx := context.Background()
	cases := map[string]func(*plan.Payload, *plan.AutonomousProvenance){
		"source id":           func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Source.ID = "src-other" },
		"source type":         func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Source.Type = "other-type" },
		"source organization": func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Source.OrganizationID = "org-other" },
		"source revision":     func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Source.Revision++ },
		"source mapping digest": func(_ *plan.Payload, a *plan.AutonomousProvenance) {
			a.Source.MappingDigest = plan.Digest([]byte("other"))
		},
		"trigger id": func(p *plan.Payload, a *plan.AutonomousProvenance) {
			a.Trigger.ID, p.Provenance.TriggerRef = "trg-other", "trg-other"
		},
		"trigger event type":     func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Trigger.EventType = "other.event" },
		"trigger event version":  func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Trigger.EventVersion++ },
		"trigger correlation id": func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Trigger.CorrelationID = "corr-other" },
		"trigger payload digest": func(_ *plan.Payload, a *plan.AutonomousProvenance) {
			a.Trigger.PayloadDigest = plan.Digest([]byte("other"))
		},
		"trigger observed at": func(_ *plan.Payload, a *plan.AutonomousProvenance) {
			a.Trigger.ObservedAt = a.Trigger.ObservedAt.Add(time.Second)
		},
		"source principal kind":     func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.SourcePrincipal.Kind = "team" },
		"source principal id":       func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.SourcePrincipal.ID = "principal-other" },
		"source principal revision": func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.SourcePrincipal.Revision++ },
		"processor kind": func(p *plan.Payload, a *plan.AutonomousProvenance) {
			a.ProcessorPrincipal.Kind = "system"
			p.Provenance.Initiator = plan.ActorRef{Kind: "system", ID: a.ProcessorPrincipal.ID}
		},
		"processor id": func(p *plan.Payload, a *plan.AutonomousProvenance) {
			a.ProcessorPrincipal.ID = "processor-other"
			p.Provenance.Initiator = plan.ActorRef{Kind: a.ProcessorPrincipal.Kind, ID: "processor-other"}
		},
		"processor revision": func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.ProcessorPrincipal.Revision++ },
		"receipt id":         func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Receipt.ID = "rcpt-other" },
		"receipt state":      func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Receipt.State = "closed" },
		"receipt fencing epoch": func(_ *plan.Payload, a *plan.AutonomousProvenance) {
			a.Receipt.FencingEpoch++
		},
		"receipt fencing epoch zero": func(_ *plan.Payload, a *plan.AutonomousProvenance) { a.Receipt.FencingEpoch = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			before := snapshotDB(t, d.s)
			_, err := d.repo.CommitAutonomousPlan(ctx, d.tampered(mutate))
			if !errors.Is(err, plan.ErrConflict) && !errors.Is(err, plan.ErrInvalid) {
				t.Fatalf("a Plan that does not restate the verified context must be refused (conflict/validation): %v", err)
			}
			if after := snapshotDB(t, d.s); after != before {
				t.Fatalf("a refused commit left side effects: before=%+v after=%+v", before, after)
			}
		})
	}

	// Every provenance field that the Plan restates is individually bound: a tamper that is accepted
	// would have created the Plan above. The genuine request is untouched by all of the refusals.
	if committedPlanCount(t, d.s) != 0 {
		t.Fatal("a tampered Plan was committed")
	}
	fresh, err := d.repo.CommitAutonomousPlan(ctx, d.req)
	if err != nil || fresh.Replayed || committedPlanCount(t, d.s) != 1 {
		t.Fatalf("the genuine request must commit once after all refusals: replayed=%v err=%v", fresh.Replayed, err)
	}
	replay, err := d.repo.CommitAutonomousPlan(ctx, d.req)
	if err != nil || !replay.Replayed || replay.Plan.ID != fresh.Plan.ID || committedPlanCount(t, d.s) != 1 {
		t.Fatalf("the genuine request must replay: %+v %v", replay.Replayed, err)
	}
}

func TestRepositoryCommitAutonomousPlanComparesTheLiveSourcePrincipalRevision(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "prov-principal-rev", time.Minute)
	ctx := context.Background()
	// The principal row advanced after the facts were resolved: the Plan's SourcePrincipal.Revision no
	// longer names the authoritative identity revision.
	if _, err := d.s.pool.Exec(ctx, `UPDATE technical_identities SET revision=revision+1, document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE principal_kind='service' AND principal_id=$1`, d.processing.Receipt().SourcePrincipal.ID); err != nil {
		t.Fatal(err)
	}
	before := snapshotDB(t, d.s)
	if _, err := d.repo.CommitAutonomousPlan(ctx, d.req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("a stale SourcePrincipal.Revision must be refused: %v", err)
	}
	if after := snapshotDB(t, d.s); after != before {
		t.Fatalf("a refused commit left side effects: before=%+v after=%+v", before, after)
	}
}

func TestRepositoryCommitAutonomousPlanRefusesAContextOfAnotherReceipt(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "prov-other-receipt", time.Minute)
	ctx := context.Background()
	// A second, perfectly valid claimed receipt of the same Source: a real ProcessingContext, but not
	// the one the Plan was built from.
	event := pgTriggerEvent(d.source, "trg-prov-other", "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if _, err := d.backend.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := d.backend.Claim(ctx, d.source.OrganizationID, d.source.ID, event.TriggerID, "worker-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := (&trigger.Ingress{Registry: d.backend, Inbox: d.backend}).ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotDB(t, d.s)
	req := d.req
	req.Processing = foreign
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("a Plan must not be committed through the context of another receipt: %v", err)
	}
	// And a zero ProcessingContext proves nothing at all.
	req.Processing = trigger.ProcessingContext{}
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); err == nil {
		t.Fatal("an empty ProcessingContext was accepted")
	}
	if after := snapshotDB(t, d.s); after != before {
		t.Fatalf("a refused commit left side effects: before=%+v after=%+v", before, after)
	}
}

func TestRepositoryCommitAutonomousPlanRefusesAnotherProcessorAndAnotherTenant(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "prov-processor", time.Minute)
	ctx := context.Background()
	before := snapshotDB(t, d.s)
	req := d.req
	req.Processor.ID = "processor-other"
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("another processor principal must be refused: %v", err)
	}
	req = d.req
	req.Processor.Revision++
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("another processor revision must be refused: %v", err)
	}
	foreign := d.req
	foreign.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-other"}
	foreign.Plan.Owner = foreign.Owner
	if _, err := d.repo.CommitAutonomousPlan(ctx, foreign); err == nil {
		t.Fatal("a commit for another tenant was accepted")
	}
	if after := snapshotDB(t, d.s); after != before {
		t.Fatalf("a refused commit left side effects: before=%+v after=%+v", before, after)
	}
}

// ---- idempotency replay (P1/P2) -------------------------------------------------------------

func commitOnce(t *testing.T, d *directEnv) plan.CommitReceipt {
	t.Helper()
	r, err := d.repo.CommitAutonomousPlan(context.Background(), d.req)
	if err != nil || r.Replayed {
		t.Fatalf("fresh commit: replayed=%v err=%v", r.Replayed, err)
	}
	return r
}

func TestRepositoryReplayWithTheSameTrustedContextSucceeds(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "replay-same", time.Minute)
	first := commitOnce(t, d)
	for i := 0; i < 3; i++ {
		again, err := d.repo.CommitAutonomousPlan(context.Background(), d.req)
		if err != nil || !again.Replayed || again.Plan.ID != first.Plan.ID || again.Plan.Digest != first.Plan.Digest {
			t.Fatalf("replay %d: %+v %v", i, again.Replayed, err)
		}
	}
	if committedPlanCount(t, d.s) != 1 {
		t.Fatal("a replay created another Plan")
	}
}

func TestRepositoryReplayRefusesAChangedRequestDigest(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "replay-digest", time.Minute)
	commitOnce(t, d)
	req := d.req
	req.RequestDigest = plan.Digest([]byte("another request"))
	if _, err := d.repo.CommitAutonomousPlan(context.Background(), req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("same key with another request digest must conflict: %v", err)
	}
}

func TestRepositoryReplayRefusesAnotherProcessorAndAnotherReceiptContext(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "replay-foreign", time.Minute)
	ctx := context.Background()
	commitOnce(t, d)

	req := d.req
	req.Processor.ID = "processor-other"
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("replay by another processor principal must be refused: %v", err)
	}

	event := pgTriggerEvent(d.source, "trg-replay-other", "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")
	if _, err := d.backend.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := d.backend.Claim(ctx, d.source.OrganizationID, d.source.ID, event.TriggerID, "worker-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := (&trigger.Ingress{Registry: d.backend, Inbox: d.backend}).ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotDB(t, d.s)
	req = d.req
	req.Processing = foreign
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("replay through the context of another receipt must be refused: %v", err)
	}
	req = d.req
	req.Processing = trigger.ProcessingContext{}
	if _, err := d.repo.CommitAutonomousPlan(ctx, req); err == nil {
		t.Fatal("replay through an empty ProcessingContext was accepted")
	}
	// A generic (interactive) commit path never hands out an Autonomous Plan, not even on replay.
	generic := d.req.CommitRequest
	if _, err := d.repo.CommitPlan(ctx, generic); err == nil {
		t.Fatal("the generic commit path returned an Autonomous Plan")
	}
	if after := snapshotDB(t, d.s); after != before {
		t.Fatalf("a refused replay left side effects: before=%+v after=%+v", before, after)
	}
}

func TestRepositoryReplayRefusesAReclaimedReceiptButServesTheCurrentEpoch(t *testing.T) {
	d := newDirectEnv(t, "replay-reclaim", 1500*time.Millisecond)
	ctx := context.Background()
	first := commitOnce(t, d)
	oldEpoch := d.processing.FencingEpoch()

	// The worker died after the commit and before completing the receipt: its lease expires and another
	// worker reclaims the receipt under a new fencing epoch.
	other := openSecondStore(t, d.s)
	other.orgID = d.s.orgID
	time.Sleep(time.Until(d.processing.Receipt().LeaseUntil) + 100*time.Millisecond)
	reclaimed, err := other.TriggerBackend().Claim(ctx, d.source.OrganizationID, d.source.ID, d.processing.Receipt().TriggerID, "worker-b", time.Minute)
	if err != nil || reclaimed.FencingEpoch != oldEpoch+1 {
		t.Fatalf("lease takeover: %+v %v", reclaimed, err)
	}
	current, err := (&trigger.Ingress{Registry: other.TriggerBackend(), Inbox: other.TriggerBackend()}).ProcessingContext(ctx, reclaimed)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotDB(t, d.s)

	// The superseded context must not be able to read the Plan back.
	if _, err := d.repo.CommitAutonomousPlan(ctx, d.req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("a context of a previous fencing epoch must be refused: %v", err)
	}
	// The worker that legitimately holds the receipt now gets the original Plan (liveness): the receipt
	// can be completed with the Plan committed under the previous epoch.
	req := d.req
	req.Processing = current
	again, err := d.repo.CommitAutonomousPlan(ctx, req)
	if err != nil || !again.Replayed || again.Plan.ID != first.Plan.ID {
		t.Fatalf("the current epoch must replay the original Plan: %+v %v", again.Replayed, err)
	}
	if after := snapshotDB(t, d.s); after != before {
		t.Fatalf("replays changed the database: before=%+v after=%+v", before, after)
	}
}

func TestRepositoryReplayRefusesAnExpiredContext(t *testing.T) {
	d := newDirectEnv(t, "replay-expired", 1500*time.Millisecond)
	commitOnce(t, d)
	// Nobody reclaimed the receipt, but the lease of the context is over: it proves nothing any more.
	time.Sleep(time.Until(d.processing.Receipt().LeaseUntil) + 100*time.Millisecond)
	if _, err := d.repo.CommitAutonomousPlan(context.Background(), d.req); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("an expired ProcessingContext must be refused: %v", err)
	}
}

func TestRepositoryReplayRefusesAChangedSource(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "replay-source", time.Minute)
	commitOnce(t, d)
	changed := d.source
	changed.RateLimitPerMinute++
	changed.Revision++
	changed.MutationID, changed.LastAuditEventID = "mutation-replay-source", "audit-replay-source"
	changed.UpdatedAt = changed.UpdatedAt.Add(time.Second)
	pgPutTriggerSource(t, d.s, changed, d.source.Revision, d.actor)
	if _, err := d.repo.CommitAutonomousPlan(context.Background(), d.req); err == nil {
		t.Fatal("a context of a superseded Source revision must be refused")
	}
}

func TestRepositoryReplaySurvivesAnUnrelatedOrganizationChange(t *testing.T) {
	t.Parallel()
	d := newDirectEnv(t, "replay-unrelated", time.Minute)
	ctx := context.Background()
	first := commitOnce(t, d)
	// An unrelated write advances the Organization revision fence: a new, unrelated Source.
	unrelated, actor := pgTriggerSource(t, d.s, "src-unrelated", 10)
	pgPutTriggerSource(t, d.s, unrelated, 0, actor)
	fenceAfter := snapshotDB(t, d.s).fence
	if fenceAfter <= d.req.ExpectedRevisions.FenceRevision {
		t.Fatalf("the unrelated write did not advance the fence: %d <= %d", fenceAfter, d.req.ExpectedRevisions.FenceRevision)
	}
	again, err := d.repo.CommitAutonomousPlan(ctx, d.req)
	if err != nil || !again.Replayed || again.Plan.ID != first.Plan.ID {
		t.Fatalf("an unrelated change must not block a correct replay: %+v %v", again.Replayed, err)
	}
}

// ---- the same guarantees through the service (replay path) ----------------------------------

func TestAutonomousServiceReplayIsBoundToTheContextAndProcessor(t *testing.T) {
	e := newAutoEnvLease(t, "svc-replay", 1500*time.Millisecond)
	ctx := context.Background()
	first, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil || replay.ID != first.ID || e.facts.calls.Load() != 1 {
		t.Fatalf("same context and key must replay without re-resolving facts: %v calls=%d", err, e.facts.calls.Load())
	}
	other := e.command
	other.Processor.ID = "processor-other"
	if _, err := e.svc.CreateAutonomousPlan(ctx, other); err == nil {
		t.Fatal("replay by another processor principal was accepted")
	}
	foreign := e.command
	foreign.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-other"}
	if _, err := e.svc.CreateAutonomousPlan(ctx, foreign); err == nil {
		t.Fatal("replay for another tenant was accepted")
	}
	// Reclaimed receipt: the old context can no longer retrieve the Plan.
	second := openSecondStore(t, e.s)
	second.orgID = e.s.orgID
	time.Sleep(time.Until(e.processing.Receipt().LeaseUntil) + 100*time.Millisecond)
	if _, err := second.TriggerBackend().Claim(ctx, e.source.OrganizationID, e.source.ID, e.processing.Receipt().TriggerID, "worker-b", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateAutonomousPlan(ctx, e.command); err == nil {
		t.Fatal("a reclaimed receipt must not serve a Plan to its previous context")
	}
	if committedPlanCount(t, e.s) != 1 || e.facts.calls.Load() != 1 {
		t.Fatalf("refused replays must not create Plans or re-resolve facts: plans=%d calls=%d", committedPlanCount(t, e.s), e.facts.calls.Load())
	}
}

func TestRepositoryCommitAutonomousPlanRefusesRevokedProcessingGrantAndDelegation(t *testing.T) {
	t.Parallel()
	t.Run("revoked Grant", func(t *testing.T) {
		d := newDirectEnv(t, "processing-grant-revoked", time.Minute)
		if _, err := d.s.AuthorizationBackend().RevokeGrant(context.Background(), "grant-processing", 1,
			"revoke-processing-grant", "audit-revoke-processing-grant"); err != nil {
			t.Fatal(err)
		}
		before := snapshotDB(t, d.s)
		if _, err := d.repo.CommitAutonomousPlan(context.Background(), d.req); !errors.Is(err, plan.ErrConflict) {
			t.Fatalf("revoked processor Grant must be refused: %v", err)
		}
		if after := snapshotDB(t, d.s); after != before {
			t.Fatalf("refused commit left side effects: before=%+v after=%+v", before, after)
		}
	})
	t.Run("revoked Team Delegation", func(t *testing.T) {
		d := newDirectEnv(t, "processing-delegation-revoked", time.Minute)
		if _, err := d.s.AuthorizationBackend().RevokeDelegation(context.Background(), "delegation-processing", 1,
			"revoke-processing-delegation", "audit-revoke-processing-delegation"); err != nil {
			t.Fatal(err)
		}
		before := snapshotDB(t, d.s)
		if _, err := d.repo.CommitAutonomousPlan(context.Background(), d.req); !errors.Is(err, plan.ErrConflict) {
			t.Fatalf("revoked processor Team Delegation must be refused: %v", err)
		}
		if after := snapshotDB(t, d.s); after != before {
			t.Fatalf("refused commit left side effects: before=%+v after=%+v", before, after)
		}
	})
}
