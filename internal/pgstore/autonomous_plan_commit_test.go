// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

var seq atomic.Int32

func pgRecordProcessingAuthorizationOutcome(t *testing.T, s *Store, eventID, mutationID, action, resourceType, resourceID, teamID string, actor identity.ActorRef) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.CriticalRecorder().AppendIntent(context.Background(), audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: plan.Digest([]byte(eventID)),
		ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: s.orgID, TeamID: teamID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append processing authorization intent: %v", err)
	}
	if err := s.CriticalRecorder().AppendOutcome(context.Background(), audit.CriticalOutcome{
		EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append processing authorization outcome: %v", err)
	}
}

func pgCreateProcessingAuthorization(t *testing.T, s *Store, principal identity.Identity, actor identity.ActorRef, exact trigger.ExactTarget) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	object := authorization.ObjectRef{
		ClusterID: exact.ClusterID, Group: exact.APIGroup, Version: exact.APIVersion, Resource: exact.Resource,
		Namespace: exact.Namespace, Name: exact.Name, UID: exact.UID,
	}
	grant := authorization.Grant{
		ID: "grant-processing", Principal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID}},
		Targets: authorization.TargetScope{OrgID: s.orgID, Objects: []authorization.ObjectRef{object}},
		State:   authorization.GrantActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "mutation-processing-grant", LastAuditEventID: "audit-processing-grant",
	}
	createdGrant, err := s.AuthorizationBackend().CreateGrant(context.Background(), grant)
	if err != nil || createdGrant.Revision != 1 {
		t.Fatalf("create Phase 6 processing Grant: %+v %v", createdGrant, err)
	}
	pgRecordProcessingAuthorizationOutcome(t, s, grant.LastAuditEventID, grant.LastMutationID,
		"authorization.grant.create", "authorization-grant", grant.ID, "", actor)

	delegation := authorization.Delegation{
		ID: "delegation-processing", OrgID: s.orgID, OwnerTeamID: s.teamID, ServicePrincipal: principal.Ref,
		PrincipalRevision: principal.Revision,
		Actions:           []authorization.OperationAction{{OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID}},
		Targets:           authorization.TargetScope{OrgID: s.orgID, Objects: []authorization.ObjectRef{object}},
		State:             authorization.DelegationActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "mutation-processing-delegation", LastAuditEventID: "audit-processing-delegation",
	}
	createdDelegation, err := s.AuthorizationBackend().CreateDelegation(context.Background(), delegation)
	if err != nil || createdDelegation.Revision != 1 {
		t.Fatalf("create Phase 6 processing Delegation: %+v %v", createdDelegation, err)
	}
	pgRecordProcessingAuthorizationOutcome(t, s, delegation.LastAuditEventID, delegation.LastMutationID,
		"authorization.delegation.create", "authorization-delegation", delegation.ID, s.teamID, actor)
}

type autoCatalog struct{ version string }

type allowProcessingEvaluator struct{}

func (allowProcessingEvaluator) EvaluateKubronGrant(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
	if req.OperationID != authorization.ProcessingOperationID || req.ActionID != authorization.ProcessingActionID {
		return authorization.GrantDecision{}, authorization.ErrForbidden
	}
	return authorization.GrantDecision{Granted: true, PrincipalRevision: 1, GrantIDs: []string{"grant-processing"}, GrantRevisions: []uint64{1},
		DelegationID: "delegation-processing", DelegationRevision: 1}, nil
}

func (c autoCatalog) NormalizeOperation(_ context.Context, op plan.OperationRef, in []plan.ActionInput) (plan.OperationPayload, string, error) {
	return plan.OperationPayload{Operation: op, Actions: in}, c.version, nil
}

// autoFacts is the stand-in for the Lane A/E facts resolver. It derives everything from the
// verified processing context and a seeded, committed-able base payload.
type autoFacts struct {
	s           *Store
	base        plan.Payload
	owner       plan.OwnerScope
	calls       atomic.Int32
	uid         string
	budgetRules []autonomy.BudgetRule
	execution   sourceExecution
	// tamper lets a test make the resolver return facts that do not restate the context.
	tamper func(*plan.AutonomousPlanFacts)
}

type autoTargetResolver struct{ exact trigger.ExactTarget }

