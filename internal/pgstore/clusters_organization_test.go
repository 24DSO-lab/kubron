// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"bytes"
	"context"
	"errors"
	"database/sql"
	"testing"
)

func TestClustersOrganizationOwnedRoundTrip(t *testing.T) {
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
