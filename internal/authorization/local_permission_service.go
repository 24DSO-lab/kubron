// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
)

type LocalPermissionAdminAction string

const (
	LocalPermissionCreate LocalPermissionAdminAction = "create"
	LocalPermissionRevoke LocalPermissionAdminAction = "revoke"
	LocalPermissionRead   LocalPermissionAdminAction = "read"
)

// LocalPermissionAdminAuthorizer checks the actor's current access to the exact cluster.
// ownerTeamID is resolved from the trusted owner catalog, never from a request DTO.
type LocalPermissionAdminAuthorizer interface {
	AuthorizeLocalPermissionGrant(context.Context, identity.ActorRef, identity.PrincipalRef, string, string, LocalPermissionAdminAction, identity.ActorRef) error
}

// LocalPermissionOwnerScopeAuthorizer authorizes a requested list scope even when it contains no grants.
// This prevents empty-list responses from becoming an existence oracle for inaccessible scopes.
type LocalPermissionOwnerScopeAuthorizer interface {
	AuthorizeLocalPermissionOwnerScope(context.Context, identity.ActorRef, identity.PrincipalRef, string) error
}

// LocalPermissionOrganizationOwnerScopeAuthorizer authorizes a Team/Organization scope before
// a cross-principal query, including when that scope has no grants.
type LocalPermissionOrganizationOwnerScopeAuthorizer interface {
	AuthorizeLocalPermissionOrganizationOwnerScope(context.Context, identity.ActorRef, string, string) error
}

type CreateLocalPermissionGrantRequest struct {
	Actor      identity.ActorRef
	Principal  identity.PrincipalRef
	ClusterID  string
	ExpiresAt  time.Time
	MutationID string
}

type ListLocalPermissionGrantRequest struct {
	Actor       identity.ActorRef
	Principal   identity.PrincipalRef
	OwnerTeamID string
}

type ListLocalPermissionGrantOwnerScopeRequest struct {
	Actor       identity.ActorRef
	OrgID       string
	OwnerTeamID string
}

// ListLocalPermissionGrantsForOwnerScope lists LocalPermissionGrant metadata for one current
// cluster-owner scope without enumerating unrelated Organization ServicePrincipals.
func (s *Service) ListLocalPermissionGrantsForOwnerScope(ctx context.Context, req ListLocalPermissionGrantOwnerScopeRequest) ([]LocalPermissionGrant, error) {
	if s == nil || s.localPermissions == nil || s.localAdmin == nil || s.owners == nil ||
		!validID(req.OrgID) || (req.OwnerTeamID != "" && !validID(req.OwnerTeamID)) {
		return nil, invalid("ListLocalPermissionGrantsForOwnerScope request")
	}
	if ctx == nil || ctx.Err() != nil {
		return nil, unavailable("local permission owner-scope list context")
	}
	if err := s.authorizeActor(req.Actor); err != nil {
		return nil, err
	}
	reader, ok := s.localPermissions.(LocalPermissionGrantOwnerScopeReader)
	if !ok {
		return nil, unavailable("local permission owner-scope reader")
	}
	scopeAuthorizer, ok := s.localAdmin.(LocalPermissionOrganizationOwnerScopeAuthorizer)
	if !ok {
		return nil, unavailable("local permission organization owner-scope authorizer")
	}
	if err := scopeAuthorizer.AuthorizeLocalPermissionOrganizationOwnerScope(ctx, req.Actor, req.OrgID, req.OwnerTeamID); err != nil {
		return nil, s.mapAuthz(err)
	}
	items, err := reader.ListLocalPermissionGrantsByOwnerScope(ctx, req.OrgID, req.OwnerTeamID)
	if err != nil {
		return nil, normalize(err)
	}
	out := make([]LocalPermissionGrant, 0, len(items))
	for _, grant := range items {
		if grant.Validate() != nil || grant.Principal.Kind != identity.PrincipalService ||
			grant.Principal.OrgID != req.OrgID || grant.Principal.TeamID != "" {
			return nil, unavailable("invalid owner-scoped local permission grant record")
		}
		facts, resolveErr := s.owners.ResolveTargetFacts(ctx, TargetRef{ClusterID: grant.ClusterID})
		if resolveErr != nil || facts.OrgID != req.OrgID ||
			(facts.OwnerKind == identity.OwnerOrganization && facts.TeamID != "") ||
			(facts.OwnerKind == identity.OwnerTeam && !validID(facts.TeamID)) ||
			(facts.OwnerKind != identity.OwnerOrganization && facts.OwnerKind != identity.OwnerTeam) {
			return nil, unavailable("local permission target ownership")
		}
		inScope := (req.OwnerTeamID == "" && facts.OwnerKind == identity.OwnerOrganization) ||
			(req.OwnerTeamID != "" && facts.OwnerKind == identity.OwnerTeam && facts.TeamID == req.OwnerTeamID)
		if !inScope {
			continue
		}
		if err := s.localAdmin.AuthorizeLocalPermissionGrant(ctx, req.Actor, grant.Principal, grant.ClusterID,
			facts.TeamID, LocalPermissionRead, grant.CreatedBy); err != nil {
			return nil, s.mapAuthz(err)
		}
		out = append(out, grant.Canonical())
	}
	return out, nil
}

