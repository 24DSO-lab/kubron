// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
)

type identityRecordsStub struct {
	principal              identity.Identity
	binding                identity.CredentialBinding
	resolveErr, bindingErr error
	gotKind                identity.PrincipalKind
	gotID                  string
}

func (s *identityRecordsStub) ResolveByID(_ context.Context, kind identity.PrincipalKind, id string) (identity.Identity, error) {
	s.gotKind, s.gotID = kind, id
	if s.principal.Ref.Kind != kind || s.principal.Ref.ID != id {
		return identity.Identity{}, identity.ErrNotFound
	}
	return s.principal, s.resolveErr
}
func (s *identityRecordsStub) ResolveBinding(context.Context, identity.PrincipalRef, string) (identity.CredentialBinding, error) {
	return s.binding, s.bindingErr
}

type credentialListStub struct {
	metas []credential.Meta
	err   error
}

func (s credentialListStub) ListPrincipal(context.Context, identity.PrincipalRef) ([]credential.Meta, error) {
	return s.metas, s.err
}

func (s credentialListStub) ListPrincipalForCluster(_ context.Context, principal identity.PrincipalRef, clusterID, bindingID string) ([]credential.Meta, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []credential.Meta
	for _, meta := range s.metas {
		if meta.ClusterID == clusterID && meta.BindingID == bindingID && meta.Key.Principal == principal {
			out = append(out, meta)
		}
	}
	return out, nil
}

func trustedFixture() (plan.OwnerScope, plan.IdentityBinding, *identityRecordsStub, credentialListStub) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	identityOwner := identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"}
	created := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "admin-1"}
	current := identity.Identity{
		Ref: principal, Owner: identityOwner, DisplayName: "Service principal",
		State: identity.IdentityActive, Revision: 3, CreatedBy: actor,
		CreatedAt: created, UpdatedAt: created, LastMutationID: "identity-mutation-1", LastAuditEventID: "identity-audit-1",
	}
	binding := identity.CredentialBinding{
		ID: "binding-1", Principal: principal, ClusterID: "cluster-1", State: identity.BindingActive, Revision: 4,
		CreatedBy: actor, CreatedAt: created, UpdatedAt: created,
		LastMutationID: "binding-mutation-1", LastAuditEventID: "binding-audit-1",
	}
	selector := base64.RawURLEncoding.EncodeToString([]byte(string(principal.Kind) + "\x00" + principal.ID))
	planBinding := plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: 3, CredentialBindingRef: binding.ID, CredentialBindingRevision: 4, CredentialVersion: 5, ClusterID: "cluster-1"}
	meta := credential.Meta{Key: credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding-1"},
		Kind: credential.KindStatic, Version: 5, UpdatedAt: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
		KeyID: "key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: "credential-audit-1",
	}
	records := &identityRecordsStub{principal: current, binding: binding}
	return owner, planBinding, records, credentialListStub{metas: []credential.Meta{meta}}
}

func TestTrustedResolverChecksAllCurrentIdentityAndCredentialRevisions(t *testing.T) {
	owner, binding, records, credentials := trustedFixture()
	resolver := NewTrustedResolver(records, credentials)
	resolver.now = func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) }
	principal, err := resolver.ResolvePlanIdentity(context.Background(), owner, binding)
	if err != nil {
		t.Fatalf("ResolvePlanIdentity: %v", err)
	}
	if principal.ID != "service-1" || principal.Kind != identity.PrincipalService || records.gotKind != identity.PrincipalService || records.gotID != "service-1" {
		t.Fatalf("principal must be resolved by trusted kind+ID: %+v %+v", principal, records)
	}
}

func TestTrustedResolverDoesNotInferServicePrincipalOwnerFromTeamPlan(t *testing.T) {
	_, binding, records, credentials := trustedFixture()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	resolver := NewTrustedResolver(records, credentials)
	resolver.now = func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) }
	got, err := resolver.ResolvePlanIdentity(context.Background(), owner, binding)
	if err != nil {
		t.Fatalf("Organization-owned ServicePrincipal must resolve for same-Organization Team Plan: %v", err)
	}
	if got.Kind != identity.PrincipalService || records.gotKind != identity.PrincipalService ||
		records.gotID != "service-1" || records.principal.Owner.Kind != identity.OwnerOrganization ||
		records.principal.Owner.OrgID != owner.OrganizationID {
		t.Fatalf("resolver inferred principal ownership from Plan Owner: %+v %+v", got, records)
	}
}

