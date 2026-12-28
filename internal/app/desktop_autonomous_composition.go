// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// desktopPrincipalCredentialReader exposes only confirmed metadata for the exact technical
// credential binding. A missing or ambiguous record is never replaced with another credential.
type desktopPrincipalCredentialReader struct {
	store    credential.PrincipalStore
	outcomes authorization.OutcomeReader
}

func (r desktopPrincipalCredentialReader) ListPrincipalForCluster(ctx context.Context, principal identity.PrincipalRef,
	clusterID, bindingID string) ([]credential.Meta, error) {
	if r.store == nil || r.outcomes == nil || ctx == nil || ctx.Err() != nil ||
		principal.Validate() != nil || principal.Kind != identity.PrincipalService ||
		!identity.ValidID(clusterID) || !identity.ValidID(bindingID) {
		return nil, credential.ErrAuditUnavailable
	}
	metas, err := r.store.ListPrincipal(ctx, principal)
	if err != nil {
		return nil, credential.ErrAuditUnavailable
	}
	var out []credential.Meta
	for _, meta := range metas {
		if meta.Scope != credential.ScopePrincipal || meta.ClusterID != clusterID ||
			meta.BindingID != bindingID || meta.Key.Principal != principal {
			continue
		}
		if meta.ValidateAny() != nil || meta.Version <= 0 || !identity.ValidID(meta.LastAuditEventID) {
			return nil, credential.ErrAuditUnavailable
		}
		outcome, err := r.outcomes.GetOutcome(ctx, principal.OrgID, meta.LastAuditEventID)
		if err != nil || outcome.EventID != meta.LastAuditEventID ||
			outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != uint64(meta.Version) ||
			outcome.Validate() != nil {
			return nil, credential.ErrAuditUnavailable
		}
		out = append(out, meta)
	}
	return out, nil
}

type desktopAutonomousPlanCreator struct {
	coord *revisioncoord.Coordinator
	inner interface {
		CreateAutonomousPlan(context.Context, plan.AutonomousPlanCommand) (plan.Plan, error)
	}
}

// CreateAutonomousPlan holds the local revision fence from trusted fact resolution
// through the durable Draft and Plan commit. This prevents unrelated Run/Step writes
// from invalidating the exact revision vector between resolution and commit.
func (c desktopAutonomousPlanCreator) CreateAutonomousPlan(ctx context.Context, command plan.AutonomousPlanCommand) (plan.Plan, error) {
	if c.coord == nil || c.inner == nil || ctx == nil || ctx.Err() != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	if c.coord.Held(ctx) {
		return c.inner.CreateAutonomousPlan(ctx, command)
	}
	var committed plan.Plan
	err := c.coord.WithExclusive(ctx, func(locked context.Context) error {
		var createErr error
		committed, createErr = c.inner.CreateAutonomousPlan(locked, command)
		return createErr
	})
	return committed, err
}

type desktopAutonomousFactsResolver struct {
	coord *revisioncoord.Coordinator
	inner plan.AutonomousFactsResolver
}

// ResolveAutonomousPlanFacts holds the single local revision fence across all source,
// identity, grant, policy and target-snapshot reads used to assemble one immutable Plan vector.
func (r desktopAutonomousFactsResolver) ResolveAutonomousPlanFacts(ctx context.Context, req plan.AutonomousFactsRequest) (plan.AutonomousPlanFacts, error) {
	if r.coord == nil || r.inner == nil || ctx == nil || ctx.Err() != nil {
		return plan.AutonomousPlanFacts{}, plan.ErrUnavailable
	}
	if r.coord.Held(ctx) {
		return r.inner.ResolveAutonomousPlanFacts(ctx, req)
	}
	var out plan.AutonomousPlanFacts
	err := r.coord.WithExclusive(ctx, func(locked context.Context) error {
		var resolveErr error
		out, resolveErr = r.inner.ResolveAutonomousPlanFacts(locked, req)
		return resolveErr
	})
	return out, err
}

