// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"errors"
	"fmt"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

var (
	ErrNoReviewerDependencies = errors.New("plan identity: RBAC reviewer dependencies unavailable")
	ErrSSARFailed             = errors.New("plan identity: Kubernetes SelfSubjectAccessReview failed")
)

type RBACReviewer struct {
	plans    engine.PlanReader
	resolver *Resolver
	clients  scale.PlanBoundK8sClientGetter
}

func NewRBACReviewer(plans engine.PlanReader, resolver *Resolver, clients scale.PlanBoundK8sClientGetter) *RBACReviewer {
	return &RBACReviewer{plans: plans, resolver: resolver, clients: clients}
}

var _ engine.PlanBoundKubernetesRBACReviewer = (*RBACReviewer)(nil)

func (r *RBACReviewer) ReviewPlanBoundKubernetesRBAC(ctx context.Context, req engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error) {
	if r == nil || nilDependency(r.plans) || nilDependency(r.resolver) || nilDependency(r.clients) {
		return engine.PlanBoundKubernetesRBACReview{}, ErrNoReviewerDependencies
	}
	committed, err := r.plans.GetCommittedPlan(ctx, req.Owner, req.PlanID)
	if err != nil {
		return engine.PlanBoundKubernetesRBACReview{}, fmt.Errorf("plan identity: read committed Plan: %w", err)
	}
	if committed.Owner != req.Owner || committed.ID != req.PlanID || committed.Digest != req.PlanDigest {
		return engine.PlanBoundKubernetesRBACReview{}, engine.ErrBlocked
	}
	call := engine.ActionCall{Owner: req.Owner, Action: req.Action, Target: req.Target, Identity: req.Identity}
	execIdentity, snapshot, resolved, err := r.resolver.ResolvePlanCall(ctx, committed, call)
	if err != nil {
		return engine.PlanBoundKubernetesRBACReview{}, fmt.Errorf("plan identity: resolve Plan-bound target and identity: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return engine.PlanBoundKubernetesRBACReview{}, fmt.Errorf("plan identity: invalid target snapshot: %w", err)
	}
	if len(snapshot.Targets) != 1 || resolved.Identity != snapshot.Targets[0].Identity {
		return engine.PlanBoundKubernetesRBACReview{}, ErrInvalidTargetSnapshot
	}

	client, err := r.clients.ClientForPlanIdentity(ctx, execIdentity)
	if err != nil {
		return engine.PlanBoundKubernetesRBACReview{}, fmt.Errorf("plan identity: create Plan-bound RBAC client: %w", err)
	}
	if client == nil || client.AuthorizationV1() == nil {
		return engine.PlanBoundKubernetesRBACReview{}, errors.New("plan identity: Authorization API unavailable")
	}

	targetID := resolved.Identity
	review := engine.PlanBoundKubernetesRBACReview{
		Owner: req.Owner, PlanID: req.PlanID, PlanDigest: req.PlanDigest, Action: req.Action,
		ClusterID: execIdentity.ClusterID, PrincipalRef: execIdentity.PrincipalRef, PrincipalRevision: execIdentity.PrincipalRevision,
		CredentialBindingRef: execIdentity.CredentialBindingRef, CredentialBindingRevision: execIdentity.CredentialBindingRevision,
		CredentialVersion: execIdentity.CredentialVersion, TargetSnapshotRef: req.Target.SnapshotRef,
		TargetSnapshotDigest: req.Target.SnapshotDigest,
		Target: engine.KubernetesTargetIdentity{Group: targetID.Group, Version: targetID.Version, Kind: targetID.Kind,
			Resource: targetID.Resource, Namespace: targetID.Namespace, Name: targetID.Name, UID: targetID.UID},
		TargetCount: len(snapshot.Targets), Checks: make([]engine.KubernetesPermissionCheck, 0, 5),
	}

	checks := []struct {
		permission engine.KubernetesPermission
		attributes authv1.ResourceAttributes
	}{
		{engine.KubernetesPermission{Group: "apps", Resource: "deployments", Verb: "get", Namespace: targetID.Namespace}, authv1.ResourceAttributes{Verb: "get", Group: "apps", Version: "v1", Resource: "deployments", Namespace: targetID.Namespace, Name: targetID.Name}},
		{engine.KubernetesPermission{Group: "apps", Resource: "deployments/scale", Verb: "get", Namespace: targetID.Namespace}, authv1.ResourceAttributes{Verb: "get", Group: "apps", Version: "v1", Resource: "deployments", Subresource: "scale", Namespace: targetID.Namespace, Name: targetID.Name}},
		{engine.KubernetesPermission{Group: "apps", Resource: "deployments/scale", Verb: "update", Namespace: targetID.Namespace}, authv1.ResourceAttributes{Verb: "update", Group: "apps", Version: "v1", Resource: "deployments", Subresource: "scale", Namespace: targetID.Namespace, Name: targetID.Name}},
		{engine.KubernetesPermission{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "get", Namespace: targetID.Namespace}, authv1.ResourceAttributes{Verb: "get", Group: "autoscaling", Version: "v1", Resource: "horizontalpodautoscalers", Namespace: targetID.Namespace}},
		{engine.KubernetesPermission{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verb: "list", Namespace: targetID.Namespace}, authv1.ResourceAttributes{Verb: "list", Group: "autoscaling", Version: "v1", Resource: "horizontalpodautoscalers", Namespace: targetID.Namespace}},
	}
	allAllowed := true
	var firstErr error
	for _, check := range checks {
		response, callErr := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &check.attributes},
		}, metav1.CreateOptions{})
		allowed := callErr == nil && response != nil && response.Status.Allowed && !response.Status.Denied && response.Status.EvaluationError == ""
		review.Checks = append(review.Checks, engine.KubernetesPermissionCheck{Permission: check.permission, Allowed: allowed})
		if !allowed {
			allAllowed = false
		}
		if callErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("%w: %v", ErrSSARFailed, callErr)
		}
		if response == nil && callErr == nil && firstErr == nil {
			firstErr = fmt.Errorf("%w: nil response", ErrSSARFailed)
		}
		if response != nil && response.Status.EvaluationError != "" && firstErr == nil {
			firstErr = fmt.Errorf("%w: evaluation error", ErrSSARFailed)
		}
	}
	review.AllAllowed = allAllowed && firstErr == nil && len(review.Checks) == len(checks)
	if firstErr != nil {
		return review, firstErr
	}
	return review, nil
}
