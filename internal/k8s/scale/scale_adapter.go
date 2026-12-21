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
	typedauthorizationv1 "k8s.io/client-go/kubernetes/typed/authorization/v1"
	typedautoscalingv1 "k8s.io/client-go/kubernetes/typed/autoscaling/v1"

	"github.com/24DSO-lab/kubron/internal/plan"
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

// PlanBoundIdentity is the exact Plan-bound Execution Identity that a Kubernetes
// client must be resolved for. It is derived from the committed Plan's IdentityBinding
// and contains no credential bytes.
type PlanBoundIdentity struct {
	Owner                     plan.OwnerScope
	ClusterID                 string
	PrincipalRef              string
	PrincipalRevision         uint64
	CredentialBindingRef      string
	CredentialBindingRevision uint64
	CredentialVersion         uint64
}

// PlanBoundK8sClientGetter resolves a Kubernetes client bound to the exact
// Plan-bound Execution Identity. Credential bytes never cross this interface.
// Implementations must fail closed when they cannot prove the identity binding.
type PlanBoundK8sClientGetter interface {
	ClientForPlanIdentity(ctx context.Context, identity PlanBoundIdentity) (K8sClientInterface, error)
}

// K8sClientInterface is the narrow Kubernetes client surface the adapter uses:
// AppsV1 Deployments GetScale/UpdateScale, AutoscalingV1 HPA List and AuthorizationV1 SSAR.
// *k8s.ClusterConnection satisfies this via wrapper methods in connection_for.go.
// *fake.Clientset satisfies it for tests.
type K8sClientInterface interface {
	AppsV1() typedappsv1.AppsV1Interface
	AutoscalingV1() typedautoscalingv1.AutoscalingV1Interface
	AuthorizationV1() typedauthorizationv1.AuthorizationV1Interface
}

// K8sClientGetter returns a client for a specific cluster without making it active.
// Kept for backward compatibility; the ScaleAdapter uses PlanBoundK8sClientGetter
// instead so that the client is bound to the exact Plan-bound Execution Identity.
type K8sClientGetter interface {
	ClientForCluster(string) (K8sClientInterface, error)
}

type ScaleAdapter struct {
	planBound PlanBoundK8sClientGetter
	snapshots SnapshotResolver
}

func NewScaleAdapter(planBound PlanBoundK8sClientGetter, snapshots SnapshotResolver) *ScaleAdapter {
	return &ScaleAdapter{planBound: planBound, snapshots: snapshots}
}

func (a *ScaleAdapter) Observe(ctx context.Context, call engine.ActionCall) (engine.Observation, error) {
	if ctx.Err() != nil {
		return engine.Observation{}, ctx.Err()
	}
	conn, identity, err := a.resolveClientAndTarget(ctx, call)
	if err != nil {
		return engine.Observation{}, err
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: parse input: %w", err)
	}
	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Observation{}, fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(scale.UID) != identity.UID {
		return engine.Observation{}, errors.New("scale: deployment UID mismatch — delete/recreate with same name")
	}
	if scale.DeletionTimestamp != nil {
		return engine.Observation{}, errors.New("scale: deployment is being deleted")
	}
	if scale.ResourceVersion == "" {
		return engine.Observation{}, errors.New("scale: missing resource version")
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
		TargetRevision: scale.ResourceVersion,
		SnapshotDigest: call.Target.SnapshotDigest,
		SafeCode:       "observed",
	}, nil
}

func (a *ScaleAdapter) Dispatch(ctx context.Context, call engine.ActionCall) (engine.InvocationResult, error) {
	if ctx.Err() != nil {
		return engine.InvocationResult{}, ctx.Err()
	}
	if call.Preflight == nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: missing preflight — refuse dispatch")
	}
	if call.Preflight.Action != call.Action {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: preflight is for a different action")
	}
	if call.Preflight.TargetSnapshotRef != call.Target.SnapshotRef ||
		call.Preflight.TargetSnapshotDigest != call.Target.SnapshotDigest {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: preflight target snapshot mismatch")
	}
	conn, identity, err := a.resolveClientAndTarget(ctx, call)
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true}, err
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.InvocationResult{}, fmt.Errorf("scale: parse input: %w", err)
	}
	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(scale.UID) != call.Preflight.Target.UID {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment UID changed since preflight — delete/recreate with same name")
	}
	if scale.ResourceVersion != call.Preflight.ResourceVersion {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment resource version changed since preflight")
	}
	currentReplicas := scale.Spec.Replicas
	if currentReplicas != call.Preflight.Replicas {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			fmt.Errorf("scale: deployment replicas changed since preflight: %d != %d", currentReplicas, call.Preflight.Replicas)
	}
	if string(scale.UID) != identity.UID {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment UID mismatch — delete/recreate with same name")
	}
	if scale.DeletionTimestamp != nil {
		return engine.InvocationResult{DefinitivelyNotDispatched: true},
			errors.New("scale: deployment is being deleted")
	}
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
		Completed:        true,
		ProviderRevision: scale.ResourceVersion,
		SafeCode:         "dispatched",
	}, nil
}

