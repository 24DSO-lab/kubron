// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestRequiredDeploymentScalePermissionsAreExact(t *testing.T) {
	got := RequiredDeploymentScalePermissions("production")
	want := []KubernetesPermission{
		{Group: "apps", Resource: "deployments", Verb: "get", Namespace: "production"},
		{Group: "apps", Resource: "deployments/scale", Verb: "get", Namespace: "production"},
		{Group: "apps", Resource: "deployments/scale", Verb: "update", Namespace: "production"},
		{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "get", Namespace: "production"},
		{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "list", Namespace: "production"},
	}
	if len(got) != len(want) {
		t.Fatalf("permission count=%d", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("permission[%d]=%+v want %+v", i, got[i], want[i])
		}
	}
	if RequiredDeploymentScalePermissions("") != nil {
		t.Fatal("empty namespace must not produce an unscoped review")
	}
}

func TestPlanBoundRBACReviewFailsClosed(t *testing.T) {
	req := PlanBoundKubernetesRBACRequest{
		Owner:  plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"},
		PlanID: "plan", PlanDigest: "sha256:0123456789012345678901234567890123456789012345678901234567890123",
		Action: plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: 1},
		Target: plan.TargetBinding{SnapshotRef: "snapshot", SnapshotDigest: "sha256:0123456789012345678901234567890123456789012345678901234567890123"},
		Identity: plan.IdentityBinding{PrincipalRef: "principal", PrincipalRevision: 1, CredentialBindingRef: "binding",
			CredentialBindingRevision: 2, CredentialVersion: 3, ClusterID: "cluster"},
	}
	review := PlanBoundKubernetesRBACReview{
		Owner: req.Owner, PlanID: req.PlanID, PlanDigest: req.PlanDigest, Action: req.Action,
		ClusterID: "cluster", PrincipalRef: "principal", PrincipalRevision: 1, CredentialBindingRef: "binding", CredentialBindingRevision: 2, CredentialVersion: 3,
		TargetSnapshotRef: "snapshot", TargetSnapshotDigest: req.Target.SnapshotDigest, TargetCount: 1,
		Target: KubernetesTargetIdentity{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api", UID: "uid-1"},
		Checks: func() []KubernetesPermissionCheck {
			out := []KubernetesPermissionCheck{}
			for _, p := range RequiredDeploymentScalePermissions("production") {
				out = append(out, KubernetesPermissionCheck{Permission: p, Allowed: true})
			}
			return out
		}(), AllAllowed: true,
	}
	if err := ValidatePlanBoundKubernetesRBACReview(req, review); err != nil {
		t.Fatalf("valid exact review rejected: %v", err)
	}
	for name, mutate := range map[string]func(*PlanBoundKubernetesRBACReview){
		"denied":  func(r *PlanBoundKubernetesRBACReview) { r.Checks[2].Allowed = false },
		"missing": func(r *PlanBoundKubernetesRBACReview) { r.Checks = r.Checks[:4] },
		"extra": func(r *PlanBoundKubernetesRBACReview) {
			r.Checks = append(r.Checks, KubernetesPermissionCheck{Permission: KubernetesPermission{Group: "*", Resource: "*", Verb: "*", Namespace: "production"}, Allowed: true})
		},
		"wrong namespace":   func(r *PlanBoundKubernetesRBACReview) { r.Checks[0].Permission.Namespace = "default" },
		"wrong subresource": func(r *PlanBoundKubernetesRBACReview) { r.Checks[2].Permission.Resource = "deployments" },
		"wrong identity":    func(r *PlanBoundKubernetesRBACReview) { r.CredentialBindingRef = "other" },
		"wrong Plan digest": func(r *PlanBoundKubernetesRBACReview) {
			r.PlanDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		},
		"wrong principal revision": func(r *PlanBoundKubernetesRBACReview) { r.PrincipalRevision++ },
		"wrong credential version": func(r *PlanBoundKubernetesRBACReview) { r.CredentialVersion++ },
		"wrong target":             func(r *PlanBoundKubernetesRBACReview) { r.Target.UID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := review
			bad.Checks = append([]KubernetesPermissionCheck(nil), review.Checks...)
			mutate(&bad)
			if err := ValidatePlanBoundKubernetesRBACReview(req, bad); err == nil {
				t.Fatal("invalid review was accepted")
			}
		})
	}
}

func TestDeploymentScalePreflightFailsClosed(t *testing.T) {
	call := ActionCall{
		Action:          plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: 1},
		CanonicalInputs: []byte(`{"expectedReplicas":2,"replicas":3}`),
		Target:          plan.TargetBinding{SnapshotRef: "snapshot", SnapshotDigest: "sha256:0123456789012345678901234567890123456789012345678901234567890123"},
		Identity:        plan.IdentityBinding{PrincipalRef: "principal", PrincipalRevision: 1, CredentialBindingRef: "binding", CredentialBindingRevision: 2, CredentialVersion: 3, ClusterID: "cluster"},
	}
	valid := DeploymentScalePreflight{Action: call.Action, ClusterID: "cluster", TargetSnapshotRef: "snapshot",
		TargetSnapshotDigest: call.Target.SnapshotDigest, TargetCount: 1,
		Target:         KubernetesTargetIdentity{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "production", Name: "api", UID: "uid"},
		ObservedTarget: KubernetesTargetIdentity{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "production", Name: "api", UID: "uid"},
		Replicas:       2, ResourceVersion: "42", HPAListComplete: true, ObservedAt: time.Now()}
	if err := ValidateDeploymentScalePreflight(call, valid, time.Now()); err != nil {
		t.Fatalf("valid preflight rejected: %v", err)
	}
	cases := map[string]func(*DeploymentScalePreflight){
		"stale":               func(v *DeploymentScalePreflight) { v.ObservedAt = time.Now().Add(-time.Minute) },
		"missing UID":         func(v *DeploymentScalePreflight) { v.ObservedTarget.UID = "" },
		"delete/recreate":     func(v *DeploymentScalePreflight) { v.ObservedTarget.UID = "new-uid" },
		"deleting":            func(v *DeploymentScalePreflight) { v.Deleting = true },
		"missing RV":          func(v *DeploymentScalePreflight) { v.ResourceVersion = "" },
		"HPA list incomplete": func(v *DeploymentScalePreflight) { v.HPAListComplete = false },
		"matching HPA":        func(v *DeploymentScalePreflight) { v.MatchingHPA = true },
		"replicas changed":    func(v *DeploymentScalePreflight) { v.Replicas = 4 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			bad := valid
			mutate(&bad)
			if err := ValidateDeploymentScalePreflight(call, bad, time.Now()); err == nil {
				t.Fatal("invalid preflight was accepted")
			}
		})
	}
}
