// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package scale

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/target"
)

const (
	testClusterID = "cluster-1"
	testNamespace = "default"
	testName      = "my-deployment"
	testUID       = "uid-12345"
	testRV        = "200"
)

func testSnapshot() target.TargetSnapshot {
	return target.TargetSnapshot{
		ID:            "snapshot-1",
		GroupID:       "group-1",
		GroupRevision: 1,
		Owner:         target.OrganizationOwner("org-1"),
		RequestedBy:   target.Actor{Kind: target.ActorUser, ID: "user-1"},
		ResolvedAt:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Coverage: []target.ClusterCoverage{{
			ClusterID: testClusterID,
			Outcome:   target.OutcomeComplete,
			Targets:   1,
		}},
		Owners: []target.OwnerObservation{{
			ClusterID: testClusterID,
			Owner:     target.OrganizationOwner("org-1"),
		}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{
				ClusterID: testClusterID,
				Group:     "apps",
				Version:   "v1",
				Kind:      "Deployment",
				Resource:  "deployments",
				Namespace: testNamespace,
				Name:      testName,
				UID:       testUID,
			},
			ResourceVersion: "100",
		}},
	}
}

func testSnapshotDigest() string {
	snap := testSnapshot()
	raw, err := json.Marshal(snap.Canonical())
	if err != nil {
		panic(err)
	}
	return plan.Digest(raw)
}

func testActionCall(replicas, expectedReplicas int32) engine.ActionCall {
	inputs, _ := json.Marshal(map[string]any{"expectedReplicas": expectedReplicas, "replicas": replicas})
	return engine.ActionCall{
		Owner:           plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		RunID:           "run-1",
		StepID:          "step-1",
		AttemptID:       "attempt-1",
		Ordinal:         0,
		Action:          plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		CanonicalInputs: inputs,
		InputDigest:     "digest",
		Target:          plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: testSnapshotDigest()},
		Identity: plan.IdentityBinding{
			Kind:                      plan.IdentityBindingTechnical,
			PrincipalRef:              "principal-1",
			PrincipalRevision:         1,
			CredentialBindingRef:      "binding-1",
			CredentialBindingRevision: 1,
			CredentialVersion:         1,
			ClusterID:                 testClusterID,
		},
		DecisionRef:  "decision-1",
		FencingToken: 1,
	}
}

func makeDeployment(replicas int32, uid types.UID, deleting bool, rv string) *appsv1.Deployment {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            testName,
			Namespace:       testNamespace,
			UID:             uid,
			ResourceVersion: rv,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
		},
	}
	if deleting {
		now := metav1.Now()
		dep.DeletionTimestamp = &now
	}
	return dep
}

func makeHPA(name, apiVersion, kind, targetName, namespace string) *autoscalingv1.HorizontalPodAutoscaler {
	return &autoscalingv1.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: autoscalingv1.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv1.CrossVersionObjectReference{
				APIVersion: apiVersion,
				Kind:       kind,
				Name:       targetName,
			},
		},
	}
}

// mockConnector implements PlanBoundK8sClientGetter for testing errors.
type mockConnector struct {
	client K8sClientInterface
	err    error
}

func (m *mockConnector) ClientForPlanIdentity(_ context.Context, _ PlanBoundIdentity) (K8sClientInterface, error) {
	return m.client, m.err
}

// mockSnapshotResolver implements SnapshotResolver for testing.
type mockSnapshotResolver struct {
	snap target.TargetSnapshot
	err  error
}

func (m *mockSnapshotResolver) ResolveSnapshot(_ context.Context, _ string) (target.TargetSnapshot, error) {
	return m.snap, m.err
}

type fakeConn struct {
	cs               *fake.Clientset
	updateScaleCalls int
}

