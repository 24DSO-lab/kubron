// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

type dispatchTrustResolverFunc func(context.Context, engine.Claim, engine.Step, engine.Attempt) (engine.DispatchTrust, error)

func (f dispatchTrustResolverFunc) ResolveDispatchTrust(ctx context.Context, claim engine.Claim, step engine.Step, attempt engine.Attempt) (engine.DispatchTrust, error) {
	return f(ctx, claim, step, attempt)
}

func TestSingleDispatchProfileRequiresOneExactProfile(t *testing.T) {
	tests := []struct {
		name    string
		policy  plan.PolicyDecision
		wantID  string
		wantRev uint64
		wantErr bool
	}{
		{
			name: "version one",
			policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion,
				Profiles: []plan.PolicyFactRef{{Ref: "profile-a", Revision: 7}}},
			wantID: "profile-a", wantRev: 7,
		},
		{
			name:    "legacy",
			policy:  plan.PolicyDecision{ProfileRef: "profile-legacy", ProfileRevision: 3},
			wantID:  "profile-legacy",
			wantRev: 3,
		},
		{name: "missing", policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion}, wantErr: true},
		{
			name: "zero revision",
			policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion,
				Profiles: []plan.PolicyFactRef{{Ref: "profile-a", Revision: 0}}},
			wantErr: true,
		},
		{
			name: "empty profile reference",
			policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion,
				Profiles: []plan.PolicyFactRef{{Revision: 1}}},
			wantErr: true,
		},
		{
			name:    "legacy empty profile reference",
			policy:  plan.PolicyDecision{ProfileRevision: 3},
			wantErr: true,
		},
		{
			name:    "legacy zero revision",
			policy:  plan.PolicyDecision{ProfileRef: "profile-legacy"},
			wantErr: true,
		},
		{
			name: "ambiguous",
			policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion,
				Profiles: []plan.PolicyFactRef{{Ref: "profile-a", Revision: 1}, {Ref: "profile-b", Revision: 1}}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, revision, err := singleDispatchProfile(tt.policy)
			if (err != nil) != tt.wantErr || id != tt.wantID || revision != tt.wantRev {
				t.Fatalf("singleDispatchProfile() = (%q, %d, %v)", id, revision, err)
			}
		})
	}
}

func TestWebDispatchTrustResolverRequiresManualTrustDependencies(t *testing.T) {
	resolver := webDispatchTrustResolver{}
	_, err := resolver.ResolveDispatchTrust(context.Background(), engine.Claim{}, engine.Step{}, engine.Attempt{})
	if !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("missing manual trust dependencies returned %v", err)
	}
}

func TestWebDispatchTrustResolverDelegatesAutonomousPlansToLaneD(t *testing.T) {
	want := engine.DispatchTrust{Autonomous: true}
	called := false
	resolver := webDispatchTrustResolver{
		autonomous: dispatchTrustResolverFunc(func(context.Context, engine.Claim, engine.Step, engine.Attempt) (engine.DispatchTrust, error) {
			called = true
			return want, nil
		}),
	}
	claim := engine.Claim{Plan: plan.Plan{Payload: plan.Payload{Autonomous: &plan.AutonomousProvenance{}}}}
	got, err := resolver.ResolveDispatchTrust(context.Background(), claim, engine.Step{}, engine.Attempt{})
	if err != nil || !called || !got.Autonomous {
		t.Fatalf("Autonomous trust delegation = (%+v, %v), called=%v", got, err, called)
	}
}
