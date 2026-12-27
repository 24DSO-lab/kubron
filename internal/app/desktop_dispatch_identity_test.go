// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

type desktopDispatchStepReaderFunc func(context.Context, runDomain.OwnerScope, runDomain.StepID) (runDomain.Step, error)

func (f desktopDispatchStepReaderFunc) GetStep(ctx context.Context, owner runDomain.OwnerScope, id runDomain.StepID) (runDomain.Step, error) {
	return f(ctx, owner, id)
}

func TestDesktopDispatchIdentityUsesExactCommittedStepBinding(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	digest := runDomain.Digest("sha256:" + strings.Repeat("0", 64))
	step, err := runDomain.RestoreStep(runDomain.StepSnapshot{
		ID: "step-1", Owner: owner, RunID: "run-1", ActionID: "scale", ActionVersion: 1,
		InputDigest: digest, ClusterID: "cluster-1", IdentityBindingRef: "binding-1",
		IdentityBindingDigest: digest, State: runDomain.StepPending, Version: 1,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("restore committed Step fixture: %v", err)
	}
	reader := desktopDispatchStepReaderFunc(func(_ context.Context, gotOwner runDomain.OwnerScope, id runDomain.StepID) (runDomain.Step, error) {
		if !gotOwner.Equal(owner) || id != "step-1" {
			t.Fatalf("unexpected Step lookup: owner=%+v id=%q", gotOwner, id)
		}
		return step, nil
	})
	binding := plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "principal-1", PrincipalRevision: 1,
		CredentialBindingRef: "binding-1", CredentialBindingRevision: 1, ClusterID: "cluster-1",
	}
	p := plan.Plan{Owner: owner, Payload: plan.Payload{Identities: []plan.IdentityBinding{binding}}}
	cmd := runDomain.DispatchBoundaryCommand{
		Owner: owner, RunID: "run-1", StepID: "step-1",
		Facts: autonomy.DispatchFacts{ActionID: "scale", ActionVersion: 1, Cluster: "cluster-1"},
	}

	got, err := desktopDispatchIdentityForStep(context.Background(), reader, p, cmd)
	if err != nil || got != binding {
		t.Fatalf("exact Step binding rejected: got=%+v err=%v", got, err)
	}

	// A different valid identity for the same cluster must not be substituted merely
	// because it is the only identity that happens to resolve from the Plan.
	p.Payload.Identities[0].CredentialBindingRef = "binding-2"
	if _, err := desktopDispatchIdentityForStep(context.Background(), reader, p, cmd); err == nil {
		t.Fatal("dispatch accepted a Plan identity different from the committed Step binding")
	}
}

func TestDesktopDispatchIdentityRejectsMismatchedStepProvenance(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	digest := runDomain.Digest("sha256:" + strings.Repeat("0", 64))
	step, err := runDomain.RestoreStep(runDomain.StepSnapshot{
		ID: "step-1", Owner: owner, RunID: "another-run", ActionID: "scale", ActionVersion: 1,
		InputDigest: digest, ClusterID: "cluster-1", IdentityBindingRef: "binding-1",
		IdentityBindingDigest: digest, State: runDomain.StepPending, Version: 1,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("restore committed Step fixture: %v", err)
	}
	reader := desktopDispatchStepReaderFunc(func(context.Context, runDomain.OwnerScope, runDomain.StepID) (runDomain.Step, error) {
		return step, nil
	})
	binding := plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "principal-1", PrincipalRevision: 1,
		CredentialBindingRef: "binding-1", CredentialBindingRevision: 1, ClusterID: "cluster-1",
	}
	p := plan.Plan{Owner: owner, Payload: plan.Payload{Identities: []plan.IdentityBinding{binding}}}
	cmd := runDomain.DispatchBoundaryCommand{
		Owner: owner, RunID: "run-1", StepID: "step-1",
		Facts: autonomy.DispatchFacts{ActionID: "scale", ActionVersion: 1, Cluster: "cluster-1"},
	}
	if _, err := desktopDispatchIdentityForStep(context.Background(), reader, p, cmd); err == nil {
		t.Fatal("dispatch accepted a Step from another Run")
	}
}
