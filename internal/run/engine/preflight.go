// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

const KubernetesDeploymentScaleActionID = "kubernetes.deployment.scale"
const KubernetesDeploymentScaleActionVersion uint64 = 1

// DeploymentScalePreflight is a read-only observation contract for the one Phase 5
// candidate Action. Implementations resolve the exact Plan-bound target snapshot and
// Plan-bound execution credential. This observation is advisory: the adapter MUST repeat
// UID, replicas, ResourceVersion and HPA checks immediately before deployments/scale mutation.
type DeploymentScalePreflight struct {
	Action               plan.ActionRef
	ClusterID            string
	TargetSnapshotRef    string
	TargetSnapshotDigest string
	TargetCount          int
	Target               KubernetesTargetIdentity // exact target identity from the immutable Plan snapshot
	ObservedTarget       KubernetesTargetIdentity // exact identity returned by the fresh Kubernetes GET
	Replicas             int32
	ResourceVersion      string
	Deleting             bool
	HPAListComplete      bool
	MatchingHPA          bool
	ObservedAt           time.Time
}

// ActionPreflight performs fresh, side-effect-free Action-specific observations.
type ActionPreflight interface {
	PreflightDeploymentScale(context.Context, ActionCall) (DeploymentScalePreflight, error)
}

// ValidateDeploymentScalePreflight rejects missing, stale, ambiguous or mismatched evidence.
// It intentionally does not claim to close the race with a later adapter mutation.
func ValidateDeploymentScalePreflight(call ActionCall, got DeploymentScalePreflight, now time.Time) error {
	if call.Action != (plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion}) ||
		got.Action != call.Action || call.Target.Validate() != nil || call.Identity.Validate() != nil || call.Identity.Kind == plan.IdentityBindingLocalUser || call.Identity.CredentialVersion == 0 ||
		got.ClusterID == "" || got.ClusterID != call.Identity.ClusterID ||
		got.TargetSnapshotRef == "" || got.TargetSnapshotRef != call.Target.SnapshotRef ||
		got.TargetSnapshotDigest == "" || got.TargetSnapshotDigest != call.Target.SnapshotDigest || got.TargetCount != 1 ||
		got.Target.Group != "apps" || got.Target.Version != "v1" || got.Target.Kind != "Deployment" || got.Target.Resource != "deployments" ||
		got.Target.Namespace == "" || got.Target.Name == "" || got.Target.UID == "" || got.ObservedTarget != got.Target ||
		got.ResourceVersion == "" || got.Replicas < 0 || got.Deleting || !got.HPAListComplete || got.MatchingHPA ||
		got.ObservedAt.IsZero() || got.ObservedAt.After(now.Add(time.Second)) ||
		now.Sub(got.ObservedAt) > 30*time.Second {
		return ErrBlocked
	}
	var inputs struct {
		ExpectedReplicas int32 `json:"expectedReplicas"`
		Replicas         int32 `json:"replicas"`
	}
	decoder := json.NewDecoder(bytes.NewReader(call.CanonicalInputs))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&inputs); err != nil {
		return ErrIntegrity
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return ErrIntegrity
	}
	if inputs.ExpectedReplicas < 1 || inputs.Replicas < 1 || inputs.ExpectedReplicas > 10 ||
		inputs.Replicas > 10 || got.Replicas != inputs.ExpectedReplicas || abs32(inputs.Replicas-inputs.ExpectedReplicas) > 3 {
		return ErrBlocked
	}
	return nil
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}
