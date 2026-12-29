// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestAutonomyApplicationAPIRequiresSessionAndUsesAuditedService(t *testing.T) {
	unauthenticated := startedDesktop(t)
	if _, err := unauthenticated.GetAutonomyConfiguration(localAutonomyOwner, false); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("configuration without an authenticated actor = %v, want forbidden", err)
	}

	a := startedDesktop(t)
	admin, err := a.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	owner := localAutonomyOwner
	input := localPolicyInput()
	created, err := a.CreateAutonomyPolicy(owner, input)
	if err != nil || created.Revision != 1 || created.Owner != owner {
		t.Fatalf("create policy = %+v, %v", created, err)
	}
	snapshot, err := a.GetAutonomyConfiguration(owner, false)
	if err != nil || len(snapshot.Policies) != 1 || snapshot.Policies[0].ID != created.ID {
		t.Fatalf("configuration snapshot = %+v, %v", snapshot, err)
	}
	updatedInput := input
	updatedInput.Constraints.ModeCeiling = autonomy.Assisted
	updated, err := a.UpdateAutonomyPolicy(owner, created.ID, created.Revision, updatedInput)
	if err != nil || updated.Revision != created.Revision+1 {
		t.Fatalf("CAS policy update = %+v, %v", updated, err)
	}
	if _, err := a.UpdateAutonomyPolicy(owner, created.ID, created.Revision, input); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale policy revision = %v, want conflict", err)
	}
	if _, err := a.DeactivateAutonomyPolicy(owner, created.ID, updated.Revision); err != nil {
		t.Fatalf("deactivate policy = %v", err)
	}
	if _, err := a.CreateAutonomyPolicy(autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "foreign-org"}, input); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("foreign owner = %v, want forbidden", err)
	}
	_ = admin
	if pending, err := a.criticalAudit.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("audited mutations left pending intents: %+v, %v", pending, err)
	}
}

func TestAutonomousRunReadersAreUnavailableOutsideWebSessionViews(t *testing.T) {
	a := startedDesktop(t)
	if _, err := a.ListAutonomousRuns(localAutonomyOwner, AutonomousRunFilter{}, AutonomousPageCursor{}, 50); !errors.Is(err, runDomain.ErrUnavailable) {
		t.Fatalf("Desktop Run history API = %v, want unavailable", err)
	}
	if _, err := a.ListAutonomousRunSteps(localAutonomyOwner, "run-test", AutonomousPageCursor{}, 50); !errors.Is(err, runDomain.ErrUnavailable) {
		t.Fatalf("Desktop Run steps API = %v, want unavailable", err)
	}
}

func TestWebTriggerAdministrationIsUnavailableOutsideWebSessionViews(t *testing.T) {
	a := startedDesktop(t)
	if _, err := a.ListWebTriggerSources(); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("Desktop Trigger source list = %v, want unavailable", err)
	}
	if _, err := a.SetWebTriggerSource(WebTriggerSourceInput{}, 0); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("Desktop Trigger source mutation = %v, want unavailable", err)
	}
	if _, err := a.ListWebTriggerReceipts("", 50); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("Desktop Trigger receipt list = %v, want unavailable", err)
	}
}
