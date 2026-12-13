// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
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

// mockCriticalRecorder is a test-only CriticalRecorder that returns pre-configured outcomes.
type mockCriticalRecorder struct {
	outcomes map[string]audit.CriticalOutcome
	err      error
}

func (m *mockCriticalRecorder) AppendIntent(ctx context.Context, in audit.CriticalIntent) error {
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockCriticalRecorder) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if m.err != nil {
		return m.err
	}
	if m.outcomes == nil {
		m.outcomes = make(map[string]audit.CriticalOutcome)
	}
	m.outcomes[out.EventID] = out
	return nil
}

func (m *mockCriticalRecorder) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	return audit.CriticalIntent{}, audit.ErrCriticalNotFound
}

func (m *mockCriticalRecorder) GetOutcome(ctx context.Context, orgID, eventID string) (audit.CriticalOutcome, error) {
	if m.err != nil {
		return audit.CriticalOutcome{}, m.err
	}
	if m.outcomes == nil {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	if out, ok := m.outcomes[eventID]; ok {
		return out, nil
	}
	return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
}

func (m *mockCriticalRecorder) ListPending(ctx context.Context, orgID string, limit int) ([]audit.CriticalIntent, error) {
	return nil, nil
}

// credentialListStubWithRecorder extends credentialListStub with a CriticalRecorder for audit checks.
type credentialListStubWithRecorder struct {
	credentialListStub
	recorder audit.CriticalRecorder
}

func (s credentialListStubWithRecorder) ListPrincipalForCluster(ctx context.Context, principal identity.PrincipalRef, clusterID, bindingID string) ([]credential.Meta, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []credential.Meta
	for _, meta := range s.metas {
		if meta.ClusterID == clusterID && meta.BindingID == bindingID && meta.Key.Principal == principal {
			// Simulate the audit check that ListPrincipalForCluster does.
			if s.recorder == nil || meta.LastAuditEventID == "" {
				return nil, credential.ErrCredentialUnconfirmed
			}
			outcome, err := s.recorder.GetOutcome(ctx, principal.OrgID, meta.LastAuditEventID)
			if err != nil {
				if errors.Is(err, audit.ErrCriticalNotFound) {
					return nil, credential.ErrCredentialUnconfirmed
				}
				return nil, credential.ErrAuditUnavailable
			}
			if outcome.EventID != meta.LastAuditEventID ||
				outcome.Result != audit.CriticalSucceeded ||
				outcome.ResourceRevision != uint64(meta.Version) {
				return nil, credential.ErrCredentialUnconfirmed
			}
			out = append(out, meta)
		}
	}
	return out, nil
}

// TestTrustedResolverAuditScenarios covers the 8 mandatory audit/identity scenarios.
func TestTrustedResolverAuditScenarios(t *testing.T) {
	baseTime := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-1"}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	identityOwner := identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "admin-1"}
	clusterID := "cluster-1"
	bindingID := "binding-1"
	auditEventID := "credential-audit-1"

	currentIdentity := identity.Identity{
		Ref: principal, Owner: identityOwner, DisplayName: "Service principal",
		State: identity.IdentityActive, Revision: 3, CreatedBy: actor,
		CreatedAt: baseTime, UpdatedAt: baseTime, LastMutationID: "identity-mutation-1", LastAuditEventID: "identity-audit-1",
	}
	currentBinding := identity.CredentialBinding{
		ID: bindingID, Principal: principal, ClusterID: clusterID, State: identity.BindingActive, Revision: 4,
		CreatedBy: actor, CreatedAt: baseTime, UpdatedAt: baseTime,
		LastMutationID: "binding-mutation-1", LastAuditEventID: "binding-audit-1",
	}
	selector := base64.RawURLEncoding.EncodeToString([]byte(string(principal.Kind) + "\x00" + principal.ID))

	baseMeta := credential.Meta{
		Key:  credential.Key{ClusterID: clusterID, Scope: credential.ScopePrincipal, Principal: principal, BindingID: bindingID},
		Kind: credential.KindStatic, Version: 5, UpdatedAt: baseTime,
		KeyID: "key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: auditEventID,
	}

	testCases := []struct {
		name          string
		setupRecorder func() audit.CriticalRecorder
		setupMeta     func() credential.Meta
		wantErr       error
		checkErrIs    bool
	}{
		{
			name: "confirmed audit (CriticalSucceeded) - success",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 5, CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta: func() credential.Meta { return baseMeta },
			wantErr:   nil,
		},
		{
			name: "audit ResourceRevision below credential version",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{outcomes: map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 4, CompletedAt: baseTime.Add(time.Second)},
				}}
			},
			setupMeta: func() credential.Meta { return baseMeta },
			wantErr:   credential.ErrCredentialUnconfirmed, checkErrIs: true,
		},
		{
			name: "audit ResourceRevision above credential version",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{outcomes: map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 6, CompletedAt: baseTime.Add(time.Second)},
				}}
			},
			setupMeta: func() credential.Meta { return baseMeta },
			wantErr:   credential.ErrCredentialUnconfirmed, checkErrIs: true,
		},
		{
			name: "zero audit ResourceRevision",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{outcomes: map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 0, CompletedAt: baseTime.Add(time.Second)},
				}}
			},
			setupMeta: func() credential.Meta { return baseMeta },
			wantErr:   credential.ErrCredentialUnconfirmed, checkErrIs: true,
		},
		{
			name: "audit outcome EventID mismatch",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{outcomes: map[string]audit.CriticalOutcome{
					auditEventID: {EventID: "different-event", Result: audit.CriticalSucceeded, ResourceRevision: 5, CompletedAt: baseTime.Add(time.Second)},
				}}
			},
			setupMeta: func() credential.Meta { return baseMeta },
			wantErr:   credential.ErrCredentialUnconfirmed, checkErrIs: true,
		},
		{
			name: "absent audit (ErrCriticalNotFound) - ErrCredentialUnconfirmed",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{} // no outcomes
			},
			setupMeta:  func() credential.Meta { return baseMeta },
			wantErr:    credential.ErrCredentialUnconfirmed,
			checkErrIs: true,
		},
		{
			name: "unknown audit (CriticalUnknown) - ErrCredentialUnconfirmed",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalUnknown, ResourceRevision: 1, ReasonCode: "cas_conflict", CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta:  func() credential.Meta { return baseMeta },
			wantErr:    credential.ErrCredentialUnconfirmed,
			checkErrIs: true,
		},
		{
			name: "failed audit (CriticalFailed) - ErrCredentialUnconfirmed",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalFailed, ResourceRevision: 1, ReasonCode: "cas_conflict", CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta:  func() credential.Meta { return baseMeta },
			wantErr:    credential.ErrCredentialUnconfirmed,
			checkErrIs: true,
		},
		{
			name: "audit error (journal unavailable) - ErrAuditUnavailable",
			setupRecorder: func() audit.CriticalRecorder {
				return &mockCriticalRecorder{err: errors.New("journal down")}
			},
			setupMeta:  func() credential.Meta { return baseMeta },
			wantErr:    credential.ErrAuditUnavailable,
			checkErrIs: true,
		},
		{
			name: "wrong cluster - filtered out, ErrIdentityMismatch",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta: func() credential.Meta {
				m := baseMeta
				m.ClusterID = "other-cluster"
				return m
			},
			wantErr:    ErrIdentityMismatch,
			checkErrIs: true,
		},
		{
			name: "wrong principal - filtered out, ErrIdentityMismatch",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta: func() credential.Meta {
				m := baseMeta
				m.Key.Principal = identity.PrincipalRef{Kind: identity.PrincipalService, ID: "other-service", OrgID: "org-1"}
				return m
			},
			wantErr:    ErrIdentityMismatch,
			checkErrIs: true,
		},
		{
			name: "wrong binding - filtered out, ErrIdentityMismatch",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta: func() credential.Meta {
				m := baseMeta
				m.BindingID = "other-binding"
				return m
			},
			wantErr:    ErrIdentityMismatch,
			checkErrIs: true,
		},
		{
			name: "wrong version - filtered out, ErrIdentityMismatch",
			setupRecorder: func() audit.CriticalRecorder {
				rec := &mockCriticalRecorder{}
				rec.outcomes = map[string]audit.CriticalOutcome{
					auditEventID: {EventID: auditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 999, CompletedAt: baseTime.Add(time.Second)},
				}
				return rec
			},
			setupMeta: func() credential.Meta {
				m := baseMeta
				m.Version = 999
				return m
			},
			wantErr:    ErrCredentialVersionMismatch,
			checkErrIs: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			records := &identityRecordsStub{principal: currentIdentity, binding: currentBinding}
			meta := tc.setupMeta()
			credentials := credentialListStubWithRecorder{
				credentialListStub: credentialListStub{metas: []credential.Meta{meta}},
				recorder:           tc.setupRecorder(),
			}
			resolver := NewTrustedResolver(records, credentials)
			resolver.now = func() time.Time { return baseTime }

			bindingVersion := uint64(baseMeta.Version) // Use base version for binding, meta might be modified in test
			binding := plan.IdentityBinding{
				Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: 3,
				CredentialBindingRef: bindingID, CredentialBindingRevision: 4, CredentialVersion: bindingVersion, ClusterID: clusterID,
			}
			got, err := resolver.ResolvePlanIdentity(context.Background(), owner, binding)
			if tc.wantErr != nil && got != (identity.PrincipalRef{}) {
				t.Fatalf("failed credential audit returned an Execution Identity: %+v", got)
			}
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if tc.checkErrIs {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
			} else {
				if err != tc.wantErr {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
			}
		})
	}
}
