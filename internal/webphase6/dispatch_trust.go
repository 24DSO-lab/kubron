// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// webDispatchTrustResolver composes the Lane D Autonomous trust resolver with the existing
// Web Plan-identity resolver for manual Plans. The same atomic boundary is used for both paths;
// manual Plans still use their committed snapshot/identity and never inherit Autonomous budget
// or trigger provenance.
type webDispatchTrustResolver struct {
	deploymentID string
	guard        *autonomy.DispatchGuard
	identities   *planidentity.Resolver
	autonomous   engine.DispatchTrustResolver
}

var _ engine.DispatchTrustResolver = webDispatchTrustResolver{}

func (r webDispatchTrustResolver) ResolveDispatchTrust(ctx context.Context, claim engine.Claim, step engine.Step, attempt engine.Attempt) (engine.DispatchTrust, error) {
	if claim.Plan.Payload.Autonomous != nil {
		if r.autonomous == nil {
			return engine.DispatchTrust{}, autonomy.ErrUnavailable
		}
		return r.autonomous.ResolveDispatchTrust(ctx, claim, step, attempt)
	}
	if r.guard == nil || r.identities == nil || r.deploymentID == "" || ctx.Err() != nil {
		return engine.DispatchTrust{}, autonomy.ErrUnavailable
	}
	p := claim.Plan
	if p.Validate() != nil || !p.Owner.Equal(claim.Run.Owner) || step.RunID != claim.Run.ID ||
		int(step.Ordinal) >= len(p.Payload.Operation.Actions) {
		return engine.DispatchTrust{}, engine.ErrIntegrity
	}
	action := p.Payload.Operation.Actions[step.Ordinal]
	if action.Action != step.Action {
		return engine.DispatchTrust{}, engine.ErrIntegrity
	}
	var identity *plan.IdentityBinding
	for i := range p.Payload.Identities {
		candidate := &p.Payload.Identities[i]
		if candidate.ClusterID == step.ClusterID && webIdentityBindingReference(*candidate) == step.IdentityBindingRef {
			identity = candidate
			break
		}
	}
	if identity == nil {
		return engine.DispatchTrust{}, engine.ErrIntegrity
	}
	call := engine.ActionCall{Owner: p.Owner, Action: step.Action, Target: p.Payload.Target, Identity: *identity}
	_, _, resolved, err := r.identities.ResolvePlanCall(ctx, p, call)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	profileID, profileRevision, err := singleDispatchProfile(p.Payload.Policy)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	targetID := resolved.Identity
	target := autonomy.TargetRef{
		ClusterID: targetID.ClusterID, APIGroup: targetID.Group, APIVersion: targetID.Version,
		Kind: targetID.Kind, APIResource: targetID.Resource, Namespace: targetID.Namespace,
		Name: targetID.Name, UID: targetID.UID,
	}
	trusted := autonomy.TrustedDispatch{
		Organization: p.Owner.OrganizationID, Cluster: targetID.ClusterID,
		ActionID: step.Action.ID, ActionVersion: step.Action.Version,
		Target: target, ProfileID: profileID, ProfileRevision: profileRevision,
	}
	proof, err := r.guard.Check(ctx, trusted)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	facts := autonomy.DispatchFacts{
		DeploymentID: r.deploymentID, Organization: trusted.Organization, Cluster: trusted.Cluster,
		ActionID: trusted.ActionID, ActionVersion: trusted.ActionVersion,
		Target: trusted.Target, ProfileID: trusted.ProfileID, ProfileRevision: trusted.ProfileRevision,
	}
	if err := facts.Validate(); err != nil {
		return engine.DispatchTrust{}, errors.Join(autonomy.ErrUnavailable, err)
	}
	return engine.DispatchTrust{Facts: facts, ExpectedControls: &proof}, nil
}

func singleDispatchProfile(policy plan.PolicyDecision) (string, uint64, error) {
	if policy.Version == plan.PolicyDecisionVersion {
		if len(policy.Profiles) != 1 || policy.Profiles[0].Ref == "" || policy.Profiles[0].Revision == 0 {
			return "", 0, autonomy.ErrUnavailable
		}
		return policy.Profiles[0].Ref, policy.Profiles[0].Revision, nil
	}
	if policy.ProfileRef == "" || policy.ProfileRevision == 0 {
		return "", 0, autonomy.ErrUnavailable
	}
	return policy.ProfileRef, policy.ProfileRevision, nil
}

func webIdentityBindingReference(identity plan.IdentityBinding) string {
	if identity.Kind == plan.IdentityBindingLocalUser {
		return identity.LocalUserID
	}
	return identity.CredentialBindingRef
}
