// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package scale

import (
	"context"
	"encoding/json"
	"errors"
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
		ResolvedAt:    time.Now().UTC(),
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

func testActionCall(replicas, expectedReplicas int32) engine.ActionCall {
	inputs, _ := json.Marshal(map[string]any{"expectedReplicas": expectedReplicas, "replicas": replicas})
	return engine.ActionCall{
		RunID:           "run-1",
		StepID:          "step-1",
		AttemptID:       "attempt-1",
		Ordinal:         0,
		Action:          plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		CanonicalInputs: inputs,
		InputDigest:     "digest",
		Target:          plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: "sha256:deadbeef"},
		Identity: plan.IdentityBinding{
			Kind:      plan.IdentityBindingTechnical,
			ClusterID: testClusterID,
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

// mockConnector implements K8sClientGetter for testing errors.
type mockConnector struct {
	client K8sClientInterface
	err    error
}

func (m *mockConnector) ClientForCluster(string) (K8sClientInterface, error) {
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
	cs *fake.Clientset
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
				Name:            name,
				Namespace:       ns,
				ResourceVersion: dep.ResourceVersion,
				UID:             dep.UID,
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

	return &fakeConn{cs: cs}
}

func (f *fakeConn) ClientForCluster(string) (K8sClientInterface, error) {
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

	call := testActionCall(5, 3)
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for UID mismatch")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for pre-dispatch failure")
	}

	unchanged, err := fake.NewSimpleClientset().AppsV1().Deployments(testNamespace).Get(context.Background(), testName, metav1.GetOptions{})
	_ = unchanged
	_ = err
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
	res, err := adapter.Dispatch(context.Background(), call)
	if err == nil {
		t.Fatal("expected error for NotFound deployment")
	}
	if !res.DefinitivelyNotDispatched {
		t.Fatal("expected DefinitivelyNotDispatched=true for NotFound")
	}
}