func (a *ScaleAdapter) VerifyFresh(ctx context.Context, call engine.ActionCall, obs engine.Observation, result engine.InvocationResult) (engine.Verification, error) {
	if ctx.Err() != nil {
		return engine.Verification{}, ctx.Err()
	}
	conn, identity, err := a.resolveClientAndTarget(ctx, call)
	if err != nil {
		return engine.Verification{}, err
	}
	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: parse input: %w", err)
	}
	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.Verification{}, fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(scale.UID) != identity.UID {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: scale.ResourceVersion,
			SafeCode:       "uid-mismatch",
		}, nil
	}
	if scale.Spec.Replicas != input.Replicas {
		return engine.Verification{
			Verified:       false,
			Definitive:     true,
			ObservedAt:     time.Now().UTC(),
			TargetRevision: scale.ResourceVersion,
			SafeCode:       "replicas-mismatch",
		}, nil
	}
	return engine.Verification{
		Verified:       true,
		Definitive:     true,
		ObservedAt:     time.Now().UTC(),
		TargetRevision: scale.ResourceVersion,
		SafeCode:       "verified",
	}, nil
}

func (a *ScaleAdapter) ReconcileFresh(ctx context.Context, call engine.ActionCall) (engine.Verification, error) {
	return a.VerifyFresh(ctx, call, engine.Observation{}, engine.InvocationResult{})
}

// validateCall checks the immutable parts of the ActionCall that are common to every
// adapter entry point. It fails closed on missing or invalid Plan-bound identity.
func (a *ScaleAdapter) validateCall(ctx context.Context, call engine.ActionCall) (PlanBoundIdentity, target.TargetSnapshot, target.ResolvedTarget, error) {
	if err := call.Action.Validate(); err != nil || call.Action != (plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}) {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: unsupported action identity")
	}
	if err := call.Owner.Validate(); err != nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: missing or invalid Plan owner")
	}
	if err := call.Identity.Validate(); err != nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("scale: invalid identity: %w", err)
	}
	if call.Identity.Kind == plan.IdentityBindingLocalUser {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: local-user identity not permitted")
	}
	if call.Identity.CredentialVersion == 0 {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: missing credential version")
	}

	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: missing target snapshot binding")
	}

	if a.snapshots == nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: no SnapshotResolver")
	}

	snapshot, err := a.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("scale: resolve target snapshot: %w", err)
	}

	if err := snapshot.Validate(); err != nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("scale: invalid target snapshot: %w", err)
	}
	if snapshot.ID != targetBinding.SnapshotRef ||
		(targetBinding.TargetGroupID != "" && (snapshot.GroupID != targetBinding.TargetGroupID || snapshot.GroupRevision != targetBinding.TargetGroupRevision)) {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target snapshot binding mismatch")
	}
	ownerMatches := snapshot.Owner.OrgID == call.Owner.OrganizationID &&
		((call.Owner.Kind == plan.OwnerOrganization && snapshot.Owner.Kind == target.OwnerOrganization && snapshot.Owner.TeamID == "") ||
			(call.Owner.Kind == plan.OwnerTeam && snapshot.Owner.Kind == target.OwnerTeam && snapshot.Owner.TeamID == call.Owner.TeamID))
	if !ownerMatches {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target snapshot owner mismatch")
	}

	raw, marshalErr := json.Marshal(snapshot.Canonical())
	if marshalErr != nil {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("scale: encode target snapshot: %w", marshalErr)
	}
	if digest := plan.Digest(raw); digest != targetBinding.SnapshotDigest {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target snapshot digest mismatch")
	}

	if len(snapshot.Targets) != 1 {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target snapshot must contain exactly one target")
	}
	resolved := snapshot.Targets[0]
	identity := resolved.Identity
	if identity.Group != "apps" || identity.Version != "v1" || identity.Kind != "Deployment" || identity.Resource != "deployments" {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target must be apps/v1 Deployment deployments")
	}
	if identity.Namespace == "" || identity.Name == "" || identity.UID == "" {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: target identity missing namespace, name or UID")
	}
	if identity.ClusterID != call.Identity.ClusterID {
		return PlanBoundIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("scale: cluster ID mismatch")
	}

	planIdentity := PlanBoundIdentity{
		Owner:                     call.Owner,
		ClusterID:                 call.Identity.ClusterID,
		PrincipalRef:              call.Identity.PrincipalRef,
		PrincipalRevision:         call.Identity.PrincipalRevision,
		CredentialBindingRef:      call.Identity.CredentialBindingRef,
		CredentialBindingRevision: call.Identity.CredentialBindingRevision,
		CredentialVersion:         call.Identity.CredentialVersion,
	}
	return planIdentity, snapshot, resolved, nil
}

func (a *ScaleAdapter) clientFor(ctx context.Context, planIdentity PlanBoundIdentity) (K8sClientInterface, error) {
	if a.planBound == nil {
		return nil, errors.New("scale: no Plan-bound client provider")
	}
	conn, err := a.planBound.ClientForPlanIdentity(ctx, planIdentity)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, errors.New("scale: nil client for Plan-bound identity")
	}
	return conn, nil
}

