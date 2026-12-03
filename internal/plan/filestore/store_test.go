// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"runtime"
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type testRevisionValidator struct{}

func (testRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
}

func TestOpenRecoversBeforeExposingRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory durability is intentionally unsupported on Windows")
	}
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
	if runtime.GOOS == "windows" {
		t.Skip("directory durability is intentionally unsupported on Windows")
	}
	now := time.Now().UTC().Truncate(time.Second)
	validator := &mutableRevisionValidator{}
	coord := revisioncoord.New()
	s, err := Open(t.TempDir(), coord, validator, Options{Clock: func() time.Time { return now }})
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
	approved, err := s.AppendApproval(context.Background(), p.Owner, "approval-key", plan.Digest([]byte("approval-request")), approval)
	if err != nil || approved.Event.ID != approval.ID {
		t.Fatalf("append approval: %+v, %v", approved, err)
	}
	events, err := s.ListApprovals(context.Background(), p.Owner, p.ID)
	if err != nil || len(events) != 1 || events[0].ID != approval.ID {
		t.Fatalf("approval stream: %+v, %v", events, err)
	}
	revoke := plan.ApprovalEvent{ID: "revoke-1", AuditEventID: "audit-revoke-1", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: plan.ActorRef{Kind: "user", ID: "owner"}, Decision: plan.DecisionRevoke, RevokesEventID: approval.ID, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now.Add(time.Second)}
	if _, err := s.AppendApproval(context.Background(), p.Owner, "revoke-key", plan.Digest([]byte("revoke-request")), revoke); err != nil {
		t.Fatalf("valid revoke: %v", err)
	}
	revoke.ID, revoke.AuditEventID = "revoke-2", "audit-revoke-2"
	if _, err := s.AppendApproval(context.Background(), p.Owner, "revoke-key-2", plan.Digest([]byte("revoke-request-2")), revoke); !errors.Is(err, plan.ErrApproval) {
		t.Fatalf("double revoke: %v", err)
	}
}
