// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func pgTechnicalIdentity(t *testing.T, s *Store, kind identity.PrincipalKind, id string) (identity.Identity, identity.ActorRef) {
	t.Helper()
	ctx := context.Background()
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "pgstore-actor"}
	ref := identity.PrincipalRef{Kind: kind, ID: id, OrgID: s.orgID}
	if kind == identity.PrincipalTeam {
		ref.TeamID = s.teamID
	}
	owner, err := ref.Owner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	in := identity.Identity{
		Ref: ref, Owner: owner, DisplayName: "PostgreSQL test principal", State: identity.IdentityActive,
		CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "identity-create-" + id, LastAuditEventID: "audit-identity-create-" + id,
	}
	out, err := s.IdentityBackend().Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return out, actor
}

func TestPostgresServicePrincipalBindingToOrganizationOwnedCluster(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-org-cluster-binding")
	const clusterID = "organization-owned-binding-cluster"
	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,org_id,team_id,display_name,mode)
		VALUES ($1,$2,NULL,'Organization-owned binding cluster','in-cluster')`, clusterID, s.orgID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	binding := identity.CredentialBinding{
		ID: "organization-owned-binding", Principal: principal.Ref, ClusterID: clusterID,
		State: identity.BindingPending, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "organization-binding-create", LastAuditEventID: "audit-organization-binding-create",
	}
	created, err := s.IdentityBackend().PutBinding(ctx, binding, 0, binding.LastMutationID, binding.LastAuditEventID)
	if err != nil {
		t.Fatalf("ServicePrincipal binding to Organization-owned Cluster: %v", err)
	}
	if created.Principal != principal.Ref || created.ClusterID != clusterID || created.Revision != 1 {
		t.Fatalf("wrong Organization-owned credential binding: %+v", created)
	}
}

func TestPostgresIdentityBackendMutationsAdvanceOrganizationFence(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalTeam, "team-principal-fence")
	fence := readOrganizationFence(t, s)

	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,team_id,display_name,mode)
		VALUES ('identity-fence-cluster',$1,'Identity fence cluster','in-cluster')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "cluster setup")

	backend := s.IdentityBackend()
	created, err := backend.Get(ctx, principal.Ref)
	if err != nil || created.Revision != 1 {
		t.Fatalf("Get created identity: %+v, %v", created, err)
	}
	updated, err := backend.UpdateDisplayName(ctx, principal.Ref, 1, "Renamed principal",
		"identity-rename", "audit-identity-rename")
	if err != nil || updated.Revision != 2 || updated.DisplayName != "Renamed principal" {
		t.Fatalf("UpdateDisplayName: %+v, %v", updated, err)
	}
	if _, err := backend.UpdateDisplayName(ctx, principal.Ref, 1, "Renamed principal",
		"identity-rename", "audit-identity-rename-different"); !errors.Is(err, identity.ErrConflict) {
		t.Fatalf("same identity mutation with a different audit event = %v, want conflict", err)
	}
	fence = assertFenceAdvanced(t, s, fence, "identity display-name update")

	now := time.Now().UTC().Truncate(time.Microsecond)
	binding := identity.CredentialBinding{
		ID: "binding-fence-test", Principal: principal.Ref, ClusterID: "identity-fence-cluster",
		State: identity.BindingPending, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "binding-create", LastAuditEventID: "audit-binding-create",
	}
	createdBinding, err := backend.PutBinding(ctx, binding, 0, binding.LastMutationID, binding.LastAuditEventID)
	if err != nil || createdBinding.Revision != 1 {
		t.Fatalf("PutBinding: %+v, %v", createdBinding, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "credential binding insert")

	// Same mutation ID and same immutable request return the original row.
	replayed, err := backend.PutBinding(ctx, binding, 0, binding.LastMutationID, binding.LastAuditEventID)
	if err != nil || replayed.ID != createdBinding.ID || replayed.Revision != 1 {
		t.Fatalf("PutBinding replay: %+v, %v", replayed, err)
	}
	active, err := backend.ActivateBinding(ctx, binding.ID, 1, "binding-activate", "audit-binding-activate")
	if err != nil || active.State != identity.BindingActive || active.Revision != 2 {
		t.Fatalf("ActivateBinding: %+v, %v", active, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "credential binding activation")

	listed, err := backend.ListBindings(ctx, principal.Ref)
	if err != nil || len(listed) != 1 || listed[0].ID != binding.ID {
		t.Fatalf("ListBindings: %+v, %v", listed, err)
	}
	revoked, err := backend.RevokeBinding(ctx, binding.ID, 2, "binding-revoke", "audit-binding-revoke")
	if err != nil || revoked.State != identity.BindingRevoked || revoked.Revision != 3 {
		t.Fatalf("RevokeBinding: %+v, %v", revoked, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "credential binding revocation")
	if got, err := backend.GetBinding(ctx, principal.Ref, binding.ClusterID); !errors.Is(err, identity.ErrRevoked) || got.ID != binding.ID {
		t.Fatalf("GetBinding after revoke: %+v, %v", got, err)
	}

	suspended, err := backend.SetState(ctx, principal.Ref, 2, identity.IdentitySuspended,
		"identity-suspend", "audit-identity-suspend")
	if err != nil || suspended.State != identity.IdentitySuspended || suspended.Revision != 3 {
		t.Fatalf("SetState: %+v, %v", suspended, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "identity suspension")
	if after := readOrganizationFence(t, s); after <= fence-1 {
		t.Fatalf("identity mutation did not advance fence: %d", after)
	}
}

func TestPostgresAuthorizationBackendsSerializeAndFenceWrites(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-principal-authz")
	backend := s.AuthorizationBackend()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newGrant := authorization.Grant{
		ID: "grant-fence-test", Principal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, TeamIDs: []string{s.teamID}},
		State:   authorization.GrantActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "grant-create", LastAuditEventID: "audit-grant-create",
	}

	before := readOrganizationFence(t, s)
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := backend.CreateGrant(ctx, newGrant)
			if err == nil && (got.ID != newGrant.ID || got.Revision != 1) {
				err = errors.New("concurrent CreateGrant returned a different receipt")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent idempotent CreateGrant: %v", err)
		}
	}
	fence := assertFenceAdvanced(t, s, before, "concurrent grant create")
	grants, err := backend.ListGrants(ctx, principal.Ref)
	if err != nil || len(grants) != 1 {
		t.Fatalf("ListGrants: count=%d err=%v", len(grants), err)
	}

	conflicting := newGrant
	conflicting.Actions = []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.delete"}}
	if _, err := backend.CreateGrant(ctx, conflicting); !errors.Is(err, authorization.ErrConflict) {
		t.Fatalf("same grant ID with different digest = %v, want conflict", err)
	}
	updatedGrant := newGrant
	updatedGrant.Revision = 0
	updatedGrant.ExpiresAt = now.Add(2 * time.Hour)
	updatedGrant.LastMutationID = "grant-update"
	updatedGrant.LastAuditEventID = "audit-grant-update"
	updated, err := backend.UpdateGrant(ctx, updatedGrant, 1)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("UpdateGrant: %+v, %v", updated, err)
	}
	updatedGrant.LastAuditEventID = "audit-grant-update-different"
	if _, err := backend.UpdateGrant(ctx, updatedGrant, 1); !errors.Is(err, authorization.ErrConflict) {
		t.Fatalf("same grant mutation with a different audit event = %v, want conflict", err)
	}
	fence = assertFenceAdvanced(t, s, fence, "grant update")
	revokedGrant, err := backend.RevokeGrant(ctx, newGrant.ID, 2, "grant-revoke", "audit-grant-revoke")
	if err != nil || revokedGrant.State != authorization.GrantRevoked || revokedGrant.Revision != 3 {
		t.Fatalf("RevokeGrant: %+v, %v", revokedGrant, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "grant revoke")

	delegation := authorization.Delegation{
		ID: "delegation-fence-test", OrgID: s.orgID, OwnerTeamID: s.teamID, ServicePrincipal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, TeamIDs: []string{s.teamID}},
		State:   authorization.DelegationActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "delegation-create", LastAuditEventID: "audit-delegation-create",
	}
	createdDelegation, err := backend.CreateDelegation(ctx, delegation)
	if err != nil || createdDelegation.Revision != 1 {
		t.Fatalf("CreateDelegation: %+v, %v", createdDelegation, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "delegation create")
	delegations, err := backend.ListDelegations(ctx, principal.Ref, s.teamID)
	if err != nil || len(delegations) != 1 {
		t.Fatalf("ListDelegations: count=%d err=%v", len(delegations), err)
	}
	updatedDelegation := delegation
	updatedDelegation.Revision = 0
	updatedDelegation.State = authorization.DelegationSuspended
	updatedDelegation.ExpiresAt = now.Add(2 * time.Hour)
	updatedDelegation.LastMutationID = "delegation-suspend"
	updatedDelegation.LastAuditEventID = "audit-delegation-suspend"
	suspended, err := backend.UpdateDelegation(ctx, updatedDelegation, 1)
	if err != nil || suspended.State != authorization.DelegationSuspended || suspended.Revision != 2 {
		t.Fatalf("UpdateDelegation: %+v, %v", suspended, err)
	}
	fence = assertFenceAdvanced(t, s, fence, "delegation suspension")
	revokedDelegation, err := backend.RevokeDelegation(ctx, delegation.ID, 2, "delegation-revoke", "audit-delegation-revoke")
	if err != nil || revokedDelegation.State != authorization.DelegationRevoked || revokedDelegation.Revision != 3 {
		t.Fatalf("RevokeDelegation: %+v, %v", revokedDelegation, err)
	}
	_ = assertFenceAdvanced(t, s, fence, "delegation revocation")
}

// TestOrganizationRevisionFenceSerializesAllPhase3SecuritySources verifies that the
// Identity, CredentialBinding, Grant and Delegation database triggers acquire the same
// transaction-scoped fence lock as CommitPlan. A writer that reaches its AFTER trigger
// while the fence is held must not become visible before that transaction commits.
func TestOrganizationRevisionFenceSerializesAllPhase3SecuritySources(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-fence-serialization")
	const clusterID = "phase3-fence-serialization-cluster"
	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,team_id,display_name,mode)
		VALUES ($1,$2,'Fence serialization cluster','in-cluster')`, clusterID, s.teamID); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := s.IdentityBackend().PutBinding(ctx, identity.CredentialBinding{
		ID: "phase3-fence-serialization-binding", Principal: principal.Ref, ClusterID: clusterID,
		State: identity.BindingPending, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "phase3-binding-create", LastAuditEventID: "phase3-binding-audit",
	}, 0, "phase3-binding-create", "phase3-binding-audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizationBackend().CreateGrant(ctx, authorization.Grant{
		ID: "phase3-fence-serialization-grant", Principal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, ClusterIDs: []string{clusterID}},
		State:   authorization.GrantActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "phase3-grant-create", LastAuditEventID: "phase3-grant-audit",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizationBackend().CreateDelegation(ctx, authorization.Delegation{
		ID: "phase3-fence-serialization-delegation", OrgID: s.orgID, OwnerTeamID: s.teamID,
		ServicePrincipal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, TeamIDs: []string{s.teamID}},
		State:   authorization.DelegationActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "phase3-delegation-create", LastAuditEventID: "phase3-delegation-audit",
	}); err != nil {
		t.Fatal(err)
	}

	writers := []struct {
		name string
		sql  string
		args []any
	}{
		{
			name: "technical identity",
			sql: `UPDATE technical_identities
				SET revision=revision+1,
				    document=jsonb_set(document,'{Revision}',to_jsonb(revision+1))
				WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2`,
			args: []any{principal.Ref.ID, s.orgID},
		},
		{
			name: "credential binding",
			sql: `UPDATE identity_credential_bindings
				SET revision=revision+1,
				    document=jsonb_set(document,'{Revision}',to_jsonb(revision+1))
				WHERE binding_id=$1 AND org_id=$2`,
			args: []any{"phase3-fence-serialization-binding", s.orgID},
		},
		{
			name: "authorization grant",
			sql: `UPDATE authorization_grants
				SET revision=revision+1,
				    document=jsonb_set(document,'{Revision}',to_jsonb(revision+1))
				WHERE grant_id=$1 AND org_id=$2`,
			args: []any{"phase3-fence-serialization-grant", s.orgID},
		},
		{
			name: "authorization delegation",
			sql: `UPDATE authorization_delegations
				SET revision=revision+1,
				    document=jsonb_set(document,'{Revision}',to_jsonb(revision+1))
				WHERE delegation_id=$1 AND org_id=$2`,
			args: []any{"phase3-fence-serialization-delegation", s.orgID},
		},
	}

	for _, writer := range writers {
		writer := writer
		t.Run(writer.name, func(t *testing.T) {
			before := readOrganizationFence(t, s)
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var lockedRevision int64
			if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences
				WHERE organization_id=$1 FOR UPDATE`, s.orgID).Scan(&lockedRevision); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				_, err := s.pool.Exec(ctx, writer.sql, writer.args...)
				done <- err
			}()
			select {
			case err := <-done:
				_ = tx.Rollback(ctx)
				if err != nil {
					t.Fatalf("writer failed before fence was released: %v", err)
				}
				t.Fatal("security writer bypassed the organization fence lock")
			case <-time.After(100 * time.Millisecond):
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("writer after fence release: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("security writer did not resume after fence release")
			}
			assertFenceAdvanced(t, s, before, writer.name)
		})
	}
}

func TestPostgresPhase3RevisionSourcesRejectIndexedDocumentDivergence(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-document-consistency")
	const clusterID = "phase3-document-consistency-cluster"
	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,team_id,display_name,mode)
		VALUES ($1,$2,'Document consistency cluster','in-cluster')`, clusterID, s.teamID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := s.IdentityBackend().PutBinding(ctx, identity.CredentialBinding{
		ID: "phase3-document-consistency-binding", Principal: principal.Ref, ClusterID: clusterID,
		State: identity.BindingPending, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "phase3-consistency-binding-create", LastAuditEventID: "phase3-consistency-binding-audit",
	}, 0, "phase3-consistency-binding-create", "phase3-consistency-binding-audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizationBackend().CreateGrant(ctx, authorization.Grant{
		ID: "phase3-document-consistency-grant", Principal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, ClusterIDs: []string{clusterID}},
		State:   authorization.GrantActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "phase3-consistency-grant-create", LastAuditEventID: "phase3-consistency-grant-audit",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthorizationBackend().CreateDelegation(ctx, authorization.Delegation{
		ID: "phase3-document-consistency-delegation", OrgID: s.orgID, OwnerTeamID: s.teamID,
		ServicePrincipal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: []authorization.OperationAction{{OperationID: "operation.deploy", ActionID: "action.apply"}},
		Targets: authorization.TargetScope{OrgID: s.orgID, TeamIDs: []string{s.teamID}},
		State:   authorization.DelegationActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: "phase3-consistency-delegation-create", LastAuditEventID: "phase3-consistency-delegation-audit",
	}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		sql  string
		args []any
	}{
		{"identity", `UPDATE technical_identities SET state='revoked' WHERE principal_id=$1`, []any{principal.Ref.ID}},
		{"credential binding", `UPDATE identity_credential_bindings SET state='active' WHERE binding_id=$1`, []any{"phase3-document-consistency-binding"}},
		{"grant", `UPDATE authorization_grants SET state='revoked' WHERE grant_id=$1`, []any{"phase3-document-consistency-grant"}},
		{"delegation", `UPDATE authorization_delegations SET state='suspended' WHERE delegation_id=$1`, []any{"phase3-document-consistency-delegation"}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if _, err := s.pool.Exec(ctx, test.sql, test.args...); err == nil {
				t.Fatal("indexed security state changed without the canonical document")
			}
		})
	}
}
