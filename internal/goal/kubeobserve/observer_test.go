// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package kubeobserve

import (
	"context"
	"errors"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/target"
)

type backend struct {
	snap                        target.TargetSnapshot
	group                       target.Group
	client                      *fake.Clientset
	deny, grantDenied, badOwner bool
	clientCalls                 int
}

func (b *backend) GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error) {
	return b.snap, nil
}
func (b *backend) GetGroup(context.Context, target.Actor, string) (target.Group, error) {
	return b.group, nil
}
func (b *backend) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	if b.badOwner {
		return target.ClusterOwner{OrgID: "other"}, nil
	}
	return target.ClusterOwner{OrgID: "org"}, nil
}
func (b *backend) ResolvePlanIdentityBinding(_ context.Context, _ plan.OwnerScope, selector, cluster string) (plan.IdentityBinding, identity.PrincipalRef, error) {
	return plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: 1,
			CredentialBindingRef: "binding", CredentialBindingRevision: 1, CredentialVersion: 1, ClusterID: cluster},
		identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc", OrgID: "org"}, nil
}
func (b *backend) EvaluateKubronGrant(context.Context, authorization.GrantRequest) (authorization.GrantDecision, error) {
	return authorization.GrantDecision{Granted: !b.grantDenied, PrincipalRevision: 1, GrantIDs: []string{"grant"}, GrantRevisions: []uint64{1}}, nil
}
func (b *backend) ClientForPlanIdentity(context.Context, planidentity.ExecutionIdentity) (scale.K8sClientInterface, error) {
	b.clientCalls++
	return b.client, nil
}

func TestReadOnlyObservationAndDenials(t *testing.T) {
	now := time.Now().UTC()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	towner := target.OrganizationOwner("org")
	id := target.TargetIdentity{ClusterID: "cluster", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "ns", Name: "web", UID: "uid"}
	snap := target.TargetSnapshot{ID: "snapshot", GroupID: "group", GroupRevision: 1, Owner: towner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "alice"}, ResolvedAt: now,
		Owners:   []target.OwnerObservation{{ClusterID: "cluster", Owner: towner}},
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster", Outcome: target.OutcomeComplete, Targets: 1}},
		Targets:  []target.ResolvedTarget{{Identity: id, ResourceVersion: "1", OwnerChain: []target.TargetIdentity{}}}}
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "deployments", func(a ktesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "scale" {
			return true, nil, errors.New("unexpected read")
		}
		return true, &autoscalingv1.Scale{ObjectMeta: metav1.ObjectMeta{UID: "uid", ResourceVersion: "1"},
			Spec: autoscalingv1.ScaleSpec{Replicas: 3}}, nil
	})
	b := &backend{snap: snap, group: target.Group{ID: "group", Owner: towner, State: target.GroupActive, Revision: 1}, client: client}
	o := &Observer{Targets: b, Owners: b, Identities: b, Grants: b, Clients: b,
		Authorize: func(context.Context, plan.ActorRef, plan.OwnerScope, string) error {
			if b.deny {
				return errors.New("denied")
			}
			return nil
		},
		Clock: func() time.Time { return now }}
	actor := plan.ActorRef{Kind: "user", ID: "alice"}
	ctx := context.Background()
	obs, err := o.ObserveScale(ctx, owner, actor, "selector", "snapshot")
	if err != nil || obs.Target != id || obs.Replicas != 3 || !obs.HPAListComplete || obs.MatchingHPA {
		t.Fatal(obs, err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			t.Fatalf("unexpected Kubernetes action: %s", a.GetVerb())
		}
	}
	before := b.clientCalls
	for _, deny := range []func(){func() { b.deny = true }, func() { b.grantDenied = true }, func() { b.badOwner = true }} {
		b.deny, b.grantDenied, b.badOwner = false, false, false
		deny()
		if _, err := o.ObserveScale(ctx, owner, actor, "selector", "snapshot"); err == nil || b.clientCalls != before {
			t.Fatal("denied request acquired a Kubernetes client")
		}
	}
	b.deny, b.grantDenied, b.badOwner = false, false, false
	client.PrependReactor("list", "horizontalpodautoscalers", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, &autoscalingv1.HorizontalPodAutoscalerList{ListMeta: metav1.ListMeta{Continue: "more"}}, nil
	})
	if _, err := o.ObserveScale(ctx, owner, actor, "selector", "snapshot"); err == nil {
		t.Fatal("partial HPA list accepted")
	}
}
