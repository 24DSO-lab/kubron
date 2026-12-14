// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// Every one of the five ADR-0043 permissions is individually mandatory: denying or dropping any
// single one must block dispatch.
func TestPlanBoundRBACReviewRequiresEachOfFivePermissions(t *testing.T) {
	const digest = "sha256:0123456789012345678901234567890123456789012345678901234567890123"
	req := PlanBoundKubernetesRBACRequest{
		Owner:  plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"},
		PlanID: "plan", PlanDigest: digest,
		Action: plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: 1},
		Target: plan.TargetBinding{SnapshotRef: "snapshot", SnapshotDigest: digest},
		Identity: plan.IdentityBinding{PrincipalRef: "principal", PrincipalRevision: 1, CredentialBindingRef: "binding",
			CredentialBindingRevision: 2, CredentialVersion: 3, ClusterID: "cluster"},
	}
	build := func() PlanBoundKubernetesRBACReview {
		review := PlanBoundKubernetesRBACReview{
			Owner: req.Owner, PlanID: req.PlanID, PlanDigest: digest, Action: req.Action, ClusterID: "cluster",
			PrincipalRef: "principal", PrincipalRevision: 1, CredentialBindingRef: "binding",
			CredentialBindingRevision: 2, CredentialVersion: 3,
			TargetSnapshotRef: "snapshot", TargetSnapshotDigest: digest, TargetCount: 1,
			Target: KubernetesTargetIdentity{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
				Namespace: "production", Name: "api", UID: "uid-1"},
			AllAllowed: true,
		}
		for _, p := range RequiredDeploymentScalePermissions("production") {
			review.Checks = append(review.Checks, KubernetesPermissionCheck{Permission: p, Allowed: true})
		}
		return review
	}
	if got := len(build().Checks); got != 5 {
		t.Fatalf("ADR-0043 requires exactly five permissions, got %d", got)
	}
	if err := ValidatePlanBoundKubernetesRBACReview(req, build()); err != nil {
		t.Fatalf("complete review rejected: %v", err)
	}
	for i := 0; i < 5; i++ {
		denied := build()
		denied.Checks[i].Allowed = false
		if err := ValidatePlanBoundKubernetesRBACReview(req, denied); err == nil {
			t.Fatalf("review with permission #%d denied was accepted", i)
		}
		missing := build()
		missing.Checks = append(missing.Checks[:i], missing.Checks[i+1:]...)
		if err := ValidatePlanBoundKubernetesRBACReview(req, missing); err == nil {
			t.Fatalf("review without permission #%d was accepted", i)
		}
	}
}