func TestTrustedResolverAllowsTeamPrincipalOnItsOwnTeamForOrganizationPlan(t *testing.T) {
	owner, binding, records, credentials := trustedFixture()
	principal := identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-principal-1", OrgID: "org-1", TeamID: "team-2"}
	current := records.principal
	current.Ref = principal
	current.Owner = identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: "org-1", TeamID: "team-2"}
	records.principal = current
	records.binding.Principal = principal
	binding.PrincipalRef = base64.RawURLEncoding.EncodeToString([]byte("team\x00team-principal-1"))
	credentials.metas[0].Key.Principal = principal
	resolver := NewTrustedResolver(records, credentials)
	resolver.now = func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) }
	got, err := resolver.ResolvePlanIdentity(context.Background(), owner, binding)
	if err != nil {
		t.Fatalf("TeamPrincipal must resolve from its own trusted Team owner for an Organization Plan: %v", err)
	}
	if got != principal || records.gotKind != identity.PrincipalTeam || records.gotID != principal.ID {
		t.Fatalf("wrong TeamPrincipal resolved: %+v %+v", got, records)
	}

	// A Team-owned Plan cannot borrow a different Team's TeamPrincipal.
	otherTeamPlan := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	if _, err := resolver.ResolvePlanIdentity(context.Background(), otherTeamPlan, binding); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("cross-Team Plan borrowed TeamPrincipal: %v", err)
	}
}

func TestTrustedResolverFailsClosedForEveryMismatch(t *testing.T) {
	cases := map[string]func(*plan.OwnerScope, *plan.IdentityBinding, *identityRecordsStub, *credentialListStub){
		"principal ref mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.PrincipalRef = "missing"
		},
		"principal revision mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.PrincipalRevision++
		},
		"binding ref mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.CredentialBindingRef = "other"
		},
		"binding revision mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.CredentialBindingRevision++
		},
		"credential version mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.CredentialVersion++
		},
		"cluster mismatch": func(_ *plan.OwnerScope, b *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			b.ClusterID = "other"
		},
		"tenant mismatch": func(o *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, _ *credentialListStub) {
			o.OrganizationID = "other-org"
		},
		"revoked principal": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, r *identityRecordsStub, _ *credentialListStub) {
			r.resolveErr = identity.ErrRevoked
		},
		"principal owner mismatch": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, r *identityRecordsStub, _ *credentialListStub) {
			r.principal.Owner = identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: "org-1", TeamID: "team-1"}
		},
		"binding principal mismatch": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, r *identityRecordsStub, _ *credentialListStub) {
			r.binding.Principal = identity.PrincipalRef{Kind: identity.PrincipalService, ID: "other-service", OrgID: "org-1"}
		},
		"binding cluster mismatch": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, r *identityRecordsStub, _ *credentialListStub) {
			r.binding.ClusterID = "other-cluster"
		},
		"revoked binding": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, r *identityRecordsStub, _ *credentialListStub) {
			r.bindingErr = identity.ErrRevoked
		},
		"missing credential": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas = nil
		},
		"credential storage unavailable": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.err = errors.New("store unavailable")
		},
		"credential principal mismatch": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas[0].Key.Principal = identity.PrincipalRef{Kind: identity.PrincipalService, ID: "other-service", OrgID: "org-1"}
		},
		"credential legacy scope": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas[0].Scope = credential.ScopeTeam
		},
		"credential envelope mismatch": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas[0].EncFormat = credential.EncLegacyV1
		},
		"credential key id missing": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas[0].KeyID = ""
		},
		"credential updated timestamp missing": func(_ *plan.OwnerScope, _ *plan.IdentityBinding, _ *identityRecordsStub, c *credentialListStub) {
			c.metas[0].UpdatedAt = time.Time{}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			o, b, r, c := trustedFixture()
			mutate(&o, &b, r, &c)
			resolver := NewTrustedResolver(r, c)
			resolver.now = func() time.Time { return time.Now() }
			if _, err := resolver.ResolvePlanIdentity(context.Background(), o, b); err == nil {
				t.Fatal("mismatched or unavailable trusted record accepted")
			}
		})
	}
}

func TestTrustedResolverRejectsExpiredCredential(t *testing.T) {
	o, b, r, c := trustedFixture()
	expired := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	c.metas[0].ExpiresAt = &expired
	resolver := NewTrustedResolver(r, c)
	resolver.now = func() time.Time { return time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC) }
	if _, err := resolver.ResolvePlanIdentity(context.Background(), o, b); !errors.Is(err, ErrCredentialExpired) {
		t.Fatalf("expected expiry rejection, got %v", err)
	}
}

func TestTrustedResolverRequiresBothServices(t *testing.T) {
	resolver := NewTrustedResolver(nil, nil)
	if _, err := resolver.ResolvePlanIdentity(context.Background(), plan.OwnerScope{}, plan.IdentityBinding{}); !errors.Is(err, ErrIdentityResolverUnavailable) {
		t.Fatalf("expected missing resolver error, got %v", err)
	}
}
