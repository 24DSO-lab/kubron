// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/plan"
	planfile "github.com/24DSO-lab/kubron/internal/plan/filestore"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	runfile "github.com/24DSO-lab/kubron/internal/run/filestore"
	"github.com/24DSO-lab/kubron/internal/target"
)

type childLifecycleAccess struct{}

func (childLifecycleAccess) ResolveOwnerAndAuthorizePlan(_ context.Context, _ plan.ActorRef, owner plan.OwnerScope, _ string) (plan.OwnerScope, error) {
	return owner, nil
}
func (childLifecycleAccess) AuthorizeParent(context.Context, plan.ActorRef, run.OwnerScope) error {
	return nil
}
func (childLifecycleAccess) AuthorizeSlotReference(context.Context, plan.ActorRef, Slot) error {
	return nil
}
func (childLifecycleAccess) AuthorizeCreateRun(context.Context, plan.ActorRef, run.OwnerScope, string) error {
	return nil
}
func (childLifecycleAccess) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}
func (childLifecycleAccess) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
}

type childLifecycleParents struct {
	Repository
	parent ParentSnapshot
}

func (r *childLifecycleParents) Get(_ context.Context, owner run.OwnerScope, id ParentID) (ParentSnapshot, error) {
	if owner != r.parent.Owner || id != r.parent.ID {
		return ParentSnapshot{}, ErrInvalid
	}
	return r.parent, nil
}

type childLifecycleValidator struct {
	err   error
	calls int
}

func (v *childLifecycleValidator) ValidateForExecution(context.Context, plan.OwnerScope, plan.Plan) error {
	v.calls++
	return v.err
}

type childLostOutcome struct {
	*audit.FileCriticalRecorder
	fail bool
}

func (a *childLostOutcome) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if a.fail {
		a.fail = false
		return errors.New("injected lost audit outcome")
	}
	return a.FileCriticalRecorder.AppendOutcome(ctx, out)
}

