// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	runfile "github.com/24DSO-lab/kubron/internal/run/filestore"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

const desktopDeploymentID = "desktop-local"

type desktopDispatchTrustResolver struct {
	deploymentID       string
	identities         *planidentity.Resolver
	coord              desktopDispatchFence
	controls           desktopDispatchControls
	autonomousEvidence securitygate.AutonomousEvidenceSource
}

type desktopDispatchFence interface {
	Held(context.Context) bool
	WithExclusive(context.Context, func(context.Context) error) error
}

type desktopDispatchControls interface {
	EvaluateKillSwitchControls(context.Context, autonomy.DispatchFacts, *autonomy.ControlsProof) (autonomy.ControlsProof, error)
	EvaluateDispatchControls(context.Context, autonomy.DispatchFacts, *autonomy.ControlsProof) (autonomy.ControlsProof, error)
}

// desktopDispatchControlsProof obtains the complete proof required by the selected dispatch
// mode. Autonomous dispatch includes the Rollout revision; manual dispatch checks Kill Switches
// only. The Autonomous preflight runs under the shared revision fence, and the atomic boundary
// re-evaluates the same proof while it already holds that fence.
func desktopDispatchControlsProof(ctx context.Context, coord desktopDispatchFence, controls desktopDispatchControls,
	facts autonomy.DispatchFacts, autonomous bool) (autonomy.ControlsProof, error) {
	if ctx == nil || ctx.Err() != nil || controls == nil {
		return autonomy.ControlsProof{}, autonomy.ErrControlsUnproven
	}
	if !autonomous {
		return controls.EvaluateKillSwitchControls(ctx, facts, nil)
	}
	if coord == nil {
		return autonomy.ControlsProof{}, autonomy.ErrControlsUnproven
	}
	if coord.Held(ctx) {
		return controls.EvaluateDispatchControls(ctx, facts, nil)
	}
	var proof autonomy.ControlsProof
	err := coord.WithExclusive(ctx, func(locked context.Context) error {
		var evalErr error
		proof, evalErr = controls.EvaluateDispatchControls(locked, facts, nil)
		return evalErr
	})
	return proof, err
}

var _ engine.DispatchTrustResolver = desktopDispatchTrustResolver{}

func (r desktopDispatchTrustResolver) ResolveDispatchTrust(ctx context.Context, claim engine.Claim, step engine.Step, _ engine.Attempt) (engine.DispatchTrust, error) {
	if r.identities == nil || r.deploymentID == "" || ctx == nil || ctx.Err() != nil {
		return engine.DispatchTrust{}, autonomy.ErrUnavailable
	}
	p := claim.Plan
	isAutonomous := p.Payload.Autonomous != nil || p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous
	if isAutonomous {
		if r.autonomousEvidence == nil || p.Payload.Autonomous == nil ||
			p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous {
			return engine.DispatchTrust{}, autonomy.ErrUnavailable
		}
		evidence, err := r.autonomousEvidence.ResolveAutonomousEvidence(ctx, securitygate.AutonomousEvidenceRequest{
			Owner: p.Owner, Plan: p, RunID: claim.Run.ID, StepID: step.ID, Action: step.Action,
			ClusterID: step.ClusterID, BeforeDispatch: true,
		})
		if err != nil {
			return engine.DispatchTrust{}, errors.Join(autonomy.ErrUnavailable, err)
		}
		profileID, profileRevision, err := desktopDispatchProfile(p.Payload.Policy)
		if err != nil {
			return engine.DispatchTrust{}, err
		}
		facts := autonomy.DispatchFacts{
			DeploymentID: evidence.DeploymentID, Organization: p.Owner.OrganizationID,
			Cluster: evidence.Target.ClusterID, ActionID: step.Action.ID, ActionVersion: step.Action.Version,
			Target: evidence.Target, ProfileID: profileID, ProfileRevision: profileRevision,
		}
		if err := facts.Validate(); err != nil || !evidence.ClusterOwned || !evidence.TargetOwned ||
			evidence.Target != p.Payload.Autonomous.Target {
			return engine.DispatchTrust{}, autonomy.ErrControlsUnproven
		}
		if r.controls == nil {
			return engine.DispatchTrust{}, autonomy.ErrControlsUnproven
		}
		proof, err := desktopDispatchControlsProof(ctx, r.coord, r.controls, facts, true)
		if err != nil {
			return engine.DispatchTrust{}, err
		}
		return engine.DispatchTrust{Facts: facts, ExpectedControls: &proof, Autonomous: true}, nil
	}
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
	proof, err := desktopDispatchControlsProof(ctx, r.coord, r.controls, facts, false)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	return engine.DispatchTrust{Facts: facts, ExpectedControls: &proof}, nil
}

type desktopDispatchBoundaryTrust struct {
	graph              *phase3file.Store
	revalidator        *DesktopFactRevalidator
	identities         *planidentity.Resolver
	deploymentID       string
	autonomousEvidence securitygate.AutonomousEvidenceSource
}

var _ runfile.DispatchTrust = desktopDispatchBoundaryTrust{}

func desktopDispatchDenied(reason string, cause error) error {
	if cause != nil {
		return fmt.Errorf("%w: %s: %w", runDomain.ErrDispatchDenied, reason, cause)
	}
	return fmt.Errorf("%w: %s", runDomain.ErrDispatchDenied, reason)
}

