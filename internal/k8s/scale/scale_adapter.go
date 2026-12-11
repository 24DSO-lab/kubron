// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package scale implements the kubernetes.deployment.scale@1 Action adapter.
package scale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedappsv1 "k8s.io/client-go/kubernetes/typed/apps/v1"
	typedautoscalingv1 "k8s.io/client-go/kubernetes/typed/autoscaling/v1"

	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/target"
)

const maxScaleDelta = 3

type scaleInput struct {
	ExpectedReplicas int32 `json:"expectedReplicas"`
	Replicas         int32 `json:"replicas"`
}

type SnapshotResolver interface {
	ResolveSnapshot(ctx context.Context, ref string) (target.TargetSnapshot, error)
}

// K8sClientInterface is the narrow Kubernetes client surface the adapter uses:
// AppsV1 Deployments Get/GetScale/UpdateScale and AutoscalingV1 HPA List.
// *k8s.ClusterConnection satisfies this via wrapper methods in connection_for.go.
// *fake.Clientset satisfies it for tests.
type K8sClientInterface interface {
	AppsV1() typedappsv1.AppsV1Interface
	AutoscalingV1() typedautoscalingv1.AutoscalingV1Interface
}

// K8sClientGetter returns a client for a specific cluster without making it active.
// *k8s.Manager satisfies this via ConnectionForCluster plus wrapper methods.
type K8sClientGetter interface {
	ClientForCluster(string) (K8sClientInterface, error)
}

type ScaleAdapter struct {
	connector K8sClientGetter
	snapshots SnapshotResolver
}

func NewScaleAdapter(connector K8sClientGetter, snapshots SnapshotResolver) *ScaleAdapter {
	return &ScaleAdapter{connector: connector, snapshots: snapshots}
}

func (a *ScaleAdapter) Observe(ctx context.Context, call engine.ActionCall) (engine.Observation, error) {
	if ctx.Err() != nil {
		return engine.Observation{}, ctx.Err()
	}
	clusterID := call.Identity.ClusterID
	if clusterID == "" {
		return engine.Observation{}, errors.New("scale: missing cluster identity")
	}
	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return engine.Observation{}, errors.New("scale: missing target snapshot binding")
	}
	snapshot, err := a.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: resolve target snapshot: %w", err)
	}
	if len(snapshot.Targets) != 1 {
		return engine.Observation{}, errors.New("scale: target snapshot must contain exactly one target")
	}
	identity := snapshot.Targets[0].Identity
	if identity.Group != "apps" || identity.Version != "v1" || identity.Kind != "Deployment" || identity.Resource != "deployments" {
		return engine.Observation{}, errors.New("scale: target must be apps/v1 Deployment deployments")
	}
	if identity.Namespace == "" || identity.Name == "" || identity.UID == "" {
		return engine.Observation{}, errors.New("scale: target identity missing namespace, name or UID")
	}
	conn, err := a.connector.ClientForCluster(clusterID)
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: connect to cluster %s: %w", clusterID, err)
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: parse input: %w", err)
	}
	dep, err := conn.AppsV1().Deployments(identity.Namespace).Get(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: get deployment %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(dep.UID) != identity.UID {
		return engine.Observation{}, errors.New("scale: deployment UID mismatch — delete/recreate with same name")
	}
	if dep.DeletionTimestamp != nil {
		return engine.Observation{}, errors.New("scale: deployment is being deleted")
	}
	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	currentReplicas := scale.Spec.Replicas
	if currentReplicas != input.ExpectedReplicas {
		return engine.Observation{}, fmt.Errorf("scale: current replicas %d != expectedReplicas %d", currentReplicas, input.ExpectedReplicas)
	}
	if delta := absInt32(input.Replicas - currentReplicas); delta > maxScaleDelta {
		return engine.Observation{}, fmt.Errorf("scale: desired change %d exceeds max delta %d", delta, maxScaleDelta)
	}
	hpas, err := conn.AutoscalingV1().HorizontalPodAutoscalers(identity.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: list horizontal pod autoscalers: %w", err)
	}
	for i := range hpas.Items {
		hpa := &hpas.Items[i]
		ref := hpa.Spec.ScaleTargetRef
		if ref.APIVersion == "apps/v1" && ref.Kind == "Deployment" && ref.Name == identity.Name {
			return engine.Observation{}, errors.New("scale: deployment is targeted by a HorizontalPodAutoscaler")
		}
	}
	return engine.Observation{
		ObservedAt:     time.Now().UTC(),
		TargetRevision: dep.ResourceVersion,
		SnapshotDigest: call.Target.SnapshotDigest,
		SafeCode:       "observed",
	}, nil
}

