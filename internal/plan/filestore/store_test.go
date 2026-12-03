// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"testing"
)

type testRevisionValidator struct{}

func (testRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
}

func TestOpenRecoversBeforeExposingRepository(t *testing.T) {
	root := t.TempDir()
	coord := revisioncoord.New()
	s, err := Open(root, coord, testRevisionValidator{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	if _, err := s.GetPlan(context.Background(), owner, "missing"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("GetPlan: %v", err)
	}
	events, err := s.ListApprovals(context.Background(), owner, "missing")
	if err != nil || len(events) != 0 {
		t.Fatalf("ListApprovals = %v, %v", events, err)
	}
	if _, err := Open(root, coord, testRevisionValidator{}, Options{}); err != nil {
		t.Fatalf("reopen: %v", err)
	}
}

func TestOpenRequiresRevisionFenceAndValidator(t *testing.T) {
	if _, err := Open(t.TempDir(), nil, testRevisionValidator{}, Options{}); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("nil coordinator: %v", err)
	}
	if _, err := Open(t.TempDir(), revisioncoord.New(), nil, Options{}); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("nil validator: %v", err)
	}
}

type mutableRevisionValidator struct{ err error }

func (v *mutableRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return v.err
}

func validCommittedPlan(t *testing.T, now time.Time) plan.Plan {
	t.Helper()
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"value": {Version: 1, Type: actioncatalog.TypeString},
	}, Required: []string{"value"}}
	values, inputDigest, err := actioncatalog.NormalizeAndDigest(schema, map[string]any{"value": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation:               plan.OperationPayload{Operation: plan.OperationRef{ID: "op.test", Version: 1}, Actions: []plan.ActionInput{{Action: plan.ActionRef{ID: "act.test", Version: 1}, SchemaVersion: 1, CanonicalInputs: input, InputDigest: inputDigest}}},
		CatalogVersion:          plan.Digest([]byte("catalog")),
		Target:                  plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities:              []plan.IdentityBinding{{PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "binding-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:              plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "owner"}, TriggerKind: "manual", CreatedAt: now.Add(-time.Minute)},
		Revisions:               plan.RevisionVector{FenceDomain: "org", FenceRevision: 1, Items: []plan.Revision{{Domain: "identity", Ref: "principal-1", Value: 1}}},
		Policy:                  plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals:               plan.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Expiry:                  plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour), ApprovalExpiresAt: now.Add(30 * time.Minute)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	return plan.Plan{ID: "plan-1", Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-plan-1"}
}

func TestCommitPlanAndApprovalPersistenceAreAtomicAndIdempotent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	validator := &mutableRevisionValidator{}
	root := t.TempDir()
	coord := revisioncoord.New()
	s, err := Open(root, coord, validator, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	p := validCommittedPlan(t, now)
	req := plan.CommitRequest{Owner: p.Owner, IdempotencyKey: "commit-key", RequestDigest: plan.Digest([]byte("commit-request")), ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID}
	receipt, err := s.CommitPlan(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Plan.ID != p.ID || receipt.Replayed {
		t.Fatalf("unexpected first receipt: %+v", receipt)
	}
	validator.err = errors.New("revision source unavailable")
	replay, err := s.CommitPlan(context.Background(), req)
	if err != nil || !replay.Replayed || replay.Plan.ID != p.ID {
		t.Fatalf("idempotent replay = %+v, %v", replay, err)
	}
	conflict := req
	conflict.RequestDigest = plan.Digest([]byte("different-request"))
	if _, err := s.CommitPlan(context.Background(), conflict); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("same key/different digest: %v", err)
	}
	validator.err = nil

	approval := plan.ApprovalEvent{ID: "approval-1", AuditEventID: "audit-approval-1", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: plan.ActorRef{Kind: "user", ID: "reviewer"}, Decision: plan.DecisionApprove, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now, ExpiresAt: now.Add(20 * time.Minute)}
	approvalDigest := plan.Digest([]byte("approval-request"))
	approved, err := s.AppendApproval(context.Background(), p.Owner, "approval-key", approvalDigest, approval)
	if err != nil || approved.Event.ID != approval.ID {
		t.Fatalf("append approval: %+v, %v", approved, err)
	}
	replayedApproval, err := s.AppendApproval(context.Background(), p.Owner, "approval-key", approvalDigest, approval)
	if err != nil || replayedApproval.Event.ID != approval.ID {
		t.Fatalf("approval idempotent replay: %+v, %v", replayedApproval, err)
	}
	if _, err := s.AppendApproval(context.Background(), p.Owner, "approval-key", plan.Digest([]byte("different-approval")), approval); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("approval key/different digest: %v", err)
	}
	if _, err := s.AppendApproval(context.Background(), p.Owner, "invalid-digest-key", "not-a-digest", approval); !errors.Is(err, plan.ErrInvalid) {
		t.Fatalf("invalid approval digest: %v", err)
	}

	makeRevoke := func(id string, at time.Time) plan.ApprovalEvent {
		return plan.ApprovalEvent{ID: id, AuditEventID: "audit-" + id, PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
			Approver: plan.ActorRef{Kind: "user", ID: "owner"}, Decision: plan.DecisionRevoke, RevokesEventID: approval.ID, Scope: []string{},
			TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
			Risk: p.Payload.Policy.Risk, OccurredAt: at}
	}
	type revokeResult struct { id string; err error }
	start := make(chan struct{})
	results := make(chan revokeResult, 2)
	var wg sync.WaitGroup
	for i, event := range []plan.ApprovalEvent{
		makeRevoke("revoke-1", now.Add(time.Second)),
		makeRevoke("revoke-2", now.Add(2*time.Second)),
	} {
		key := "revoke-key-" + string(rune('1'+i))
		digest := plan.Digest([]byte(key))
		wg.Add(1)
		go func(event plan.ApprovalEvent, key, digest string) {
			defer wg.Done()
			<-start
			_, err := s.AppendApproval(context.Background(), p.Owner, key, digest, event)
			results <- revokeResult{id: event.ID, err: err}
		}(event, key, digest)
	}
	close(start)
	wg.Wait()
	close(results)
	succeeded, rejected := 0, 0
	for result := range results {
		switch {
		case result.err == nil:
			succeeded++
		case errors.Is(result.err, plan.ErrApproval):
			rejected++
		default:
			t.Fatalf("concurrent revoke %s: %v", result.id, result.err)
		}
	}
	if succeeded != 1 || rejected != 1 {
		t.Fatalf("concurrent revokes: succeeded=%d rejected=%d", succeeded, rejected)
	}
	events, err := s.ListApprovals(context.Background(), p.Owner, p.ID)
	if err != nil || len(events) != 2 || events[0].ID != approval.ID {
		t.Fatalf("append order: %+v, %v", events, err)
	}

	// Reopening with a fresh coordinator simulates a new process. Both durable
	// idempotency indexes must still resolve to their original records.
	reopened, err := Open(root, revisioncoord.New(), validator, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen plan store: %v", err)
	}
	commitAfterRestart, err := reopened.GetCommitByIdempotency(context.Background(), p.Owner, "commit-key")
	if err != nil || commitAfterRestart.Plan.ID != p.ID || commitAfterRestart.AuditEventID != p.AuditEventID {
		t.Fatalf("commit idempotency after restart: %+v, %v", commitAfterRestart, err)
	}
	approvalAfterRestart, err := reopened.GetApprovalByIdempotency(context.Background(), p.Owner, "approval-key")
	if err != nil || approvalAfterRestart.Event.ID != approval.ID || approvalAfterRestart.RequestDigest != approvalDigest {
		t.Fatalf("approval idempotency after restart: %+v, %v", approvalAfterRestart, err)
	}
	events, err = reopened.ListApprovals(context.Background(), p.Owner, p.ID)
	if err != nil || len(events) != 2 || events[0].ID != approval.ID {
		t.Fatalf("approval stream after restart: %+v, %v", events, err)
	}
}
