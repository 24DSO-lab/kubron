// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/identity"
)

type processingEvaluatorFunc func(context.Context, GrantRequest) (GrantDecision, error)

func (f processingEvaluatorFunc) EvaluateKubronGrant(ctx context.Context, req GrantRequest) (GrantDecision, error) {
	return f(ctx, req)
}

func TestEvaluatePhase6ProcessingGrantUsesOnlyTheReservedPermission(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-a", OrgID: "org-a"}
	target := TargetRef{ClusterID: "cluster-a"}
	called := false
	evaluator := processingEvaluatorFunc(func(_ context.Context, req GrantRequest) (GrantDecision, error) {
		called = true
		if req.Principal != principal || req.OperationID != ProcessingOperationID ||
			req.ActionID != ProcessingActionID || req.Target != target {
			t.Fatalf("unexpected processing authorization request: %+v", req)
		}
		return GrantDecision{Granted: true, PrincipalRevision: 7}, nil
	})
	decision, err := EvaluatePhase6ProcessingGrant(context.Background(), evaluator, principal, "org-a", target)
	if err != nil || !decision.Granted || decision.PrincipalRevision != 7 || !called {
		t.Fatalf("processing grant decision = %+v, %v, called=%t", decision, err, called)
	}
}

func TestEvaluatePhase6ProcessingGrantRejectsNonOrganizationServicePrincipal(t *testing.T) {
	called := false
	evaluator := processingEvaluatorFunc(func(context.Context, GrantRequest) (GrantDecision, error) {
		called = true
		return GrantDecision{Granted: true}, nil
	})
	cases := []struct {
		name      string
		principal identity.PrincipalRef
		org       string
	}{
		{"team principal", identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-a", OrgID: "org-a", TeamID: "team-a"}, "org-a"},
		{"team-owned service", identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-a", OrgID: "org-a", TeamID: "team-a"}, "org-a"},
		{"foreign organization", identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-a", OrgID: "org-b"}, "org-a"},
		{"user principal", identity.PrincipalRef{Kind: identity.PrincipalUser, ID: "user-a", OrgID: "org-a"}, "org-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			if _, err := EvaluatePhase6ProcessingGrant(context.Background(), evaluator, tc.principal, tc.org, TargetRef{ClusterID: "cluster-a"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("invalid processor principal must fail closed, got %v", err)
			}
			if called {
				t.Fatal("Evaluator must not be called for a non-Organization ServicePrincipal")
			}
		})
	}
}

func TestEvaluatePhase6ProcessingGrantFailsClosedOnDenyAndUnavailable(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-a", OrgID: "org-a"}
	target := TargetRef{ClusterID: "cluster-a"}
	for _, tc := range []struct {
		name string
		fn   processingEvaluatorFunc
		want error
	}{
		{"denied", func(context.Context, GrantRequest) (GrantDecision, error) {
			return GrantDecision{Granted: false}, nil
		}, ErrForbidden},
		{"unavailable", func(context.Context, GrantRequest) (GrantDecision, error) {
			return GrantDecision{}, ErrUnavailable
		}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EvaluatePhase6ProcessingGrant(context.Background(), tc.fn, principal, "org-a", target); !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
		})
	}
}
