// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity provides the shared Plan-bound Execution Identity infrastructure.
package planidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ErrInvalidCall is returned when the ActionCall validation fails.
var ErrInvalidCall = errors.New("plan identity: invalid call")

// ErrMissingSnapshotBinding is returned when the target snapshot binding is missing.
var ErrMissingSnapshotBinding = errors.New("plan identity: missing target snapshot binding")

// ErrNoSnapshotResolver is returned when no SnapshotResolver is provided.
var ErrNoSnapshotResolver = errors.New("plan identity: no SnapshotResolver")

// ErrSnapshotDigestMismatch is returned when the target snapshot digest doesn't match.
var ErrSnapshotDigestMismatch = errors.New("plan identity: target snapshot digest mismatch")

// ErrInvalidTargetSnapshot is returned when the target snapshot is invalid for the action.
var ErrInvalidTargetSnapshot = errors.New("plan identity: invalid target snapshot")

// ErrClusterIDMismatch is returned when the cluster ID in the snapshot doesn't match the identity.
var ErrClusterIDMismatch = errors.New("plan identity: cluster ID mismatch")

// ErrLocalUserNotPermitted is returned when a local user identity is used where only technical identities are allowed.
var ErrLocalUserNotPermitted = errors.New("plan identity: local-user identity not permitted")

// Resolver validates an ActionCall, resolves the TargetSnapshot, verifies its digest
// against the Plan-bound digest, and returns the ExecutionIdentity and resolved target.
// This replicates the Scale adapter's validateCall logic for shared use.
type Resolver struct {
	snapshots SnapshotResolver
}

// NewResolver creates a new Resolver with the given SnapshotResolver.
func NewResolver(snapshots SnapshotResolver) *Resolver {
	return &Resolver{snapshots: snapshots}
}

// ResolveCall validates the ActionCall, resolves the TargetSnapshot, verifies its digest
// against the Plan-bound digest, and returns the ExecutionIdentity and the resolved target.
// This is the shared implementation that both Web and Desktop runtimes must use.
func (r *Resolver) ResolveCall(ctx context.Context, call ActionCall) (ExecutionIdentity, target.TargetSnapshot, target.ResolvedTarget, error) {
	if err := call.Action.Validate(); err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("%w: action: %v", ErrInvalidCall, err)
	}
	if err := call.Identity.Validate(); err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("%w: identity: %v", ErrInvalidCall, err)
	}
	if call.Identity.Kind == plan.IdentityBindingLocalUser {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrLocalUserNotPermitted
	}
	if call.Identity.CredentialVersion == 0 {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, errors.New("plan identity: missing credential version")
	}

	targetBinding := call.Target
	if targetBinding.SnapshotRef == "" || targetBinding.SnapshotDigest == "" {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrMissingSnapshotBinding
	}

	if r.snapshots == nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrNoSnapshotResolver
	}

	snapshot, err := r.snapshots.ResolveSnapshot(ctx, targetBinding.SnapshotRef)
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: resolve target snapshot: %w", err)
	}

	raw, marshalErr := json.Marshal(snapshot.Canonical())
	if marshalErr != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: encode target snapshot: %w", marshalErr)
	}
	if digest := plan.Digest(raw); digest != targetBinding.SnapshotDigest {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrSnapshotDigestMismatch
	}

	if len(snapshot.Targets) != 1 {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	resolved := snapshot.Targets[0]
	identity := resolved.Identity
	if identity.ClusterID != call.Identity.ClusterID {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrClusterIDMismatch
	}

	execIdentity := ExecutionIdentity{
		ClusterID:                 call.Identity.ClusterID,
		PrincipalRef:              call.Identity.PrincipalRef,
		PrincipalRevision:         call.Identity.PrincipalRevision,
		CredentialBindingRef:      call.Identity.CredentialBindingRef,
		CredentialBindingRevision: call.Identity.CredentialBindingRevision,
		CredentialVersion:         call.Identity.CredentialVersion,
	}

	return execIdentity, snapshot, resolved, nil
}

// ActionCall is the minimal subset of engine.ActionCall needed for identity resolution.
type ActionCall struct {
	Action    plan.ActionRef
	Target    plan.TargetBinding
	Identity  plan.IdentityBinding
	CanonicalInputs []byte
}