func (r autoTargetResolver) ResolveFresh(_ context.Context, processing trigger.ProcessingContext) (trigger.ExactTarget, error) {
	binding, err := processing.TargetBinding()
	if err != nil || binding.SnapshotRef != r.exact.SnapshotRef || r.exact.Validate() != nil {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	return r.exact, nil
}

func pgExactTarget(t *testing.T, s *Store, snapshotRef string) trigger.ExactTarget {
	t.Helper()
	snapshot, err := s.ResolveSnapshot(context.Background(), snapshotRef)
	if err != nil || snapshot.Validate() != nil || len(snapshot.Targets) != 1 {
		t.Fatalf("load exact fixture TargetSnapshot: %v", err)
	}
	id := snapshot.Targets[0].Identity
	return trigger.ExactTarget{SnapshotRef: snapshot.ID, ClusterID: id.ClusterID, APIGroup: id.Group,
		APIVersion: id.Version, Kind: id.Kind, Resource: id.Resource, Namespace: id.Namespace, Name: id.Name, UID: id.UID}
}

func (f *autoFacts) ResolveAutonomousPlanFacts(ctx context.Context, req plan.AutonomousFactsRequest) (plan.AutonomousPlanFacts, error) {
	f.calls.Add(1)
	r := req.Processing.Receipt()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var fence uint64
	if err := f.s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, f.owner.OrganizationID).Scan(&fence); err != nil {
		return plan.AutonomousPlanFacts{}, err
	}
	revisions := f.execution.apply(f.base.Revisions)
	revisions.Items = append(revisions.Items, plan.Revision{Domain: "processor-principal", Ref: req.Processor.ID, Value: req.Processor.Revision})
	revisions.FenceRevision = fence
	action := f.base.Operation.Actions[0]
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "attempts", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: f.owner.OrganizationID},
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: f.owner.OrganizationID},
		Dimension: autonomy.BudgetActionAttempts, Limit: 3, Revision: 1, Lifecycle: autonomy.Active,
		Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, PolicyRef: f.base.Policy.PolicyRef, PolicyRevision: 1,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "u1", UpdatedByKind: "user", UpdatedByID: "u1", CreatedAt: now, UpdatedAt: now}}
	effectiveBudgetRules := append([]autonomy.BudgetRule{rule}, f.budgetRules...)
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 50, BudgetRules: effectiveBudgetRules}
	budgetProvenance := []plan.BudgetProvenance{{RuleID: rule.ID, Revision: rule.Revision, Dimension: string(rule.Dimension), Limit: rule.Limit}}
	for _, budgetRule := range f.budgetRules {
		budgetProvenance = append(budgetProvenance, plan.BudgetProvenance{
			RuleID: budgetRule.ID, Revision: budgetRule.Revision, Dimension: string(budgetRule.Dimension), Limit: budgetRule.Limit,
		})
	}
	policy := plan.PolicyDecision{Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true, Risk: 10,
		Effective: effective, Policies: []plan.PolicyFactRef{{Ref: f.base.Policy.PolicyRef, Revision: f.base.Policy.PolicyRevision}},
		ActionDecisions: []plan.ActionPolicyDecision{{Action: action.Action, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true, Risk: 10, Effective: effective,
			Policies: []plan.PolicyFactRef{{Ref: f.base.Policy.PolicyRef, Revision: f.base.Policy.PolicyRevision}}}}}
	receiptDigest, err := trigger.ReceiptDigest(r)
	if err != nil {
		return plan.AutonomousPlanFacts{}, err
	}
	target := autonomy.TargetRef{ClusterID: f.base.Identities[0].ClusterID, APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "workload", UID: f.uid}
	facts := plan.AutonomousPlanFacts{
		TrustedPlanFacts: plan.TrustedPlanFacts{Owner: f.owner, Target: f.base.Target, Identities: []plan.IdentityBinding{f.execution.identity},
			Provenance: plan.Provenance{Initiator: plan.ActorRef{Kind: req.Processor.Kind, ID: req.Processor.ID}, TriggerKind: plan.TriggerKindAutonomous, TriggerRef: r.TriggerID, CreatedAt: now},
			Revisions:  revisions, Policy: policy, Approvals: f.base.Approvals, Expiry: f.base.Expiry,
			Autonomous: &plan.AutonomousProvenance{SchemaVersion: plan.AutonomousProvenanceVersion,
				Source:          plan.SourceProvenance{ID: r.SourceID, Type: r.SourceType, OrganizationID: r.OrganizationID, Revision: r.SourceRevision, MappingDigest: req.Processing.MappingDigest()},
				Trigger:         plan.TriggerProvenance{ID: r.TriggerID, EventType: r.EventType, EventVersion: 1, ObservedAt: r.ObservedAt, CorrelationID: r.CorrelationID, PayloadDigest: r.PayloadDigest},
				SourcePrincipal: plan.PrincipalProvenance{Kind: string(r.SourcePrincipal.Kind), ID: r.SourcePrincipal.ID, Revision: 1}, ProcessorPrincipal: req.Processor,
				Receipt:      plan.ReceiptProvenance{ID: r.ID, Digest: receiptDigest, State: string(r.State), FencingEpoch: r.FencingEpoch},
				DeploymentID: "deploy-1", Target: target, Action: action.Action, ActionInputDigest: action.InputDigest,
				Budgets: budgetProvenance}},
		Target:    req.Target,
		Operation: f.base.Operation.Operation, Inputs: f.base.Operation.Actions,
	}
	if f.tamper != nil {
		f.tamper(&facts)
	}
	return facts, nil
}

