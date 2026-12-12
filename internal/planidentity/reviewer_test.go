// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"errors"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedappsv1 "k8s.io/client-go/kubernetes/typed/apps/v1"
	typedauthorizationv1 "k8s.io/client-go/kubernetes/typed/authorization/v1"
	typedautoscalingv1 "k8s.io/client-go/kubernetes/typed/autoscaling/v1"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/target"
)

type committedPlanStub struct {
	plan plan.Plan
	err  error
}

func (s committedPlanStub) GetCommittedPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error) {
	return s.plan, s.err
}

type planClientStub struct {
	client   scale.K8sClientInterface
	identity ExecutionIdentity
	calls    int
	err      error
}

func (s *planClientStub) ClientForPlanIdentity(_ context.Context, id ExecutionIdentity) (scale.K8sClientInterface, error) {
	s.calls++
	s.identity = id
	return s.client, s.err
}

type ssarCreateFunc func(context.Context, *authv1.SelfSubjectAccessReview, metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error)
type ssarClientStub struct {
	typedauthorizationv1.SelfSubjectAccessReviewInterface
	create ssarCreateFunc
}

func (s ssarClientStub) Create(ctx context.Context, r *authv1.SelfSubjectAccessReview, o metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error) {
	return s.create(ctx, r, o)
}

type authorizationClientStub struct {
	typedauthorizationv1.AuthorizationV1Interface
	ssar typedauthorizationv1.SelfSubjectAccessReviewInterface
}

func (s authorizationClientStub) SelfSubjectAccessReviews() typedauthorizationv1.SelfSubjectAccessReviewInterface {
	return s.ssar
}

type reviewerClientStub struct {
	typedappsv1.AppsV1Interface
	typedautoscalingv1.AutoscalingV1Interface
	auth typedauthorizationv1.AuthorizationV1Interface
}

func (s reviewerClientStub) AppsV1() typedappsv1.AppsV1Interface { return s.AppsV1Interface }
func (s reviewerClientStub) AutoscalingV1() typedautoscalingv1.AutoscalingV1Interface {
	return s.AutoscalingV1Interface
}
func (s reviewerClientStub) AuthorizationV1() typedauthorizationv1.AuthorizationV1Interface {
	return s.auth
}

func reviewerFixture(t *testing.T, client scale.K8sClientInterface) (*RBACReviewer, engine.PlanBoundKubernetesRBACRequest, *planClientStub) {
	t.Helper()
	p, snapshot, _ := resolverFixture(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	resolver := testResolver(
		snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return snapshot, nil }),
		planIdentityResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
			return principal, nil
		}),
	)
	clients := &planClientStub{client: client}
	reviewer := NewRBACReviewer(committedPlanStub{plan: p}, resolver, clients)
	req := engine.PlanBoundKubernetesRBACRequest{Owner: p.Owner, PlanID: p.ID, PlanDigest: p.Digest, Action: p.Payload.Operation.Actions[0].Action, Target: p.Payload.Target, Identity: p.Payload.Identities[0]}
	return reviewer, req, clients
}

func newReviewerClient(create ssarCreateFunc) reviewerClientStub {
	return reviewerClientStub{auth: authorizationClientStub{ssar: ssarClientStub{create: create}}}
}

