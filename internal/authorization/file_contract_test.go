// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/authorization/authorizationtest"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestFileBackend_Contract(t *testing.T) {
	authorizationtest.Run(t, func(t *testing.T) authorizationtest.Harness {
		dir := t.TempDir()
		b, err := authorization.OpenFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		return authorizationtest.Harness{
			Grants: b, Delegations: b,
			Reopen: func(t *testing.T) (authorization.GrantBackend, authorization.DelegationBackend) {
				nb, err := authorization.OpenFile(dir)
				if err != nil {
					t.Fatalf("reopen: %v", err)
				}
				return nb, nb
			},
		}
	})
}

func TestFileBackend_LocalPermissionGrantLifecycleAndV1Upgrade(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "authorization.json"), []byte(`{"version":1,"grants":[],"delegations":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	backend, err := authorization.OpenFile(dir)
	if err != nil {
		t.Fatalf("open legacy v1 file: %v", err)
	}
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	grant := authorization.LocalPermissionGrant{
		ID: "local-permission-1", Principal: principal, PrincipalRevision: 1,
		Permission: auth.PermOperate, ClusterID: "cluster-1", State: authorization.LocalPermissionActive,
		ExpiresAt:      time.Now().UTC().Add(24 * time.Hour),
		CreatedBy:      identity.ActorRef{Kind: identity.ActorUser, ID: "admin-1"},
		LastMutationID: "mutation-create-1", LastAuditEventID: "event-create-1",
	}
	created, err := backend.CreateLocalPermissionGrant(context.Background(), grant)
	if err != nil || created.Revision != 1 {
		t.Fatalf("create: %+v %v", created, err)
	}
	if _, err := backend.CreateLocalPermissionGrant(context.Background(), grant); err != nil {
		t.Fatalf("idempotent create replay: %v", err)
	}
	duplicate := grant
	duplicate.ID, duplicate.LastMutationID, duplicate.LastAuditEventID = "local-permission-2", "mutation-create-2", "event-create-2"
	if _, err := backend.CreateLocalPermissionGrant(context.Background(), duplicate); !errors.Is(err, authorization.ErrConflict) {
		t.Fatalf("second active grant for same principal/permission/cluster = %v", err)
	}
	listed, err := backend.ListLocalPermissionGrants(context.Background(), principal)
	if err != nil || len(listed) != 1 || listed[0].ID != grant.ID {
		t.Fatalf("list: %+v %v", listed, err)
	}
	revoked, err := backend.RevokeLocalPermissionGrant(context.Background(), grant.ID, 1, "mutation-revoke-1", "event-revoke-1")
	if err != nil || revoked.State != authorization.LocalPermissionRevoked || revoked.Revision != 2 {
		t.Fatalf("revoke: %+v %v", revoked, err)
	}
	if _, err := backend.RevokeLocalPermissionGrant(context.Background(), grant.ID, 1, "mutation-revoke-1", "event-revoke-1"); err != nil {
		t.Fatalf("idempotent revoke replay: %v", err)
	}
	if _, err := backend.RevokeLocalPermissionGrant(context.Background(), grant.ID, ^uint64(0), "mutation-overflow", "event-overflow"); !errors.Is(err, authorization.ErrInvalid) {
		t.Fatalf("overflowing expected revision must be rejected: %v", err)
	}
	reopened, err := authorization.OpenFile(dir)
	if err != nil {
		t.Fatalf("reopen upgraded file: %v", err)
	}
	got, err := reopened.GetLocalPermissionGrant(context.Background(), grant.ID)
	if err != nil || got.State != authorization.LocalPermissionRevoked || got.Revision != 2 {
		t.Fatalf("persisted revoked grant: %+v %v", got, err)
	}
}
