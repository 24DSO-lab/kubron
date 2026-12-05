// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestIdentityOwnerFromTargetPreservesOwnerScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		owner target.OwnerScope
		want  identity.OwnerScope
	}{
		{
			name:  "organization",
			owner: target.OrganizationOwner("org-1"),
			want:  identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"},
		},
		{
			name:  "team",
			owner: target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"},
			want:  identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: "org-1", TeamID: "team-1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := identityOwnerFromTarget(tt.owner)
			if err != nil {
				t.Fatalf("identityOwnerFromTarget() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("identityOwnerFromTarget() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestIdentityOwnerFromTargetRejectsMalformedOwnership(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		owner target.OwnerScope
	}{
		{name: "missing organization", owner: target.OwnerScope{Kind: target.OwnerOrganization}},
		{name: "organization with team", owner: target.OwnerScope{Kind: target.OwnerOrganization, OrgID: "org-1", TeamID: "team-1"}},
		{name: "team without team id", owner: target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1"}},
		{name: "unknown owner", owner: target.OwnerScope{Kind: target.OwnerKind("unknown"), OrgID: "org-1"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := identityOwnerFromTarget(tt.owner); err == nil {
				t.Fatal("identityOwnerFromTarget() accepted malformed ownership")
			}
		})
	}
}
