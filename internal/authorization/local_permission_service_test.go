// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
)

type localPermissionListBackend struct {
	grants []LocalPermissionGrant
	err    error
}

func (b *localPermissionListBackend) CreateLocalPermissionGrant(context.Context, LocalPermissionGrant) (LocalPermissionGrant, error) {
	return LocalPermissionGrant{}, ErrUnavailable
}

func (b *localPermissionListBackend) GetLocalPermissionGrant(context.Context, string) (LocalPermissionGrant, error) {
	return LocalPermissionGrant{}, ErrNotFound
}

func (b *localPermissionListBackend) ListLocalPermissionGrants(_ context.Context, principal identity.PrincipalRef) ([]LocalPermissionGrant, error) {
	if b.err != nil {
		return nil, b.err
	}
	out := make([]LocalPermissionGrant, 0, len(b.grants))
	for _, grant := range b.grants {
		if grant.Principal == principal {
			out = append(out, grant)
		}
	}
	return out, nil
}

func (b *localPermissionListBackend) ListLocalPermissionGrantsByOwnerScope(_ context.Context, orgID, _ string) ([]LocalPermissionGrant, error) {
	if b.err != nil {
		return nil, b.err
	}
	out := make([]LocalPermissionGrant, 0, len(b.grants))
	for _, grant := range b.grants {
		if grant.Principal.OrgID == orgID {
			out = append(out, grant)
		}
	}
	return out, nil
}

func (b *localPermissionListBackend) RevokeLocalPermissionGrant(context.Context, string, uint64, string, string) (LocalPermissionGrant, error) {
	return LocalPermissionGrant{}, ErrUnavailable
}

type localPermissionListOwners struct {
	facts map[string]TargetFacts
	errs  map[string]error
}

func (o localPermissionListOwners) ResolveTargetFacts(_ context.Context, ref TargetRef) (TargetFacts, error) {
	if err := o.errs[ref.ClusterID]; err != nil {
		return TargetFacts{}, err
	}
	facts, ok := o.facts[ref.ClusterID]
	if !ok {
		return TargetFacts{}, ErrNotFound
	}
	return facts, nil
}

type localPermissionListAdmin struct {
	deniedCluster string
	calls         []string
}

func (a *localPermissionListAdmin) AuthorizeLocalPermissionGrant(_ context.Context, _ identity.ActorRef, _ identity.PrincipalRef,
	clusterID, _ string, action LocalPermissionAdminAction, _ identity.ActorRef) error {
	a.calls = append(a.calls, clusterID+":"+string(action))
	if a.deniedCluster != "" && clusterID == a.deniedCluster {
		return identity.ErrForbidden
	}
	return nil
}

func (a *localPermissionListAdmin) AuthorizeLocalPermissionOwnerScope(_ context.Context, _ identity.ActorRef, _ identity.PrincipalRef, ownerTeamID string) error {
	a.calls = append(a.calls, "scope:"+ownerTeamID)
	if a.deniedCluster != "" && ownerTeamID == a.deniedCluster {
		return identity.ErrForbidden
	}
	return nil
}

func (a *localPermissionListAdmin) AuthorizeLocalPermissionOrganizationOwnerScope(_ context.Context, _ identity.ActorRef, orgID, ownerTeamID string) error {
	a.calls = append(a.calls, "org-scope:"+orgID+":"+ownerTeamID)
	if a.deniedCluster != "" && ownerTeamID == a.deniedCluster {
		return identity.ErrForbidden
	}
	return nil
}

func localPermissionListGrant(id, clusterID, storedTeam string) LocalPermissionGrant {
	return LocalPermissionGrant{
		ID: id, Revision: 1,
		Principal:         identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-a"},
		PrincipalRevision: 1, Permission: auth.PermOperate, ClusterID: clusterID, TeamID: storedTeam,
		State: LocalPermissionActive, ExpiresAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		CreatedBy:      identity.ActorRef{Kind: identity.ActorUser, ID: "user-a"},
		LastMutationID: "mutation-" + id, LastAuditEventID: "event-" + id,
	}
}

