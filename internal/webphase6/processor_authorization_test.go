// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestResolvePhase6ProcessorPrincipalIsOrganizationScoped(t *testing.T) {
	mappings := map[string]string{"org-a": "processor-a", "org-b": "processor-b"}
	for orgID, wantID := range mappings {
		got, err := ResolvePhase6ProcessorPrincipal(mappings, orgID)
		if err != nil || got.Kind != identity.PrincipalService || got.ID != wantID || got.OrgID != orgID || got.TeamID != "" {
			t.Fatalf("processor for %s = %+v, %v", orgID, got, err)
		}
	}
	if _, err := ResolvePhase6ProcessorPrincipal(mappings, "org-c"); err == nil {
		t.Fatal("unmapped Organization must not inherit another processor")
	}
	if _, err := ResolvePhase6ProcessorPrincipal(map[string]string{"org-a": "processor-a"}, ""); err == nil {
		t.Fatal("empty Organization must fail closed")
	}
	if _, err := ResolvePhase6ProcessorPrincipal(map[string]string{"org-a": ""}, "org-a"); err == nil {
		t.Fatal("empty ServicePrincipal ID must fail closed")
	}
	_ = authorization.ErrForbidden
}
