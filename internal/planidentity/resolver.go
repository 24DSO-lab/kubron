// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/target"
)

var (
	ErrInvalidCall            = errors.New("plan identity: invalid action call")
	ErrMissingSnapshotBinding = errors.New("plan identity: missing target snapshot binding")
	ErrNoSnapshotResolver     = errors.New("plan identity: no target snapshot resolver")
	ErrNoClusterOwnerResolver = errors.New("plan identity: no cluster owner resolver")
	ErrNoGrantEvaluator       = errors.New("plan identity: no grant evaluator")
	ErrSnapshotDigestMismatch = errors.New("plan identity: target snapshot digest mismatch")
	ErrInvalidTargetSnapshot  = errors.New("plan identity: invalid target snapshot")
	ErrClusterIDMismatch      = errors.New("plan identity: target cluster mismatch")
	ErrLocalUserNotPermitted  = errors.New("plan identity: local-user identity not permitted")
)

type Resolver struct {
	snapshots    SnapshotResolver
	identities   TrustedIdentityResolver
	clusterOwner ClusterOwnerResolver
	grants       authorization.Evaluator
}

func NewResolver(snapshots SnapshotResolver, identities TrustedIdentityResolver,
	clusterOwner ClusterOwnerResolver, grants authorization.Evaluator) *Resolver {
	return &Resolver{snapshots: snapshots, identities: identities, clusterOwner: clusterOwner, grants: grants}
}

// ResolvePlanCall validates the call against a committed immutable Plan, resolves its exact
// snapshot, verifies the snapshot digest and target identity, then resolves current identity records.
func (r *Resolver) ResolvePlanCall(ctx context.Context, committed plan.Plan, call engine.ActionCall) (ExecutionIdentity, target.TargetSnapshot, target.ResolvedTarget, error) {
	if committed.Validate() != nil || call.Owner != committed.Owner || call.Action != (plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}) ||
		call.Target.Validate() != nil || call.Identity.Validate() != nil || call.Identity.Kind == plan.IdentityBindingLocalUser ||
		call.Identity.CredentialVersion == 0 {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidCall
	}
	if !sameTargetBinding(committed.Payload.Target, call.Target) {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidCall
	}
	if len(committed.Payload.Operation.Actions) != 1 || committed.Payload.Operation.Actions[0].Action != call.Action {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidCall
	}
	foundIdentity := false
	for _, binding := range committed.Payload.Identities {
		if binding.ClusterID == call.Identity.ClusterID && binding == call.Identity {
			foundIdentity = true
			break
		}
	}
	if !foundIdentity || call.Identity.ClusterID == "" {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidCall
	}
	if call.Target.SnapshotRef == "" || call.Target.SnapshotDigest == "" {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrMissingSnapshotBinding
	}
	if r == nil || r.snapshots == nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrNoSnapshotResolver
	}
	if r.clusterOwner == nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrNoClusterOwnerResolver
	}
	if r.grants == nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrNoGrantEvaluator
	}
	if r.identities == nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrIdentityResolverUnavailable
	}

	snapshot, err := r.snapshots.ResolveSnapshot(ctx, call.Target.SnapshotRef)
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: resolve snapshot: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("%w: %v", ErrInvalidTargetSnapshot, err)
	}
	if snapshot.ID != call.Target.SnapshotRef ||
		(call.Target.TargetGroupID != "" && (snapshot.GroupID != call.Target.TargetGroupID || snapshot.GroupRevision != call.Target.TargetGroupRevision)) {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	raw, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: encode snapshot: %w", err)
	}
	if plan.Digest(raw) != call.Target.SnapshotDigest {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrSnapshotDigestMismatch
	}
	if len(snapshot.Targets) != 1 {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	if !snapshotOwnerMatchesPlan(snapshot.Owner, committed.Owner) {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	expectedClusterOwner, err := snapshotClusterOwner(snapshot, call.Identity.ClusterID)
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	currentClusterOwner, err := r.clusterOwner.ResolveClusterOwner(ctx, call.Identity.ClusterID)
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: resolve current cluster owner: %w", err)
	}
	currentOwnerScope, err := currentClusterOwner.Scope()
	if err != nil || currentOwnerScope != expectedClusterOwner {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}

	resolved := snapshot.Targets[0]
	targetID := resolved.Identity
	if targetID.ClusterID != call.Identity.ClusterID {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrClusterIDMismatch
	}
	if targetID.Group != "apps" || targetID.Version != "v1" || targetID.Kind != "Deployment" || targetID.Resource != "deployments" ||
		targetID.Namespace == "" || targetID.Name == "" || targetID.UID == "" {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrInvalidTargetSnapshot
	}
	principal, err := r.identities.ResolvePlanIdentity(ctx, committed.Owner, call.Identity)
	if err != nil {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, fmt.Errorf("plan identity: resolve trusted identity: %w", err)
	}
	if !principal.IsTechnical() || !principalSelectorMatches(principal, call.Identity.PrincipalRef) {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrIdentityMismatch
	}
	grant, err := r.grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{
		Principal: principal, OperationID: committed.Payload.Operation.Operation.ID, ActionID: call.Action.ID,
		Target: authorization.TargetRef{
			ClusterID: targetID.ClusterID, Group: targetID.Group, Version: targetID.Version,
			Resource: targetID.Resource, Namespace: targetID.Namespace, Name: targetID.Name, UID: targetID.UID,
		},
	})
	if err != nil || !grant.Granted || !grantDecisionMatchesPlan(grant, committed.Payload.Revisions, call.Identity.PrincipalRevision) {
		return ExecutionIdentity{}, target.TargetSnapshot{}, target.ResolvedTarget{}, ErrIdentityMismatch
	}

	execIdentity := ExecutionIdentity{
		Owner:                     committed.Owner,
		ClusterID:                 call.Identity.ClusterID,
		PrincipalRef:              call.Identity.PrincipalRef,
		PrincipalRevision:         call.Identity.PrincipalRevision,
		CredentialBindingRef:      call.Identity.CredentialBindingRef,
		CredentialBindingRevision: call.Identity.CredentialBindingRevision,
		CredentialVersion:         call.Identity.CredentialVersion,
	}
	return execIdentity, snapshot, resolved, nil
}