func TestListLocalPermissionGrantsUsesCurrentOwnerScope(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-a"}
	backend := &localPermissionListBackend{grants: []LocalPermissionGrant{
		localPermissionListGrant("grant-a", "cluster-a", "team-old"),
		localPermissionListGrant("grant-b", "cluster-b", "team-b"),
		localPermissionListGrant("grant-org", "cluster-org", ""),
	}}
	owners := localPermissionListOwners{facts: map[string]TargetFacts{
		"cluster-a":   {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-a"},
		"cluster-b":   {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-b"},
		"cluster-org": {OrgID: "org-a", OwnerKind: identity.OwnerOrganization},
	}}
	admin := &localPermissionListAdmin{}
	svc := &Service{localPermissions: backend, localAdmin: admin, owners: owners}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-a"}
	team, err := svc.ListLocalPermissionGrants(context.Background(), ListLocalPermissionGrantRequest{Actor: actor, Principal: principal, OwnerTeamID: "team-a"})
	if err != nil || len(team) != 1 || team[0].ID != "grant-a" {
		t.Fatalf("Team A list = %#v, %v; want only the grant whose cluster is currently owned by Team A", team, err)
	}
	org, err := svc.ListLocalPermissionGrants(context.Background(), ListLocalPermissionGrantRequest{Actor: actor, Principal: principal})
	if err != nil || len(org) != 1 || org[0].ID != "grant-org" {
		t.Fatalf("Organization list = %#v, %v; want only Organization-owned cluster grants", org, err)
	}
	if len(admin.calls) != 4 || admin.calls[0] != "scope:team-a" || admin.calls[1] != "cluster-a:read" ||
		admin.calls[2] != "scope:" || admin.calls[3] != "cluster-org:read" {
		t.Fatalf("authorization calls = %#v; want scope and per-cluster checks", admin.calls)
	}
}

func TestListLocalPermissionGrantsFailsClosedWithoutPartialResults(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-a"}
	grants := []LocalPermissionGrant{localPermissionListGrant("grant-a", "cluster-a", "team-a"), localPermissionListGrant("grant-b", "cluster-b", "team-a")}
	owners := localPermissionListOwners{facts: map[string]TargetFacts{
		"cluster-a": {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-a"},
		"cluster-b": {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-a"},
	}}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-a"}
	for _, tc := range []struct {
		name   string
		owners localPermissionListOwners
		admin  *localPermissionListAdmin
		want   error
	}{
		{name: "owner lookup failure", owners: localPermissionListOwners{facts: owners.facts, errs: map[string]error{"cluster-b": errors.New("owner catalog unavailable")}}, admin: &localPermissionListAdmin{}, want: ErrUnavailable},
		{name: "authorization failure", owners: owners, admin: &localPermissionListAdmin{deniedCluster: "cluster-b"}, want: ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{localPermissions: &localPermissionListBackend{grants: grants}, localAdmin: tc.admin, owners: tc.owners}
			got, err := svc.ListLocalPermissionGrants(context.Background(), ListLocalPermissionGrantRequest{Actor: actor, Principal: principal, OwnerTeamID: "team-a"})
			if !errors.Is(err, tc.want) || got != nil {
				t.Fatalf("list = %#v, %v; want nil result and %v", got, err, tc.want)
			}
		})
	}
}

func TestListLocalPermissionGrantsAuthorizesEmptyOwnerScope(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-a"}
	admin := &localPermissionListAdmin{deniedCluster: "team-secret"}
	svc := &Service{
		localPermissions: &localPermissionListBackend{},
		localAdmin:       admin,
		owners:           localPermissionListOwners{facts: map[string]TargetFacts{}},
	}
	got, err := svc.ListLocalPermissionGrants(context.Background(), ListLocalPermissionGrantRequest{
		Actor: identity.ActorRef{Kind: identity.ActorUser, ID: "user-a"}, Principal: principal, OwnerTeamID: "team-secret",
	})
	if !errors.Is(err, ErrForbidden) || got != nil {
		t.Fatalf("empty unauthorized scope = %#v, %v; want nil result and forbidden", got, err)
	}
	if len(admin.calls) != 1 || admin.calls[0] != "scope:team-secret" {
		t.Fatalf("scope authorization calls = %#v", admin.calls)
	}
}


func TestListLocalPermissionGrantsForOwnerScopeUsesCurrentOwnerAndAuthorizesEmptyScope(t *testing.T) {
	backend := &localPermissionListBackend{grants: []LocalPermissionGrant{
		localPermissionListGrant("grant-a", "cluster-a", "team-old"),
		localPermissionListGrant("grant-b", "cluster-b", "team-b"),
		localPermissionListGrant("grant-org", "cluster-org", ""),
	}}
	owners := localPermissionListOwners{facts: map[string]TargetFacts{
		"cluster-a":   {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-a"},
		"cluster-b":   {OrgID: "org-a", OwnerKind: identity.OwnerTeam, TeamID: "team-b"},
		"cluster-org": {OrgID: "org-a", OwnerKind: identity.OwnerOrganization},
	}}
	admin := &localPermissionListAdmin{}
	svc := &Service{localPermissions: backend, localAdmin: admin, owners: owners}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-a"}
	got, err := svc.ListLocalPermissionGrantsForOwnerScope(context.Background(), ListLocalPermissionGrantOwnerScopeRequest{
		Actor: actor, OrgID: "org-a", OwnerTeamID: "team-a",
	})
	if err != nil || len(got) != 1 || got[0].ID != "grant-a" {
		t.Fatalf("Team A owner-scope list = %#v, %v; want only current Team A grant", got, err)
	}
	if len(admin.calls) != 2 || admin.calls[0] != "org-scope:org-a:team-a" || admin.calls[1] != "cluster-a:read" {
		t.Fatalf("authorization calls = %#v; want scope preauthorization and per-grant authorization", admin.calls)
	}

	denied := &localPermissionListAdmin{deniedCluster: "team-empty"}
	emptySvc := &Service{localPermissions: backend, localAdmin: denied, owners: owners}
	empty, err := emptySvc.ListLocalPermissionGrantsForOwnerScope(context.Background(), ListLocalPermissionGrantOwnerScopeRequest{
		Actor: actor, OrgID: "org-a", OwnerTeamID: "team-empty",
	})
	if !errors.Is(err, ErrForbidden) || empty != nil {
		t.Fatalf("empty unauthorized Team scope = %#v, %v; want nil result and forbidden", empty, err)
	}
	if len(denied.calls) != 1 || denied.calls[0] != "org-scope:org-a:team-empty" {
		t.Fatalf("empty scope authorization calls = %#v", denied.calls)
	}
}