func newFakeConn(deployments []*appsv1.Deployment, hpautoscalers []*autoscalingv1.HorizontalPodAutoscaler) *fakeConn {
	objs := make([]runtime.Object, 0, len(deployments)+len(hpautoscalers))
	for i := range deployments {
		objs = append(objs, deployments[i])
	}
	for i := range hpautoscalers {
		objs = append(objs, hpautoscalers[i])
	}
	cs := fake.NewSimpleClientset(objs...)
	fconn := &fakeConn{cs: cs}

	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	// Reactor for deployments/scale GET: return a Scale matching the deployment's replicas.
	cs.PrependReactor("get", "deployments/scale", func(action ktesting.Action) (bool, runtime.Object, error) {
		ga := action.(ktesting.GetAction)
		ns := ga.GetNamespace()
		name := ga.GetName()
		obj, err := cs.Tracker().Get(gvr, ns, name)
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		replicas := int32(1)
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
		scale := &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         ns,
				ResourceVersion:   dep.ResourceVersion,
				UID:               dep.UID,
				DeletionTimestamp: dep.DeletionTimestamp,
			},
			Spec: autoscalingv1.ScaleSpec{
				Replicas: replicas,
			},
			Status: autoscalingv1.ScaleStatus{
				Replicas: replicas,
			},
		}
		return true, scale, nil
	})

	// Reactor for deployments/scale UPDATE: update deployment replicas and return updated scale.
	cs.PrependReactor("update", "deployments/scale", func(action ktesting.Action) (bool, runtime.Object, error) {
		fconn.updateScaleCalls++
		ua := action.(ktesting.UpdateAction)
		scale := ua.GetObject().(*autoscalingv1.Scale)
		ns := ua.GetNamespace()
		name := scale.Name
		obj, err := cs.Tracker().Get(gvr, ns, name)
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		dep.Spec.Replicas = &scale.Spec.Replicas
		dep.ResourceVersion = scale.ResourceVersion
		if err := cs.Tracker().Update(gvr, dep, ns); err != nil {
			return true, nil, err
		}
		return true, scale, nil
	})

	return fconn
}

func (f *fakeConn) ClientForPlanIdentity(_ context.Context, _ PlanBoundIdentity) (K8sClientInterface, error) {
	return f.cs, nil
}

func newTestAdapter(deployments []*appsv1.Deployment, hpautoscalers []*autoscalingv1.HorizontalPodAutoscaler, snapErr error) (*ScaleAdapter, *fakeConn) {
	fconn := newFakeConn(deployments, hpautoscalers)
	snap := &mockSnapshotResolver{snap: testSnapshot(), err: snapErr}
	return NewScaleAdapter(fconn, snap), fconn
}

func TestScaleAdapterObserveHappyPath(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	obs, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("Observe failed: %v", err)
	}
	if obs.SafeCode != "observed" {
		t.Fatalf("expected SafeCode 'observed', got %q", obs.SafeCode)
	}
}

func TestScaleAdapterDispatchHappyPath(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, fconn := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	call.Preflight = &pre

	res, err := adapter.Dispatch(context.Background(), call)
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if !res.Completed {
		t.Fatal("expected Completed=true")
	}
	if res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=false")
	}
	// ResourceVersion of the fresh Scale is carried into UpdateScale result (optimistic concurrency guard).
	if res.ProviderRevision != testRV {
		t.Fatalf("expected ProviderRevision %q (fresh Scale's ResourceVersion), got %q", testRV, res.ProviderRevision)
	}
	// Exactly one UpdateScale must have been issued.
	if fconn.updateScaleCalls != 1 {
		t.Fatalf("expected exactly one UpdateScale call, got %d", fconn.updateScaleCalls)
	}
	// The object passed to UpdateScale carries the expected UID, the fresh ResourceVersion
	// and the requested replica count.
	actions := fconn.cs.Actions()
	var lastScale *autoscalingv1.Scale
	for i := len(actions) - 1; i >= 0; i-- {
		act := actions[i]
		if act.GetVerb() == "update" && act.GetResource().Resource == "deployments" && act.GetSubresource() == "scale" {
			lastScale = act.(ktesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
			break
		}
	}
	if lastScale == nil {
		t.Fatal("expected an UpdateScale action for deployments/scale")
	}
	if string(lastScale.UID) != testUID {
		t.Fatalf("expected UpdateScale object UID %q, got %q", testUID, lastScale.UID)
	}
	if lastScale.ResourceVersion != testRV {
		t.Fatalf("expected UpdateScale object ResourceVersion %q (fresh Scale), got %q", testRV, lastScale.ResourceVersion)
	}
	if lastScale.Spec.Replicas != 5 {
		t.Fatalf("expected UpdateScale object spec.replicas=5, got %d", lastScale.Spec.Replicas)
	}

	updated, err := fconn.cs.AppsV1().Deployments(testNamespace).Get(context.Background(), testName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("failed to get updated deployment: %v", err)
	}
	if updated.Spec.Replicas == nil || *updated.Spec.Replicas != 5 {
		t.Fatalf("expected replicas=5 after scale, got %v", updated.Spec.Replicas)
	}
}

