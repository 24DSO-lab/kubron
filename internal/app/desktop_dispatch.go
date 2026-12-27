// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	runfile "github.com/24DSO-lab/kubron/internal/run/filestore"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

const desktopDeploymentID = "desktop-local"

type desktopDispatchTrustResolver struct {
	deploymentID string
	identities   *planidentity.Resolver
	controls     interface {
		EvaluateKillSwitchControls(context.Context, autonomy.DispatchFacts, *autonomy.ControlsProof) (autonomy.ControlsProof, error)
	}
}

var _ engine.DispatchTrustResolver = desktopDispatchTrustResolver{}

func (r desktopDispatchTrustResolver) ResolveDispatchTrust(ctx context.Context, claim engine.Claim, step engine.Step, _ engine.Attempt) (engine.DispatchTrust, error) {
	if r.identities == nil || r.deploymentID == "" || ctx == nil || ctx.Err() != nil {
		return engine.DispatchTrust{}, autonomy.ErrUnavailable
	}
	// The Desktop trigger inbox/evidence verifier is deliberately not substituted with a
	// local-user or server identity. Autonomous provenance stays denied until its local
	// processor/receipt verifier is composed.
	if claim.Plan.Payload.Autonomous != nil || claim.Plan.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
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
	identity, err := desktopIdentityForStep(p, step.ClusterID, step.IdentityBindingRef)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	call := engine.ActionCall{Owner: p.Owner, Action: step.Action, Target: p.Payload.Target, Identity: identity}
	_, _, resolved, err := r.identities.ResolvePlanCall(ctx, p, call)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	profileID, profileRevision, err := desktopDispatchProfile(p.Payload.Policy)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	targetID := resolved.Identity
	trusted := autonomy.TrustedDispatch{
		Organization: p.Owner.OrganizationID, Cluster: targetID.ClusterID,
		ActionID: step.Action.ID, ActionVersion: step.Action.Version,
		Target: autonomy.TargetRef{ClusterID: targetID.ClusterID, APIGroup: targetID.Group, APIVersion: targetID.Version,
			Kind: targetID.Kind, APIResource: targetID.Resource, Namespace: targetID.Namespace, Name: targetID.Name, UID: targetID.UID},
		ProfileID: profileID, ProfileRevision: profileRevision,
	}
	facts := autonomy.DispatchFacts{
		DeploymentID: r.deploymentID, Organization: trusted.Organization, Cluster: trusted.Cluster,
		ActionID: trusted.ActionID, ActionVersion: trusted.ActionVersion, Target: trusted.Target,
		ProfileID: trusted.ProfileID, ProfileRevision: trusted.ProfileRevision,
	}
	if err := facts.Validate(); err != nil {
		return engine.DispatchTrust{}, errors.Join(autonomy.ErrUnavailable, err)
	}
	if r.controls == nil {
		return engine.DispatchTrust{}, autonomy.ErrControlsUnproven
	}
	proof, err := r.controls.EvaluateKillSwitchControls(ctx, facts, nil)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	return engine.DispatchTrust{Facts: facts, ExpectedControls: &proof}, nil
}

type desktopDispatchBoundaryTrust struct {
	graph        *phase3file.Store
	revalidator  *DesktopFactRevalidator
	identities   *planidentity.Resolver
	deploymentID string
}

var _ runfile.DispatchTrust = desktopDispatchBoundaryTrust{}

