// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/target"
)

var (
	scaleOp     = OperationRef{ID: "kubernetes.deployment.scale", Version: 1}
	scaleAction = ActionRef{ID: "kubernetes.deployment.scale", Version: 1}
)

func scaleResolved() target.ResolvedTarget {
	return target.ResolvedTarget{
		Identity: target.TargetIdentity{ClusterID: "c1", Group: "apps", Version: "v1", Kind: "Deployment",
			Resource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"},
		ResourceVersion: "17",
	}
}

func scalePayload(t *testing.T, cat *actioncatalog.Catalog, raw string) (OperationPayload, ActionInput) {
	t.Helper()
	payload, _, err := CatalogAdapter{Catalog: cat}.NormalizeOperation(context.Background(), scaleOp,
		[]ActionInput{{Action: scaleAction, CanonicalInputs: json.RawMessage(raw)}})
	if err != nil {
		t.Fatalf("normalize scale operation: %v", err)
	}
	return payload, payload.Actions[0]
}

func approvals() ApprovalRequirements {
	return ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true}
}

func TestPhase5EligibilityIsExactAllowlistNotExecutionClass(t *testing.T) {
	cat, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	facts, err := CatalogAdapter{Catalog: cat}.ActionFacts(scaleOp, scaleAction)
	if err != nil {
		t.Fatal(err)
	}
	if !Phase5AssistedWriteEligible(scaleOp, scaleAction, facts) || !ActionClassAllowedInPlan(scaleOp, scaleAction, facts) {
		t.Fatal("kubernetes.deployment.scale@1 must be Phase 5 eligible")
	}
	// Same trusted facts under any other Action/Operation identity are not eligible: ExecutionMutating alone is not enough.
	other := ActionRef{ID: "kubernetes.deployment.restart", Version: 1}
	if Phase5AssistedWriteEligible(scaleOp, other, facts) || ActionClassAllowedInPlan(scaleOp, other, facts) {
		t.Fatal("arbitrary mutating Action admitted by class alone")
	}
	if Phase5AssistedWriteEligible(scaleOp, ActionRef{ID: scaleAction.ID, Version: 2}, facts) {
		t.Fatal("unlisted Action version admitted")
	}
	mut := facts
	mut.RequiredLocalPermissions = []string{"operate", "cluster.scale"}
	if Phase5AssistedWriteEligible(scaleOp, scaleAction, mut) {
		t.Fatal("a new Kubron permission must not be silently accepted")
	}
	mut = facts
	mut.Approvals = nil
	if Phase5AssistedWriteEligible(scaleOp, scaleAction, mut) {
		t.Fatal("approval-free mutating Action admitted")
	}
	mut = facts
	mut.Execution = actioncatalog.ExecutionClass("autonomous")
	if ActionClassAllowedInPlan(scaleOp, scaleAction, mut) {
		t.Fatal("unknown execution class admitted")
	}
}

func TestScaleInputsDoNotCarryTargetIdentity(t *testing.T) {
	cat, _ := actioncatalog.NewBuiltinCatalog()
	payload, in := scalePayload(t, cat, `{"expectedReplicas":2,"replicas":4}`)
	if err := ValidateCommitAction(cat, payload, in, scaleResolved(), approvals()); err != nil {
		t.Fatalf("valid Scale Plan rejected: %v", err)
	}
	// Client-supplied target identity inside the inputs is rejected by the strict schema.
	if _, _, err := (CatalogAdapter{Catalog: cat}).NormalizeOperation(context.Background(), scaleOp, []ActionInput{{
		Action: scaleAction, CanonicalInputs: json.RawMessage(`{"expectedReplicas":2,"replicas":4,"name":"other"}`)}}); err == nil {
		t.Fatal("Scale inputs with a target name were accepted")
	}
}

