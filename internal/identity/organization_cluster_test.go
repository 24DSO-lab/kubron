// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package identity_test

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestService_ServicePrincipalMayBindOrganizationOwnedCluster(t *testing.T) {
	e := newEnv(t)
	service := e.createService("org-binding-service")
	binding, err := e.svc.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: orgAdmin, Principal: service.Ref, ClusterID: "cl-org", MutationID: e.mut(),
	})
	if err != nil {
		t.Fatalf("ServicePrincipal binding to Organization-owned Cluster: %v", err)
	}
	if binding.Principal != service.Ref || binding.ClusterID != "cl-org" || binding.State != identity.BindingPending {
		t.Fatalf("wrong binding: %+v", binding)
	}

	team := e.createTeam("org-binding-team")
	if _, err := e.svc.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: adminA, Principal: team.Ref, ClusterID: "cl-org", MutationID: e.mut(),
	}); err == nil {
		t.Fatal("TeamPrincipal must not bind to an Organization-owned Cluster")
	}
}