func (a *ScaleAdapter) Dispatch(ctx context.Context, call engine.ActionCall) (engine.InvocationResult, error) {
	if ctx.Err() != nil {
		return engine.InvocationResult{}, ctx.Err()
	}
	clusterID := call.Identity.ClusterID
	if clusterID == "" {
		return engine.InvocationResult{}, errors.New("scale: missing cluster identity")
	}
	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return engine.InvocationResult{}, errors.New("scale: missing target snapshot binding")
	}
	snapshot, err := a.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return engine.InvocationResult{}, fmt.Errorf("scale: resolve target snapshot: %w", err)
	}
	if len(snapshot.Targets) != 1 {
		return engine.InvocationResult{}, errors.New("scale: target snapshot must contain exactly one target")
	}
	identity := snapshot.Targets[0].Identity
	if identity.Group != "apps" || identity.Version != "v1" || identity.Kind != "Deployment" || identity.Resource != "deployments" {
		return engine.InvocationResult{}, errors.New("scale: target must be apps/v1 Deployment deployments")
	}
	if identity.Namespace == "" || identity.Name == "" || identity.UID == "" {
		return engine.InvocationResult{}, errors.New("scale: target identity missing namespace, name or UID")
	}
	conn, err := a.connector.ClientForCluster(clusterID)
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: connect to cluster %s: %w", clusterID, err)
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.InvocationResult{}, fmt.Errorf("scale: parse input: %w", err)
	}
	dep, err := conn.AppsV1().Deployments(identity.Namespace).Get(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: get deployment %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(dep.UID) != identity.UID {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment UID mismatch — delete/recreate with same name")
	}
	if dep.DeletionTimestamp != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment is being deleted")
	}
	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	currentReplicas := scale.Spec.Replicas
	if currentReplicas != input.ExpectedReplicas {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: current replicas %d != expectedReplicas %d", currentReplicas, input.ExpectedReplicas)
	}
	if delta := absInt32(input.Replicas - currentReplicas); delta > maxScaleDelta {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: desired change %d exceeds max delta %d", delta, maxScaleDelta)
	}
	hpas, err := conn.AutoscalingV1().HorizontalPodAutoscalers(identity.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: list horizontal pod autoscalers: %w", err)
	}
	for i := range hpas.Items {
		hpa := &hpas.Items[i]
		ref := hpa.Spec.ScaleTargetRef
		if ref.APIVersion == "apps/v1" && ref.Kind == "Deployment" && ref.Name == identity.Name {
			return engine.InvocationResult{DefinitivelyNotDispatched: true},
				errors.New("scale: deployment is targeted by a HorizontalPodAutoscaler")
		}
	}
	scale.Spec.Replicas = input.Replicas
	_, err = conn.AppsV1().Deployments(identity.Namespace).UpdateScale(ctx, identity.Name, scale, metav1.UpdateOptions{})
	if err != nil {
		return engine.InvocationResult{}, fmt.Errorf("scale: update deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	return engine.InvocationResult{
		Completed:         true,
		ProviderRevision:  scale.ResourceVersion,
		SafeCode:          "dispatched",
	}, nil
}

