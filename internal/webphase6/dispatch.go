// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// NewRunRuntimeComposition wires the same PostgreSQL Store into the atomic dispatch boundary,
// Critical Audit trust, Controls preflight and the Lane B Budget ledger. The Autonomous evidence
// source and attempt charge resolver remain deliberately unavailable until trusted trigger/target/
// identity facts and a concrete receipt-to-Plan/Run processor are composed. Plan Budget
// canonicalization and transaction-bound Run-level reservations are implemented, but this does
// not authorize dispatch. Autonomous dispatch therefore fails closed; the production Action
// allowlist remains empty.
func NewRunRuntimeComposition(pg *pgstore.Store, deploymentID, auditOrganizationID string) (app.RunRuntimeComposition, error) {
	if pg == nil {
		return app.RunRuntimeComposition{}, errors.New("Phase 6 dispatch composition requires PostgreSQL")
	}
	if deploymentID == "" || auditOrganizationID == "" {
		return app.RunRuntimeComposition{}, nil // fail closed: Engine blocks Autonomous Plans without the atomic boundary
	}
	if auditOrganizationID != pg.OrgID() {
		return app.RunRuntimeComposition{}, errors.New("Phase 6 audit Organization must match the server PostgreSQL Organization")
	}
	plans, err := pg.PlanRepository()
	if err != nil {
		return app.RunRuntimeComposition{}, err
	}
	boundary, err := pg.DispatchBoundaryRepository(pgstore.DispatchBoundaryConfig{
		Plans: plans, Budgets: pg.BudgetRepositories(),
		AuditTrust: pgstore.DispatchAuditTrust{DeploymentOrganizationID: auditOrganizationID},
	})
	if err != nil {
		return app.RunRuntimeComposition{}, err
	}
	guard, err := autonomy.NewDispatchGuard(deploymentID, pg.AutonomyControls().Reader)
	if err != nil {
		return app.RunRuntimeComposition{}, err
	}
	attemptBudget, err := domainrepo.NewAttemptBudget(pg.BudgetRepositories(), unavailableAttemptChargeResolver{})
	if err != nil {
		return app.RunRuntimeComposition{}, err
	}
	autonomousTrust := dispatchTrustResolver{deploymentID: deploymentID, guard: guard}
	trustFactory := func(identities *planidentity.Resolver) engine.DispatchTrustResolver {
		return webDispatchTrustResolver{
			deploymentID: deploymentID, guard: guard, identities: identities, autonomous: autonomousTrust,
		}
	}
	return app.RunRuntimeComposition{
		Boundary: boundary, Trust: autonomousTrust, TrustFactory: trustFactory,
		Budget: selectiveBudgetLifecycle{inner: attemptBudget, plans: plans},
		// Nil is deliberate and fail-closed. It must not be replaced with trigger/request facts.
		AutonomousEvidence: nil,
	}, nil
}

type dispatchTrustResolver struct {
	deploymentID string
	guard        *autonomy.DispatchGuard
}

func (r dispatchTrustResolver) ResolveDispatchTrust(ctx context.Context, claim engine.Claim, step engine.Step, attempt engine.Attempt) (engine.DispatchTrust, error) {
	provenance := claim.Plan.Payload.Autonomous
	if provenance == nil {
		return engine.DispatchTrust{}, nil
	}
	if r.guard == nil || provenance.DeploymentID != r.deploymentID ||
		provenance.Source.OrganizationID != claim.Plan.Owner.OrganizationID ||
		provenance.Action.ID != step.Action.ID || provenance.Action.Version != step.Action.Version ||
		provenance.Target.ClusterID != step.ClusterID || len(claim.Plan.Payload.Policy.Profiles) != 1 {
		return engine.DispatchTrust{}, autonomy.ErrUnavailable
	}
	profile := claim.Plan.Payload.Policy.Profiles[0]
	trusted := autonomy.TrustedDispatch{
		Organization: claim.Plan.Owner.OrganizationID, Cluster: provenance.Target.ClusterID,
		ActionID: provenance.Action.ID, ActionVersion: provenance.Action.Version,
		Target: provenance.Target, ProfileID: profile.Ref, ProfileRevision: profile.Revision,
	}
	proof, err := r.guard.Check(ctx, trusted)
	if err != nil {
		return engine.DispatchTrust{}, err
	}
	facts := autonomy.DispatchFacts{
		DeploymentID: r.deploymentID, Organization: trusted.Organization, Cluster: trusted.Cluster,
		ActionID: trusted.ActionID, ActionVersion: trusted.ActionVersion,
		ActionOwnerOrganization: trusted.ActionOwnerOrganization, Target: trusted.Target,
		ProfileID: trusted.ProfileID, ProfileRevision: trusted.ProfileRevision,
	}
	return engine.DispatchTrust{Facts: facts, ExpectedControls: &proof, Autonomous: true}, nil
}

type unavailableAttemptChargeResolver struct{}

// ResolveAttemptReservation remains fail-closed until a trusted Lane E resolver can derive
// attempt charges from the committed Plan and fresh execution facts.
func (unavailableAttemptChargeResolver) ResolveAttemptReservation(context.Context, engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error) {
	return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
}

// selectiveBudgetLifecycle keeps the Lane B Budget lifecycle scoped to Autonomous Plans. Manual
// CreateRun retains its Phase 5 behavior even though the shared Engine has an atomic boundary.
type selectiveBudgetLifecycle struct {
	inner engine.BudgetLifecycle
	plans engine.CommittedPlanRepository
}

func (b selectiveBudgetLifecycle) ReserveAttempt(ctx context.Context, req engine.AttemptBudgetRequest) ([]guardrails.ReservationKey, error) {
	if req.Plan.Payload.Autonomous == nil {
		return nil, nil
	}
	return b.inner.ReserveAttempt(ctx, req)
}

func (b selectiveBudgetLifecycle) SettleAttempt(ctx context.Context, settlement engine.AttemptBudgetSettlement) error {
	committed, err := b.plans.GetPlan(ctx, settlement.Owner, settlement.PlanID)
	if err != nil {
		return err
	}
	if committed.Payload.Autonomous == nil {
		return nil
	}
	return b.inner.SettleAttempt(ctx, settlement)
}