func (a *App) newDesktopAutonomousTargetResolver(graph *phase3file.Store, recorder audit.CriticalRecorder, managers ...planidentity.PlanConnectionManager) (*desktopAutonomousTargetResolver, error) {
	if a == nil || graph == nil || graph.Credentials == nil || graph.Identity == nil ||
		a.broker == nil || a.store == nil || recorder == nil {
		return nil, trigger.ErrUnavailable
	}
	var connections planidentity.PlanConnectionManager
	if len(managers) > 0 {
		connections = managers[0]
	}
	if connections == nil {
		connections = a.k8sMgr
	}
	if connections == nil {
		return nil, trigger.ErrUnavailable
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok {
		return nil, trigger.ErrUnavailable
	}
	identities, err := a.newDesktopIdentityService(graph, recorder)
	if err != nil {
		return nil, err
	}
	objects, err := newDesktopPlanBoundPrincipalTargetReader(desktopPlanBoundPrincipalTargetReaderDeps{
		Identities:  identities,
		Credentials: desktopPrincipalCredentialReader{store: graph.Credentials, outcomes: outcomes},
		Broker:      a.broker, Connections: connections, Timeout: 25 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return newDesktopAutonomousTargetResolver(desktopAutonomousTargetResolverDeps{
		Snapshots: desktopPlanSnapshotResolver{graph: graph},
		Owners:    store.NewTargetOwnership(a.store), Objects: objects, Timeout: 30 * time.Second,
	})
}

func (a *App) newDesktopAutonomousFactsResolver(graph *phase3file.Store, recorder audit.CriticalRecorder) (plan.AutonomousFactsResolver, error) {
	if a == nil || graph == nil || graph.Coord == nil || graph.Target == nil || graph.Identity == nil ||
		graph.Credentials == nil || graph.Authorization == nil || graph.Autonomy == nil || graph.Controls == nil ||
		a.store == nil || a.planCatalog == nil || a.planGrantEvaluator == nil || recorder == nil {
		return nil, plan.ErrUnavailable
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok {
		return nil, plan.ErrUnavailable
	}
	inner, err := plan.NewAutonomousWebFactsResolver(plan.AutonomousWebFactsDeps{
		Fence: func(ctx context.Context, organizationID string) (uint64, error) {
			if organizationID != target.LocalOrgID || graph.Coord == nil || !graph.Coord.Held(ctx) {
				return 0, plan.ErrUnavailable
			}
			return graph.Coord.Current(ctx)
		},
		Snapshots: desktopPlanSnapshotResolver{graph: graph},
		Owners:    store.NewTargetOwnership(a.store),
		Identities: func() *identity.Service {
			ids, identityErr := a.newDesktopIdentityService(graph, recorder)
			if identityErr != nil {
				return nil
			}
			return ids
		}(),
		Credentials: graph.Credentials, Grants: a.planGrantEvaluator,
		LocalPermissions: graph.Authorization, Autonomy: graph.Autonomy, Rollouts: graph.Controls.AutonomousRolloutEvidence(), Outcomes: outcomes,
		Catalog: plan.CatalogAdapter{Catalog: a.planCatalog}, DeploymentID: desktopDeploymentID,
		Clock: time.Now, FenceDomain: "local",
	})
	if err != nil {
		return nil, err
	}
	return desktopAutonomousFactsResolver{coord: graph.Coord, inner: inner}, nil
}

// newDesktopAutonomousPlanService composes the same Draft → Commit service used by Web,
// but selects the local File fence and the Desktop-owned processor principal explicitly.
func (a *App) newDesktopAutonomousPlanService(graph *phase3file.Store, recorder audit.CriticalRecorder,
	processorPrincipalID string, managers ...planidentity.PlanConnectionManager) (*plan.AutonomousService, error) {
	if a == nil || graph == nil || graph.Plans == nil || a.planCatalog == nil ||
		a.planGrantEvaluator == nil || !identity.ValidID(processorPrincipalID) {
		return nil, plan.ErrUnavailable
	}
	targets, err := a.newDesktopAutonomousTargetResolver(graph, recorder, managers...)
	if err != nil {
		return nil, err
	}
	identities, err := a.newDesktopIdentityService(graph, recorder)
	if err != nil {
		return nil, err
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok || outcomes == nil {
		return nil, plan.ErrUnavailable
	}
	verifier, err := phase6handoff.NewProcessingVerifier(graph.Triggers, graph.Triggers, identities, outcomes,
		map[string]string{target.LocalOrgID: processorPrincipalID})
	if err != nil {
		return nil, err
	}
	if err := graph.Plans.SetAutonomousCommitValidator(desktopAutonomousPlanCommitValidator{
		verifier: verifier, targets: targets, authorization: a.planGrantEvaluator,
	}); err != nil {
		return nil, err
	}
	facts, err := a.newDesktopAutonomousFactsResolver(graph, recorder)
	if err != nil {
		return nil, err
	}
	return plan.NewAutonomousService(plan.AutonomousServiceDeps{
		Drafts: graph.Plans, Commits: graph.Plans, AutonomousCommits: graph.Plans,
		Catalog: plan.CatalogAdapter{Catalog: a.planCatalog}, Targets: targets, Facts: facts,
		ProcessingAuthorization: a.planGrantEvaluator,
		ProcessorPrincipals:     map[string]string{target.LocalOrgID: processorPrincipalID},
		Audit:                   recorder, Clock: time.Now, FenceDomain: "local",
	})
}