func TestChildPrepareAndRunLifecycle(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "normal"
		if lost {
			name = "lost commit response"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC().Truncate(time.Second)
			clock := func() time.Time { return now }
			evidence, _, owner, payload, facts, ids, grants, targets := childEvidenceFixture(t)
			selector := base64.RawURLEncoding.EncodeToString([]byte("service\x00svc"))
			ids.binding.PrincipalRef = selector
			facts.facts.Identities[0] = ids.binding
			actor := payload.Provenance.Initiator
			facts.facts.Provenance = plan.Provenance{Initiator: actor, TriggerKind: "user", CreatedAt: now}
			facts.facts.Approvals = plan.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true}
			facts.facts.Expiry = plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)}
			catalog, err := actioncatalog.NewBuiltinCatalog()
			if err != nil {
				t.Fatal(err)
			}
			adapter := plan.CatalogAdapter{Catalog: catalog}
			raw, _ := json.Marshal(map[string]any{"expectedReplicas": 2, "replicas": 3})
			op, _, err := adapter.NormalizeOperation(ctx, plan.OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
				[]plan.ActionInput{{Action: plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}, CanonicalInputs: raw}})
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			coord := revisioncoord.New()
			plans, err := planfile.Open(filepath.Join(root, "plans"), coord, childLifecycleAccess{}, planfile.Options{Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
			if err != nil {
				t.Fatal(err)
			}
			defer recorder.Close()
			aud := &childLostOutcome{FileCriticalRecorder: recorder, fail: lost}
			access := childLifecycleAccess{}
			service, err := plan.NewService(plan.ServiceDeps{Drafts: plans, Commits: plans, Catalog: adapter,
				Facts: facts, Access: access, Audit: aud, Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			validator := &childLifecycleValidator{}
			evidence.Commits, evidence.Outcomes, evidence.Validator = plans, recorder, validator
			parentOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org", TeamID: "team-a"}
			slot := Slot{ID: "slot-b", Owner: owner, ClusterID: "cluster-a", Wave: 1, Target: &targets.snapshot.Targets[0].Identity}
			parent, err := NewParent("parent-a", parentOwner, "parent-key", Manifest{Version: 2, Slots: []Slot{slot},
				MaxConcurrency: 1, MaxConcurrentPerTeam: 1, FailurePolicy: StopScheduling,
				BlastRadius: &BlastRadiusLimits{MaxClusters: 1, MaxTeams: 1, MaxTargets: 1, MaxTargetsPerTeam: 1}}, now)
			if err != nil {
				t.Fatal(err)
			}
			parent.Lease, err = ClaimLease(parent.Lease, "worker", now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			parents := &childLifecycleParents{parent: parent}
			preparer := &ChildPlanPreparer{Parents: parents, Authorization: access, Plans: service, Catalog: adapter, Evidence: evidence}
			input := ChildPlanPreparation{ParentOwner: parentOwner, ParentID: parent.ID, SlotID: slot.ID,
				SnapshotRef: payload.Target.SnapshotRef, PrincipalRef: selector, Operation: op}
			first, err := preparer.Prepare(ctx, actor, input)
			if lost {
				if err == nil {
					t.Fatal("expected lost audit response")
				}
				first, err = preparer.Prepare(ctx, actor, input)
			}
			if err != nil {
				t.Fatal(err)
			}
			replay, err := preparer.Prepare(ctx, actor, input)
			if err != nil || replay.ID != first.ID || replay.Digest != first.Digest {
				t.Fatalf("replay: %v", err)
			}
			changed := input
			changed.SnapshotRef = "other-snapshot"
			if _, err := preparer.Prepare(ctx, actor, changed); !errors.Is(err, plan.ErrConflict) {
				t.Fatalf("request conflict: %v", err)
			}
			key, _ := ChildIdempotencyKey(parentOwner, parent.ID, parent.ManifestDigest, slot.ID)
			req := ChildRunRequest{ParentOwner: parentOwner, ParentID: parent.ID, ManifestDigest: parent.ManifestDigest, Slot: slot, IdempotencyKey: key}
			cmd, err := evidence.ResolveChildPlan(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name   string
				change func() func()
			}{
				{"execution validator", func() func() {
					validator.err = plan.ErrConflict
					return func() { validator.err = nil }
				}},
				{"principal revision", func() func() {
					old := ids.binding
					ids.binding.PrincipalRevision++
					return func() { ids.binding = old }
				}},
				{"binding revision", func() func() {
					old := ids.binding
					ids.binding.CredentialBindingRevision++
					return func() { ids.binding = old }
				}},
				{"delegation revision", func() func() {
					old := grants.decision
					grants.decision.DelegationRevision++
					return func() { grants.decision = old }
				}},
				{"grant revision", func() func() {
					old := grants.decision
					grants.decision.GrantRevisions = []uint64{99}
					return func() { grants.decision = old }
				}},
				{"cluster owner", func() func() {
					old := evidence.Owners
					evidence.Owners = &childTestOwners{owner: target.ClusterOwner{OrgID: "org", TeamID: "other-team"}}
					return func() { evidence.Owners = old }
				}},
				{"revision fence", func() func() {
					old := facts.facts.Revisions.FenceRevision
					facts.facts.Revisions.FenceRevision++
					validator.err = plan.ErrConflict
					return func() { facts.facts.Revisions.FenceRevision = old; validator.err = nil }
				}},
				{"delegation", func() func() {
					old := grants.decision
					grants.decision.Granted = false
					return func() { grants.decision = old }
				}},
				{"credentials", func() func() {
					old := ids.binding
					ids.binding.CredentialVersion++
					return func() { ids.binding = old }
				}},
				{"policy", func() func() {
					old := facts.facts.Policy
					facts.facts.Policy.PolicyRevision++
					validator.err = plan.ErrConflict
					return func() { facts.facts.Policy = old; validator.err = nil }
				}},
				{"target", func() func() {
					old := evidence.Targets.(*childTestTargets).snapshot.GroupRevision
					evidence.Targets.(*childTestTargets).snapshot.GroupRevision++
					return func() { evidence.Targets.(*childTestTargets).snapshot.GroupRevision = old }
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					restore := tc.change()
					defer restore()
					if _, err := preparer.Prepare(ctx, actor, input); err == nil {
						t.Fatal("stale replay accepted")
					}
					if err := evidence.ValidateChildPlan(ctx, req, cmd); err == nil {
						t.Fatal("stale child accepted")
					}
				})
			}
			runs, err := runfile.Open(filepath.Join(root, "runs"), coord, runfile.Options{Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			defer runs.Close()
			runService, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: plans, Authorizer: access, Actions: access, Runs: runs, Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runService.CreateRun(ctx, cmd); err == nil {
				t.Fatal("unapproved Plan launched")
			}
			_, err = service.AppendApproval(ctx, plan.ActorRef{Kind: "user", ID: "reviewer"}, owner, "approval-key",
				plan.ApprovalEvent{PlanID: first.ID, PlanDigest: first.Digest, Decision: plan.DecisionApprove,
					TargetDigest: first.Payload.Target.SnapshotDigest, PolicyRef: first.Payload.Policy.PolicyRef,
					PolicyRevision: first.Payload.Policy.PolicyRevision, Risk: first.Payload.Policy.Risk})
			if err != nil {
				t.Fatal(err)
			}
			parents.parent.Lease, err = ClaimLease(parents.parent.Lease, "worker", now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ReserveIntent(&parents.parent, slot.ID, parents.parent.Lease, now); err != nil {
				t.Fatal(err)
			}
			// The Run store checks the parent fence under the shared revision lock.
			parentDocument, err := json.Marshal(struct {
				Version int              `json:"version"`
				Parents []ParentSnapshot `json:"parents"`
			}{1, []ParentSnapshot{parents.parent}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "runs", parentfence.FileName), parentDocument, 0600); err != nil {
				t.Fatal(err)
			}
			req.Lease = parents.parent.Lease
			child := &ChildService{Plans: evidence, Reader: plans, Runs: runService, Parents: parents, Clock: clock}
			id, err := child.CreateChildRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			found, ok, err := child.FindChildRun(ctx, req)
			if err != nil || !ok || found != id {
				t.Fatalf("child replay: %s %v %v", found, ok, err)
			}
		})
	}
}