func (r desktopDispatchBoundaryTrust) ValidateDispatch(ctx context.Context, cmd runDomain.DispatchBoundaryCommand, committedStep runDomain.Step, _ time.Time, stopped bool) (runDomain.DispatchEvidence, error) {
	if r.graph == nil || r.graph.Coord == nil || r.graph.Plans == nil || r.graph.Controls == nil ||
		r.identities == nil || !r.graph.Coord.Held(ctx) || ctx.Err() != nil ||
		cmd.Facts.DeploymentID != r.deploymentID {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("dispatch dependencies, revision fence, or deployment identity unavailable", nil)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerKind(cmd.Owner.Kind), OrganizationID: cmd.Owner.OrganizationID, TeamID: cmd.Owner.TeamID}
	p, err := r.graph.Plans.GetPlan(ctx, owner, cmd.PlanID)
	if err != nil {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("committed Plan unavailable", err)
	}
	if p.Validate() != nil || !p.Owner.Equal(owner) || p.Digest != string(cmd.PlanDigest) {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("committed Plan identity or digest mismatch", nil)
	}
	if cmd.Autonomous {
		if p.Payload.Autonomous == nil || p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous ||
			r.autonomousEvidence == nil || !cmd.RequireBudget || r.revalidator == nil {
			return runDomain.DispatchEvidence{}, desktopDispatchDenied("Autonomous dispatch prerequisites are incomplete", nil)
		}
		if err := r.revalidator.ValidateForExecution(ctx, owner, p); err != nil {
			return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
		}
	} else {
		if p.Payload.Autonomous != nil || p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous || r.revalidator == nil {
			return runDomain.DispatchEvidence{}, desktopDispatchDenied("manual dispatch has Autonomous provenance or no revalidator", nil)
		}
		if err := r.revalidator.ValidateForExecution(ctx, owner, p); err != nil {
			return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
		}
	}
	if cmd.Facts.Organization != owner.OrganizationID || cmd.Facts.ActionID == "" || cmd.Facts.ActionVersion == 0 ||
		cmd.Facts.Cluster == "" || cmd.Facts.Target.ClusterID != cmd.Facts.Cluster {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("dispatch facts are incomplete or inconsistent", nil)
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
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("dispatch Action is not uniquely present in committed Plan", nil)
	}
	identity, err := desktopDispatchIdentityForStep(committedStep, p, cmd)
	if err != nil {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("Run Step identity binding does not match committed Plan", err)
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
	if err != nil {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("committed Plan policy profile is invalid", err)
	}
	if wantTarget != cmd.Facts.Target || profileID != cmd.Facts.ProfileID || profileRevision != cmd.Facts.ProfileRevision {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("dispatch target or profile facts differ from committed Plan", nil)
	}
	if cmd.Autonomous {
		evidence, evidenceErr := r.autonomousEvidence.ResolveAutonomousEvidence(ctx, securitygate.AutonomousEvidenceRequest{
			Owner: owner, Plan: p, RunID: string(cmd.RunID), StepID: string(cmd.StepID), Action: action,
			ClusterID: cmd.Facts.Cluster, BeforeDispatch: true,
		})
		if evidenceErr != nil {
			return runDomain.DispatchEvidence{}, desktopDispatchDenied("Autonomous evidence revalidation failed", evidenceErr)
		}
		if !evidence.ClusterOwned || !evidence.TargetOwned || evidence.Target != p.Payload.Autonomous.Target ||
			evidence.DeploymentID != cmd.Facts.DeploymentID || evidence.PrincipalRef != identity.PrincipalRef ||
			evidence.PrincipalRevision != identity.PrincipalRevision ||
			evidence.CredentialBindingRef != identity.CredentialBindingRef ||
			evidence.CredentialBindingRevision != identity.CredentialBindingRevision {
			return runDomain.DispatchEvidence{}, desktopDispatchDenied("Autonomous evidence does not match committed target or execution identity", nil)
		}
	}
	var proof autonomy.ControlsProof
	if cmd.ExpectedControls != nil {
		if cmd.Autonomous {
			proof, err = r.graph.Controls.EvaluateDispatchControls(ctx, cmd.Facts, cmd.ExpectedControls)
		} else {
			proof, err = r.graph.Controls.EvaluateKillSwitchControls(ctx, cmd.Facts, cmd.ExpectedControls)
		}
		if err != nil {
			return runDomain.DispatchEvidence{}, errors.Join(runDomain.ErrDispatchDenied, err)
		}
	} else if cmd.Autonomous {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("Autonomous dispatch has no expected controls proof", nil)
	}
	if stopped {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("Rollout Stop Criteria is active", nil)
	}
	fence, err := r.graph.Coord.Current(ctx)
	if err != nil || fence == 0 {
		return runDomain.DispatchEvidence{}, desktopDispatchDenied("organization revision fence is unavailable", err)
	}
	return runDomain.DispatchEvidence{ControlsProof: proof, OrganizationFence: fence}, nil
}

// desktopDispatchIdentityForStep binds dispatch to the immutable Run manifest entry
// already read by the atomic repository while holding its Run/Step transaction lock.
func desktopDispatchIdentityForStep(step runDomain.Step, p plan.Plan, cmd runDomain.DispatchBoundaryCommand) (plan.IdentityBinding, error) {
	if !step.Owner().Equal(cmd.Owner) || step.RunID() != cmd.RunID ||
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
