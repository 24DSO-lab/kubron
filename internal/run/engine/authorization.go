// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type KubernetesPermission struct {
	Group     string
	Resource  string
	Verb      string
	Namespace string
}

type KubernetesPermissionCheck struct {
	Permission KubernetesPermission
	Allowed    bool
}

type KubernetesTargetIdentity struct {
	Group     string
	Version   string
	Kind      string
	Resource  string
	Namespace string
	Name      string
	UID       string
}

type PlanBoundKubernetesRBACRequest struct {
	Owner      plan.OwnerScope
	PlanID     string
	PlanDigest string
	Action     plan.ActionRef
	Target     plan.TargetBinding
	Identity   plan.IdentityBinding
}

type PlanBoundKubernetesRBACReview struct {
	Owner                     plan.OwnerScope
	PlanID                    string
	PlanDigest                string
	Action                    plan.ActionRef
	ClusterID                 string
	PrincipalRef              string
	PrincipalRevision         uint64
	CredentialBindingRef      string
	CredentialBindingRevision uint64
	CredentialVersion         uint64
	TargetSnapshotRef         string
	TargetSnapshotDigest      string
	Target                    KubernetesTargetIdentity
	TargetCount               int
	Checks                    []KubernetesPermissionCheck
	AllAllowed                bool
}

// PlanBoundKubernetesRBACReviewer MUST resolve the exact target snapshot and exact
// Plan-bound credential, construct a Kubernetes client from that credential, and perform
// SelfSubjectAccessReview (or equivalent) for every required tuple. It MUST NOT use the
// initiator's credential, an interactive connection, default kubeconfig or service account.
// Credential bytes never cross this interface.
type PlanBoundKubernetesRBACReviewer interface {
	ReviewPlanBoundKubernetesRBAC(context.Context, PlanBoundKubernetesRBACRequest) (PlanBoundKubernetesRBACReview, error)
}

func RequiredDeploymentScalePermissions(namespace string) []KubernetesPermission {
	if namespace == "" {
		return nil
	}
	return []KubernetesPermission{
		{Group: "apps", Resource: "deployments", Verb: "get", Namespace: namespace},
		{Group: "apps", Resource: "deployments/scale", Verb: "get", Namespace: namespace},
		{Group: "apps", Resource: "deployments/scale", Verb: "update", Namespace: namespace},
		{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "get", Namespace: namespace},
		{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "list", Namespace: namespace},
	}
}

// ValidatePlanBoundKubernetesRBACReview verifies that the reviewer returned exactly the
// five required permissions for the same technical identity, credential binding and target.
// A missing, extra, duplicate, denied or ambiguous check is a denial.
func ValidatePlanBoundKubernetesRBACReview(req PlanBoundKubernetesRBACRequest, got PlanBoundKubernetesRBACReview) error {
	wantAction := plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion}
	identity := req.Identity
	if req.Owner.Validate() != nil || req.PlanID == "" || req.PlanDigest == "" ||
		req.Action != wantAction || !validPlanDigest(req.PlanDigest) || req.Target.Validate() != nil ||
		identity.Validate() != nil || identity.Kind == plan.IdentityBindingLocalUser || identity.CredentialVersion == 0 ||
		got.Owner != req.Owner || got.PlanID != req.PlanID || got.PlanDigest != req.PlanDigest || got.Action != req.Action ||
		got.ClusterID != identity.ClusterID || got.PrincipalRef != identity.PrincipalRef || got.PrincipalRevision != identity.PrincipalRevision ||
		got.CredentialBindingRef != identity.CredentialBindingRef ||
		got.CredentialBindingRevision != identity.CredentialBindingRevision ||
		got.CredentialVersion != identity.CredentialVersion ||
		got.TargetSnapshotRef != req.Target.SnapshotRef || got.TargetSnapshotDigest != req.Target.SnapshotDigest ||
		got.Target.Group != "apps" || got.Target.Version != "v1" || got.Target.Kind != "Deployment" ||
		got.Target.Resource != "deployments" || got.Target.Namespace == "" || got.Target.Name == "" ||
		got.Target.UID == "" || got.TargetCount != 1 || !got.AllAllowed {
		return ErrBlocked
	}
	required := RequiredDeploymentScalePermissions(got.Target.Namespace)
	if len(required) != len(got.Checks) {
		return ErrBlocked
	}
	seen := make(map[KubernetesPermission]bool, len(got.Checks))
	for _, check := range got.Checks {
		if _, duplicate := seen[check.Permission]; duplicate {
			return ErrBlocked
		}
		seen[check.Permission] = check.Allowed
	}
	for _, permission := range required {
		allowed, ok := seen[permission]
		if !ok || !allowed {
			return ErrBlocked
		}
	}
	return nil
}

var ErrPlanBoundRBACUnavailable = errors.New("run engine: plan-bound Kubernetes RBAC review unavailable")

func validPlanDigest(value string) bool {
	if len(value) != 71 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(value[7:])
	return err == nil
}
