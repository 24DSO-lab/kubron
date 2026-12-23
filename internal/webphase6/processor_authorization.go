// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ResolvePhase6ProcessorPrincipal resolves only an explicit Organization mapping. It never falls
// back to the Source principal, an interactive actor, a default identity or a Trigger payload value.
func ResolvePhase6ProcessorPrincipal(mappings map[string]string, organizationID string) (identity.PrincipalRef, error) {
	if !identity.ValidID(organizationID) {
		return identity.PrincipalRef{}, authorization.ErrInvalid
	}
	id, ok := mappings[organizationID]
	if !ok || !identity.ValidID(id) {
		return identity.PrincipalRef{}, authorization.ErrForbidden
	}
	return identity.PrincipalRef{Kind: identity.PrincipalService, ID: id, OrgID: organizationID}, nil
}

type processorIdentityAdminDenied struct{}

func (processorIdentityAdminDenied) AuthorizeIdentityAdmin(context.Context, identity.ActorRef, identity.AdminAction, identity.OwnerScope) error {
	return identity.ErrForbidden
}

type processorIdentityClusterOwners struct{ owners target.OwnershipResolver }

func (r processorIdentityClusterOwners) ResolveClusterOwner(ctx context.Context, clusterID string) (identity.OwnerScope, error) {
	if r.owners == nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, clusterID)
	if err != nil {
		if errors.Is(err, target.ErrNotFound) {
			return identity.OwnerScope{}, identity.ErrNotFound
		}
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	scope, err := owner.Scope()
	if err != nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	if scope.Kind == target.OwnerOrganization {
		return identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: owner.OrgID}, nil
	}
	if scope.Kind == target.OwnerTeam {
		return identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: owner.OrgID, TeamID: owner.TeamID}, nil
	}
	return identity.OwnerScope{}, identity.ErrUnavailable
}

type processorPrincipalOwnerReader struct {
	identities interface {
		Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
	}
}

func (r processorPrincipalOwnerReader) GetPrincipalOwner(ctx context.Context, principal identity.PrincipalRef) (identity.OwnerScope, error) {
	if r.identities == nil {
		return identity.OwnerScope{}, authorization.ErrUnavailable
	}
	resolved, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			return identity.OwnerScope{}, authorization.ErrNotFound
		}
		return identity.OwnerScope{}, authorization.ErrUnavailable
	}
	return resolved.Owner, nil
}

type processorTargetFactsReader struct {
	clusters interface {
		Get(string) (*k8s.ClusterMeta, error)
	}
	owners target.OwnershipResolver
}

func (r processorTargetFactsReader) ResolveTargetFacts(ctx context.Context, ref authorization.TargetRef) (authorization.TargetFacts, error) {
	if ctx.Err() != nil || r.clusters == nil || r.owners == nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, ref.ClusterID)
	if err != nil {
		if errors.Is(err, target.ErrNotFound) {
			return authorization.TargetFacts{}, authorization.ErrNotFound
		}
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	meta, err := r.clusters.Get(ref.ClusterID)
	if err != nil || meta == nil || meta.ID != ref.ClusterID {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	scope, err := owner.Scope()
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	facts := authorization.TargetFacts{OrgID: owner.OrgID, TeamID: owner.TeamID, Environment: meta.Environment}
	switch scope.Kind {
	case target.OwnerOrganization:
		facts.OwnerKind = identity.OwnerOrganization
	case target.OwnerTeam:
		facts.OwnerKind = identity.OwnerTeam
	default:
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	return facts, nil
}

// processingOnlyActionFactsResolver deliberately knows no Kubernetes Actions. The GrantEvaluator
// special-cases only the reserved non-destructive processing permission; every other pair is unknown.
type processingOnlyActionFactsResolver struct{}

func (processingOnlyActionFactsResolver) ResolveActionFacts(context.Context, string, string) (authorization.ActionFacts, error) {
	return authorization.ActionFacts{}, authorization.ErrNotFound
}

// NewPhase6ProcessorAuthorizationEvaluator composes the existing Organization Grant/Team
// Delegation evaluator over live PostgreSQL identity, authorization, ownership and Critical Audit
// backends. It cannot authorize or resolve any executable Kubernetes Action.
func NewPhase6ProcessorAuthorizationEvaluator(pg *pgstore.Store) (authorization.Evaluator, error) {
	if pg == nil || pg.IdentityBackend() == nil || pg.AuthorizationBackend() == nil || pg.CriticalRecorder() == nil {
		return nil, errors.New("Phase 6 processor authorization: PostgreSQL identity, grants and Critical Audit are required")
	}
	st := store.FromPostgres(pg)
	owners := store.NewTargetOwnership(st)
	identities, err := identity.NewService(pg.IdentityBackend(), pg.CriticalRecorder(),
		processorIdentityAdminDenied{}, processorIdentityClusterOwners{owners: owners})
	if err != nil {
		return nil, err
	}
	backend := pg.AuthorizationBackend()
	return authorization.NewEvaluator(authorization.Deps{
		Grants: backend, Delegations: backend,
		Owners:          processorTargetFactsReader{clusters: st.Clusters(), owners: owners},
		Principals:      authorization.NewIdentityStateReader(identities),
		PrincipalOwners: processorPrincipalOwnerReader{identities: identities},
		Actions:         processingOnlyActionFactsResolver{}, Outcomes: pg.CriticalRecorder(),
		Clock: authorization.ClockFunc(time.Now),
	})
}