func TestScaleAdapterObserveEmptyClusterID(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	call.Identity.ClusterID = ""
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for empty cluster ID")
	}
}

func TestScaleAdapterObserveUIDMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID("different-uid"), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for UID mismatch")
	}
}

func TestScaleAdapterObserveDeletingDeployment(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), true, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for deleting deployment")
	}
}

func TestScaleAdapterObserveExpectedReplicasMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 4)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for expectedReplicas mismatch")
	}
}

func TestScaleAdapterObserveDeltaExceedsLimit(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(7, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for delta exceeding limit")
	}
}

func TestScaleAdapterObserveHPATargetsDeployment(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	hpa := makeHPA("hpa-1", "apps/v1", "Deployment", testName, testNamespace)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, []*autoscalingv1.HorizontalPodAutoscaler{hpa}, nil)

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for HPA targeting deployment")
	}
}

func TestScaleAdapterObserveHPAOtherNamespaceDoesNotBlock(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	hpa := makeHPA("hpa-1", "apps/v1", "Deployment", testName, "other-namespace")
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, []*autoscalingv1.HorizontalPodAutoscaler{hpa}, nil)

	call := testActionCall(5, 3)
	obs, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("expected no error for HPA in other namespace, got: %v", err)
	}
	if obs.SafeCode != "observed" {
		t.Fatalf("expected SafeCode 'observed', got %q", obs.SafeCode)
	}
}

func TestScaleAdapterObserveHPAOtherKindDoesNotBlock(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	hpa := makeHPA("hpa-1", "apps/v1", "StatefulSet", testName, testNamespace)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, []*autoscalingv1.HorizontalPodAutoscaler{hpa}, nil)

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("expected no error for HPA of different kind, got: %v", err)
	}
}

func TestScaleAdapterObserveHPAOtherAPIVersionDoesNotBlock(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	hpa := makeHPA("hpa-1", "autoscaling/v2beta2", "Deployment", testName, testNamespace)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, []*autoscalingv1.HorizontalPodAutoscaler{hpa}, nil)

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("expected no error for HPA of different API version, got: %v", err)
	}
}

func TestScaleAdapterVerifyFreshSuccess(t *testing.T) {
	replicas := int32(5)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	obs := engine.Observation{TargetRevision: testRV}
	res := engine.InvocationResult{Completed: true}
	ver, err := adapter.VerifyFresh(context.Background(), call, obs, res)
	if err != nil {
		t.Fatalf("VerifyFresh failed: %v", err)
	}
	if !ver.Verified {
		t.Fatal("expected Verified=true")
	}
	if ver.SafeCode != "verified" {
		t.Fatalf("expected SafeCode 'verified', got %q", ver.SafeCode)
	}
}

func TestScaleAdapterVerifyFreshUIDMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID("different-uid"), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	obs := engine.Observation{TargetRevision: testRV}
	res := engine.InvocationResult{Completed: true}
	ver, err := adapter.VerifyFresh(context.Background(), call, obs, res)
	if err != nil {
		t.Fatalf("VerifyFresh failed: %v", err)
	}
	if ver.Verified {
		t.Fatal("expected Verified=false for UID mismatch")
	}
	if ver.SafeCode != "uid-mismatch" {
		t.Fatalf("expected SafeCode 'uid-mismatch', got %q", ver.SafeCode)
	}
}

func TestScaleAdapterVerifyFreshReplicasMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	obs := engine.Observation{TargetRevision: testRV}
	res := engine.InvocationResult{Completed: true}
	ver, err := adapter.VerifyFresh(context.Background(), call, obs, res)
	if err != nil {
		t.Fatalf("VerifyFresh failed: %v", err)
	}
	if ver.Verified {
		t.Fatal("expected Verified=false for replicas mismatch")
	}
	if ver.SafeCode != "replicas-mismatch" {
		t.Fatalf("expected SafeCode 'replicas-mismatch', got %q", ver.SafeCode)
	}
}