func TestRBACReviewerUsesAllFiveExactSSARAttributes(t *testing.T) {
	var got []authv1.ResourceAttributes
	client := newReviewerClient(func(_ context.Context, request *authv1.SelfSubjectAccessReview, _ metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error) {
		got = append(got, *request.Spec.ResourceAttributes)
		return &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	reviewer, req, provider := reviewerFixture(t, client)
	review, err := reviewer.ReviewPlanBoundKubernetesRBAC(context.Background(), req)
	if err != nil {
		t.Fatalf("ReviewPlanBoundKubernetesRBAC: %v", err)
	}
	if !review.AllAllowed || len(review.Checks) != 5 || len(got) != 5 || provider.calls != 1 {
		t.Fatalf("incomplete review: %+v calls=%d attrs=%d", review, provider.calls, len(got))
	}
	want := []authv1.ResourceAttributes{
		{Verb: "get", Group: "apps", Version: "v1", Resource: "deployments", Namespace: "production", Name: "api"},
		{Verb: "get", Group: "apps", Version: "v1", Resource: "deployments", Subresource: "scale", Namespace: "production", Name: "api"},
		{Verb: "update", Group: "apps", Version: "v1", Resource: "deployments", Subresource: "scale", Namespace: "production", Name: "api"},
		{Verb: "get", Group: "autoscaling", Version: "v1", Resource: "horizontalpodautoscalers", Namespace: "production"},
		{Verb: "list", Group: "autoscaling", Version: "v1", Resource: "horizontalpodautoscalers", Namespace: "production"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SSAR[%d]=%+v want %+v", i, got[i], want[i])
		}
	}
	if review.Checks[1].Permission.Resource != "deployments/scale" || review.Checks[2].Permission.Resource != "deployments/scale" {
		t.Fatal("Lane C review lost the scale subresource permission")
	}
	if provider.identity.Owner != req.Owner || provider.identity.ClusterID != req.Identity.ClusterID ||
		provider.identity.PrincipalRef != req.Identity.PrincipalRef ||
		provider.identity.PrincipalRevision != req.Identity.PrincipalRevision ||
		provider.identity.CredentialBindingRef != req.Identity.CredentialBindingRef ||
		provider.identity.CredentialBindingRevision != req.Identity.CredentialBindingRevision ||
		provider.identity.CredentialVersion != req.Identity.CredentialVersion {
		t.Fatalf("RBAC client provider did not receive the exact Plan-bound Execution Identity: got %+v, want owner=%+v identity=%+v",
			provider.identity, req.Owner, req.Identity)
	}
	if review.PrincipalRef != provider.identity.PrincipalRef ||
		review.PrincipalRevision != provider.identity.PrincipalRevision ||
		review.CredentialBindingRef != provider.identity.CredentialBindingRef ||
		review.CredentialBindingRevision != provider.identity.CredentialBindingRevision ||
		review.CredentialVersion != provider.identity.CredentialVersion {
		t.Fatalf("RBAC review evidence is not bound to the identity used to create its Kubernetes client: review=%+v clientIdentity=%+v",
			review, provider.identity)
	}
}

func TestRBACReviewerRejectsEveryIncompleteOrDeniedSSAR(t *testing.T) {
	cases := map[string]struct {
		at       int
		response *authv1.SelfSubjectAccessReview
		err      error
	}{
		"denied":           {at: 2, response: &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Denied: true}}},
		"evaluation error": {at: 1, response: &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true, EvaluationError: "unknown"}}},
		"nil response":     {at: 0, response: nil}, "API error": {at: 3, err: errors.New("api unavailable")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			index := 0
			client := newReviewerClient(func(context.Context, *authv1.SelfSubjectAccessReview, metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error) {
				current := index
				index++
				if current == tc.at {
					return tc.response, tc.err
				}
				return &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
			})
			reviewer, req, _ := reviewerFixture(t, client)
			review, err := reviewer.ReviewPlanBoundKubernetesRBAC(context.Background(), req)
			if review.AllAllowed || len(review.Checks) != 5 {
				t.Fatalf("negative review accepted: %+v", review)
			}
			if name != "denied" && err == nil {
				t.Fatal("expected error for ambiguous SSAR result")
			}
		})
	}
}

func TestRBACReviewerTreatsAuthorizationTimeoutAsDenied(t *testing.T) {
	client := newReviewerClient(func(ctx context.Context, _ *authv1.SelfSubjectAccessReview, _ metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error) {
		return nil, ctx.Err()
	})
	reviewer, req, _ := reviewerFixture(t, client)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	review, err := reviewer.ReviewPlanBoundKubernetesRBAC(ctx, req)
	if err == nil || review.AllAllowed {
		t.Fatalf("expired Authorization API context was accepted: review=%+v err=%v", review, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error was not preserved: %v", err)
	}
}

func TestRBACReviewerRejectsPlanMismatchAndMissingAuthorizationAPI(t *testing.T) {
	client := newReviewerClient(func(context.Context, *authv1.SelfSubjectAccessReview, metav1.CreateOptions) (*authv1.SelfSubjectAccessReview, error) {
		return &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	reviewer, req, provider := reviewerFixture(t, client)
	req.PlanDigest = plan.Digest([]byte("wrong"))
	if _, err := reviewer.ReviewPlanBoundKubernetesRBAC(context.Background(), req); err == nil {
		t.Fatal("wrong Plan digest accepted")
	}
	if provider.calls != 0 {
		t.Fatal("client created for mismatched Plan")
	}
	missing := reviewerClientStub{}
	reviewer, req, _ = reviewerFixture(t, missing)
	if _, err := reviewer.ReviewPlanBoundKubernetesRBAC(context.Background(), req); err == nil {
		t.Fatal("missing Authorization API accepted")
	}
}
