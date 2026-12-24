// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type AutonomousCompositionDeps struct {
	Catalog             *actioncatalog.Catalog
	Broker              *credential.Service
	ExecutionIdentities *identity.Service
	ProcessorPrincipals map[string]string
}

// NewRunRuntimeComposition wires the same PostgreSQL Store into the atomic dispatch boundary,
// Critical Audit trust, Controls preflight, Lane B Budget ledger and, when explicitly configured,
// the trusted Autonomous evidence source. The Action allowlist remains independent and empty.
func NewRunRuntimeComposition(pg *pgstore.Store, deploymentID, auditOrganizationID string,
	autonomous ...AutonomousCompositionDeps) (app.RunRuntimeComposition, error) {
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
	attemptBudget, err := domainrepo.NewAttemptBudget(pg.BudgetRepositories(), planAttemptChargeResolver{})
	if err != nil {
		return app.RunRuntimeComposition{}, err
	}
	autonomousTrust := dispatchTrustResolver{deploymentID: deploymentID, guard: guard}
	if len(autonomous) > 1 {
		return app.RunRuntimeComposition{}, errors.New("Phase 6 dispatch composition accepts one autonomous dependency set")
	}
	var evidence securitygate.AutonomousEvidenceSource
	if len(autonomous) == 1 {
		evidence, err = composeAutonomousEvidence(pg, deploymentID, autonomous[0])
		if err != nil {
			return app.RunRuntimeComposition{}, err
		}
	}
	trustFactory := func(identities *planidentity.Resolver) engine.DispatchTrustResolver {
		return webDispatchTrustResolver{
			deploymentID: deploymentID, guard: guard, identities: identities, autonomous: autonomousTrust,
		}
	}
	return app.RunRuntimeComposition{
		Boundary: boundary, Trust: autonomousTrust, TrustFactory: trustFactory,
		Budget:             selectiveBudgetLifecycle{inner: attemptBudget, plans: plans},
		AutonomousEvidence: evidence,
	}, nil
}

func composeAutonomousEvidence(pg *pgstore.Store, deploymentID string, d AutonomousCompositionDeps) (securitygate.AutonomousEvidenceSource, error) {
	if len(d.ProcessorPrincipals) == 0 {
		return nil, nil
	}
	if pg == nil || d.Catalog == nil || d.Broker == nil || d.ExecutionIdentities == nil || deploymentID == "" {
		return nil, errors.New("Phase 6 evidence composition requires catalog, broker, execution identities and deployment identity")
	}
	verifier, err := NewPostgresAutonomousProcessingVerifier(pg, d.ProcessorPrincipals)
	if err != nil {
		return nil, err
	}
	manager := k8s.NewManager()
	objects, err := NewPlanBoundPrincipalTargetReader(PlanBoundPrincipalTargetReaderDeps{
		Identities: d.ExecutionIdentities, Credentials: d.Broker, Broker: d.Broker, Connections: manager,
	})
	if err != nil {
		return nil, err
	}
	owners := store.NewTargetOwnership(store.FromPostgres(pg))
	targets, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{Snapshots: pg, Owners: owners, Objects: objects})
	if err != nil {
		return nil, err
	}
	facts, err := app.NewWebAutonomousFactsResolver(pg, d.Catalog, deploymentID)
	if err != nil {
		return nil, err
	}
	trusted := planidentity.NewTrustedResolver(d.ExecutionIdentities, d.Broker)
	clients := planidentity.NewClientProvider(manager, d.Broker, trusted)
	preconditions, err := NewPlanBoundActionPreconditions(scale.NewScaleAdapter(clients, pg), time.Now)
	if err != nil {
		return nil, err
	}
	return NewPostgresAutonomousEvidenceSource(PostgresAutonomousEvidenceDeps{
		Receipts: verifier, Ingress: &trigger.Ingress{Registry: pg.TriggerBackend(), Inbox: pg.TriggerBackend()},
		Targets: targets, Facts: facts, Preconditions: preconditions, Rollouts: pg.AutonomyControls().Rollouts, Clock: time.Now,
	})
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
