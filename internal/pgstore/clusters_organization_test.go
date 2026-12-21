// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestClustersSaveCannotReassignExistingOrganizationOwner(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	c := s.Clusters()
	original := []byte("apiVersion: v1\nkind: Config\n")
	if err := c.Save(&Cluster{
		ID: "org-owner-immutable", DisplayName: "Organization cluster", Environment: "prod",
		ContextName: "org-context", OrganizationOwned: true,
	}, original); err != nil {
		t.Fatalf("create Organization-owned cluster: %v", err)
	}
	// A Team-scoped Save must not take ownership of an Organization-owned Cluster,
	// regardless of whether the caller supplies a replacement kubeconfig.
	if err := c.Save(&Cluster{ID: "org-owner-immutable", DisplayName: "Team takeover"}, []byte("replacement kubeconfig")); !errors.Is(err, ErrClusterNotFound) {
		t.Fatalf("Team Save changed Organization ownership = %v, want not-found", err)
	}
	if err := c.Save(&Cluster{ID: "org-owner-immutable", DisplayName: "Team takeover"}, nil); !errors.Is(err, ErrClusterNotFound) {
		t.Fatalf("Team metadata-only Save changed Organization ownership = %v, want not-found", err)
	}
	got, err := c.Get("org-owner-immutable")
	if err != nil || !got.OrganizationOwned || got.TeamID != "" || got.DisplayName != "Organization cluster" {
		t.Fatalf("Organization owner or metadata changed after rejected Team Save: %+v, %v", got, err)
	}
	stored, err := c.Kubeconfig(got.ID)
	if err != nil || !bytes.Equal(stored, original) {
		t.Fatalf("Organization kubeconfig changed after rejected Team Save: %q, %v", stored, err)
	}
}

func TestClustersDatabaseRejectsOwnershipTransferWithinOrganization(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	clusters := s.Clusters()
	if err := clusters.Save(&Cluster{
		ID: "immutable-team-owner", DisplayName: "Team cluster", TeamID: s.teamID,
	}, []byte("team kubeconfig")); err != nil {
		t.Fatalf("create Team-owned cluster: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE clusters SET team_id=NULL WHERE id=$1 AND org_id=$2`,
		"immutable-team-owner", s.orgID); err == nil {
		t.Fatal("database allowed Team-owned Cluster to become Organization-owned")
	}
	if err := clusters.Save(&Cluster{
		ID: "immutable-org-owner", DisplayName: "Organization cluster", OrganizationOwned: true,
	}, []byte("organization kubeconfig")); err != nil {
		t.Fatalf("create Organization-owned cluster: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE clusters SET team_id=$1 WHERE id=$2 AND org_id=$3`,
		s.teamID, "immutable-org-owner", s.orgID); err == nil {
		t.Fatal("database allowed Organization-owned Cluster to become Team-owned")
	}
	var organizationOwned bool
	if err := s.pool.QueryRow(ctx, `SELECT team_id IS NULL FROM clusters WHERE id=$1 AND org_id=$2`,
		"immutable-org-owner", s.orgID).Scan(&organizationOwned); err != nil || !organizationOwned {
		t.Fatalf("Organization owner changed after rejected transfer: organizationOwned=%v err=%v", organizationOwned, err)
	}
}

func TestClustersOrganizationOwnedRoundTrip(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	c := s.Clusters()
	kubeconfig := []byte("apiVersion: v1\nkind: Config\n")
	if err := c.Save(&Cluster{
		ID: "org-owned-cluster", DisplayName: "Organization cluster", Environment: "prod",
		ContextName: "org-context", OrganizationOwned: true,
	}, kubeconfig); err != nil {
		t.Fatalf("save Organization-owned cluster: %v", err)
	}
	got, err := c.Get("org-owned-cluster")
	if err != nil || !got.OrganizationOwned || got.TeamID != "" {
		t.Fatalf("Organization owner was not preserved: %+v, %v", got, err)
	}
	var orgID string
	var teamID sql.NullString
	if err := s.pool.QueryRow(context.Background(),
		`SELECT org_id,team_id FROM clusters WHERE id=$1`, got.ID).Scan(&orgID, &teamID); err != nil {
		t.Fatal(err)
	}
	if orgID != s.orgID || teamID.Valid {
		t.Fatalf("wrong persisted ownership: org=%q team=%+v", orgID, teamID)
	}
	if team, ok := s.Access().ClusterTeam(got.ID); !ok || team != "" {
		t.Fatalf("Organization-owned cluster access snapshot = %q, %t", team, ok)
	}
	if raw, err := c.Kubeconfig(got.ID); err != nil || !bytes.Equal(raw, kubeconfig) {
		t.Fatalf("Organization-owned kubeconfig: %q, %v", raw, err)
	}

	// Organization-owned names are unique within the Organization.
	if err := c.Save(&Cluster{ID: "org-owned-duplicate", DisplayName: "organization CLUSTER", OrganizationOwned: true}, kubeconfig); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate Organization cluster name = %v, want conflict", err)
	}
	// Legacy omission still selects the default Team; it is not reinterpreted as Organization ownership.
	if err := c.Save(&Cluster{ID: "legacy-default-team", DisplayName: "Legacy Team cluster"}, kubeconfig); err != nil {
		t.Fatal(err)
	}
	legacy, err := c.Get("legacy-default-team")
	if err != nil || legacy.OrganizationOwned || legacy.TeamID != s.teamID {
		t.Fatalf("legacy default-Team behavior changed: %+v, %v", legacy, err)
	}
	if err := c.Save(&Cluster{ID: "invalid-org-owner", TeamID: s.teamID, OrganizationOwned: true, DisplayName: "Invalid"}, kubeconfig); err == nil {
		t.Fatal("Organization owner with a TeamID must be rejected")
	}
}