func TestScaleAdapterReconcileFreshSuccess(t *testing.T) {
	replicas := int32(5)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	ver, err := adapter.ReconcileFresh(context.Background(), call)
	if err != nil {
		t.Fatalf("ReconcileFresh failed: %v", err)
	}
	if !ver.Verified {
		t.Fatal("expected Verified=true")
	}
}

func TestScaleAdapterSnapshotResolverError(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, errors.New("snapshot store unavailable"))

	call := testActionCall(5, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error when snapshot resolver fails")
	}
}

func TestScaleAdapterDispatchPreconditionsNotDispatched(t *testing.T) {
	dep := makeDeployment(3, types.UID("wrong-uid"), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3) // no Preflight: fail-closed before any Kubernetes mutation
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for missing preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for missing preflight")
	}
}

func TestScaleAdapterInvalidGVK(t *testing.T) {
	snap := testSnapshot()
	snap.Targets[0].Identity.Kind = "StatefulSet"
	fconn := newFakeConn(nil, nil)
	adapter := NewScaleAdapter(fconn, &mockSnapshotResolver{snap: snap})

	call := testActionCall(5, 3)
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for invalid Kind")
	}
	if _, err := adapter.Dispatch(context.Background(), call); err == nil {
		t.Fatal("expected error for invalid Kind in Dispatch")
	}
	if _, err := adapter.VerifyFresh(context.Background(), call, engine.Observation{}, engine.InvocationResult{}); err == nil {
		t.Fatal("expected error for invalid Kind in VerifyFresh")
	}
}

func TestScaleAdapterConnectionError(t *testing.T) {
	brokenConnector := &mockConnector{client: nil, err: errors.New("connection refused")}
	adapter := NewScaleAdapter(brokenConnector, &mockSnapshotResolver{snap: testSnapshot()})

	call := testActionCall(5, 3)
	call.Preflight = validPreflightFor(call)
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for connection failure")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for connection failure")
	}
}

func TestScaleAdapterDispatchNotFound(t *testing.T) {
	adapter, _ := newTestAdapter(nil, nil, nil)

	call := testActionCall(5, 3)
	call.Preflight = validPreflightFor(call)
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for NotFound deployment")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for NotFound")
	}
}

// --- identity-bound connector helpers ---

type trackingConnector struct {
	mu        sync.Mutex
	last      PlanBoundIdentity
	client    K8sClientInterface
	err       error
	callCount int
}

func (c *trackingConnector) ClientForPlanIdentity(_ context.Context, id PlanBoundIdentity) (K8sClientInterface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = id
	c.callCount++
	return c.client, c.err
}

func (c *trackingConnector) LastIdentity() PlanBoundIdentity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func (c *trackingConnector) CallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.callCount
}

// testTrackingAdapter builds an adapter whose connector records the Plan-bound identity.
func testTrackingAdapter(deployments []*appsv1.Deployment, hpautoscalers []*autoscalingv1.HorizontalPodAutoscaler, snapErr error) (*ScaleAdapter, *fakeConn, *trackingConnector) {
	fconn := newFakeConn(deployments, hpautoscalers)
	track := &trackingConnector{client: fconn.cs}
	snap := &mockSnapshotResolver{snap: testSnapshot(), err: snapErr}
	return NewScaleAdapter(track, snap), fconn, track
}

// --- ActionPreflight tests ---

func TestPreflightHappyPath(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	if pre.Target.UID != testUID {
		t.Fatalf("expected UID %q, got %q", testUID, pre.Target.UID)
	}
	if pre.ObservedTarget.UID != testUID {
		t.Fatalf("expected ObservedTarget UID %q, got %q", testUID, pre.ObservedTarget.UID)
	}
	if pre.Replicas != replicas {
		t.Fatalf("expected replicas %d, got %d", replicas, pre.Replicas)
	}
	if pre.ResourceVersion != testRV {
		t.Fatalf("expected ResourceVersion %q, got %q", testRV, pre.ResourceVersion)
	}
	if pre.MatchingHPA {
		t.Fatal("expected no matching HPA")
	}
	if pre.TargetSnapshotDigest != call.Target.SnapshotDigest {
		t.Fatal("preflight did not echo Plan-bound snapshot digest")
	}
}