type autoEnv struct {
	actor      identity.ActorRef
	s          *Store
	svc        *plan.AutonomousService
	repo       *PlanRepository
	facts      *autoFacts
	targets    trigger.TargetResolver
	owner      plan.OwnerScope
	source     trigger.Source
	backend    *TriggerBackend
	processing trigger.ProcessingContext
	command    plan.AutonomousPlanCommand
}

func newAutoEnv(t *testing.T, id string) *autoEnv { return newAutoEnvLease(t, id, time.Minute) }

func newAutoEnvLease(t *testing.T, id string, lease time.Duration) *autoEnv {
	t.Helper()
	s := newTestStore(t, keyString("auto-"+id))
	ctx := context.Background()
	base, owner, _ := pgPlanFixture(t, s, "plan-"+id, "audit-plan-"+id)
	exactTarget := pgExactTarget(t, s, base.Payload.Target.SnapshotRef)
	source, actor := pgTriggerSource(t, s, "src-"+id, 10)
	source.TargetBindings = map[string]trigger.TargetBinding{"production": {SnapshotRef: exactTarget.SnapshotRef}}
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	event := pgTriggerEvent(source, "trg-"+id, "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	event.TargetReference.Reference = "production"
	if _, err := backend.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", lease)
	if err != nil {
		t.Fatal(err)
	}
	processing, err := (&trigger.Ingress{Registry: backend, Inbox: backend}).ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	repo := mustPlanRepository(t, s)
	drafts, err := s.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	// The fixture only has a bare policy head; give it the full immutable revision a real
	// evaluation reads, scoped to exactly the fixture Action and target object.
	orgOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}
	insertPGAutonomyRevision(t, s, "policy", orgOwner, base.Payload.Policy.PolicyRef, "", 1, autonomy.Active, autonomy.Policy{
		ID: base.Payload.Policy.PolicyRef, Owner: orgOwner, Scope: pgPlanActionScope(owner, "uid-plan-"+id),
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Autonomous}, Revision: 1, Lifecycle: autonomy.Active,
		Provenance: pgPlanAutonomyProvenance(time.Now().UTC().Truncate(time.Microsecond))})
	facts := &autoFacts{s: s, base: base.Payload, owner: owner, uid: "uid-plan-" + id,
		execution: pgSeedSourceExecution(t, s, source.Principal)}
	svc, err := plan.NewAutonomousService(plan.AutonomousServiceDeps{Drafts: drafts, Commits: repo, AutonomousCommits: repo,
		Catalog: autoCatalog{version: base.Payload.CatalogVersion}, Targets: autoTargetResolver{exact: exactTarget},
		Facts: facts, ProcessingAuthorization: allowProcessingEvaluator{},
		ProcessorPrincipals: map[string]string{owner.OrganizationID: "processor-1"}, Audit: s.CriticalRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	processor, processorActor := pgTechnicalIdentity(t, s, identity.PrincipalService, "processor-1")
	pgRecordIdentityCreateOutcome(t, s, processor, processorActor)
	pgCreateProcessingAuthorization(t, s, processor, processorActor, exactTarget)
	cmd := plan.AutonomousPlanCommand{Owner: owner, Processing: processing, Processor: plan.PrincipalProvenance{
		Kind: string(identity.PrincipalService), ID: processor.Ref.ID, Revision: processor.Revision,
	}}
	return &autoEnv{actor: actor, s: s, svc: svc, repo: repo, facts: facts, targets: autoTargetResolver{exact: exactTarget},
		owner: owner, source: source, backend: backend, processing: processing, command: cmd}
}

func committedPlanCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM committed_plans`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAutonomousPlanCommitFreshThenReplayReturnsTheSamePlan(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "fresh")
	ctx := context.Background()
	first, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil {
		t.Fatalf("fresh commit: %v", err)
	}
	if first.Payload.Autonomous == nil || first.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous || first.Validate() != nil {
		t.Fatalf("committed Plan is not a valid Autonomous Plan: %+v", first.Payload.Provenance)
	}
	if want, err := plan.PayloadDigest(first.Payload); err != nil || want != first.Digest {
		t.Fatalf("committed digest does not match the immutable payload: %v", err)
	}
	if first.Payload.Autonomous.Receipt.FencingEpoch != e.processing.FencingEpoch() || first.Payload.Autonomous.Source.Revision != e.source.Revision {
		t.Fatalf("provenance does not restate the verified context: %+v", first.Payload.Autonomous)
	}
	replay, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil || replay.ID != first.ID || replay.Digest != first.Digest {
		t.Fatalf("replay must return the original Plan: %+v %v", replay.ID, err)
	}
	if e.facts.calls.Load() != 1 || committedPlanCount(t, e.s) != 1 {
		t.Fatalf("replay re-resolved facts or created another Plan: calls=%d plans=%d", e.facts.calls.Load(), committedPlanCount(t, e.s))
	}
}

func TestAutonomousPlanExecutionRevalidatesProcessorPrincipalRevision(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "processor-execution-revision")
	ctx := context.Background()
	p, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil {
		t.Fatalf("commit Autonomous Plan: %v", err)
	}
	if err := e.repo.ValidateForExecution(ctx, e.owner, p); err != nil {
		t.Fatalf("fresh processor principal revision should validate: %v", err)
	}
	if _, err := e.s.pool.Exec(ctx, `UPDATE technical_identities
		SET revision=revision+1, document=jsonb_set(document,'{Revision}',to_jsonb(revision+1))
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''`,
		e.command.Processor.ID, e.owner.OrganizationID); err != nil {
		t.Fatalf("advance processor principal revision: %v", err)
	}
	if err := e.repo.ValidateForExecution(ctx, e.owner, p); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale processor principal revision must deny execution: %v", err)
	}
}

func TestAutonomousPlanCannotBeCommittedThroughTheGenericPath(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "generic")
	p, err := e.svc.CreateAutonomousPlan(context.Background(), e.command)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.repo.CommitPlan(context.Background(), plan.CommitRequest{Owner: e.owner, IdempotencyKey: "generic-key-1",
		RequestDigest: plan.Digest([]byte("x")), ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
	if !errors.Is(err, plan.ErrInvalid) {
		t.Fatalf("a generic CommitPlan must refuse an Autonomous Plan: %v", err)
	}
}

func TestAutonomousPlanIdempotencyConflictIsRejected(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "conflict")
	p, err := e.svc.CreateAutonomousPlan(context.Background(), e.command)
	if err != nil {
		t.Fatal(err)
	}
	var key string
	if err := e.s.pool.QueryRow(context.Background(), `SELECT idempotency_key FROM plan_idempotency WHERE plan_id=$1`, p.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	_, err = e.repo.CommitAutonomousPlan(context.Background(), plan.AutonomousCommitRequest{Processing: e.processing, Processor: e.command.Processor, CommitRequest: plan.CommitRequest{
		Owner: e.owner, IdempotencyKey: key, RequestDigest: plan.Digest([]byte("different request")),
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID}})
	if !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("same key with another request digest must conflict: %v", err)
	}
	if committedPlanCount(t, e.s) != 1 {
		t.Fatal("a conflicting request created a Plan")
	}
}

func TestAutonomousPlanRejectsStaleSourceRevisionAndMapping(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "stale-source")
	changed := e.source
	changed.Mappings = map[string][]trigger.ActionCandidate{"deployment.changed@1": {{CatalogID: "observe", Version: 2}}}
	changed.Revision++
	changed.MutationID, changed.LastAuditEventID = "mutation-remap", "audit-remap"
	changed.UpdatedAt = changed.UpdatedAt.Add(time.Second)
	pgPutTriggerSource(t, e.s, changed, e.source.Revision, e.actor)
	_, err := e.svc.CreateAutonomousPlan(context.Background(), e.command)
	if err == nil || !(errors.Is(err, plan.ErrForbidden) || errors.Is(err, plan.ErrConflict)) {
		t.Fatalf("Plan built from a stale SourceRevision/MappingDigest must be refused: %v", err)
	}
	if committedPlanCount(t, e.s) != 0 {
		t.Fatal("a stale Source produced a committed Plan")
	}
}

func TestAutonomousPlanRejectsStaleFencingEpoch(t *testing.T) {
	t.Parallel()
	e := newAutoEnvLease(t, "fencing", 1500*time.Millisecond)
	ctx := context.Background()
	other := openSecondStore(t, e.s)
	other.orgID = e.s.orgID
	time.Sleep(time.Until(e.processing.Receipt().LeaseUntil) + 100*time.Millisecond)
	reclaimed, err := other.TriggerBackend().Claim(ctx, e.source.OrganizationID, e.source.ID, e.processing.Receipt().TriggerID, "worker-b", time.Minute)
	if err != nil || reclaimed.FencingEpoch != e.processing.FencingEpoch()+1 {
		t.Fatalf("lease takeover: %+v %v", reclaimed, err)
	}
	// The first worker still holds an old processing context: it must not create a Plan.
	if _, err := e.svc.CreateAutonomousPlan(ctx, e.command); err == nil || committedPlanCount(t, e.s) != 0 {
		t.Fatalf("a stale fencing epoch must not commit a Plan: %v", err)
	}
}

func TestAutonomousPlanRejectsFactsThatDoNotRestateTheVerifiedContext(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*plan.AutonomousPlanFacts){
		"source revision":          func(f *plan.AutonomousPlanFacts) { f.Autonomous.Source.Revision++ },
		"mapping digest":           func(f *plan.AutonomousPlanFacts) { f.Autonomous.Source.MappingDigest = plan.Digest([]byte("other")) },
		"receipt":                  func(f *plan.AutonomousPlanFacts) { f.Autonomous.Receipt.ID = "rcpt-other" },
		"fencing epoch":            func(f *plan.AutonomousPlanFacts) { f.Autonomous.Receipt.FencingEpoch++ },
		"trigger":                  func(f *plan.AutonomousPlanFacts) { f.Autonomous.Trigger.ID = "trg-other" },
		"processor":                func(f *plan.AutonomousPlanFacts) { f.Autonomous.ProcessorPrincipal.ID = "processor-other" },
		"source principal kind":    func(f *plan.AutonomousPlanFacts) { f.Autonomous.SourcePrincipal.Kind = string(identity.PrincipalTeam) },
		"processor principal kind": func(f *plan.AutonomousPlanFacts) { f.Autonomous.ProcessorPrincipal.Kind = "system" },
		"trigger event type":       func(f *plan.AutonomousPlanFacts) { f.Autonomous.Trigger.EventType = "other.event" },
		"trigger correlation id":   func(f *plan.AutonomousPlanFacts) { f.Autonomous.Trigger.CorrelationID = "corr-other" },
		"receipt state":            func(f *plan.AutonomousPlanFacts) { f.Autonomous.Receipt.State = "closed" },
		"trigger event version":    func(f *plan.AutonomousPlanFacts) { f.Autonomous.Trigger.EventVersion = 999 },
		"initiator":                func(f *plan.AutonomousPlanFacts) { f.Provenance.Initiator = plan.ActorRef{Kind: "user", ID: "someone"} },
		"tenant":                   func(f *plan.AutonomousPlanFacts) { f.Owner.OrganizationID = "org-other" },
		"source org":               func(f *plan.AutonomousPlanFacts) { f.Autonomous.Source.OrganizationID = "org-other" },
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			e := newAutoEnv(t, fmt.Sprintf("facts-%d", seq.Add(1)))
			e.facts.tamper = tamper
			if _, err := e.svc.CreateAutonomousPlan(context.Background(), e.command); err == nil {
				t.Fatal("facts that do not restate the verified context were accepted")
			}
			if committedPlanCount(t, e.s) != 0 {
				t.Fatal("a Plan was committed from tampered facts")
			}
		})
	}
}

func TestAutonomousPlanRejectsForeignTargetAndTenantCommands(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "foreign")
	foreign := e.command
	foreign.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-other"}
	if _, err := e.svc.CreateAutonomousPlan(context.Background(), foreign); err == nil {
		t.Fatal("a command for another tenant was accepted")
	}
	e.facts.tamper = func(f *plan.AutonomousPlanFacts) { f.Target.SnapshotRef = "snapshot-of-another-tenant" }
	if _, err := e.svc.CreateAutonomousPlan(context.Background(), e.command); err == nil {
		t.Fatal("a Target that is not owned by the tenant was accepted")
	}
	if committedPlanCount(t, e.s) != 0 {
		t.Fatal("a Plan with a foreign target was committed")
	}
}
