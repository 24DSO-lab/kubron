// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package kubeobserve provides read-only Goal planning observations. It never
// invokes Action adapters or exposes a Kubernetes mutation method to the planner.
package kubeobserve

import (
	"context"
	"encoding/json"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/target"
)

type Targets interface {
	GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error)
	GetGroup(context.Context, target.Actor, string) (target.Group, error)
}

// AuthorizeTarget must resolve the authenticated actor and enforce the same
// cluster-scoped local permissions used by Plan facts resolution.
type AuthorizeTarget func(context.Context, plan.ActorRef, plan.OwnerScope, string) error

type Observer struct {
	Targets    Targets
	Owners     target.OwnershipResolver
	Identities plan.DesktopTechnicalIdentityResolver
	Grants     authorization.Evaluator
	Clients    planidentity.PlanBoundK8sClientGetter
	Authorize  AuthorizeTarget
	Clock      func() time.Time
}

var _ goal.ScaleObserver = (*Observer)(nil)

func (o *Observer) ObserveScale(ctx context.Context, owner plan.OwnerScope, actor plan.ActorRef, principal, snapshotID string) (goal.ScaleObservation, error) {
	fail := func() (goal.ScaleObservation, error) { return goal.ScaleObservation{}, goal.ErrDependency }
	if o == nil || o.Targets == nil || o.Owners == nil || o.Identities == nil || o.Grants == nil ||
		o.Clients == nil || o.Authorize == nil || owner.Validate() != nil ||
		actor.Validate() != nil || actor.Kind != "user" || principal == "" || ctx.Err() != nil {
		return fail()
	}
	user := target.Actor{Kind: target.ActorUser, ID: actor.ID}
	snap, err := o.Targets.GetSnapshot(ctx, user, snapshotID)
	if err != nil || snap.ID != snapshotID || snap.Validate() != nil || len(snap.Targets) != 1 || len(snap.Owners) != 1 {
		return fail()
	}
	if string(snap.Owner.Kind) != string(owner.Kind) || snap.Owner.OrgID != owner.OrganizationID || snap.Owner.TeamID != owner.TeamID {
		return fail()
	}
	group, err := o.Targets.GetGroup(ctx, user, snap.GroupID)
	if err != nil || group.ID != snap.GroupID || group.Owner != snap.Owner ||
		group.State != target.GroupActive || group.Revision != snap.GroupRevision {
		return fail()
	}
	id := snap.Targets[0].Identity
	if id.Group != "apps" || id.Version != "v1" || id.Kind != "Deployment" ||
		id.Resource != "deployments" || id.Namespace == "" || id.UID == "" {
		return fail()
	}
	if err := o.Authorize(ctx, actor, owner, id.ClusterID); err != nil {
		return fail()
	}
	clusterOwner, err := o.Owners.ResolveClusterOwner(ctx, id.ClusterID)
	if err != nil || !target.OwnerCompatible(snap.Owner, clusterOwner) {
		return fail()
	}
	currentOwner, err := clusterOwner.Scope()
	if err != nil || snap.Owners[0].ClusterID != id.ClusterID || snap.Owners[0].Owner != currentOwner {
		return fail()
	}
	binding, principalRef, err := o.Identities.ResolvePlanIdentityBinding(ctx, owner, principal, id.ClusterID)
	if err != nil || binding.Validate() != nil || binding.Kind != plan.IdentityBindingTechnical ||
		binding.PrincipalRef != principal || binding.ClusterID != id.ClusterID || binding.CredentialVersion == 0 ||
		principalRef.Validate() != nil {
		return fail()
	}
	grant, err := o.Grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{Principal: principalRef,
		OperationID: goal.ScaleAction, ActionID: goal.ScaleAction,
		Target: authorization.TargetRef{ClusterID: id.ClusterID, Group: id.Group, Version: id.Version,
			Resource: id.Resource, Namespace: id.Namespace, Name: id.Name, UID: id.UID}})
	if err != nil || !grant.Granted || grant.PrincipalRevision != binding.PrincipalRevision ||
		len(grant.GrantIDs) == 0 || len(grant.GrantIDs) != len(grant.GrantRevisions) {
		return fail()
	}
	client, err := o.Clients.ClientForPlanIdentity(ctx, planidentity.ExecutionIdentity{Owner: owner, ClusterID: id.ClusterID,
		PrincipalRef: principal, PrincipalRevision: binding.PrincipalRevision, CredentialBindingRef: binding.CredentialBindingRef,
		CredentialBindingRevision: binding.CredentialBindingRevision, CredentialVersion: binding.CredentialVersion})
	if err != nil || client == nil || client.AppsV1() == nil || client.AutoscalingV1() == nil {
		return fail()
	}
	now := time.Now
	if o.Clock != nil {
		now = o.Clock
	}
	// Timestamp the start of the read so a slow request cannot appear fresh.
	observedAt := now().UTC()
	scale, err := client.AppsV1().Deployments(id.Namespace).GetScale(ctx, id.Name, metav1.GetOptions{})
	if err != nil || scale == nil || string(scale.UID) != id.UID || scale.ResourceVersion == "" {
		return fail()
	}
	hpas, err := client.AutoscalingV1().HorizontalPodAutoscalers(id.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil || hpas == nil || hpas.Continue != "" {
		return fail()
	}
	matching := false
	for _, h := range hpas.Items {
		ref := h.Spec.ScaleTargetRef
		if ref.APIVersion == "apps/v1" && ref.Kind == "Deployment" && ref.Name == id.Name {
			matching = true
		}
	}
	raw, err := json.Marshal(snap.Canonical())
	if err != nil {
		return fail()
	}
	return goal.ScaleObservation{SnapshotRef: snap.ID, SnapshotDigest: plan.Digest(raw), Target: id,
		ResourceVersion: scale.ResourceVersion, Replicas: scale.Spec.Replicas, Deleting: scale.DeletionTimestamp != nil,
		HPAListComplete: true, MatchingHPA: matching, ObservedAt: observedAt,
		SourceRef: "kubernetes-deployment-scale", SourceVersion: "1"}, nil
}