func (a *ScaleAdapter) VerifyFresh(ctx context.Context, call engine.ActionCall, obs engine.Observation, result engine.InvocationResult) (engine.Verification, error) {
	if ctx.Err() != nil {
		return engine.Verification{}, ctx.Err()
	}
	clusterID := call.Identity.ClusterID
	if clusterID == "" {
		return engine.Verification{}, errors.New("scale: missing cluster identity")
	}
	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return engine.Verification{}, errors.New("scale: missing target snapshot binding")
	}
	snapshot, err := a.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: resolve target snapshot: %w", err)
	}
	if len(snapshot.Targets) != 1 {
		return engine.Verification{}, errors.New("scale: target snapshot must contain exactly one target")
	}
	identity := snapshot.Targets[0].Identity
	if identity.Group != "apps" || identity.Version != "v1" || identity.Kind != "Deployment" || identity.Resource != "deployments" {
		return engine.Verification{}, errors.New("scale: target must be apps/v1 Deployment deployments")
	}
	if identity.Namespace == "" || identity.Name == "" || identity.UID == "" {
		return engine.Verification{}, errors.New("scale: target identity missing namespace, name or UID")
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: parse input: %w", err)
	}
	conn, err := a.connector.ClientForCluster(clusterID)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: connect to cluster %s: %w", clusterID, err)
	}
	dep, err := conn.AppsV1().Deployments(identity.Namespace).Get(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: get deployment %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(dep.UID) != identity.UID {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: dep.ResourceVersion,
			SafeCode:       "uid-mismatch",
		}, nil
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != input.Replicas {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: dep.ResourceVersion,
			SafeCode:       "replicas-mismatch",
		}, nil
	}
	return engine.Verification{
		Verified:       true,
		Definitive:     true,
		ObservedAt:     time.Now().UTC(),
		TargetRevision: dep.ResourceVersion,
		SafeCode:       "verified",
	}, nil
}

func (a *ScaleAdapter) ReconcileFresh(ctx context.Context, call engine.ActionCall) (engine.Verification, error) {
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: parse input: %w", err)
	}
	clusterID := call.Identity.ClusterID
	if clusterID == "" {
		return engine.Verification{}, errors.New("scale: missing cluster identity")
	}
	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return engine.Verification{}, errors.New("scale: missing target snapshot binding")
	}
	snapshot, err := a.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: resolve target snapshot: %w", err)
	}
	if len(snapshot.Targets) != 1 {
		return engine.Verification{}, errors.New("scale: target snapshot must contain exactly one target")
	}
	identity := snapshot.Targets[0].Identity
	if identity.Group != "apps" || identity.Version != "v1" || identity.Kind != "Deployment" || identity.Resource != "deployments" {
		return engine.Verification{}, errors.New("scale: target must be apps/v1 Deployment deployments")
	}
	if identity.Namespace == "" || identity.Name == "" || identity.UID == "" {
		return engine.Verification{}, errors.New("scale: target identity missing namespace, name or UID")
	}
	conn, err := a.connector.ClientForCluster(clusterID)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: connect to cluster %s: %w", clusterID, err)
	}
	dep, err := conn.AppsV1().Deployments(identity.Namespace).Get(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: get deployment %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(dep.UID) != identity.UID {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: dep.ResourceVersion,
			SafeCode:       "uid-mismatch",
		}, nil
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != input.Replicas {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: dep.ResourceVersion,
			SafeCode:       "replicas-mismatch",
		}, nil
	}
	return engine.Verification{
		Verified:       true,
		Definitive:     true,
		ObservedAt:     time.Now().UTC(),
		TargetRevision: dep.ResourceVersion,
		SafeCode:       "verified",
	}, nil
}

func parseScaleInput(raw []byte) (scaleInput, error) {
	var in scaleInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return scaleInput{}, fmt.Errorf("decode scale input: %w", err)
	}
	if in.ExpectedReplicas < 1 || in.ExpectedReplicas > 10 {
		return scaleInput{}, fmt.Errorf("expectedReplicas %d out of range 1..10", in.ExpectedReplicas)
	}
	if in.Replicas < 1 || in.Replicas > 10 {
		return scaleInput{}, fmt.Errorf("replicas %d out of range 1..10", in.Replicas)
	}
	return in, nil
}

func absInt32(x int32) int32 {
	if x < 0 {
		return -x
	}
	return x
}

var _ engine.ActionAdapter = (*ScaleAdapter)(nil)