func TestCommitActionRejectsInvalidScaleFacts(t *testing.T) {
	cat, _ := actioncatalog.NewBuiltinCatalog()
	payload, in := scalePayload(t, cat, `{"expectedReplicas":2,"replicas":4}`)

	cases := []struct {
		name     string
		mutate   func(*OperationPayload, *ActionInput, *target.ResolvedTarget, *ApprovalRequirements)
		wantErrs []error
	}{
		{"missing UID", func(_ *OperationPayload, _ *ActionInput, r *target.ResolvedTarget, _ *ApprovalRequirements) {
			r.Identity.UID = ""
		}, []error{ErrConflict}},
		{"missing resourceVersion", func(_ *OperationPayload, _ *ActionInput, r *target.ResolvedTarget, _ *ApprovalRequirements) {
			r.ResourceVersion = ""
		}, []error{ErrConflict}},
		{"wrong kind", func(_ *OperationPayload, _ *ActionInput, r *target.ResolvedTarget, _ *ApprovalRequirements) {
			r.Identity.Kind, r.Identity.Resource = "StatefulSet", "statefulsets"
		}, []error{ErrForbidden}},
		{"digest mismatch", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.InputDigest = Digest([]byte("forged"))
		}, []error{ErrConflict}},
		{"canonical bytes mismatch", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.CanonicalInputs = json.RawMessage(`{"replicas":4,"expectedReplicas":2}`)
		}, []error{ErrConflict}},
		{"delta over limit", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.CanonicalInputs = json.RawMessage(`{"expectedReplicas":1,"replicas":9}`)
		}, []error{ErrInvalid}},
		{"missing required field", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.CanonicalInputs = json.RawMessage(`{"replicas":4}`)
		}, []error{ErrInvalid}},
		{"trailing data", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.CanonicalInputs = json.RawMessage(`{"expectedReplicas":2,"replicas":4} {}`)
		}, []error{ErrInvalid}},
		{"weakened quorum", func(_ *OperationPayload, _ *ActionInput, _ *target.ResolvedTarget, ap *ApprovalRequirements) {
			ap.Quorum = 0
		}, []error{ErrConflict}},
		{"approver may equal initiator", func(_ *OperationPayload, _ *ActionInput, _ *target.ResolvedTarget, ap *ApprovalRequirements) {
			ap.RequireApproverDistinctFromInitiator = false
		}, []error{ErrConflict}},
		{"mutating action batched with another", func(p *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			p.Actions = append(append([]ActionInput(nil), p.Actions...), *a)
		}, []error{ErrForbidden}},
		{"wrong schema version", func(_ *OperationPayload, a *ActionInput, _ *target.ResolvedTarget, _ *ApprovalRequirements) {
			a.SchemaVersion = 99
		}, []error{ErrConflict}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, a, r, ap := payload, in, scaleResolved(), approvals()
			p.Actions = append([]ActionInput(nil), payload.Actions...)
			tc.mutate(&p, &a, &r, &ap)
			err := ValidateCommitAction(cat, p, a, r, ap)
			if err == nil {
				t.Fatal("expected rejection")
			}
			for _, want := range tc.wantErrs {
				if errors.Is(err, want) {
					return
				}
			}
			t.Fatalf("got %v, want one of %v", err, tc.wantErrs)
		})
	}
}

func TestNormalizeOperationEnforcesCrossFieldDelta(t *testing.T) {
	cat, _ := actioncatalog.NewBuiltinCatalog()
	_, _, err := CatalogAdapter{Catalog: cat}.NormalizeOperation(context.Background(), scaleOp,
		[]ActionInput{{Action: scaleAction, CanonicalInputs: json.RawMessage(`{"expectedReplicas":1,"replicas":5}`)}})
	if err == nil {
		t.Fatal("Plan normalization accepted a replica delta above the Catalog bound")
	}
	if _, _, err := (CatalogAdapter{Catalog: cat}).NormalizeOperation(context.Background(), scaleOp,
		[]ActionInput{{Action: scaleAction, CanonicalInputs: json.RawMessage(`{"expectedReplicas":1,"replicas":4}`)}}); err != nil {
		t.Fatalf("delta at the bound must pass: %v", err)
	}
}

// A mutating Action that is non-destructive and carries Scale-identical trusted facts is still
// refused unless its exact Operation/Action version is allowlisted: destructive=false is not eligibility.
func TestCommitActionRejectsEveryNonExactMutatingAction(t *testing.T) {
	cat := parityCatalog(t)
	scaleRaw := `{"expectedReplicas":2,"replicas":4}`
	exactPayload, exactIn := scalePayload(t, cat, scaleRaw)
	if err := ValidateCommitAction(cat, exactPayload, exactIn, scaleResolved(), approvals()); err != nil {
		t.Fatalf("exact Scale must pass eligibility: %v", err)
	}
	restart := OperationRef{ID: "kubernetes.deployment.restart", Version: 1}
	restartAction := ActionRef{ID: "kubernetes.deployment.restart", Version: 1}
	facts, err := CatalogAdapter{Catalog: cat}.ActionFacts(restart, restartAction)
	if err != nil || facts.Execution != actioncatalog.ExecutionMutating || facts.Risk.Destructive {
		t.Fatalf("fixture must be a non-destructive mutating Action: %+v err=%v", facts, err)
	}
	cases := map[string]func() (OperationPayload, ActionInput){
		"other mutating Action": func() (OperationPayload, ActionInput) {
			op, _, err := CatalogAdapter{Catalog: cat}.NormalizeOperation(context.Background(), restart,
				[]ActionInput{{Action: restartAction, CanonicalInputs: json.RawMessage(scaleRaw)}})
			if err != nil {
				t.Fatal(err)
			}
			return op, op.Actions[0]
		},
		"Scale action id, wrong action version": func() (OperationPayload, ActionInput) {
			p := exactPayload
			p.Actions = append([]ActionInput(nil), exactPayload.Actions...)
			p.Actions[0].Action.Version = 2
			return p, p.Actions[0]
		},
		"Scale action, wrong operation version": func() (OperationPayload, ActionInput) {
			p := exactPayload
			p.Operation.Version = 2
			return p, exactIn
		},
		"Scale action under a different operation": func() (OperationPayload, ActionInput) {
			p := exactPayload
			p.Operation = restart
			return p, exactIn
		},
		"unknown Action": func() (OperationPayload, ActionInput) {
			p := exactPayload
			p.Actions = append([]ActionInput(nil), exactPayload.Actions...)
			p.Actions[0].Action = ActionRef{ID: "kubernetes.node.drain", Version: 1}
			return p, p.Actions[0]
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			p, in := build()
			if err := ValidateCommitAction(cat, p, in, scaleResolved(), approvals()); err == nil {
				t.Fatal("non-exact mutating Action was admitted")
			}
		})
	}
}