// ListLocalPermissionGrants returns a complete list for one current cluster-owner scope.
// It resolves every cluster against the trusted ownership catalog and fails the whole request
// if ownership or authorization cannot be established; it never returns a partial cross-team list.
func (s *Service) ListLocalPermissionGrants(ctx context.Context, req ListLocalPermissionGrantRequest) ([]LocalPermissionGrant, error) {
	if s == nil || s.localPermissions == nil || s.localAdmin == nil || s.owners == nil ||
		req.Principal.Validate() != nil || req.Principal.Kind != identity.PrincipalService || req.Principal.TeamID != "" ||
		(req.OwnerTeamID != "" && !validID(req.OwnerTeamID)) {
		return nil, invalid("ListLocalPermissionGrants request")
	}
	if ctx == nil || ctx.Err() != nil {
		return nil, unavailable("local permission list context")
	}
	if err := s.authorizeActor(req.Actor); err != nil {
		return nil, err
	}
	scopeAuthorizer, ok := s.localAdmin.(LocalPermissionOwnerScopeAuthorizer)
	if !ok {
		return nil, unavailable("local permission owner-scope authorizer")
	}
	if err := scopeAuthorizer.AuthorizeLocalPermissionOwnerScope(ctx, req.Actor, req.Principal, req.OwnerTeamID); err != nil {
		return nil, s.mapAuthz(err)
	}
	items, err := s.localPermissions.ListLocalPermissionGrants(ctx, req.Principal)
	if err != nil {
		return nil, normalize(err)
	}
	out := make([]LocalPermissionGrant, 0, len(items))
	for _, grant := range items {
		if grant.Validate() != nil || grant.Principal != req.Principal {
			return nil, unavailable("invalid local permission grant record")
		}
		facts, resolveErr := s.owners.ResolveTargetFacts(ctx, TargetRef{ClusterID: grant.ClusterID})
		if resolveErr != nil || facts.OrgID != req.Principal.OrgID ||
			(facts.OwnerKind == identity.OwnerOrganization && facts.TeamID != "") ||
			(facts.OwnerKind == identity.OwnerTeam && !validID(facts.TeamID)) ||
			(facts.OwnerKind != identity.OwnerOrganization && facts.OwnerKind != identity.OwnerTeam) {
			return nil, unavailable("local permission target ownership")
		}
		inScope := (req.OwnerTeamID == "" && facts.OwnerKind == identity.OwnerOrganization) ||
			(req.OwnerTeamID != "" && facts.OwnerKind == identity.OwnerTeam && facts.TeamID == req.OwnerTeamID)
		if !inScope {
			continue
		}
		if err := s.localAdmin.AuthorizeLocalPermissionGrant(ctx, req.Actor, req.Principal, grant.ClusterID,
			facts.TeamID, LocalPermissionRead, grant.CreatedBy); err != nil {
			return nil, s.mapAuthz(err)
		}
		out = append(out, grant.Canonical())
	}
	return out, nil
}

type RevokeLocalPermissionGrantRequest struct {
	Actor            identity.ActorRef
	ID               string
	ExpectedRevision uint64
	MutationID       string
}