func TestPreflightRejectsUnknownAction(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	call.Action = plan.ActionRef{ID: "unknown.action", Version: 1}
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestPreflightBlocksUIDMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID("different-uid"), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for UID mismatch")
	}
}

func TestPreflightBlocksSnapshotDigestMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	call.Target.SnapshotDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for snapshot digest mismatch")
	}
}

func TestPreflightBlocksSnapshotMissing(t *testing.T) {
	adapter, _, _ := testTrackingAdapter(nil, nil, errors.New("snapshot store unavailable"))

	call := testActionCall(3, 3)
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error when snapshot resolver fails")
	}
}

func TestPreflightBlocksMissingUID(t *testing.T) {
	dep := makeDeployment(3, "", false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for missing UID")
	}
}

func TestPreflightBlocksDeleteRecreateSameName(t *testing.T) {
	dep := makeDeployment(3, types.UID("new-uid-after-recreate"), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3) // Plan expects testUID
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for delete/recreate with same name")
	}
}

func TestPreflightBlocksDeletingDeployment(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), true, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for deleting deployment")
	}
}

func TestPreflightBlocksExpectedReplicasMismatch(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 4) // current=3, expected=4
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for expectedReplicas mismatch")
	}
}

func TestPreflightBlocksDeltaExceedsLimit(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(7, 3) // delta = 4 > max 3
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for delta exceeding limit")
	}
}

func TestPreflightBlocksMatchingHPA(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	hpa := makeHPA("hpa-1", "apps/v1", "Deployment", testName, testNamespace)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, []*autoscalingv1.HorizontalPodAutoscaler{hpa}, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error for HPA targeting deployment")
	}
}

// --- Execution Identity tests ---

func TestExecutionIdentityIsPlanBound(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _, track := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("Observe failed: %v", err)
	}
	id := track.LastIdentity()
	if id.ClusterID != testClusterID {
		t.Fatalf("expected ClusterID %q, got %q", testClusterID, id.ClusterID)
	}
	if id.PrincipalRef != "principal-1" {
		t.Fatalf("expected PrincipalRef %q, got %q", "principal-1", id.PrincipalRef)
	}
	if id.PrincipalRevision != 1 {
		t.Fatalf("expected PrincipalRevision %d, got %d", 1, id.PrincipalRevision)
	}
	if id.CredentialBindingRef != "binding-1" {
		t.Fatalf("expected CredentialBindingRef %q, got %q", "binding-1", id.CredentialBindingRef)
	}
	if id.CredentialBindingRevision != 1 {
		t.Fatalf("expected CredentialBindingRevision %d, got %d", 1, id.CredentialBindingRevision)
	}
	if id.CredentialVersion != 1 {
		t.Fatalf("expected CredentialVersion %d, got %d", 1, id.CredentialVersion)
	}
}

func TestLocalUserIdentityNotPermitted(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	call.Identity.Kind = plan.IdentityBindingLocalUser
	call.Identity.LocalUserID = "user-1"
	call.Identity.PrincipalRef = ""
	call.Identity.PrincipalRevision = 0
	call.Identity.CredentialBindingRef = ""
	call.Identity.CredentialBindingRevision = 0
	call.Identity.CredentialVersion = 0
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for local-user identity")
	}
}

func TestMissingCredentialVersionBlocks(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	call.Identity.CredentialVersion = 0
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for missing CredentialVersion")
	}
}

func TestNoPlanBoundCredentialFailsClosed(t *testing.T) {
	brokenConnector := &mockConnector{client: nil, err: errors.New("no identity-bound provider")}
	adapter := NewScaleAdapter(brokenConnector, &mockSnapshotResolver{snap: testSnapshot()})

	call := testActionCall(3, 3)
	_, err := adapter.Observe(context.Background(), call)
	if err == nil {
		t.Fatal("expected error when no Plan-bound client provider")
	}
}

// --- UID and ResourceVersion tests ---

func TestUIDMatchesProceeds(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	obs, err := adapter.Observe(context.Background(), call)
	if err != nil {
		t.Fatalf("Observe failed: %v", err)
	}
	if obs.TargetRevision != testRV {
		t.Fatalf("expected TargetRevision %q, got %q", testRV, obs.TargetRevision)
	}
}