func principalSelectorMatches(principal identity.PrincipalRef, selector string) bool {
	if !principal.IsTechnical() || selector == "" {
		return false
	}
	raw := string(principal.Kind) + "\x00" + principal.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw)) == selector

}

// grantDecisionMatchesPlan prevents an active but changed/replaced grant from silently
// authorizing a Plan committed against a different Grant or delegation revision.
func grantDecisionMatchesPlan(decision authorization.GrantDecision, vector plan.RevisionVector, principalRevision uint64) bool {
	if principalRevision == 0 || decision.PrincipalRevision != principalRevision {
		return false
	}
	expectedGrants := make(map[string]uint64)
	expectedDelegations := make(map[string]uint64)
	for _, item := range vector.Items {
		switch item.Domain {
		case "grant", "authorization-grant":
			expectedGrants[item.Ref] = item.Value
		case "delegation", "authorization-delegation":
			expectedDelegations[item.Ref] = item.Value
		}
	}
	if len(decision.GrantIDs) != len(decision.GrantRevisions) || len(decision.GrantIDs) != len(expectedGrants) {
		return false
	}
	for i, id := range decision.GrantIDs {
		if expectedGrants[id] == 0 || expectedGrants[id] != decision.GrantRevisions[i] {
			return false
		}
		delete(expectedGrants, id)
	}
	if len(expectedGrants) != 0 {
		return false
	}
	if decision.DelegationID == "" {
		return decision.DelegationRevision == 0 && len(expectedDelegations) == 0
	}
	if len(expectedDelegations) != 1 || expectedDelegations[decision.DelegationID] != decision.DelegationRevision ||
		decision.DelegationRevision == 0 {
		return false
	}
	return true
}

func sameTargetBinding(a, b plan.TargetBinding) bool { return a == b }

func snapshotClusterOwner(snapshot target.TargetSnapshot, clusterID string) (target.OwnerScope, error) {
	var found target.OwnerScope
	matches := 0
	for _, observation := range snapshot.Owners {
		if observation.ClusterID != clusterID {
			continue
		}
		matches++
		found = observation.Owner
	}
	if matches != 1 || found.Validate() != nil {
		return target.OwnerScope{}, ErrInvalidTargetSnapshot
	}
	return found, nil
}

func snapshotOwnerMatchesPlan(owner target.OwnerScope, planOwner plan.OwnerScope) bool {
	// TargetSnapshot.Owner is the Target Group owner, not the Kubernetes Cluster owner.
	// Keep the Plan bound to its Target Group owner; Cluster Owner is resolved independently below.
	if owner.OrgID != planOwner.OrganizationID {
		return false
	}
	switch planOwner.Kind {
	case plan.OwnerOrganization:
		return owner.Kind == target.OwnerOrganization && owner.TeamID == ""
	case plan.OwnerTeam:
		return owner.Kind == target.OwnerTeam && owner.TeamID == planOwner.TeamID
	default:
		return false
	}
}