// resolveClientAndTarget validates the ActionCall, resolves the TargetSnapshot,
// verifies its digest against the Plan-bound digest, and returns a Kubernetes
// client bound to the exact Plan-bound Execution Identity plus the resolved target.
func (a *ScaleAdapter) resolveClientAndTarget(ctx context.Context, call engine.ActionCall) (K8sClientInterface, target.TargetIdentity, error) {
	planIdentity, _, resolved, err := a.validateCall(ctx, call)
	if err != nil {
		return nil, target.TargetIdentity{}, err
	}
	conn, err := a.clientFor(ctx, planIdentity)
	if err != nil {
		return nil, target.TargetIdentity{}, fmt.Errorf("scale: connect to cluster %s: %w", call.Identity.ClusterID, err)
	}
	return conn, resolved.Identity, nil
}

// PreflightDeploymentScale implements engine.ActionPreflight. It performs a fresh,
// side-effect-free observation of the exact Deployment and HPA state immediately
// before execution. It never mutates Kubernetes resources.
func (a *ScaleAdapter) PreflightDeploymentScale(ctx context.Context, call engine.ActionCall) (engine.DeploymentScalePreflight, error) {
	if ctx.Err() != nil {
		return engine.DeploymentScalePreflight{}, ctx.Err()
	}
	want := plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}
	if call.Action != want {
		return engine.DeploymentScalePreflight{}, errors.New("scale: unexpected action for preflight")
	}

	conn, identity, err := a.resolveClientAndTarget(ctx, call)
	if err != nil {
		return engine.DeploymentScalePreflight{}, err
	}

	input, err := parseScaleInput(call.CanonicalInputs)
	if err != nil {
		return engine.DeploymentScalePreflight{}, fmt.Errorf("scale: parse input: %w", err)
	}

	scale, err := conn.AppsV1().Deployments(identity.Namespace).GetScale(ctx, identity.Name, metav1.GetOptions{})
	if err != nil {
		return engine.DeploymentScalePreflight{}, fmt.Errorf("scale: get deployment scale %s/%s: %w", identity.Namespace, identity.Name, err)
	}
	if string(scale.UID) != identity.UID {
		return engine.DeploymentScalePreflight{}, errors.New("scale: deployment UID mismatch — delete/recreate with same name")
	}
	if scale.DeletionTimestamp != nil {
		return engine.DeploymentScalePreflight{}, errors.New("scale: deployment is being deleted")
	}
	if scale.ResourceVersion == "" {
		return engine.DeploymentScalePreflight{}, errors.New("scale: missing resource version")
	}
	currentReplicas := scale.Spec.Replicas
	if currentReplicas != input.ExpectedReplicas {
		return engine.DeploymentScalePreflight{}, fmt.Errorf("scale: current replicas %d != expectedReplicas %d", currentReplicas, input.ExpectedReplicas)
	}
	if delta := absInt32(input.Replicas - currentReplicas); delta > maxScaleDelta {
		return engine.DeploymentScalePreflight{}, fmt.Errorf("scale: desired change %d exceeds max delta %d", delta, maxScaleDelta)
	}
	hpas, err := conn.AutoscalingV1().HorizontalPodAutoscalers(identity.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return engine.DeploymentScalePreflight{}, fmt.Errorf("scale: list horizontal pod autoscalers: %w", err)
	}
	matchingHPA := false
	for i := range hpas.Items {
		hpa := &hpas.Items[i]
		ref := hpa.Spec.ScaleTargetRef
		if ref.APIVersion == "apps/v1" && ref.Kind == "Deployment" && ref.Name == identity.Name {
			matchingHPA = true
			break
		}
	}
	if matchingHPA {
		return engine.DeploymentScalePreflight{}, errors.New("scale: deployment is targeted by a HorizontalPodAutoscaler")
	}

	return engine.DeploymentScalePreflight{
		Action:               call.Action,
		ClusterID:            call.Identity.ClusterID,
		TargetSnapshotRef:    call.Target.SnapshotRef,
		TargetSnapshotDigest: call.Target.SnapshotDigest,
		TargetCount:          1,
		Target: engine.KubernetesTargetIdentity{
			Group:     identity.Group,
			Version:   identity.Version,
			Kind:      identity.Kind,
			Resource:  identity.Resource,
			Namespace: identity.Namespace,
			Name:      identity.Name,
			UID:       identity.UID,
		},
		ObservedTarget: engine.KubernetesTargetIdentity{
			Group:     identity.Group,
			Version:   identity.Version,
			Kind:      identity.Kind,
			Resource:  identity.Resource,
			Namespace: identity.Namespace,
			Name:      identity.Name,
			UID:       identity.UID,
		},
		Replicas:        currentReplicas,
		ResourceVersion: scale.ResourceVersion,
		Deleting:        scale.DeletionTimestamp != nil,
		HPAListComplete: true,
		MatchingHPA:     matchingHPA,
		ObservedAt:      time.Now().UTC(),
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
var _ engine.ActionPreflight = (*ScaleAdapter)(nil)