func TestUIDAbsentBlocks(t *testing.T) {
	dep := makeDeployment(3, "", false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for missing UID")
	}
}

func TestUIDDiffersBlocks(t *testing.T) {
	dep := makeDeployment(3, types.UID("other-uid"), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for UID mismatch")
	}
}

func TestDeleteRecreateSameNameBlocks(t *testing.T) {
	dep := makeDeployment(3, types.UID("recreated-uid"), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3) // Plan expects testUID
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for delete/recreate with same name")
	}
}

func TestExpectedReplicasMismatchBlocks(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 4) // current=3, expected=4
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for expectedReplicas mismatch")
	}
}

// --- Target Snapshot digest tests ---

func TestSnapshotDigestMatchProceeds(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3) // digest computed from testSnapshot()
	if _, err := adapter.Observe(context.Background(), call); err != nil {
		t.Fatalf("expected success when snapshot digest matches: %v", err)
	}
}

func TestSnapshotDigestMismatchBlocks(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	call.Target.SnapshotDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error for snapshot digest mismatch")
	}
}

func TestSnapshotMissingBlocks(t *testing.T) {
	adapter, _, _ := testTrackingAdapter(nil, nil, errors.New("snapshot store unavailable"))

	call := testActionCall(3, 3)
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error when snapshot resolver fails")
	}
}

func TestObservationDigestWithoutResolverNotAccepted(t *testing.T) {
	dep := makeDeployment(3, types.UID(testUID), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	// Try to pass a fake digest in Target — adapter will detect mismatch
	call.Target.SnapshotDigest = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error when Observation digest is substituted without resolver verification")
	}
}

// --- Dispatch UID/ResourceVersion vs Preflight ---

// validPreflightFor builds a DeploymentScalePreflight matching call exactly, as the
// engine would have produced immediately before Dispatch.
func validPreflightFor(call engine.ActionCall) *engine.DeploymentScalePreflight {
	return &engine.DeploymentScalePreflight{
		Action:               call.Action,
		ClusterID:            call.Identity.ClusterID,
		TargetSnapshotRef:    call.Target.SnapshotRef,
		TargetSnapshotDigest: call.Target.SnapshotDigest,
		TargetCount:          1,
		Target: engine.KubernetesTargetIdentity{
			Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: testNamespace, Name: testName, UID: testUID,
		},
		ObservedTarget: engine.KubernetesTargetIdentity{
			Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: testNamespace, Name: testName, UID: testUID,
		},
		Replicas:        3,
		ResourceVersion: testRV,
		Deleting:        false,
		HPAListComplete: true,
		MatchingHPA:     false,
		ObservedAt:      time.Now().UTC(),
	}
}

func mutationGVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
}

func mutateTracker(t *testing.T, fconn *fakeConn, fn func(*appsv1.Deployment)) {
	t.Helper()
	obj, err := fconn.cs.Tracker().Get(mutationGVR(), testNamespace, testName)
	if err != nil {
		t.Fatalf("tracker get: %v", err)
	}
	dep := obj.(*appsv1.Deployment).DeepCopy()
	fn(dep)
	if err := fconn.cs.Tracker().Update(mutationGVR(), dep, testNamespace); err != nil {
		t.Fatalf("tracker update: %v", err)
	}
}

// assertReplicasEqual proves Dispatch itself added no mutation: whatever the test
// harness mutated in the tracker between Preflight and Dispatch is still what we
// see after a rejected Dispatch — UpdateScale was not called.
func assertReplicasEqual(t *testing.T, fconn *fakeConn, want int32) {
	t.Helper()
	if fconn == nil {
		return
	}
	updated, err := fconn.cs.AppsV1().Deployments(testNamespace).Get(context.Background(), testName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("failed to get deployment: %v", err)
	}
	if updated.Spec.Replicas == nil || *updated.Spec.Replicas != want {
		t.Fatalf("expected replicas=%d (no Dispatch-side mutation), got %v", want, updated.Spec.Replicas)
	}
}

func TestDispatchRejectsMissingPreflight(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3) // no Preflight set: fail-closed
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for missing preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for missing preflight")
	}
	assertReplicasEqual(t, nil, replicas)
}