func (s *Service) CreateLocalPermissionGrant(ctx context.Context, req CreateLocalPermissionGrantRequest) (LocalPermissionGrant, error) {
	if s == nil || s.localPermissions == nil || s.localAdmin == nil {
		return LocalPermissionGrant{}, unavailable("local permission service")
	}
	if !validID(req.MutationID) || req.Principal.Validate() != nil || req.Principal.Kind != identity.PrincipalService || req.Principal.TeamID != "" || !validID(req.ClusterID) {
		return LocalPermissionGrant{}, invalid("LocalPermissionGrant request")
	}
	if err := s.authorizeActor(req.Actor); err != nil {
		return LocalPermissionGrant{}, err
	}
	facts, err := s.owners.ResolveTargetFacts(ctx, TargetRef{ClusterID: req.ClusterID})
	if err != nil || facts.OrgID != req.Principal.OrgID ||
		(facts.OwnerKind != identity.OwnerOrganization && facts.OwnerKind != identity.OwnerTeam) ||
		(facts.OwnerKind == identity.OwnerOrganization && facts.TeamID != "") ||
		(facts.OwnerKind == identity.OwnerTeam && !validID(facts.TeamID)) {
		return LocalPermissionGrant{}, ErrForbidden
	}
	if err := s.localAdmin.AuthorizeLocalPermissionGrant(ctx, req.Actor, req.Principal, req.ClusterID, facts.TeamID, LocalPermissionCreate, identity.ActorRef{}); err != nil {
		return LocalPermissionGrant{}, s.mapAuthz(err)
	}
	state, err := s.principals.GetPrincipalState(ctx, req.Principal)
	if err != nil || state != identity.IdentityActive {
		return LocalPermissionGrant{}, ErrForbidden
	}
	revision, err := s.principalRevision(ctx, req.Principal)
	if err != nil {
		return LocalPermissionGrant{}, err
	}
	if !req.ExpiresAt.After(s.clock.Now()) || req.ExpiresAt.After(s.clock.Now().Add(90*24*time.Hour)) {
		return LocalPermissionGrant{}, invalid("ExpiresAt")
	}
	g := LocalPermissionGrant{ID: derivedID("lpg-", req.Principal.ID, req.ClusterID, req.MutationID), Principal: req.Principal,
		PrincipalRevision: revision, Permission: auth.PermOperate, ClusterID: req.ClusterID, TeamID: facts.TeamID,
		State: LocalPermissionActive, ExpiresAt: req.ExpiresAt, CreatedBy: req.Actor,
		LastMutationID: req.MutationID, LastAuditEventID: pendingEventID}.Canonical()
	if err := g.validate(false); err != nil {
		return LocalPermissionGrant{}, err
	}
	if current, getErr := s.localPermissions.GetLocalPermissionGrant(ctx, g.ID); getErr == nil {
		if current.Revision == 1 && current.LastMutationID == req.MutationID && reflect.DeepEqual(normalizedLocalPermissionGrant(current), normalizedLocalPermissionGrant(g)) {
			if err := s.confirm(ctx, current.Principal.OrgID, current.LastAuditEventID, current.Revision); err != nil {
				return LocalPermissionGrant{}, err
			}
			return current, nil
		}
		return LocalPermissionGrant{}, conflict("mutation id reused")
	} else if !errors.Is(getErr, ErrNotFound) {
		return LocalPermissionGrant{}, normalize(getErr)
	}
	var out LocalPermissionGrant
	err = s.protect(ctx, protected{actor: req.Actor, action: "local-permission.create", resourceType: "local-permission-grant",
		resourceID: g.ID, principal: req.Principal, orgID: req.Principal.OrgID, teamID: facts.TeamID,
		mutationID: req.MutationID, digest: requestDigest("local-permission.create", g.ID, req.Actor.ID, req.Principal.ID,
			req.ClusterID, facts.TeamID, fmt.Sprint(revision), req.ExpiresAt.UTC().Format(time.RFC3339Nano), req.MutationID)},
		func(eventID string) (uint64, string, error) {
			g.LastAuditEventID = eventID
			got, err := s.localPermissions.CreateLocalPermissionGrant(ctx, g)
			if err != nil {
				return 0, "", err
			}
			out = got
			return got.Revision, got.LastAuditEventID, nil
		})
	if err != nil {
		return LocalPermissionGrant{}, err
	}
	return out, nil
}

func (s *Service) RevokeLocalPermissionGrant(ctx context.Context, req RevokeLocalPermissionGrantRequest) (LocalPermissionGrant, error) {
	if s == nil || s.localPermissions == nil || s.localAdmin == nil || !validID(req.ID) || req.ExpectedRevision == 0 || !validID(req.MutationID) {
		return LocalPermissionGrant{}, invalid("RevokeLocalPermissionGrant request")
	}
	cur, err := s.localPermissions.GetLocalPermissionGrant(ctx, req.ID)
	if err != nil {
		return LocalPermissionGrant{}, normalize(err)
	}
	facts, err := s.owners.ResolveTargetFacts(ctx, TargetRef{ClusterID: cur.ClusterID})
	if err != nil || facts.OrgID != cur.Principal.OrgID {
		return LocalPermissionGrant{}, ErrForbidden
	}
	if err := s.localAdmin.AuthorizeLocalPermissionGrant(ctx, req.Actor, cur.Principal, cur.ClusterID, facts.TeamID, LocalPermissionRevoke, cur.CreatedBy); err != nil {
		return LocalPermissionGrant{}, s.mapAuthz(err)
	}
	if cur.LastMutationID == req.MutationID {
		if cur.State == LocalPermissionRevoked && cur.Revision == req.ExpectedRevision+1 {
			if err := s.confirm(ctx, cur.Principal.OrgID, cur.LastAuditEventID, cur.Revision); err != nil {
				return LocalPermissionGrant{}, err
			}
			return cur, nil
		}
		return LocalPermissionGrant{}, conflict("mutation id reused")
	}
	var out LocalPermissionGrant
	err = s.protect(ctx, protected{actor: req.Actor, action: "local-permission.revoke", resourceType: "local-permission-grant",
		resourceID: cur.ID, principal: cur.Principal, orgID: cur.Principal.OrgID, teamID: cur.TeamID,
		mutationID: req.MutationID, expectedRev: req.ExpectedRevision,
		digest: requestDigest("local-permission.revoke", cur.ID, fmt.Sprint(req.ExpectedRevision), req.Actor.ID, req.MutationID)},
		func(eventID string) (uint64, string, error) {
			got, err := s.localPermissions.RevokeLocalPermissionGrant(ctx, cur.ID, req.ExpectedRevision, req.MutationID, eventID)
			if err != nil {
				return 0, "", err
			}
			out = got
			return got.Revision, got.LastAuditEventID, nil
		})
	if err != nil {
		return LocalPermissionGrant{}, err
	}
	return out, nil
}