func (r desktopDispatchBoundaryTrust) ValidateDispatch(ctx context.Context, cmd runDomain.DispatchBoundaryCommand, _ time.Time, stopped bool) (runDomain.DispatchEvidence, error) {
	if r.graph == nil || r.graph.Coord == nil || r.graph.Plans == nil || r.graph.Controls == nil || r.revalidator == nil ||
		r.identities == nil || !r.graph.Coord.Held(ctx) || ctx.Err() != nil ||
		cmd.Autonomous || cmd.Facts.DeploymentID != r.deploymentID {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	owner := plan.OwnerScope{Kind: plan.OwnerKind(cmd.Owner.Kind), OrganizationID: cmd.Owner.OrganizationID, TeamID: cmd.Owner.TeamID}
	p, err := r.graph.Plans.GetPlan(ctx, owner, cmd.PlanID)
	if err != nil || p.Validate() != nil || !p.Owner.Equal(owner) || p.Digest != string(cmd.PlanDigest) ||
		p.Payload.Autonomous != nil || p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	if err := r.revalidator.ValidateForExecution(ctx, owner, p); err != nil {
		return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
	}
	if cmd.Facts.Organization != owner.OrganizationID || cmd.Facts.ActionID == "" || cmd.Facts.ActionVersion == 0 ||
		cmd.Facts.Cluster == "" || cmd.Facts.Target.ClusterID != cmd.Facts.Cluster {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	var action plan.ActionRef
	matches := 0
	for _, planned := range p.Payload.Operation.Actions {
		if planned.Action.ID == cmd.Facts.ActionID && planned.Action.Version == cmd.Facts.ActionVersion {
			action = planned.Action
			matches++
		}
	}
	if matches != 1 {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	identity, err := desktopDispatchIdentityForStep(ctx, r.graph.Runs, p, cmd)
	if err != nil {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	call := engine.ActionCall{Owner: p.Owner, Action: action, Target: p.Payload.Target, Identity: identity}
	_, _, resolved, err := r.identities.ResolvePlanCall(ctx, p, call)
	if err != nil {
		return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
	}
	targetID := resolved.Identity
	wantTarget := autonomy.TargetRef{ClusterID: targetID.ClusterID, APIGroup: targetID.Group, APIVersion: targetID.Version,
		Kind: targetID.Kind, APIResource: targetID.Resource, Namespace: targetID.Namespace, Name: targetID.Name, UID: targetID.UID}
	profileID, profileRevision, err := desktopDispatchProfile(p.Payload.Policy)
	if err != nil || wantTarget != cmd.Facts.Target || profileID != cmd.Facts.ProfileID || profileRevision != cmd.Facts.ProfileRevision {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	var proof autonomy.ControlsProof
	if cmd.ExpectedControls != nil {
		proof, err = r.graph.Controls.EvaluateKillSwitchControls(ctx, cmd.Facts, cmd.ExpectedControls)
		if err != nil {
			return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
		}
	} else if cmd.Autonomous {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	if stopped {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	fence, err := r.graph.Coord.Current(ctx)
	if err != nil || fence == 0 {
		return runDomain.DispatchEvidence{}, runDomain.ErrDispatchDenied
	}
	return runDomain.DispatchEvidence{ControlsProof: proof, OrganizationFence: fence}, nil
}

type desktopDispatchStepReader interface {
	GetStep(context.Context, runDomain.OwnerScope, runDomain.StepID) (runDomain.Step, error)
}

// desktopDispatchIdentityForStep independently binds the dispatch to the immutable Run
// manifest entry. The Plan's cluster identity alone is insufficient: the Step's exact
// binding reference is part of the committed execution identity.
func desktopDispatchIdentityForStep(ctx context.Context, steps desktopDispatchStepReader, p plan.Plan,
	cmd runDomain.DispatchBoundaryCommand) (plan.IdentityBinding, error) {
	if ctx == nil || ctx.Err() != nil || steps == nil || !p.Owner.Equal(cmd.Owner) ||
		cmd.RunID == "" || cmd.StepID == "" || cmd.Facts.ActionID == "" ||
		cmd.Facts.ActionVersion == 0 || cmd.Facts.Cluster == "" {
		return plan.IdentityBinding{}, runDomain.ErrDispatchDenied
	}
	step, err := steps.GetStep(ctx, cmd.Owner, cmd.StepID)
	if err != nil || !step.Owner().Equal(cmd.Owner) || step.RunID() != cmd.RunID ||
		step.ActionID() != cmd.Facts.ActionID || step.ActionVersion() != cmd.Facts.ActionVersion ||
		step.ClusterID() != cmd.Facts.Cluster || step.IdentityBindingRef() == "" {
		return plan.IdentityBinding{}, runDomain.ErrDispatchDenied
	}
	identity, err := desktopIdentityForStep(p, cmd.Facts.Cluster, step.IdentityBindingRef())
	if err != nil {
		return plan.IdentityBinding{}, runDomain.ErrDispatchDenied
	}
	return identity, nil
}

func desktopIdentityForStep(p plan.Plan, clusterID, bindingRef string) (plan.IdentityBinding, error) {
	var found plan.IdentityBinding
	matches := 0
	for _, candidate := range p.Payload.Identities {
		if candidate.ClusterID != clusterID {
			continue
		}
		if bindingRef != "" && desktopIdentityBindingReference(candidate) != bindingRef {
			continue
		}
		found = candidate
		matches++
	}
	if matches != 1 || found.Validate() != nil {
		return plan.IdentityBinding{}, plan.ErrConflict
	}
	return found, nil
}

func desktopIdentityBindingReference(identity plan.IdentityBinding) string {
	if identity.Kind == plan.IdentityBindingLocalUser {
		return identity.LocalUserID
	}
	return identity.CredentialBindingRef
}

func desktopDispatchProfile(policy plan.PolicyDecision) (string, uint64, error) {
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

// desktopManualBudget is intentionally inert for manual Plans. The Engine never asks it
// to reserve a manual Attempt; Autonomous Plans are denied by the trust resolver above.
type desktopManualBudget struct{}

var _ engine.BudgetLifecycle = desktopManualBudget{}

func (desktopManualBudget) ReserveAttempt(context.Context, engine.AttemptBudgetRequest) ([]guardrails.ReservationKey, error) {
	return nil, autonomy.ErrUnavailable
}

func (desktopManualBudget) SettleAttempt(context.Context, engine.AttemptBudgetSettlement) error {
	return nil
}