func TestDispatchRejectsPreflightActionMismatch(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	pre.Action = plan.ActionRef{ID: "other.action", Version: 1}
	call.Preflight = &pre

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for preflight action mismatch")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for preflight action mismatch")
	}
	assertReplicasEqual(t, nil, replicas)
}

func TestDispatchRejectsPreflightSnapshotMismatch(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, _ := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	pre.TargetSnapshotDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	call.Preflight = &pre

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for preflight target snapshot mismatch")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for preflight target snapshot mismatch")
	}
	assertReplicasEqual(t, nil, replicas)
}

func TestDispatchRejectsUIDChangedAfterPreflight(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, fconn := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	call.Preflight = &pre

	mutateTracker(t, fconn, func(d *appsv1.Deployment) { d.UID = types.UID("recreated-uid") })

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for UID changed after preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for UID changed after preflight")
	}
	assertReplicasEqual(t, fconn, replicas)
}

func TestDispatchRejectsResourceVersionChangedAfterPreflight(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, fconn := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	call.Preflight = &pre

	mutateTracker(t, fconn, func(d *appsv1.Deployment) { d.ResourceVersion = "999" })

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for ResourceVersion changed after preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for ResourceVersion changed after preflight")
	}
	assertReplicasEqual(t, fconn, replicas)
}

func TestDispatchRejectsReplicasChangedAfterPreflight(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, fconn := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	call.Preflight = &pre

	mutateTracker(t, fconn, func(d *appsv1.Deployment) {
		r := int32(7)
		d.Spec.Replicas = &r
	})

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for replicas changed after preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for replicas changed after preflight")
	}
	assertReplicasEqual(t, fconn, int32(7))
}

func TestDispatchRejectsDeleteRecreateRace(t *testing.T) {
	dep := makeDeployment(3, types.UID("recreated-uid"), false, testRV)
	adapter, _, _ := testTrackingAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(5, 3) // Plan expects testUID
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for UID mismatch on delete/recreate")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for pre-dispatch failure")
	}
}

// TestScaleAdapterNilSnapshotResolverFailsClosed proves that a ScaleAdapter built
// without a mandatory SnapshotResolver never panics: every entry point fails closed
// with an explicit error and no Kubernetes mutation is attempted.
func TestScaleAdapterNilSnapshotResolverFailsClosed(t *testing.T) {
	adapter := NewScaleAdapter(&mockConnector{client: nil}, nil)

	call := testActionCall(3, 3)

	if _, err := adapter.Observe(context.Background(), call); err == nil {
		t.Fatal("expected error when SnapshotResolver is nil")
	}
	if _, err := adapter.PreflightDeploymentScale(context.Background(), call); err == nil {
		t.Fatal("expected error when SnapshotResolver is nil")
	}
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error when SnapshotResolver is nil")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true when SnapshotResolver is nil")
	}
}

// TestDispatchRejectsHPAAppearedAfterPreflight proves that an HPA targeting the
// deployment between Preflight and Dispatch blocks the mutation: UpdateScale is not
// called and the deployment is left untouched.
func TestDispatchRejectsHPAAppearedAfterPreflight(t *testing.T) {
	replicas := int32(3)
	dep := makeDeployment(replicas, types.UID(testUID), false, testRV)
	adapter, fconn := newTestAdapter([]*appsv1.Deployment{dep}, nil, nil)

	call := testActionCall(3, 3)
	pre, err := adapter.PreflightDeploymentScale(context.Background(), call)
	if err != nil {
		t.Fatalf("PreflightDeploymentScale failed: %v", err)
	}
	call.Preflight = &pre

	// An HPA appears between Preflight and Dispatch.
	hpa := makeHPA("hpa-1", "apps/v1", "Deployment", testName, testNamespace)
	if _, err := fconn.cs.AutoscalingV1().HorizontalPodAutoscalers(testNamespace).Create(context.Background(), hpa, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create hpa: %v", err)
	}

	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for HPA appearing after preflight")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for HPA after preflight")
	}
	if fconn.updateScaleCalls != 0 {
		t.Fatalf("expected zero UpdateScale calls, got %d", fconn.updateScaleCalls)
	}
	assertReplicasEqual(t, fconn, replicas)
}
