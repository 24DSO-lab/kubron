// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type webWorkerSnapshots struct{ pg *pgstore.Store }

func (r webWorkerSnapshots) ResolveSnapshot(ctx context.Context, id string) (target.TargetSnapshot, error) {
	if r.pg == nil || ctx.Err() != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	return r.pg.ResolveSnapshot(ctx, id)
}

type webWorkerAuthorizationOwners struct {
	clusters interface {
		Get(string) (*k8s.ClusterMeta, error)
	}
	owners target.OwnershipResolver
}

func (r webWorkerAuthorizationOwners) ResolveTargetFacts(ctx context.Context, ref authorization.TargetRef) (authorization.TargetFacts, error) {
	if ctx.Err() != nil || r.clusters == nil || r.owners == nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, ref.ClusterID)
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrNotFound
	}
	meta, err := r.clusters.Get(ref.ClusterID)
	if err != nil || meta == nil || meta.ID != ref.ClusterID {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	scope, err := owner.Scope()
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	var kind identity.OwnerKind
	switch scope.Kind {
	case target.OwnerOrganization:
		kind = identity.OwnerOrganization
	case target.OwnerTeam:
		kind = identity.OwnerTeam
	default:
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	return authorization.TargetFacts{OrgID: owner.OrgID, OwnerKind: kind, TeamID: owner.TeamID, Environment: meta.Environment}, nil
}

// NewWebPlanBoundRunRuntime composes the production Web Worker with the same trusted identity
// and credential services used by the broker. Web production composition enables the exact
// Plan-bound Scale adapter; Autonomous dispatch still requires the complete Phase 6 evidence gates.
func NewWebPlanBoundRunRuntime(pg *pgstore.Store, catalog *actioncatalog.Catalog, broker *credential.Service,
	identities *identity.Service, tuning RunRuntimeTuning) (*RunRuntime, error) {
	return NewWebPlanBoundRunRuntimeWithComposition(pg, catalog, broker, identities, tuning, RunRuntimeComposition{})
}

// NewWebPlanBoundRunRuntimeWithComposition injects the server-owned Phase 6 dispatch boundary
// without changing the existing Web identity/credential composition.
func NewWebPlanBoundRunRuntimeWithComposition(pg *pgstore.Store, catalog *actioncatalog.Catalog, broker *credential.Service,
	identities *identity.Service, tuning RunRuntimeTuning, composition RunRuntimeComposition) (*RunRuntime, error) {
	if pg == nil || catalog == nil || broker == nil || identities == nil {
		return nil, errors.New("run engine runtime: PostgreSQL, catalog, credential broker and identity service are required")
	}
	return newWebPlanBoundRunRuntimeWithComposition(pg, catalog, broker, identities, nil, tuning, composition)
}

type webPlanBoundCredentialBroker interface {
	credential.Broker
	planidentity.PrincipalCredentialLister
}

func newWebPlanBoundRunRuntime(pg *pgstore.Store, catalog *actioncatalog.Catalog, broker *credential.Service,
	identities *identity.Service, registry *production.Registry, tuning RunRuntimeTuning) (*RunRuntime, error) {
	return newWebPlanBoundRunRuntimeWithComposition(pg, catalog, broker, identities, registry, tuning, RunRuntimeComposition{})
}

func newWebPlanBoundRunRuntimeWithComposition(pg *pgstore.Store, catalog *actioncatalog.Catalog, broker *credential.Service,
	identities *identity.Service, registry *production.Registry, tuning RunRuntimeTuning, composition RunRuntimeComposition) (*RunRuntime, error) {
	if pg == nil {
		return nil, errors.New("run engine runtime: a required production dependency is missing")
	}
	return newWebPlanBoundRunRuntimeWithCompositionAndDependencies(pg, catalog, broker, identities, registry,
		k8s.NewManager(), pg.CriticalRecorder(), nil, tuning, composition)
}

// newWebPlanBoundRunRuntimeWithDependencies is the package-private composition seam for
// integration tests. Production always supplies k8s.NewManager and the PostgreSQL Critical
// Audit recorder through newWebPlanBoundRunRuntime; tests can route both Reviewer and Adapter
// clients through one deterministic Kubernetes API and observe the same audit boundary.
func newWebPlanBoundRunRuntimeWithDependencies(pg *pgstore.Store, catalog *actioncatalog.Catalog,
	broker webPlanBoundCredentialBroker, identities *identity.Service, registry *production.Registry,
	manager planidentity.PlanConnectionManager, recorder audit.CriticalRecorder,
	wrapReviewer func(engineReviewer) engineReviewer, tuning RunRuntimeTuning) (*RunRuntime, error) {
	return newWebPlanBoundRunRuntimeWithCompositionAndDependencies(pg, catalog, broker, identities, registry,
		manager, recorder, wrapReviewer, tuning, RunRuntimeComposition{})
}

func newWebPlanBoundRunRuntimeWithCompositionAndDependencies(pg *pgstore.Store, catalog *actioncatalog.Catalog,
	broker webPlanBoundCredentialBroker, identities *identity.Service, registry *production.Registry,
	manager planidentity.PlanConnectionManager, recorder audit.CriticalRecorder,
	wrapReviewer func(engineReviewer) engineReviewer, tuning RunRuntimeTuning, composition RunRuntimeComposition) (*RunRuntime, error) {
	if pg == nil || catalog == nil || broker == nil || identities == nil || manager == nil || recorder == nil {
		return nil, errors.New("run engine runtime: a required production dependency is missing")
	}
	if err := bindPostgresPlanCatalog(pg, catalog); err != nil {
		return nil, err
	}
	runs, err := pg.RunRepository()
	if err != nil {
		return nil, err
	}
	plans, err := pg.PlanRepository()
	if err != nil {
		return nil, err
	}
	facts, err := securitygate.WebFacts(plans)
	if err != nil {
		return nil, err
	}

	st := store.FromPostgres(pg)
	owners := store.NewTargetOwnership(st)
	trusted := planidentity.NewTrustedResolver(identities, broker)
	authzBackend := pg.AuthorizationBackend()
	outcomes, ok := pg.CriticalRecorder().(authorization.OutcomeReader)
	if !ok || authzBackend == nil {
		return nil, errors.New("run engine runtime: trusted authorization or critical audit reader unavailable")
	}
	grants, err := authorization.NewEvaluator(authorization.Deps{
		Grants: authzBackend, Delegations: authzBackend,
		Owners:          webWorkerAuthorizationOwners{clusters: st.Clusters(), owners: owners},
		Principals:      webIdentityStateReader{identities: identities},
		PrincipalOwners: webIdentityStateReader{identities: identities},
		Actions:         webActionFactsResolver{catalog: catalog}, Outcomes: outcomes,
		Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		return nil, err
	}
	resolver := planidentity.NewResolver(webWorkerSnapshots{pg: pg}, trusted, owners, grants)
	dispatchTrust := composition.Trust
	if composition.TrustFactory != nil {
		dispatchTrust = composition.TrustFactory(resolver)
	}
	clients := planidentity.NewClientProvider(manager, broker, trusted)
	// A nil registry is reserved for the exported production composition. Build the immutable
	// allowlist only after the trusted Plan-bound client provider and snapshot resolver exist.
	// Package-private tests may still inject an isolated registry explicitly.
	if registry == nil {
		registry, err = production.ScaleRegistry(clients, webWorkerSnapshots{pg: pg})
		if err != nil {
			return nil, err
		}
	}
	reviewer := engineReviewer(planidentity.NewRBACReviewer(committedPlans{plans: plans}, resolver, clients))
	if wrapReviewer != nil {
		reviewer = wrapReviewer(reviewer)
	}
	return buildRunRuntime(runRuntimeParts{
		Mode: "web", Runs: runs, Plans: plans, Facts: facts, Audit: recorder,
		Catalog: catalog, KubernetesRBAC: reviewer,
		Boundary: composition.Boundary, Trust: dispatchTrust, Budget: composition.Budget, AutonomousEvidence: composition.AutonomousEvidence,
	}, registry, tuning)
}

// NewWebAutonomousFactsResolver composes the Lane E Plan facts resolver from the same
// Organization-scoped PostgreSQL identity, credential, Grant, ownership and autonomy stores
// used by Web execution. It does not create an interactive user context or credential fallback.
func NewWebAutonomousFactsResolver(pg *pgstore.Store, catalog *actioncatalog.Catalog, deploymentID string) (*plan.AutonomousWebFactsResolver, error) {
	if pg == nil || catalog == nil || deploymentID == "" {
		return nil, errors.New("autonomous plan facts: PostgreSQL, Action Catalog and deployment identity are required")
	}
	identities, err := NewWebExecutionIdentityService(pg)
	if err != nil {
		return nil, err
	}
	st := store.FromPostgres(pg)
	owners := store.NewTargetOwnership(st)
	grants, outcomes, err := newWebAutonomousAuthorization(pg, catalog, identities, st, owners)
	if err != nil {
		return nil, err
	}
	// Autonomy facts are read through the sanctioned service boundary. The zero LocalIdentity
	// grants no interactive mutation rights to the worker.
	autonomyFacts, err := store.NewAutonomyService(st, store.LocalIdentity{})
	if err != nil {
		return nil, err
	}
	return plan.NewAutonomousWebFactsResolver(plan.AutonomousWebFactsDeps{
		Fence: pg.OrganizationRevision, Snapshots: webWorkerSnapshots{pg: pg}, Owners: owners,
		Identities: identities, Credentials: pg.Credentials(), Grants: grants, LocalPermissions: pg.AuthorizationBackend(),
		Autonomy: autonomyFacts, Outcomes: outcomes,
		Catalog: plan.CatalogAdapter{Catalog: catalog}, DeploymentID: deploymentID, Clock: time.Now,
	})
}

func newWebAutonomousAuthorization(pg *pgstore.Store, catalog *actioncatalog.Catalog, identities *identity.Service,
	st store.Store, owners target.OwnershipResolver) (authorization.Evaluator, authorization.OutcomeReader, error) {
	backend := pg.AuthorizationBackend()
	outcomes, ok := pg.CriticalRecorder().(authorization.OutcomeReader)
	if !ok || backend == nil || identities == nil || st == nil || owners == nil {
		return nil, nil, errors.New("autonomous processing: trusted authorization or critical audit reader unavailable")
	}
	grants, err := authorization.NewEvaluator(authorization.Deps{
		Grants: backend, Delegations: backend,
		Owners:          webWorkerAuthorizationOwners{clusters: st.Clusters(), owners: owners},
		Principals:      webIdentityStateReader{identities: identities},
		PrincipalOwners: webIdentityStateReader{identities: identities},
		Actions:         webActionFactsResolver{catalog: catalog}, Outcomes: outcomes,
		Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		return nil, nil, err
	}
	return grants, outcomes, nil
}

// NewWebAutonomousServices composes the existing Plan and Run authorization boundaries for
// receipt processing. The caller must provide a trusted Source-owned TargetResolver and a
// PostgreSQL-backed processor verifier; this function never manufactures either dependency.
func NewWebAutonomousServices(pg *pgstore.Store, catalog *actioncatalog.Catalog, deploymentID string,
	processorPrincipals map[string]string, targets trigger.TargetResolver,
	verifier run.AutonomousProcessingVerifier) (*plan.AutonomousService, *run.AutonomousRunService, error) {
	if pg == nil || catalog == nil || deploymentID == "" || len(processorPrincipals) == 0 || targets == nil || verifier == nil {
		return nil, nil, errors.New("autonomous services: trusted production dependencies are required")
	}
	identities, err := NewWebExecutionIdentityService(pg)
	if err != nil {
		return nil, nil, err
	}
	st := store.FromPostgres(pg)
	owners := store.NewTargetOwnership(st)
	processingAuthorization, _, err := newWebAutonomousAuthorization(pg, catalog, identities, st, owners)
	if err != nil {
		return nil, nil, err
	}
	facts, err := NewWebAutonomousFactsResolver(pg, catalog, deploymentID)
	if err != nil {
		return nil, nil, err
	}
	plans, err := pg.PlanRepository()
	if err != nil {
		return nil, nil, err
	}
	drafts, err := pg.PlanDraftRepository()
	if err != nil {
		return nil, nil, err
	}
	runs, err := pg.RunRepository()
	if err != nil {
		return nil, nil, err
	}
	autonomousPlans, err := plan.NewAutonomousService(plan.AutonomousServiceDeps{
		Drafts: drafts, Commits: plans, AutonomousCommits: plans,
		Catalog: plan.CatalogAdapter{Catalog: catalog}, Targets: targets, Facts: facts,
		ProcessingAuthorization: processingAuthorization, ProcessorPrincipals: processorPrincipals,
		Audit: pg.CriticalRecorder(), Clock: time.Now,
	})
	if err != nil {
		return nil, nil, err
	}
	autonomousRuns, err := run.NewAutonomousRunService(run.AutonomousRunServiceDeps{
		Plans: plans, Actions: runActionCatalogValidator{catalog: catalog}, Runs: runs, Verifier: verifier,
		ProcessingAuthorization: processingAuthorization, ProcessorPrincipals: processorPrincipals, Clock: time.Now,
	})
	if err != nil {
		return nil, nil, err
	}
	return autonomousPlans, autonomousRuns, nil
}
