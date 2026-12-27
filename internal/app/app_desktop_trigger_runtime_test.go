// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

type desktopTriggerIdentityReader struct {
	principal identity.Identity
	err       error
}

func (r desktopTriggerIdentityReader) Resolve(_ context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if r.err != nil {
		return identity.Identity{}, r.err
	}
	if r.principal.Ref != ref {
		return identity.Identity{}, identity.ErrNotFound
	}
	return r.principal, nil
}

type desktopTriggerOutcomeReader struct {
	outcome audit.CriticalOutcome
	err     error
}

func (r desktopTriggerOutcomeReader) GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error) {
	return r.outcome, r.err
}

func TestDesktopTriggerProcessorRequiresAuditedOrganizationServicePrincipal(t *testing.T) {
	ctx := context.Background()
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "desktop-processor", OrgID: target.LocalOrgID}
	now := time.Now().UTC()
	principal := identity.Identity{Ref: ref, Owner: identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID},
		DisplayName: "Desktop Trigger processor", State: identity.IdentityActive, Revision: 3,
		CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "desktop-admin"}, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		LastMutationID: "principal-mutation", LastAuditEventID: "principal-event"}
	outcome := audit.CriticalOutcome{EventID: principal.LastAuditEventID, Result: audit.CriticalSucceeded,
		ResourceRevision: principal.Revision, CompletedAt: now}
	identities := desktopTriggerIdentityReader{principal: principal}
	outcomes := desktopTriggerOutcomeReader{outcome: outcome}
	if err := verifyDesktopTriggerProcessorPrincipal(ctx, identities, outcomes, ref.ID); err != nil {
		t.Fatalf("valid audited Organization processor must pass startup validation: %v", err)
	}
	cases := map[string]struct {
		id        string
		principal identity.Identity
		outcomes  desktopTriggerOutcomeReader
	}{
		"absent principal": {id: "missing-processor", principal: principal, outcomes: outcomes},
		"wrong owner": {id: ref.ID, principal: func() identity.Identity {
			copy := principal
			copy.Owner = identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: target.LocalOrgID, TeamID: "team-a"}
			return copy
		}(), outcomes: outcomes},
		"revoked principal": {id: ref.ID, principal: func() identity.Identity {
			copy := principal
			copy.State = identity.IdentityRevoked
			return copy
		}(), outcomes: outcomes},
		"missing audit outcome": {id: ref.ID, principal: principal, outcomes: desktopTriggerOutcomeReader{err: errors.New("audit unavailable")}},
		"stale audit revision": {id: ref.ID, principal: principal, outcomes: desktopTriggerOutcomeReader{outcome: func() audit.CriticalOutcome {
			copy := outcome
			copy.ResourceRevision--
			return copy
		}()}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := verifyDesktopTriggerProcessorPrincipal(ctx, desktopTriggerIdentityReader{principal: tc.principal}, tc.outcomes, tc.id); err == nil {
				t.Fatal("processor trust failure must keep Desktop receipt processing disabled")
			}
		})
	}
}
