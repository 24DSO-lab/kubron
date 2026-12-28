// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

func testEncodePrincipalRef(principal identity.PrincipalRef) string {
	return base64.RawStdEncoding.EncodeToString([]byte(strings.Join([]string{
		string(principal.Kind), principal.ID,
	}, "\x00")))
}

func decodePlanPrincipalRef(selector string, s *Store) (identity.PrincipalRef, error) {
	raw, err := base64.RawStdEncoding.DecodeString(selector)
	if err != nil {
		return identity.PrincipalRef{}, err
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 2 || parts[1] == "" {
		return identity.PrincipalRef{}, fmt.Errorf("invalid principal selector")
	}
	kind := identity.PrincipalKind(parts[0])
	if kind != identity.PrincipalTeam && kind != identity.PrincipalService {
		return identity.PrincipalRef{}, fmt.Errorf("unsupported principal kind")
	}
	if s == nil || s.IdentityBackend() == nil {
		return identity.PrincipalRef{}, fmt.Errorf("identity backend unavailable")
	}
	current, err := s.IdentityBackend().GetByID(context.Background(), kind, parts[1])
	if err != nil {
		return identity.PrincipalRef{}, err
	}
	if current.Validate() != nil || current.Ref.Kind != kind || current.Ref.ID != parts[1] {
		return identity.PrincipalRef{}, fmt.Errorf("trusted principal lookup mismatch")
	}
	return current.Ref, nil
}

// planFixtureOptions adjusts the Plan fixtures built in one test Store.
type planFixtureOptions struct {
	// triggerKind is recorded in the fixture Plan provenance. Tests that need a Plan which
	// cannot originate from the manual Phase 5 flow change it.
	triggerKind string
	// actionCount is the number of identical Actions in the fixture Plan.
	actionCount int
}

// planFixtureOverrides is keyed by *Store: every test owns its Store, so parallel tests
// cannot see each other's options.
var planFixtureOverrides sync.Map

func planFixture(s *Store) planFixtureOptions {
	if o, ok := planFixtureOverrides.Load(s); ok {
		return o.(planFixtureOptions)
	}
	return planFixtureOptions{triggerKind: "manual", actionCount: 1}
}

// setPlanFixture applies change to the fixtures of s and returns a func that undoes it.
func setPlanFixture(s *Store, change func(*planFixtureOptions)) (restore func()) {
	previous := planFixture(s)
	next := previous
	change(&next)
	planFixtureOverrides.Store(s, next)
	return func() { planFixtureOverrides.Store(s, previous) }
}

func pgFixtureActions(count int) []plan.ActionInput {
	actions := make([]plan.ActionInput, count)
	for i := range actions {
		actions[i] = plan.ActionInput{
			Action: plan.ActionRef{ID: "action.test", Version: 1}, SchemaVersion: 1,
			CanonicalInputs: json.RawMessage(`{"kind":"Deployment","name":"workload","namespace":"default"}`),
			InputDigest:     plan.Digest([]byte(`{"kind":"Deployment","name":"workload","namespace":"default"}`)),
		}
	}
	return actions
}

func pgPlanFixture(t *testing.T, s *Store, id, auditID string) (plan.Plan, plan.OwnerScope, string) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	return pgPlanFixtureForOwner(t, s, id, auditID, owner)
}

func pgPlanFixtureForOwner(t *testing.T, s *Store, id, auditID string, owner plan.OwnerScope) (plan.Plan, plan.OwnerScope, string) {
	clusterTeam := owner.TeamID
	clusterKind := target.OwnerOrganization
	if clusterTeam == "" && owner.OrganizationID == s.orgID {
		clusterTeam = s.teamID
	}
	if clusterTeam != "" {
		var teamExists bool
		if err := s.pool.QueryRow(context.Background(), `SELECT EXISTS(
			SELECT 1 FROM teams WHERE id=$1 AND org_id=$2)`, clusterTeam, owner.OrganizationID).Scan(&teamExists); err != nil {
			t.Fatal(err)
		}
		if !teamExists {
			clusterTeam = "" // missing Plan Team is tested independently; fixture target remains Organization-owned
		} else {
			clusterKind = target.OwnerTeam
		}
	}
	clusterOwner := target.OwnerScope{Kind: clusterKind, OrgID: owner.OrganizationID, TeamID: clusterTeam}
	principalKind := identity.PrincipalService
	if owner.Kind == plan.OwnerTeam && clusterKind == target.OwnerTeam && clusterTeam == owner.TeamID {
		principalKind = identity.PrincipalTeam
	}
	return pgPlanFixtureWithOwners(t, s, id, auditID, owner, clusterOwner, principalKind)
}

func pgPlanFixtureWithOwners(t *testing.T, s *Store, id, auditID string, owner plan.OwnerScope,
	clusterOwner target.OwnerScope, principalKind identity.PrincipalKind) (plan.Plan, plan.OwnerScope, string) {
	t.Helper()
	ctx := context.Background()
	if clusterOwner.Validate() != nil || clusterOwner.OrgID != owner.OrganizationID {
		t.Fatal("fixture cluster owner must be valid and in the Plan tenant")
	}
	clusterTeam := clusterOwner.TeamID
	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,org_id,team_id,display_name,mode)
		VALUES ('cluster-1',$1,NULLIF($2,''),'Plan fixture cluster','in-cluster') ON CONFLICT (id) DO NOTHING`,
		owner.OrganizationID, clusterTeam); err != nil {
		t.Fatal(err)
	}

	principalID := "principal-" + id
	bindingID := "credential-" + id
	principalTeamID := ""
	if principalKind == identity.PrincipalTeam {
		principalTeamID = clusterOwner.TeamID
	}
	principal := identity.PrincipalRef{Kind: principalKind, ID: principalID, OrgID: owner.OrganizationID, TeamID: principalTeamID}
	identityOwner, err := principal.Owner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "initiator"}
	identityAuditID := "audit-identity-" + id
	bindingAuditID := "audit-binding-" + id
	appendDomainOutcome := func(eventID, mutationID, action, resourceType, resourceID, clusterID, auditTeamID string) {
		digest := plan.Digest([]byte(eventID))
		if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
			EventID: eventID, MutationID: mutationID, RequestDigest: digest,
			ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: owner.OrganizationID,
			TeamID: auditTeamID, ClusterID: clusterID, Action: action,
			ResourceType: resourceType, ResourceID: resourceID, OccurredAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
			EventID: eventID, Result: audit.CriticalResult("succeeded"), ResourceRevision: 1, CompletedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendDomainOutcome(identityAuditID, "identity-mutation-"+id, "identity.create", "identity", principalID, "", principal.TeamID)
	appendDomainOutcome(bindingAuditID, "binding-mutation-"+id, "identity.assign-credential", "binding", bindingID, "cluster-1", principal.TeamID)
	ident := identity.Identity{
		Ref: principal, Owner: identityOwner, DisplayName: "Plan fixture identity", State: identity.IdentityActive,
		Revision: 1, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "identity-mutation-" + id, LastAuditEventID: identityAuditID,
	}
	if err := ident.Validate(); err != nil {
		t.Fatal(err)
	}
	identDoc, err := json.Marshal(ident)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO technical_identities
		(principal_kind,principal_id,org_id,team_id,owner_kind,owner_team_id,state,revision,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8::jsonb)`,
		string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID,
		string(identityOwner.Kind), identityOwner.TeamID, string(ident.State), string(identDoc)); err != nil {
		t.Fatal(err)
	}
	binding := identity.CredentialBinding{
		ID: bindingID, Principal: principal, ClusterID: "cluster-1", State: identity.BindingActive,
		Revision: 1, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "binding-mutation-" + id, LastAuditEventID: bindingAuditID,
	}
	if err := binding.Validate(); err != nil {
		t.Fatal(err)
	}
	bindingDoc, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO identity_credential_bindings
		(binding_id,principal_kind,principal_id,org_id,team_id,cluster_id,state,revision,created_at,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8,$9::jsonb)`,
		binding.ID, string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID,
		binding.ClusterID, string(binding.State), binding.CreatedAt, string(bindingDoc)); err != nil {
		t.Fatal(err)
	}

	credentialAuditID := "audit-credential-" + id
	appendDomainOutcome(credentialAuditID, "credential-mutation-"+id, "credential.put", "credential", bindingID, "cluster-1", principal.TeamID)
	credentialKey := credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: bindingID}
	credentialMeta, err := s.Credentials().Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: credentialKey, Kind: credential.KindStatic, LastAuditEventID: credentialAuditID},
		Secret: []byte("fixture-only-secret"),
	}, 0)
	if err != nil || credentialMeta.Version != 1 {
		t.Fatalf("create fixture technical credential: %#v, %v", credentialMeta, err)
	}

	grantID := "grant-" + id
	grantAuditID := "audit-grant-" + id
	appendDomainOutcome(grantAuditID, "grant-mutation-"+id, "authorization.grant.create", "authorization-grant", grantID, "cluster-1", principal.TeamID)
	grant := authorization.Grant{
		ID: grantID, Principal: principal, PrincipalRevision: 1,
		Actions: []authorization.OperationAction{{OperationID: "op.test", ActionID: "action.test"}},
		Targets: func() authorization.TargetScope {
			scope := authorization.TargetScope{OrgID: owner.OrganizationID}
			if clusterTeam == "" {
				scope.ClusterIDs = []string{"cluster-1"}
			} else {
				scope.TeamIDs = []string{clusterTeam}
			}
			return scope
		}(),
		State: authorization.GrantActive, Revision: 1, ExpiresAt: time.Now().UTC().Add(24 * time.Hour),
		CreatedBy: actor, LastMutationID: "grant-mutation-" + id, LastAuditEventID: grantAuditID,
	}
	if err := grant.Validate(); err != nil {
		t.Fatalf("fixture grant invalid: %v", err)
	}
	grantDoc, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO authorization_grants
		(grant_id,principal_kind,principal_id,org_id,team_id,state,revision,principal_revision,document)
		VALUES ($1,$2,$3,$4,$5,$6,1,1,$7::jsonb)`,
		grant.ID, string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID, string(grant.State), string(grantDoc)); err != nil {
		t.Fatal(err)
	}
	delegationID := ""
	if principal.Kind == identity.PrincipalService && clusterOwner.Kind == target.OwnerTeam {
		delegationID = "delegation-" + id
		delegationAuditID := "audit-delegation-" + id
		appendDomainOutcome(delegationAuditID, "delegation-mutation-"+id, "authorization.delegation.create", "authorization-delegation", delegationID, "cluster-1", clusterTeam)
		delegation := authorization.Delegation{
			ID: delegationID, OrgID: owner.OrganizationID, OwnerTeamID: clusterTeam, ServicePrincipal: principal, PrincipalRevision: 1,
			Actions: []authorization.OperationAction{{OperationID: "op.test", ActionID: "action.test"}},
			Targets: authorization.TargetScope{OrgID: owner.OrganizationID, TeamIDs: []string{clusterTeam}},
			State:   authorization.DelegationActive, Revision: 1, ExpiresAt: time.Now().UTC().Add(24 * time.Hour),
			CreatedBy: actor, LastMutationID: "delegation-mutation-" + id, LastAuditEventID: delegationAuditID,
		}
		if err := delegation.Validate(); err != nil {
			t.Fatalf("fixture delegation invalid: %v", err)
		}
		delegationDoc, err := json.Marshal(delegation)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO authorization_delegations
			(delegation_id,org_id,owner_team_id,service_principal_id,state,revision,principal_revision,document)
			VALUES ($1,$2,$3,$4,$5,1,1,$6::jsonb)`,
			delegation.ID, delegation.OrgID, delegation.OwnerTeamID, principal.ID, string(delegation.State), string(delegationDoc)); err != nil {
			t.Fatal(err)
		}
	}
	groupID := "tg-" + id
	policyID := "policy-" + id
	visibleScope := planRevisionScopeKey(owner)
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_heads
		(kind, owner_kind, owner_org_id, owner_team_id, id, revision, lifecycle, profile_id)
		VALUES ('policy',$1,$2,$3,$4,1,'active','')`,
		string(owner.Kind), owner.OrganizationID, owner.TeamID, policyID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO target_groups
		(id, owner_kind, owner_org_id, owner_team_id, state, revision, visible_to, doc)
		VALUES ($1,$2,$3,$4,'active',1,$5,'{}'::jsonb)`,
		groupID, string(owner.Kind), owner.OrganizationID, owner.TeamID, []string{visibleScope}); err != nil {
		t.Fatal(err)
	}
	now = time.Now().UTC().Truncate(time.Microsecond)
	targetOwner := target.OwnerScope{Kind: target.OwnerKind(owner.Kind), OrgID: owner.OrganizationID, TeamID: owner.TeamID}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-" + id, GroupID: groupID, GroupRevision: 1, Owner: targetOwner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "initiator"}, ResolvedAt: now,
		Owners:   []target.OwnerObservation{{ClusterID: "cluster-1", Owner: clusterOwner}},
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: 1}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment",
				Resource: "deployments", Namespace: "default", Name: "workload", UID: "uid-" + id},
			ResourceVersion: "1", OwnerChain: []target.TargetIdentity{},
		}},
	}
	snapshotDoc, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO target_snapshots
		(id, group_id, group_revision, owner_kind, owner_org_id, owner_team_id, doc)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb)`, snapshot.ID, snapshot.GroupID, snapshot.GroupRevision,
		string(targetOwner.Kind), targetOwner.OrgID, targetOwner.TeamID, string(snapshotDoc)); err != nil {
		t.Fatal(err)
	}
	var fence uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&fence); err != nil {
		t.Fatal(err)
	}
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{
			Operation: plan.OperationRef{ID: "op.test", Version: 1},
			Actions:   pgFixtureActions(planFixture(s).actionCount),
		},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target: plan.TargetBinding{
			SnapshotRef: snapshot.ID, SnapshotDigest: plan.Digest(snapshotDoc),
			TargetGroupID: groupID, TargetGroupRevision: 1,
		},
		Identities: []plan.IdentityBinding{{
			Kind: plan.IdentityBindingTechnical, PrincipalRef: testEncodePrincipalRef(principal), PrincipalRevision: 1, CredentialBindingRef: bindingID,
			CredentialBindingRevision: 1, CredentialVersion: uint64(credentialMeta.Version), ClusterID: "cluster-1",
		}},
		Provenance: plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "initiator"}, TriggerKind: planFixture(s).triggerKind, CreatedAt: now},
		Revisions: plan.RevisionVector{
			FenceDomain: "organization", FenceRevision: fence,
			Items: []plan.Revision{
				{Domain: "action-catalog", Ref: plan.Digest([]byte("catalog")), Value: 1},
				{Domain: "autonomy-policy", Ref: policyID, Value: 1},
				{Domain: "grant", Ref: grantID, Value: 1},
				{Domain: "credential", Ref: bindingID, Value: uint64(credentialMeta.Version)},
				{Domain: "credential-binding", Ref: bindingID, Value: 1},
				{Domain: "identity", Ref: testEncodePrincipalRef(principal), Value: 1},
				{Domain: "target-group", Ref: groupID, Value: 1},
			},
		},
		Policy:    plan.PolicyDecision{PolicyRef: policyID, PolicyRevision: 1, Decision: "assisted", Risk: 10},
		Approvals: plan.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Expiry:    plan.ExpiryConstraints{CommitExpiresAt: now.Add(2 * time.Hour), ApprovalExpiresAt: now.Add(time.Hour)},
	}
	if delegationID != "" {
		payload.Revisions.Items = append(payload.Revisions.Items, plan.Revision{Domain: "delegation", Ref: delegationID, Value: 1})
		sort.Slice(payload.Revisions.Items, func(i, j int) bool {
			if payload.Revisions.Items[i].Domain != payload.Revisions.Items[j].Domain {
				return payload.Revisions.Items[i].Domain < payload.Revisions.Items[j].Domain
			}
			return payload.Revisions.Items[i].Ref < payload.Revisions.Items[j].Ref
		})
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPlanCatalogVersion(payload.CatalogVersion); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPlanActionFactsResolver(func(operationID, actionID string) (bool, error) {
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPlanActionValidator(legacyDiagnosticPlanActionValidator); err != nil {
		t.Fatal(err)
	}
	// Synthetic fixture Actions require no Kubron permission; initiator access is covered by the
	// Catalog-backed Web integration tests.
	if err := s.SetPlanActionPermissions(func(string, uint64, string, uint64) ([]string, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: id, Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: auditID}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	return p, owner, plan.Digest([]byte("commit-request:" + id))
}

func appendPlanIntent(t *testing.T, s *Store, eventID, mutationID, digest, action, resourceType, resourceID, actorID string, at time.Time) {
	t.Helper()
	appendPlanIntentForTeam(t, s, "", eventID, mutationID, digest, action, resourceType, resourceID, actorID, at)
}

// appendPlanIntentForTeam records the durable intent in the owner scope CommitPlan reads it from:
// a Team-owned Plan must carry its Team ID, exactly as plan.Service does in production.
func appendPlanIntentForTeam(t *testing.T, s *Store, teamID, eventID, mutationID, digest, action, resourceType, resourceID, actorID string, at time.Time) {
	t.Helper()
	err := s.CriticalRecorder().AppendIntent(context.Background(), audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: digest,
		ActorKind: "user", ActorID: actorID, OrgID: s.orgID, TeamID: teamID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID, OccurredAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func commitPGPlan(t *testing.T, s *Store, p plan.Plan, owner plan.OwnerScope, requestDigest, key string) *PlanRepository {
	t.Helper()
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.CommitPlan(context.Background(), plan.CommitRequest{
		Owner: owner, IdempotencyKey: key, RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Plan.ID != p.ID || receipt.Replayed {
		t.Fatalf("unexpected first commit receipt: %+v", receipt)
	}
	return repo
}

func approvalFixture(p plan.Plan, owner plan.OwnerScope, id, auditID string, decision plan.ApprovalDecision, revokeID string, at time.Time) plan.ApprovalEvent {
	return plan.ApprovalEvent{
		ID: id, AuditEventID: auditID, PlanID: p.ID, PlanDigest: p.Digest, Owner: owner,
		Approver: plan.ActorRef{Kind: "user", ID: "approver"}, Decision: decision,
		Scope: []string{}, TargetDigest: p.Payload.Target.SnapshotDigest,
		PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: at, RevokesEventID: revokeID,
	}
}

func appendApprovalIntent(t *testing.T, s *Store, event plan.ApprovalEvent, digest string) {
	t.Helper()
	appendPlanIntent(t, s, event.AuditEventID, event.ID, digest, "plan-approval-append", "plan-approval", event.ID, event.Approver.ID, event.OccurredAt)
}

func TestPostgresPlanCommitIgnoresLegacyStaleGrantRevision(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-stale-legacy-grant", "audit-plan-stale-legacy-grant")
	principal, err := decodePlanPrincipalRef(p.Payload.Identities[0].PrincipalRef, s)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := s.AuthorizationBackend().ListGrants(ctx, principal)
	if err != nil || len(grants) != 1 {
		t.Fatalf("read fixture Grant: count=%d err=%v", len(grants), err)
	}
	stale := grants[0]
	stale.ID = "legacy-stale-grant"
	stale.PrincipalRevision = 0
	stale.LastMutationID = "legacy-stale-grant-mutation"
	stale.LastAuditEventID = "legacy-stale-grant-audit"
	if err := stale.Validate(); err != nil {
		t.Fatalf("legacy stale Grant must remain inspectable: %v", err)
	}
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO authorization_grants
		(grant_id,principal_kind,principal_id,org_id,team_id,state,revision,principal_revision,document)
		VALUES ($1,$2,$3,$4,$5,$6,1,0,$7::jsonb)`,
		stale.ID, string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID,
		string(stale.State), string(raw)); err != nil {
		t.Fatalf("insert legacy stale Grant: %v", err)
	}
	refreshPGPlanFence(t, s, &p) // the inserted legacy record advances the Organization fence
	commitPGPlan(t, s, p, owner, requestDigest, "commit-stale-legacy-grant")
}

func TestPostgresPlanCommitIgnoresLegacyStaleDelegationRevision(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: s.orgID, TeamID: s.teamID}
	p, owner, requestDigest := pgPlanFixtureWithOwners(
		t, s, "plan-stale-legacy-delegation", "audit-plan-stale-legacy-delegation",
		owner, clusterOwner, identity.PrincipalService,
	)
	principal, err := decodePlanPrincipalRef(p.Payload.Identities[0].PrincipalRef, s)
	if err != nil {
		t.Fatal(err)
	}
	delegations, err := s.AuthorizationBackend().ListDelegations(ctx, principal, s.teamID)
	if err != nil || len(delegations) != 1 {
		t.Fatalf("read fixture Delegation: count=%d err=%v", len(delegations), err)
	}
	stale := delegations[0]
	stale.ID = "legacy-stale-delegation"
	stale.PrincipalRevision = 0
	stale.LastMutationID = "legacy-stale-delegation-mutation"
	stale.LastAuditEventID = "legacy-stale-delegation-audit"
	if err := stale.Validate(); err != nil {
		t.Fatalf("legacy stale Delegation must remain inspectable: %v", err)
	}
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO authorization_delegations
		(delegation_id,org_id,owner_team_id,service_principal_kind,service_principal_id,state,revision,principal_revision,document)
		VALUES ($1,$2,$3,'service',$4,$5,1,0,$6::jsonb)`,
		stale.ID, stale.OrgID, stale.OwnerTeamID, principal.ID, string(stale.State), string(raw)); err != nil {
		t.Fatalf("insert legacy stale Delegation: %v", err)
	}
	refreshPGPlanFence(t, s, &p) // the inserted legacy record advances the Organization fence
	commitPGPlan(t, s, p, owner, requestDigest, "commit-stale-legacy-delegation")
}

func TestPostgresPlanApprovalIdempotencyAndTenantIsolation(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-approval-idem", "audit-plan-approval-idem")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "commit-key")
	now := time.Now().UTC().Truncate(time.Microsecond)
	event := approvalFixture(p, owner, "approval-idem", "audit-approval-idem", plan.DecisionApprove, "", now)
	digest := plan.Digest([]byte("approval-request"))
	appendApprovalIntent(t, s, event, digest)
	var storedDigest string
	if err := s.pool.QueryRow(ctx, `SELECT request_digest FROM critical_intents WHERE event_id=$1 AND org_id=$2 AND team_id=$3`,
		event.AuditEventID, s.orgID, "").Scan(&storedDigest); err != nil || storedDigest != digest {
		t.Fatalf("approval audit intent was not stored: digest=%q err=%v", storedDigest, err)
	}
	if err := plan.ValidateApprovalForPlan(p, event); err != nil {
		t.Fatalf("approval fixture does not match committed Plan: %v", err)
	}
	var planRaw []byte
	if err := s.pool.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND plan_id=$2`, s.orgID, p.ID).Scan(&planRaw); err != nil {
		t.Fatalf("committed Plan missing: %v", err)
	}
	var decoded plan.Plan
	if err := json.Unmarshal(planRaw, &decoded); err != nil {
		t.Fatalf("committed Plan JSON cannot be decoded: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("committed Plan is invalid after PostgreSQL bytea round-trip: %v", err)
	}
	var lockCheck int
	lockKey := fmt.Sprintf("%d:%s%d:%s%d:%s%d:%s", len(s.orgID), s.orgID, len(string(owner.Kind)), string(owner.Kind), len(owner.TeamID), owner.TeamID, len("approval-key"), "approval-key")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtextextended($1, 0))) AS held`, lockKey).Scan(&lockCheck); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("advisory lock query failed: %v", err)
	}
	_ = tx.Rollback(ctx)

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt, err := repo.AppendApproval(ctx, owner, "approval-key", digest, event)
			if err == nil && (receipt.Event.ID != event.ID || receipt.RequestDigest != digest) {
				err = errors.New("approval replay returned a different receipt")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent idempotent append: %v", err)
		}
	}
	receipt, err := repo.GetApprovalByIdempotency(ctx, owner, "approval-key")
	if err != nil || receipt.Event.ID != event.ID || receipt.RequestDigest != digest {
		t.Fatalf("idempotency lookup: %+v, %v", receipt, err)
	}
	events, err := repo.ListApprovals(ctx, owner, p.ID)
	if err != nil || len(events) != 1 || events[0].ID != event.ID {
		t.Fatalf("approval stream: %+v, %v", events, err)
	}
	otherTenant := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other-org"}
	if _, err := repo.GetApprovalByIdempotency(ctx, otherTenant, "approval-key"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("foreign tenant lookup = %v, want not found", err)
	}
	if _, err := repo.AppendApproval(ctx, owner, "approval-key", plan.Digest([]byte("different-request")), event); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("same key with different digest = %v, want conflict", err)
	}
}

func TestPostgresPlanApprovalRevokeIsSerializedAndAppendOnly(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-approval-revoke", "audit-plan-approval-revoke")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "commit-revoke")
	now := time.Now().UTC().Truncate(time.Microsecond)

	approved := approvalFixture(p, owner, "approval-original", "audit-approval-original", plan.DecisionApprove, "", now)
	approveDigest := plan.Digest([]byte("approve-request"))
	appendApprovalIntent(t, s, approved, approveDigest)
	if _, err := repo.AppendApproval(ctx, owner, "approve-key", approveDigest, approved); err != nil {
		t.Fatal(err)
	}

	revokeA := approvalFixture(p, owner, "approval-revoke-a", "audit-approval-revoke-a", plan.DecisionRevoke, approved.ID, now.Add(time.Second))
	revokeADigest := plan.Digest([]byte("revoke-a-request"))
	appendApprovalIntent(t, s, revokeA, revokeADigest)
	revokeB := approvalFixture(p, owner, "approval-revoke-b", "audit-approval-revoke-b", plan.DecisionRevoke, approved.ID, now.Add(2*time.Second))
	revokeBDigest := plan.Digest([]byte("revoke-b-request"))
	appendApprovalIntent(t, s, revokeB, revokeBDigest)

	type appendResult struct{ err error }
	results := make(chan appendResult, 2)
	var wg sync.WaitGroup
	requests := []struct {
		key    string
		digest string
		event  plan.ApprovalEvent
	}{
		{key: "revoke-key-a", digest: revokeADigest, event: revokeA},
		{key: "revoke-key-b", digest: revokeBDigest, event: revokeB},
	}
	for _, request := range requests {
		request := request
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := repo.AppendApproval(ctx, owner, request.key, request.digest, request.event)
			results <- appendResult{err: err}
		}()
	}
	wg.Wait()
	close(results)
	succeeded, rejected := 0, 0
	for result := range results {
		switch {
		case result.err == nil:
			succeeded++
		case errors.Is(result.err, plan.ErrApproval):
			rejected++
		default:
			t.Fatalf("unexpected concurrent revoke result: %v", result.err)
		}
	}
	if succeeded != 1 || rejected != 1 {
		t.Fatalf("concurrent revokes: succeeded=%d rejected=%d, want one of each", succeeded, rejected)
	}
	events, err := repo.ListApprovals(ctx, owner, p.ID)
	if err != nil || len(events) != 2 || events[0].ID != approved.ID || events[1].Decision != plan.DecisionRevoke {
		t.Fatalf("append-only history: %+v, %v", events, err)
	}
}

func TestPostgresPlanReplaySurvivesLaterFenceAdvance(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-replay-after-fence", "audit-plan-replay-after-fence")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "replay-after-fence-key")

	stored, err := repo.GetPlan(ctx, owner, p.ID)
	if err != nil || stored.Digest != p.Digest {
		t.Fatalf("GetPlan after commit: %+v, %v", stored, err)
	}

	// A later principal mutation advances the fence. It must not invalidate an
	// already committed receipt with the same idempotency key and request digest.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, org_id, username, password_hash, role, org_role)
		VALUES ('replay-fence-user', $1, 'replay-fence-user', 'hash', 'user', 'member')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "replay-after-fence-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
	if err != nil {
		t.Fatalf("idempotent replay after fence advance: %v", err)
	}
	if !receipt.Replayed || receipt.Plan.ID != p.ID || receipt.AuditEventID != p.AuditEventID {
		t.Fatalf("replay did not preserve original receipt: %+v", receipt)
	}
}

type postgresPlanDrafts struct{ draft plan.Draft }

func (d postgresPlanDrafts) CreateDraft(context.Context, plan.Draft) error { return nil }
func (d postgresPlanDrafts) GetDraft(_ context.Context, owner plan.OwnerScope, id string) (plan.Draft, error) {
	if !owner.Equal(d.draft.Owner) || id != d.draft.ID {
		return plan.Draft{}, plan.ErrNotFound
	}
	return d.draft, nil
}
func (d postgresPlanDrafts) UpdateDraft(_ context.Context, _ plan.OwnerScope, _ string, _ uint64, next plan.Draft) (plan.Draft, error) {
	return next, nil
}

type postgresPlanAuthorizer struct{ owner plan.OwnerScope }

func (a postgresPlanAuthorizer) ResolveOwnerAndAuthorizePlan(_ context.Context, _ plan.ActorRef, _ plan.OwnerScope, _ string) (plan.OwnerScope, error) {
	return a.owner, nil
}

type postgresPlanCatalog struct{}

func (postgresPlanCatalog) NormalizeOperation(_ context.Context, operation plan.OperationRef, actions []plan.ActionInput) (plan.OperationPayload, string, error) {
	return plan.OperationPayload{Operation: operation, Actions: actions}, plan.Digest([]byte("catalog")), nil
}

type postgresPlanFacts struct{}

func (postgresPlanFacts) ResolvePlanFacts(_ context.Context, owner plan.OwnerScope, actor plan.ActorRef, _ plan.TargetSelection, _ plan.OperationPayload) (plan.TrustedPlanFacts, error) {
	return plan.TrustedPlanFacts{Owner: owner, Provenance: plan.Provenance{Initiator: actor}}, nil
}

type failOnceOutcomeAudit struct {
	audit.CriticalRecorder
	audit.CriticalIntentReader
	mu   sync.Mutex
	fail bool
}

func (a *failOnceOutcomeAudit) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	a.mu.Lock()
	if a.fail {
		a.fail = false
		a.mu.Unlock()
		return errors.New("injected lost Critical Audit outcome")
	}
	a.mu.Unlock()
	return a.CriticalRecorder.AppendOutcome(ctx, out)
}

func TestPostgresPlanCommitRecoversOriginalAuditOutcomeAfterRestart(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "unused-plan-fixture", "unused-audit-fixture")
	var baselineIntents int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM critical_intents WHERE org_id=$1`, owner.OrganizationID).Scan(&baselineIntents); err != nil {
		t.Fatal(err)
	}
	draftTime := p.Payload.Provenance.CreatedAt
	draft := plan.Draft{ID: "draft-recovery", Owner: owner, Revision: 1, Payload: p.Payload, UpdatedAt: draftTime}
	actor := plan.ActorRef{Kind: "user", ID: "initiator"}
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	baseAudit := s.CriticalRecorder()
	failingAudit := &failOnceOutcomeAudit{
		CriticalRecorder:     baseAudit,
		CriticalIntentReader: baseAudit.(audit.CriticalIntentReader),
		fail:                 true,
	}
	service, err := plan.NewService(plan.ServiceDeps{
		Drafts: postgresPlanDrafts{draft: draft}, Commits: repo,
		Catalog: postgresPlanCatalog{}, Facts: postgresPlanFacts{},
		Access: postgresPlanAuthorizer{owner: owner}, Audit: failingAudit,
		Clock: func() time.Time { return draftTime.Add(time.Second) },
	})
	if err != nil {
		t.Fatal(err)
	}
	const idempotencyKey = "service-recovery-key"
	first, err := service.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, idempotencyKey)
	if !errors.Is(err, audit.ErrOutcomeUnknown) || first.ID != "" {
		t.Fatalf("first commit must fail closed on unknown audit outcome: plan=%+v err=%v", first, err)
	}

	// Simulate process restart: close every original PostgreSQL pool and reopen the same DB.
	databaseURL := s.dsn
	s.Close()
	reopened, err := Open(ctx, databaseURL, mustKeyring(t, keyString("k1")))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Init(ctx); err != nil {
		t.Fatal(err)
	}
	reopenedRepo, err := reopened.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	reopenedAudit := reopened.CriticalRecorder()
	recoveredService, err := plan.NewService(plan.ServiceDeps{
		Drafts: postgresPlanDrafts{draft: draft}, Commits: reopenedRepo,
		Catalog: postgresPlanCatalog{}, Facts: postgresPlanFacts{},
		Access: postgresPlanAuthorizer{owner: owner}, Audit: reopenedAudit,
		Clock: func() time.Time { return draftTime.Add(2 * time.Second) },
	})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := recoveredService.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, idempotencyKey)
	if err != nil || recovered.ID == "" || recovered.AuditEventID == "" {
		t.Fatalf("retry did not reconcile the original commit: plan=%+v err=%v", recovered, err)
	}
	receipt, err := reopenedRepo.GetCommitByIdempotency(ctx, owner, idempotencyKey)
	if err != nil || receipt.Plan.ID != recovered.ID || receipt.AuditEventID != recovered.AuditEventID {
		t.Fatalf("original Plan receipt was not retained: %+v, %v", receipt, err)
	}
	intent, err := reopenedAudit.(audit.CriticalIntentReader).GetIntent(ctx, owner.OrganizationID, recovered.AuditEventID)
	if err != nil || intent.ResourceID != recovered.ID {
		t.Fatalf("original Critical Audit intent was not retained: %+v, %v", intent, err)
	}
	outcome, err := reopenedAudit.GetOutcome(ctx, owner.OrganizationID, recovered.AuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("original Critical Audit outcome was not reconciled: %+v, %v", outcome, err)
	}
	var plans, intents, outcomes int
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM committed_plans WHERE organization_id=$1`, owner.OrganizationID).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM critical_intents WHERE org_id=$1`, owner.OrganizationID).Scan(&intents); err != nil {
		t.Fatal(err)
	}
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM critical_outcomes WHERE event_id=$1`, recovered.AuditEventID).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if plans != 1 || intents != baselineIntents+1 || outcomes != 1 {
		t.Fatalf("recovery duplicated durable records: plans=%d intents=%d outcomes=%d", plans, intents, outcomes)
	}
	replayed, err := recoveredService.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, idempotencyKey)
	if err != nil || replayed.ID != recovered.ID {
		t.Fatalf("second replay changed the original Plan: %+v, %v", replayed, err)
	}
}

func TestPostgresPlanApprovalRecoversOriginalAuditOutcomeAfterRestart(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-approval-recovery", "audit-plan-approval-recovery")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "commit-for-approval-recovery")
	baseAudit := s.CriticalRecorder()
	if err := baseAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: p.AuditEventID, Result: audit.CriticalSucceeded,
		ResourceRevision: 1, CompletedAt: p.CommittedAt.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	draftTime := p.Payload.Provenance.CreatedAt
	draft := plan.Draft{ID: "approval-recovery-draft", Owner: owner, Revision: 1, Payload: p.Payload, UpdatedAt: draftTime}
	actor := plan.ActorRef{Kind: "user", ID: "approver"}
	failingAudit := &failOnceOutcomeAudit{
		CriticalRecorder:     baseAudit,
		CriticalIntentReader: baseAudit.(audit.CriticalIntentReader),
		fail:                 true,
	}
	service, err := plan.NewService(plan.ServiceDeps{
		Drafts: postgresPlanDrafts{draft: draft}, Commits: repo,
		Catalog: postgresPlanCatalog{}, Facts: postgresPlanFacts{},
		Access: postgresPlanAuthorizer{owner: owner}, Audit: failingAudit,
		Clock: func() time.Time { return draftTime.Add(2 * time.Second) },
	})
	if err != nil {
		t.Fatal(err)
	}
	request := plan.ApprovalEvent{
		PlanID: p.ID, PlanDigest: p.Digest, Decision: plan.DecisionApprove, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest,
		PolicyRef:    p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk,
	}
	const idempotencyKey = "approval-recovery-key"
	first, err := service.AppendApproval(ctx, actor, owner, idempotencyKey, request)
	if !errors.Is(err, audit.ErrOutcomeUnknown) || first.ID != "" {
		t.Fatalf("first approval append must fail closed on unknown audit outcome: event=%+v err=%v", first, err)
	}

	databaseURL := s.dsn
	s.Close()
	reopened, err := Open(ctx, databaseURL, mustKeyring(t, keyString("k1")))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Init(ctx); err != nil {
		t.Fatal(err)
	}
	reopenedRepo, err := reopened.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	reopenedAudit := reopened.CriticalRecorder()
	recoveredService, err := plan.NewService(plan.ServiceDeps{
		Drafts: postgresPlanDrafts{draft: draft}, Commits: reopenedRepo,
		Catalog: postgresPlanCatalog{}, Facts: postgresPlanFacts{},
		Access: postgresPlanAuthorizer{owner: owner}, Audit: reopenedAudit,
		Clock: func() time.Time { return draftTime.Add(3 * time.Second) },
	})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := recoveredService.AppendApproval(ctx, actor, owner, idempotencyKey, request)
	if err != nil || recovered.ID == "" || recovered.AuditEventID == "" {
		t.Fatalf("retry did not reconcile the original approval: event=%+v err=%v", recovered, err)
	}
	receipt, err := reopenedRepo.GetApprovalByIdempotency(ctx, owner, idempotencyKey)
	if err != nil || receipt.Event.ID != recovered.ID || receipt.Event.AuditEventID != recovered.AuditEventID {
		t.Fatalf("original Approval receipt was not retained: %+v, %v", receipt, err)
	}
	intent, err := reopenedAudit.(audit.CriticalIntentReader).GetIntent(ctx, owner.OrganizationID, recovered.AuditEventID)
	if err != nil || intent.ResourceID != recovered.ID {
		t.Fatalf("original Approval Critical Audit intent was not retained: %+v, %v", intent, err)
	}
	outcome, err := reopenedAudit.GetOutcome(ctx, owner.OrganizationID, recovered.AuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("original Approval Critical Audit outcome was not reconciled: %+v, %v", outcome, err)
	}
	events, err := reopenedRepo.ListApprovals(ctx, owner, p.ID)
	if err != nil || len(events) != 1 || events[0].ID != recovered.ID {
		t.Fatalf("Approval history after recovery: %+v, %v", events, err)
	}
	var eventCount, intentCount, outcomeCount int
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM plan_approval_events WHERE event_id=$1`, recovered.ID).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM critical_intents WHERE event_id=$1`, recovered.AuditEventID).Scan(&intentCount); err != nil {
		t.Fatal(err)
	}
	if err := reopened.pool.QueryRow(ctx, `SELECT count(*) FROM critical_outcomes WHERE event_id=$1`, recovered.AuditEventID).Scan(&outcomeCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 1 || intentCount != 1 || outcomeCount != 1 {
		t.Fatalf("Approval recovery duplicated durable records: events=%d intents=%d outcomes=%d", eventCount, intentCount, outcomeCount)
	}
	replayed, err := recoveredService.AppendApproval(ctx, actor, owner, idempotencyKey, request)
	if err != nil || replayed.ID != recovered.ID {
		t.Fatalf("second Approval replay changed the original event: %+v, %v", replayed, err)
	}
}

func TestPostgresPlanCommitConcurrentIdempotencyIsAtomic(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-concurrent-commit", "audit-plan-concurrent-commit")
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	const key = "concurrent-plan-commit-key"
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)

	const workers = 12
	start := make(chan struct{})
	type result struct {
		receipt plan.CommitReceipt
		err     error
	}
	results := make(chan result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			receipt, err := repo.CommitPlan(ctx, plan.CommitRequest{
				Owner: owner, IdempotencyKey: key, RequestDigest: requestDigest,
				ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
			})
			results <- result{receipt: receipt, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	created, replayed := 0, 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent CommitPlan: %v", result.err)
		}
		if result.receipt.Plan.ID != p.ID || result.receipt.AuditEventID != p.AuditEventID ||
			result.receipt.RequestDigest != requestDigest {
			t.Fatalf("concurrent commit returned a different receipt: %+v", result.receipt)
		}
		if result.receipt.Replayed {
			replayed++
		} else {
			created++
		}
	}
	if created != 1 || replayed != workers-1 {
		t.Fatalf("concurrent commit results: created=%d replayed=%d, want 1 and %d", created, replayed, workers-1)
	}

	var plans, receipts, intents int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM committed_plans WHERE organization_id=$1 AND plan_id=$2`, owner.OrganizationID, p.ID).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM plan_idempotency WHERE organization_id=$1 AND idempotency_key=$2`, owner.OrganizationID, key).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM critical_intents WHERE org_id=$1 AND event_id=$2`, owner.OrganizationID, p.AuditEventID).Scan(&intents); err != nil {
		t.Fatal(err)
	}
	if plans != 1 || receipts != 1 || intents != 1 {
		t.Fatalf("concurrent commit duplicated durable state: plans=%d receipts=%d intents=%d", plans, receipts, intents)
	}

	foreignOwner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "different-tenant"}
	if _, err := repo.GetCommitByIdempotency(ctx, foreignOwner, key); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("foreign tenant Plan receipt lookup = %v, want not found", err)
	}
}

func TestPostgresPlanCommitWaitsForFenceWriterAndRejectsStaleVector(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-fence-race", "audit-plan-fence-race")
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)

	writerTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writerTx.Rollback(context.Background()) }()
	if _, err := writerTx.Exec(ctx, `UPDATE organization_revision_fences
		SET revision=revision+1, updated_at=clock_timestamp() WHERE organization_id=$1`, owner.OrganizationID); err != nil {
		t.Fatal(err)
	}

	type commitResult struct {
		receipt plan.CommitReceipt
		err     error
	}
	done := make(chan commitResult, 1)
	go func() {
		receipt, err := repo.CommitPlan(ctx, plan.CommitRequest{
			Owner: owner, IdempotencyKey: "fence-race-key", RequestDigest: requestDigest,
			ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
		})
		done <- commitResult{receipt: receipt, err: err}
	}()

	select {
	case result := <-done:
		t.Fatalf("CommitPlan crossed an uncommitted fence writer: receipt=%+v err=%v", result.receipt, result.err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := writerTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if !errors.Is(result.err, plan.ErrConflict) {
			t.Fatalf("stale revision vector commit = %v, want conflict", result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CommitPlan did not resume after the fence writer committed")
	}

	var plans, receipts int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM committed_plans WHERE organization_id=$1 AND plan_id=$2`, owner.OrganizationID, p.ID).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM plan_idempotency WHERE organization_id=$1 AND idempotency_key=$2`, owner.OrganizationID, "fence-race-key").Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if plans != 0 || receipts != 0 {
		t.Fatalf("stale Plan commit left partial state: plans=%d receipts=%d", plans, receipts)
	}
}

func TestPostgresPlanCommitRollsBackWhenIdempotencyWriteFails(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-idempotency-rollback", "audit-plan-idempotency-rollback")
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)

	const functionName = "kubron_test_reject_plan_idempotency"
	const triggerName = "kubron_test_reject_plan_idempotency"
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION `+functionName+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.idempotency_key = 'rollback-plan-key' THEN
				RAISE EXCEPTION 'injected idempotency failure';
			END IF;
			RETURN NEW;
		END;
		$$`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE TRIGGER `+triggerName+` BEFORE INSERT ON plan_idempotency
		FOR EACH ROW EXECUTE FUNCTION `+functionName+`()`); err != nil {
		_, _ = s.pool.Exec(ctx, `DROP FUNCTION `+functionName+`()`)
		t.Fatal(err)
	}
	dropTrigger := func() {
		_, _ = s.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+triggerName+` ON plan_idempotency`)
		_, _ = s.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+functionName+`()`)
	}
	defer dropTrigger()

	request := plan.CommitRequest{
		Owner: owner, IdempotencyKey: "rollback-plan-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}
	if _, err := repo.CommitPlan(ctx, request); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("injected idempotency write failure = %v, want unavailable", err)
	}
	var plans, receipts int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM committed_plans WHERE organization_id=$1 AND plan_id=$2`, owner.OrganizationID, p.ID).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM plan_idempotency WHERE organization_id=$1 AND idempotency_key=$2`, owner.OrganizationID, request.IdempotencyKey).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if plans != 0 || receipts != 0 {
		t.Fatalf("failed idempotency write left partial Plan state: plans=%d receipts=%d", plans, receipts)
	}

	dropTrigger()
	receipt, err := repo.CommitPlan(ctx, request)
	if err != nil || receipt.Plan.ID != p.ID || receipt.Replayed {
		t.Fatalf("retry after rolled-back commit: receipt=%+v err=%v", receipt, err)
	}
}

func TestPostgresPlanCommitValidatesOwnerScopeAtPersistenceBoundary(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	teamOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	p, _, requestDigest := pgPlanFixtureForOwner(t, s, "plan-team-owner", "audit-plan-team-owner", teamOwner)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	diagnosticTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlanTargetSnapshot(ctx, diagnosticTx, teamOwner, p); err != nil {
		t.Fatalf("Team target snapshot validation: %v", err)
	}
	if err := validatePlanRevisionVector(ctx, diagnosticTx, teamOwner, p, p.Payload.CatalogVersion, func(string, string) (bool, error) {
		return false, nil
	}, legacyDiagnosticPlanActionValidator, nil); err != nil {
		t.Fatalf("Team revision vector validation: %v", err)
	}
	_ = diagnosticTx.Rollback(ctx)
	intent := audit.CriticalIntent{
		EventID: p.AuditEventID, MutationID: p.ID, RequestDigest: requestDigest,
		ActorKind: p.Payload.Provenance.Initiator.Kind, ActorID: p.Payload.Provenance.Initiator.ID,
		OrgID: teamOwner.OrganizationID, TeamID: teamOwner.TeamID, Action: plan.ActionCommit,
		ResourceType: "plan", ResourceID: p.ID, OccurredAt: p.CommittedAt,
	}
	if err := s.CriticalRecorder().AppendIntent(ctx, intent); err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: teamOwner, IdempotencyKey: "team-owner-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
	if err != nil || receipt.Plan.ID != p.ID {
		t.Fatalf("valid team owner commit: receipt=%+v err=%v", receipt, err)
	}

	missingOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: "missing-team"}
	missing, _, missingDigest := pgPlanFixtureForOwner(t, s, "plan-missing-team-owner", "audit-plan-missing-team-owner", missingOwner)
	missingIntent := audit.CriticalIntent{
		EventID: missing.AuditEventID, MutationID: missing.ID, RequestDigest: missingDigest,
		ActorKind: missing.Payload.Provenance.Initiator.Kind, ActorID: missing.Payload.Provenance.Initiator.ID,
		OrgID: missingOwner.OrganizationID, TeamID: missingOwner.TeamID, Action: plan.ActionCommit,
		ResourceType: "plan", ResourceID: missing.ID, OccurredAt: missing.CommittedAt,
	}
	if err := s.CriticalRecorder().AppendIntent(ctx, missingIntent); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: missingOwner, IdempotencyKey: "missing-team-owner-key", RequestDigest: missingDigest,
		ExpectedRevisions: missing.Payload.Revisions, Plan: missing, AuditEventID: missing.AuditEventID,
	}); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("missing team owner commit = %v, want not found", err)
	}
}

func TestPostgresPlanCommitFailsClosedForUnsupportedRevisionDomain(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-unsupported-revision", "audit-plan-unsupported-revision")
	p.Payload.Revisions.Items = append(p.Payload.Revisions.Items, plan.Revision{
		Domain: "identity", Ref: "principal-1", Value: 1,
	})
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("unsupported-revision-source"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "unsupported-revision-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("unsupported revision source commit = %v, want fail-closed unavailable", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM committed_plans WHERE organization_id=$1 AND plan_id=$2`, owner.OrganizationID, p.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("unsupported revision source persisted a Plan: count=%d", count)
	}
}

func TestPostgresPlanCommitValidatesCurrentAutonomyPolicyRevision(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-stale-policy", "audit-plan-stale-policy")
	if _, err := s.pool.Exec(ctx, `UPDATE autonomy_heads SET revision=revision+1
		WHERE kind='policy' AND owner_org_id=$1 AND owner_team_id='' AND id=$2`,
		owner.OrganizationID, p.Payload.Policy.PolicyRef); err != nil {
		t.Fatal(err)
	}
	var currentFence uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`,
		owner.OrganizationID).Scan(&currentFence); err != nil {
		t.Fatal(err)
	}
	p.Payload.Revisions.FenceRevision = currentFence
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("stale-autonomy-policy-revision"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "stale-policy-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale autonomy policy revision commit = %v, want conflict", err)
	}
}

func TestPostgresPlanCommitRequiresEveryPayloadRevision(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-missing-policy-revision", "audit-plan-missing-policy-revision")
	p.Payload.Revisions.Items = []plan.Revision{{Domain: "target-group", Ref: p.Payload.Target.TargetGroupID, Value: 1}}
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("missing-autonomy-policy-revision"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "missing-policy-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("missing autonomy policy revision commit = %v, want unavailable", err)
	}
}

func TestPostgresPlanCommitValidatesCurrentTargetGroupRevision(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-stale-target-group", "audit-plan-stale-target-group")
	if _, err := s.pool.Exec(ctx, `UPDATE target_groups SET revision=revision+1 WHERE id=$1`, p.Payload.Target.TargetGroupID); err != nil {
		t.Fatal(err)
	}
	var currentFence uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID).Scan(&currentFence); err != nil {
		t.Fatal(err)
	}
	p.Payload.Revisions.FenceRevision = currentFence
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("stale-target-group-revision"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "stale-target-group-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale target group revision commit = %v, want conflict", err)
	}
}

func TestPostgresPlanCommitValidatesCurrentAutonomyProfileAndBindingRevisions(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-profile-binding", "audit-plan-profile-binding")
	profileID := "profile-plan-profile-binding"
	bindingID := "binding-plan-profile-binding"
	for _, row := range []struct{ kind, id, profile string }{
		{kind: "profile", id: profileID},
		{kind: "binding", id: bindingID, profile: profileID},
	} {
		if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_heads
			(kind, owner_kind, owner_org_id, owner_team_id, id, revision, lifecycle, profile_id)
			VALUES ($1,$2,$3,$4,$5,1,'active',$6)`, row.kind, string(owner.Kind), owner.OrganizationID, owner.TeamID, row.id, row.profile); err != nil {
			t.Fatal(err)
		}
	}
	p.Payload.Policy.ProfileRef = profileID
	p.Payload.Policy.ProfileRevision = 1
	p.Payload.Policy.BindingRef = bindingID
	p.Payload.Policy.BindingRevision = 1
	p.Payload.Revisions.Items = append(p.Payload.Revisions.Items,
		plan.Revision{Domain: "autonomy-profile", Ref: profileID, Value: 1},
		plan.Revision{Domain: "autonomy-binding", Ref: bindingID, Value: 1},
	)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID).Scan(&p.Payload.Revisions.FenceRevision); err != nil {
		t.Fatal(err)
	}
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("profile-binding-commit"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "profile-binding-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); err != nil {
		t.Fatalf("current profile and binding revisions should commit: %v", err)
	}
}

func TestPostgresPlanCommitRejectsMismatchedTargetSnapshotDigest(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-snapshot-digest", "audit-plan-snapshot-digest")
	p.Payload.Target.SnapshotDigest = plan.Digest([]byte("different snapshot"))
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	requestDigest := plan.Digest([]byte("snapshot-digest-mismatch"))
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "snapshot-digest-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("mismatched Target Snapshot digest = %v, want conflict", err)
	}
}

func TestPostgresTargetSnapshotsAreImmutable(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, _, _ := pgPlanFixture(t, s, "plan-immutable-snapshot", "audit-immutable-snapshot")
	if _, err := s.pool.Exec(ctx, `UPDATE target_snapshots SET doc='{}'::jsonb WHERE id=$1`, p.Payload.Target.SnapshotRef); err == nil {
		t.Fatal("updating a published Target Snapshot unexpectedly succeeded")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef); err == nil {
		t.Fatal("deleting a published Target Snapshot unexpectedly succeeded")
	}
}

func TestPostgresPlanCommitSerializesWriterThatStartsAfterFenceLock(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-writer-after-fence", "audit-plan-writer-after-fence")
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)

	const functionName = "kubron_test_pause_plan_insert"
	const triggerName = "kubron_test_pause_plan_insert"
	const lockA, lockB = 78123, 445566
	if _, err := s.pool.Exec(ctx, `CREATE FUNCTION `+functionName+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(78123, 445566);
			RETURN NEW;
		END;
		$$`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE TRIGGER `+triggerName+` BEFORE INSERT ON committed_plans
		FOR EACH ROW EXECUTE FUNCTION `+functionName+`()`); err != nil {
		_, _ = s.pool.Exec(ctx, `DROP FUNCTION `+functionName+`()`)
		t.Fatal(err)
	}
	cleanup := func() {
		_, _ = s.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+triggerName+` ON committed_plans`)
		_, _ = s.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+functionName+`()`)
	}
	defer cleanup()

	blocker, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	if _, err := blocker.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, lockA, lockB); err != nil {
		_ = blocker.Rollback(ctx)
		t.Fatal(err)
	}
	type commitResult struct {
		receipt plan.CommitReceipt
		err     error
	}
	commitDone := make(chan commitResult, 1)
	go func() {
		receipt, err := repo.CommitPlan(ctx, plan.CommitRequest{
			Owner: owner, IdempotencyKey: "writer-after-fence-key", RequestDigest: requestDigest,
			ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
		})
		commitDone <- commitResult{receipt: receipt, err: err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event='advisory'
			AND query LIKE 'INSERT INTO committed_plans%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("CommitPlan did not reach the paused committed_plans insert")
		}
		time.Sleep(10 * time.Millisecond)
	}

	writerDone := make(chan error, 1)
	go func() {
		_, err := s.pool.Exec(ctx, `UPDATE target_groups SET revision=revision+1 WHERE id=$1`, p.Payload.Target.TargetGroupID)
		writerDone <- err
	}()
	select {
	case err := <-writerDone:
		t.Fatalf("domain writer passed the CommitPlan fence before commit: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-commitDone:
		if result.err != nil || result.receipt.Plan.ID != p.ID || result.receipt.Replayed {
			t.Fatalf("Plan commit while writer waits: receipt=%+v err=%v", result.receipt, result.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CommitPlan did not complete after releasing the test trigger")
	}
	select {
	case err := <-writerDone:
		if err != nil {
			t.Fatalf("domain writer after Plan commit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("domain writer did not resume after CommitPlan released the fence")
	}

	var revision uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM target_groups WHERE id=$1`, p.Payload.Target.TargetGroupID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != p.Payload.Target.TargetGroupRevision+1 {
		t.Fatalf("target group revision after serialized writer = %d, want %d", revision, p.Payload.Target.TargetGroupRevision+1)
	}
	if _, err := repo.GetPlan(ctx, owner, p.ID); err != nil {
		t.Fatalf("committed Plan missing after later domain mutation: %v", err)
	}
}

func TestPostgresPlanAndApprovalRejectAuditOutcomesWrittenBeforeMutation(t *testing.T) {
	t.Parallel()
	t.Run("plan commit", func(t *testing.T) {
		s := newTestStore(t, keyString("k1"))
		ctx := context.Background()
		p, owner, digest := pgPlanFixture(t, s, "plan-audit-order", "audit-plan-audit-order")
		appendPlanIntent(t, s, p.AuditEventID, p.ID, digest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
		if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
			EventID: p.AuditEventID, Result: audit.CriticalResult("succeeded"),
			ResourceRevision: 1, CompletedAt: p.CommittedAt,
		}); err != nil {
			t.Fatal(err)
		}
		repo, err := s.PlanRepository()
		if err != nil {
			t.Fatal(err)
		}
		_, err = repo.CommitPlan(ctx, plan.CommitRequest{
			Owner: owner, IdempotencyKey: "plan-audit-order-key", RequestDigest: digest,
			ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
		})
		if !errors.Is(err, plan.ErrConflict) {
			t.Fatalf("CommitPlan with an already completed audit intent = %v, want conflict", err)
		}
	})

	t.Run("approval append", func(t *testing.T) {
		s := newTestStore(t, keyString("k1"))
		ctx := context.Background()
		p, owner, digest := pgPlanFixture(t, s, "plan-approval-audit-order", "audit-plan-approval-audit-order")
		repo := commitPGPlan(t, s, p, owner, digest, "plan-approval-audit-order-key")
		event := approvalFixture(p, owner, "approval-audit-order", "audit-approval-audit-order",
			plan.DecisionApprove, "", time.Now().UTC().Truncate(time.Microsecond))
		approvalDigest := plan.Digest([]byte("approval-audit-order"))
		appendApprovalIntent(t, s, event, approvalDigest)
		if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
			EventID: event.AuditEventID, Result: audit.CriticalResult("succeeded"),
			ResourceRevision: 1, CompletedAt: event.OccurredAt,
		}); err != nil {
			t.Fatal(err)
		}
		_, err := repo.AppendApproval(ctx, owner, "approval-audit-order-key", approvalDigest, event)
		if !errors.Is(err, plan.ErrConflict) {
			t.Fatalf("AppendApproval with an already completed audit intent = %v, want conflict", err)
		}
	})
}

func TestPostgresPlanRejectsReusedCredentialBindingAcrossClusters(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-duplicate-binding-ref", "audit-duplicate-binding-ref")
	duplicate := p.Payload.Identities[0]
	duplicate.ClusterID = "another-cluster"
	p.Payload.Identities = append(p.Payload.Identities, duplicate)
	var err error
	p.Digest, err = plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "duplicate-binding-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
	if !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("CommitPlan with one credential binding reused across clusters = %v, want conflict", err)
	}
}

func TestPostgresPlanFailsClosedWhenOrganizationFenceIsMissing(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-missing-org-fence", "audit-missing-org-fence")
	appendPlanIntent(t, s, p.AuditEventID, p.ID, requestDigest, plan.ActionCommit, "plan", p.ID, "initiator", p.CommittedAt)
	if _, err := s.pool.Exec(ctx, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID); err != nil {
		t.Fatal(err)
	}
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.CommitPlan(ctx, plan.CommitRequest{
		Owner: owner, IdempotencyKey: "missing-org-fence-key", RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
	if !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("CommitPlan without an organization fence = %v, want unavailable", err)
	}
}

func TestPlanRevisionVectorRejectsUnrelatedTeamDelegationForOrganizationOwnerTarget(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	p, owner, _ := pgPlanFixture(t, s, "plan-org-delegation-scope", "audit-plan-org-delegation-scope")
	principal, err := decodePlanPrincipalRef(p.Payload.Identities[0].PrincipalRef, s)
	if err != nil {
		t.Fatal(err)
	}
	otherTeamID := "other-team-" + p.ID
	if _, err := s.pool.Exec(ctx, `INSERT INTO teams (id,org_id,name) VALUES ($1,$2,$3)`,
		otherTeamID, owner.OrganizationID, "Other delegation team"); err != nil {
		t.Fatal(err)
	}

	delegationID := "delegation-unrelated-" + p.ID
	eventID := "audit-" + delegationID
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: eventID, MutationID: "mutation-" + delegationID, RequestDigest: plan.Digest([]byte(delegationID)),
		ActorKind: "user", ActorID: "initiator", OrgID: owner.OrganizationID, TeamID: otherTeamID,
		Action: "authorization.delegation.create", ResourceType: "delegation", ResourceID: delegationID, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	delegation := authorization.Delegation{
		ID: delegationID, OrgID: owner.OrganizationID, OwnerTeamID: otherTeamID, ServicePrincipal: principal,
		Actions:        []authorization.OperationAction{{OperationID: p.Payload.Operation.Operation.ID, ActionID: p.Payload.Operation.Actions[0].Action.ID}},
		Targets:        authorization.TargetScope{OrgID: owner.OrganizationID, TeamIDs: []string{otherTeamID}},
		State:          authorization.DelegationActive,
		Revision:       1,
		ExpiresAt:      now.Add(time.Hour),
		CreatedBy:      identity.ActorRef{Kind: identity.ActorUser, ID: "initiator"},
		LastMutationID: "mutation-" + delegationID, LastAuditEventID: eventID,
	}
	if err := delegation.Validate(); err != nil {
		t.Fatalf("unrelated delegation fixture invalid: %v", err)
	}
	document, err := json.Marshal(delegation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO authorization_delegations
		(delegation_id,org_id,owner_team_id,service_principal_kind,service_principal_id,state,revision,document)
		VALUES ($1,$2,$3,'service',$4,'active',1,$5::jsonb)`,
		delegation.ID, owner.OrganizationID, otherTeamID, principal.ID, string(document)); err != nil {
		t.Fatal(err)
	}
	p.Payload.Revisions.Items = append(p.Payload.Revisions.Items, plan.Revision{Domain: "delegation", Ref: delegationID, Value: 1})
	sort.Slice(p.Payload.Revisions.Items, func(i, j int) bool {
		if p.Payload.Revisions.Items[i].Domain != p.Payload.Revisions.Items[j].Domain {
			return p.Payload.Revisions.Items[i].Domain < p.Payload.Revisions.Items[j].Domain
		}
		return p.Payload.Revisions.Items[i].Ref < p.Payload.Revisions.Items[j].Ref
	})
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`,
		owner.OrganizationID).Scan(&p.Payload.Revisions.FenceRevision); err != nil {
		t.Fatal(err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var lockedFence uint64
	if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`,
		owner.OrganizationID).Scan(&lockedFence); err != nil {
		t.Fatal(err)
	}
	if err := validatePlanRevisionVector(ctx, tx, owner, p, p.Payload.CatalogVersion,
		func(string, string) (bool, error) { return false, nil }, legacyDiagnosticPlanActionValidator, nil); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("Plan accepted unrelated Team delegation provenance: got %v, want conflict", err)
	}
}

// insertPGAutonomyRevision stores the same immutable aggregate document and current head
// representation that the production Autonomy repository exposes.
func insertPGAutonomyRevision(t *testing.T, s *Store, kind string, owner autonomy.OwnerScope, id, profileID string, revision uint64, lifecycle autonomy.Lifecycle, document any) {
	t.Helper()
	ctx := context.Background()
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_heads
		(kind,owner_kind,owner_org_id,owner_team_id,id,revision,lifecycle,profile_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (kind,owner_org_id,owner_team_id,id) DO NOTHING`,
		kind, string(owner.Kind), owner.OrganizationID, owner.TeamID, id, int64(revision), string(lifecycle), profileID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_revisions
		(kind,owner_org_id,owner_team_id,id,revision,doc) VALUES ($1,$2,$3,$4,$5,$6::jsonb)`,
		kind, owner.OrganizationID, owner.TeamID, id, int64(revision), string(raw)); err != nil {
		t.Fatal(err)
	}
}

func deletePGPlanFixturePolicy(t *testing.T, s *Store, owner plan.OwnerScope, policyID string) {
	t.Helper()
	result, err := s.pool.Exec(context.Background(), `DELETE FROM autonomy_heads
		WHERE kind='policy' AND owner_org_id=$1 AND owner_team_id=$2 AND id=$3`,
		owner.OrganizationID, owner.TeamID, policyID)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowsAffected() != 1 {
		t.Fatalf("deleted %d fixture Policy heads, want 1", result.RowsAffected())
	}
}

func assertPGAutonomyRevisionDocument(t *testing.T, s *Store, owner autonomy.OwnerScope, kind, id string) {
	t.Helper()
	var ownerKind, ownerTeamID, lifecycle, profileID string
	var revision int64
	var doc []byte
	err := s.pool.QueryRow(context.Background(), `
		SELECT h.owner_kind,h.owner_team_id,h.revision,h.lifecycle,h.profile_id,r.doc
		FROM autonomy_heads h
		LEFT JOIN autonomy_revisions r ON r.kind=h.kind AND r.owner_org_id=h.owner_org_id
			AND r.owner_team_id=h.owner_team_id AND r.id=h.id AND r.revision=h.revision
		WHERE h.kind=$1 AND h.owner_org_id=$2 AND h.owner_kind=$3 AND h.owner_team_id=$4 AND h.id=$5`,
		kind, owner.OrganizationID, string(owner.Kind), owner.TeamID, id).
		Scan(&ownerKind, &ownerTeamID, &revision, &lifecycle, &profileID, &doc)
	if err != nil {
		t.Fatalf("read persisted %s %s head: %v", kind, id, err)
	}
	if doc == nil {
		t.Fatalf("persisted %s %s has no current revision document", kind, id)
	}
	recordOwner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(ownerKind), OrganizationID: owner.OrganizationID, TeamID: ownerTeamID}
	if recordOwner != owner || lifecycle != string(autonomy.Active) || revision != 1 {
		t.Fatalf("persisted %s %s metadata owner=%#v lifecycle=%q revision=%d", kind, id, recordOwner, lifecycle, revision)
	}
	switch kind {
	case "policy":
		var value autonomy.Policy
		if !strictJSON(doc, &value) || value.Validate() != nil || value.Owner != recordOwner || value.Revision != uint64(revision) {
			t.Fatalf("persisted Policy %s document is invalid: %s", id, doc)
		}
	case "profile":
		var value autonomy.Profile
		if !strictJSON(doc, &value) || value.Validate() != nil || value.Owner != recordOwner || value.Revision != uint64(revision) {
			t.Fatalf("persisted Profile %s document is invalid: %s", id, doc)
		}
	case "binding":
		var value autonomy.Binding
		if !strictJSON(doc, &value) || value.Validate() != nil || value.Owner != recordOwner || value.Revision != uint64(revision) || value.ProfileID != profileID {
			t.Fatalf("persisted Binding %s document is invalid: %s", id, doc)
		}
	default:
		t.Fatalf("unsupported Autonomy fact kind %q", kind)
	}
}

func refreshPGPlanFence(t *testing.T, s *Store, p *plan.Plan) {
	t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`,
		p.Owner.OrganizationID).Scan(&p.Payload.Revisions.FenceRevision); err != nil {
		t.Fatal(err)
	}
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatalf("refresh Plan payload digest: %v", err)
	}
	p.Digest = digest
}

func pgPlanV1NoPolicy(p plan.Plan) plan.Plan {
	p.Payload.Policy = plan.PolicyDecision{
		Version: plan.PolicyDecisionVersion, NoApplicablePolicy: true,
		Decision: string(autonomy.Observe), Allowed: false, MutatingAllowed: false,
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0},
		Risk:      0, ReasonCodes: []string{"no_applicable_policy"}, UnknownInputs: []string{"policies"},
		ActionDecisions: []plan.ActionPolicyDecision{{
			Action: p.Payload.Operation.Actions[0].Action, Decision: string(autonomy.Observe),
			Allowed: false, MutatingAllowed: false, Risk: 0,
			Effective:   &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0},
			ReasonCodes: []string{"no_applicable_policy"}, UnknownInputs: []string{"policies"},
		}},
	}
	items := p.Payload.Revisions.Items[:0]
	for _, item := range p.Payload.Revisions.Items {
		if item.Domain != "autonomy-policy" && item.Domain != "autonomy-profile" && item.Domain != "autonomy-binding" {
			items = append(items, item)
		}
	}
	p.Payload.Revisions.Items = items
	sort.Slice(p.Payload.Revisions.Items, func(i, j int) bool {
		if p.Payload.Revisions.Items[i].Domain != p.Payload.Revisions.Items[j].Domain {
			return p.Payload.Revisions.Items[i].Domain < p.Payload.Revisions.Items[j].Domain
		}
		return p.Payload.Revisions.Items[i].Ref < p.Payload.Revisions.Items[j].Ref
	})
	p.Digest, _ = plan.PayloadDigest(p.Payload)
	return p
}

func pgPlanAutonomyProvenance(now time.Time) autonomy.Provenance {
	return autonomy.Provenance{
		CreatedByKind: "user", CreatedByID: "initiator",
		UpdatedByKind: "user", UpdatedByID: "initiator",
		CreatedAt: now, UpdatedAt: now,
	}
}

func pgPlanActionScope(owner plan.OwnerScope, objectUID string) autonomy.ScopeRef {
	return autonomy.ScopeRef{
		Kind: autonomy.ScopeAction, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID,
		ClusterID: "cluster-1", ObjectUID: objectUID, ActionID: "action.test", ActionVersion: 1,
	}
}

func TestPostgresTeamPlanRevisionVectorAcceptsOrganizationAndTeamAutonomyFacts(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	p, _, requestDigest := pgPlanFixtureForOwner(t, s, "team-org-autonomy-vector", "audit-team-org-autonomy-vector", owner)
	now := time.Now().UTC().Truncate(time.Microsecond)
	provenance := pgPlanAutonomyProvenance(now)
	orgOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}
	teamOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	teamPolicyID := p.Payload.Policy.PolicyRef
	orgPolicyID := "org-policy-team-plan-vector"
	teamPolicy := autonomy.Policy{
		ID: teamPolicyID, Owner: teamOwner, Scope: pgPlanActionScope(owner, "uid-team-org-autonomy-vector"),
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	orgPolicy := autonomy.Policy{
		ID: orgPolicyID, Owner: orgOwner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	insertPGAutonomyRevision(t, s, "policy", teamOwner, teamPolicy.ID, "", 1, autonomy.Active, teamPolicy)
	insertPGAutonomyRevision(t, s, "policy", orgOwner, orgPolicy.ID, "", 1, autonomy.Active, orgPolicy)
	profileID, bindingID := "team-profile-org-policy-vector", "team-binding-org-policy-vector"
	profile := autonomy.Profile{
		ID: profileID, Owner: teamOwner, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		Revision: 1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	binding := autonomy.Binding{
		ID: bindingID, ProfileID: profileID, Owner: teamOwner,
		Scope:    pgPlanActionScope(owner, "uid-team-org-autonomy-vector"),
		Revision: 1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	insertPGAutonomyRevision(t, s, "profile", teamOwner, profileID, "", 1, autonomy.Active, profile)
	insertPGAutonomyRevision(t, s, "binding", teamOwner, bindingID, profileID, 1, autonomy.Active, binding)
	assertPGAutonomyRevisionDocument(t, s, orgOwner, "policy", orgPolicyID)
	assertPGAutonomyRevisionDocument(t, s, teamOwner, "policy", teamPolicyID)
	assertPGAutonomyRevisionDocument(t, s, teamOwner, "profile", profileID)
	assertPGAutonomyRevisionDocument(t, s, teamOwner, "binding", bindingID)

	teamRef := plan.PolicyFactRef{Ref: teamPolicy.ID, Revision: 1}
	orgRef := plan.PolicyFactRef{Ref: orgPolicy.ID, Revision: 1}
	profileRef := plan.PolicyFactRef{Ref: profileID, Revision: 1}
	bindingRef := plan.PolicyFactRef{Ref: bindingID, Revision: 1}
	refs := []plan.PolicyFactRef{orgRef, teamRef}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Ref < refs[j].Ref })
	p.Payload.Policy = plan.PolicyDecision{
		Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Observe),
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0},
		Policies:  refs, Profiles: []plan.PolicyFactRef{profileRef}, Bindings: []plan.PolicyFactRef{bindingRef}, Risk: 0,
		ActionDecisions: []plan.ActionPolicyDecision{{
			Action: p.Payload.Operation.Actions[0].Action, Decision: string(autonomy.Observe),
			Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0},
			Policies:  append([]plan.PolicyFactRef(nil), refs...),
			Profiles:  []plan.PolicyFactRef{profileRef}, Bindings: []plan.PolicyFactRef{bindingRef},
		}},
	}
	p.Payload.Revisions.Items = append(p.Payload.Revisions.Items,
		plan.Revision{Domain: "autonomy-policy", Ref: orgPolicy.ID, Value: 1},
		plan.Revision{Domain: "autonomy-profile", Ref: profileID, Value: 1},
		plan.Revision{Domain: "autonomy-binding", Ref: bindingID, Value: 1},
	)
	sort.Slice(p.Payload.Revisions.Items, func(i, j int) bool {
		if p.Payload.Revisions.Items[i].Domain != p.Payload.Revisions.Items[j].Domain {
			return p.Payload.Revisions.Items[i].Domain < p.Payload.Revisions.Items[j].Domain
		}
		return p.Payload.Revisions.Items[i].Ref < p.Payload.Revisions.Items[j].Ref
	})
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID).Scan(&p.Payload.Revisions.FenceRevision); err != nil {
		t.Fatal(err)
	}
	if err := p.Payload.Validate(); err != nil {
		t.Fatalf("validate complete Team Plan payload: %v", err)
	}
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatalf("digest complete Team Plan payload: %v", err)
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		t.Fatalf("validate complete Team Plan decision: %v", err)
	}
	commitPGPlan(t, s, p, owner, requestDigest, "team-org-autonomy-vector-commit")

	if _, err := s.pool.Exec(ctx, `UPDATE autonomy_heads SET revision=2
		WHERE kind='policy' AND owner_org_id=$1 AND owner_team_id=$2 AND id=$3`,
		owner.OrganizationID, owner.TeamID, teamPolicy.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := validatePlanRevisionVector(ctx, tx, owner, p, p.Payload.CatalogVersion, s.planActionFactsResolver, s.planActionValidator, nil); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale Team Policy revision after successful commit = %v, want conflict", err)
	}
}

func TestPostgresPlanNoApplicablePolicyCommitsWithoutAutonomyFacts(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixture(t, s, "no-policy-no-facts", "audit-no-policy-no-facts")
	deletePGPlanFixturePolicy(t, s, owner, p.Payload.Policy.PolicyRef)
	p = pgPlanV1NoPolicy(p)
	refreshPGPlanFence(t, s, &p)
	if err := p.Validate(); err != nil {
		t.Fatalf("validate no-policy Observe Plan: %v", err)
	}
	commitPGPlan(t, s, p, owner, requestDigest, "no-policy-no-facts-commit")
}

func TestPostgresPlanNoApplicablePolicyFailsClosedForDamagedPolicyDocument(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixtureForOwner(t, s, "no-policy-damaged-policy", "audit-no-policy-damaged-policy",
		plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID})
	// pgPlanFixtureForOwner intentionally creates a live Policy head without its
	// current immutable document. NoApplicablePolicy must not hide that corruption.
	p = pgPlanV1NoPolicy(p)
	if err := p.Validate(); err != nil {
		t.Fatalf("validate no-policy Observe Plan with dangling head: %v", err)
	}
	if _, err := commitPGPlanExpectError(t, s, p, owner, requestDigest, "no-policy-damaged-policy-commit"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("missing current Policy document commit = %v, want conflict", err)
	}
}

func TestPostgresPlanNoApplicablePolicyAllowsValidBindingAndProfileWithoutRefs(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixtureForOwner(t, s, "no-policy-with-facts", "audit-no-policy-with-facts",
		plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID})
	deletePGPlanFixturePolicy(t, s, owner, p.Payload.Policy.PolicyRef)
	p = pgPlanV1NoPolicy(p)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ownerScope := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	profileID, bindingID := "profile-no-policy-facts", "binding-no-policy-facts"
	profile := autonomy.Profile{
		ID: profileID, Owner: ownerScope, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		Revision: 1, Lifecycle: autonomy.Active, Provenance: pgPlanAutonomyProvenance(now),
	}
	binding := autonomy.Binding{
		ID: bindingID, ProfileID: profileID, Owner: ownerScope, Scope: pgPlanActionScope(owner, "uid-no-policy-with-facts"),
		Revision: 1, Lifecycle: autonomy.Active, Provenance: pgPlanAutonomyProvenance(now),
	}
	if err := profile.Validate(); err != nil {
		t.Fatalf("validate no-policy Profile fixture: %v", err)
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("validate no-policy Binding fixture: %v", err)
	}
	insertPGAutonomyRevision(t, s, "profile", ownerScope, profileID, "", 1, autonomy.Active, profile)
	insertPGAutonomyRevision(t, s, "binding", ownerScope, bindingID, profileID, 1, autonomy.Active, binding)
	assertPGAutonomyRevisionDocument(t, s, ownerScope, "profile", profileID)
	assertPGAutonomyRevisionDocument(t, s, ownerScope, "binding", bindingID)
	refreshPGPlanFence(t, s, &p)
	if err := p.Validate(); err != nil {
		t.Fatalf("validate no-policy Plan with independent Binding/Profile: %v", err)
	}
	commitPGPlan(t, s, p, owner, requestDigest, "no-policy-with-facts-commit")
}

func TestPostgresPlanNoApplicablePolicyFailsClosedForMissingBindingProfile(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixtureForOwner(t, s, "no-policy-missing-profile", "audit-no-policy-missing-profile",
		plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID})
	deletePGPlanFixturePolicy(t, s, owner, p.Payload.Policy.PolicyRef)
	p = pgPlanV1NoPolicy(p)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ownerScope := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	binding := autonomy.Binding{
		ID: "binding-missing-profile", ProfileID: "profile-does-not-exist", Owner: ownerScope,
		Scope: pgPlanActionScope(owner, "uid-no-policy-missing-profile"), Revision: 1, Lifecycle: autonomy.Active,
		Provenance: pgPlanAutonomyProvenance(now),
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("validate missing-Profile Binding fixture: %v", err)
	}
	insertPGAutonomyRevision(t, s, "binding", ownerScope, binding.ID, binding.ProfileID, 1, autonomy.Active, binding)
	refreshPGPlanFence(t, s, &p)
	if err := p.Validate(); err != nil {
		t.Fatalf("validate syntactically valid no-policy Plan: %v", err)
	}
	if _, err := commitPGPlanExpectError(t, s, p, owner, requestDigest, "no-policy-missing-profile-commit"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("applicable Binding with missing Profile commit = %v, want conflict", err)
	}
}

func TestPostgresPlanNoApplicablePolicyCannotGainPermissionFromBindingAlone(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	p, _, _ := pgPlanFixtureForOwner(t, s, "no-policy-no-escalation", "audit-no-policy-no-escalation", owner)
	deletePGPlanFixturePolicy(t, s, owner, p.Payload.Policy.PolicyRef)
	p = pgPlanV1NoPolicy(p)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ownerScope := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	profileID, bindingID := "profile-no-policy-no-escalation", "binding-no-policy-no-escalation"
	profile := autonomy.Profile{
		ID: profileID, Owner: ownerScope, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Autonomous},
		Revision: 1, Lifecycle: autonomy.Active, Provenance: pgPlanAutonomyProvenance(now),
	}
	binding := autonomy.Binding{
		ID: bindingID, ProfileID: profileID, Owner: ownerScope,
		Scope:    pgPlanActionScope(owner, "uid-no-policy-no-escalation"),
		Revision: 1, Lifecycle: autonomy.Active, Provenance: pgPlanAutonomyProvenance(now),
	}
	if err := profile.Validate(); err != nil {
		t.Fatalf("validate no-policy Profile fixture: %v", err)
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("validate no-policy Binding fixture: %v", err)
	}
	insertPGAutonomyRevision(t, s, "profile", ownerScope, profileID, "", 1, autonomy.Active, profile)
	insertPGAutonomyRevision(t, s, "binding", ownerScope, bindingID, profileID, 1, autonomy.Active, binding)
	refreshPGPlanFence(t, s, &p)
	for _, mode := range []autonomy.Mode{autonomy.Assisted, autonomy.Autonomous} {
		decision := p.Payload.Policy
		decision.Decision = string(mode)
		decision.Allowed = true
		decision.MutatingAllowed = true
		decision.Effective = &autonomy.EffectiveConstraints{Mode: mode, MaxRisk: 100}
		decision.ActionDecisions = append([]plan.ActionPolicyDecision(nil), p.Payload.Policy.ActionDecisions...)
		decision.ActionDecisions[0].Decision = string(mode)
		decision.ActionDecisions[0].Allowed = true
		decision.ActionDecisions[0].MutatingAllowed = true
		decision.ActionDecisions[0].Effective = &autonomy.EffectiveConstraints{Mode: mode, MaxRisk: 100}
		if err := decision.Validate(); err == nil {
			t.Fatalf("NoApplicablePolicy allowed %s using only valid Binding/Profile facts", mode)
		}
	}
}

func commitPGPlanExpectError(t *testing.T, s *Store, p plan.Plan, owner plan.OwnerScope, requestDigest, key string) (plan.CommitReceipt, error) {
	t.Helper()
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	return repo.CommitPlan(context.Background(), plan.CommitRequest{
		Owner: owner, IdempotencyKey: key, RequestDigest: requestDigest,
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	})
}

func TestPostgresTeamPlanRevisionVectorRejectsAutonomyFactOwnedByAnotherTeam(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	p, _, _ := pgPlanFixtureForOwner(t, s, "foreign-team-autonomy-fact", "audit-foreign-team-autonomy-fact", owner)
	policyID := p.Payload.Policy.PolicyRef
	if _, err := s.pool.Exec(ctx, `DELETE FROM autonomy_heads
		WHERE kind='policy' AND owner_org_id=$1 AND owner_team_id=$2 AND id=$3`,
		owner.OrganizationID, owner.TeamID, policyID); err != nil {
		t.Fatal(err)
	}
	var otherTeamID string
	if err := s.pool.QueryRow(ctx, `INSERT INTO teams (org_id,name) VALUES ($1,'another-team-for-plan-revision') RETURNING id`,
		owner.OrganizationID).Scan(&otherTeamID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_heads
		(kind,owner_kind,owner_org_id,owner_team_id,id,revision,lifecycle,profile_id)
		VALUES ('policy','team',$1,$2,$3,1,'active','')`, owner.OrganizationID, otherTeamID, policyID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := validatePlanRevisionVector(ctx, tx, owner, p, p.Payload.CatalogVersion, s.planActionFactsResolver, s.planActionValidator, nil); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("foreign Team autonomy fact was accepted for Team Plan: %v", err)
	}
}

func TestPostgresTeamPlanRevisionVectorRejectsAmbiguousAutonomyFactOwner(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	p, _, _ := pgPlanFixtureForOwner(t, s, "ambiguous-team-autonomy-fact", "audit-ambiguous-team-autonomy-fact", owner)
	policyID := p.Payload.Policy.PolicyRef
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_heads
		(kind,owner_kind,owner_org_id,owner_team_id,id,revision,lifecycle,profile_id)
		VALUES ('policy','organization',$1,'',$2,1,'active','')`, owner.OrganizationID, policyID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := validatePlanRevisionVector(ctx, tx, owner, p, p.Payload.CatalogVersion, s.planActionFactsResolver, s.planActionValidator, nil); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("ambiguous Organization/Team autonomy ID was accepted: %v", err)
	}
}

func TestPostgresPlanValidateForExecutionIsReadOnlyAndDetectsStaleFacts(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixture(t, s, "exec-validate", "audit-exec-validate")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "exec-validate-commit")
	ctx := context.Background()
	if err := repo.ValidateForExecution(ctx, owner, p); err != nil {
		t.Fatalf("a freshly committed Plan must validate for execution: %v", err)
	}
	// Same Plan under another owner must never validate.
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: owner.OrganizationID + "-other"}
	if err := repo.ValidateForExecution(ctx, other, p); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("foreign owner = %v, want unavailable", err)
	}
	// A revision advanced after commit invalidates the Plan for execution (fail closed).
	if _, err := s.pool.Exec(ctx, `UPDATE autonomy_heads SET revision=revision+1
		WHERE kind='policy' AND owner_org_id=$1 AND id=$2`, owner.OrganizationID, p.Payload.Policy.PolicyRef); err != nil {
		t.Fatal(err)
	}
	if err := repo.ValidateForExecution(ctx, owner, p); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale policy revision = %v, want conflict", err)
	}
	// The check must be read-only: it never changes the durable revision it just rejected.
	var revision uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM autonomy_heads WHERE kind='policy' AND owner_org_id=$1 AND id=$2`,
		owner.OrganizationID, p.Payload.Policy.PolicyRef).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("revision after validation = %d, %v", revision, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := repo.ValidateForExecution(cancelled, owner, p); err == nil {
		t.Fatal("a cancelled context must not validate")
	}
}

func TestPostgresPlanGetByIDResolvesOwnerWithinOrganization(t *testing.T) {
	t.Parallel()
	t.Run("organization owner", func(t *testing.T) {
		s := newTestStore(t, keyString("k1"))
		p, owner, digest := pgPlanFixture(t, s, "resolve-plan-owner-org", "audit-resolve-plan-owner-org")
		repo := commitPGPlan(t, s, p, owner, digest, "resolve-plan-owner-org-key")
		got, err := repo.GetPlanByID(context.Background(), p.ID)
		if err != nil {
			t.Fatalf("GetPlanByID: %v", err)
		}
		if got.ID != p.ID || !got.Owner.Equal(owner) || got.Digest != p.Digest {
			t.Fatalf("resolved Plan does not preserve its exact owner and digest: got=%+v wantOwner=%+v", got, owner)
		}
	})
	t.Run("team owner", func(t *testing.T) {
		s := newTestStore(t, keyString("k1"))
		owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
		p, _, digest := pgPlanFixtureForOwner(t, s, "resolve-plan-owner-team", "audit-resolve-plan-owner-team", owner)
		repo := commitPGPlan(t, s, p, owner, digest, "resolve-plan-owner-team-key")
		got, err := repo.GetPlanByID(context.Background(), p.ID)
		if err != nil {
			t.Fatalf("GetPlanByID: %v", err)
		}
		if got.ID != p.ID || !got.Owner.Equal(owner) || got.Digest != p.Digest {
			t.Fatalf("resolved Team Plan does not preserve its exact owner and digest: got=%+v wantOwner=%+v", got, owner)
		}
	})
}

func TestPostgresPlanCommitRejectsOrganizationGrantChangedAfterDraft(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: s.orgID}
	p, _, requestDigest := pgPlanFixtureWithOwners(
		t, s, "organization-grant-stale-commit", "audit-organization-grant-stale-commit",
		owner, clusterOwner, identity.PrincipalService,
	)
	var grantID string
	for _, revision := range p.Payload.Revisions.Items {
		if revision.Domain == "grant" || revision.Domain == "authorization-grant" {
			grantID = revision.Ref
			break
		}
	}
	if grantID == "" {
		t.Fatal("Organization Grant revision missing from Plan draft")
	}
	backend := s.AuthorizationBackend()
	current, err := backend.GetGrant(context.Background(), grantID)
	if err != nil {
		t.Fatalf("read Organization Grant: %v", err)
	}
	current.Revision = 0
	current.ExpiresAt = current.ExpiresAt.Add(time.Hour)
	current.LastMutationID = "update-organization-grant-before-commit"
	current.LastAuditEventID = "audit-update-organization-grant-before-commit"
	if _, err := backend.UpdateGrant(context.Background(), current, 1); err != nil {
		t.Fatalf("update Organization Grant after draft: %v", err)
	}
	if _, err := commitPGPlanExpectError(t, s, p, owner, requestDigest, "organization-grant-stale-commit-key"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("Plan committed after its Organization Grant changed: %v", err)
	}
}

func TestPostgresPlanCommitRejectsTeamDelegationChangedAfterDraft(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixture(t, s, "team-delegation-stale-commit", "audit-team-delegation-stale-commit")
	var delegationID string
	for _, revision := range p.Payload.Revisions.Items {
		if revision.Domain == "delegation" || revision.Domain == "authorization-delegation" {
			delegationID = revision.Ref
			break
		}
	}
	if delegationID == "" {
		t.Fatal("Team delegation revision missing from Plan draft")
	}
	backend := s.AuthorizationBackend()
	current, err := backend.GetDelegation(context.Background(), delegationID)
	if err != nil {
		t.Fatalf("read Team delegation: %v", err)
	}
	current.Revision = 0
	current.State = authorization.DelegationSuspended
	current.LastMutationID = "suspend-team-delegation-before-commit"
	current.LastAuditEventID = "audit-suspend-team-delegation-before-commit"
	if _, err := backend.UpdateDelegation(context.Background(), current, 1); err != nil {
		t.Fatalf("suspend Team delegation after draft: %v", err)
	}
	if _, err := commitPGPlanExpectError(t, s, p, owner, requestDigest, "team-delegation-stale-commit-key"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("Plan committed after its Team delegation changed: %v", err)
	}
}

func TestPostgresPlanExecutionRejectsRevokedOrganizationGrant(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: s.orgID}
	p, _, requestDigest := pgPlanFixtureWithOwners(
		t, s, "organization-grant-revoked", "audit-organization-grant-revoked",
		owner, clusterOwner, identity.PrincipalService,
	)
	repo := commitPGPlan(t, s, p, owner, requestDigest, "organization-grant-revoked-commit")
	var grantID string
	for _, revision := range p.Payload.Revisions.Items {
		if revision.Domain == "grant" || revision.Domain == "authorization-grant" {
			grantID = revision.Ref
			break
		}
	}
	if grantID == "" {
		t.Fatal("Organization Grant revision missing from committed Plan")
	}
	if _, err := s.AuthorizationBackend().RevokeGrant(context.Background(), grantID, 1,
		"revoke-organization-grant", "audit-revoke-organization-grant"); err != nil {
		t.Fatalf("revoke Organization Grant: %v", err)
	}
	if err := repo.ValidateForExecution(context.Background(), owner, p); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("execution accepted Plan after Organization Grant revoke: %v", err)
	}
}

func TestPostgresPlanExecutionRejectsRevokedTeamDelegation(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, requestDigest := pgPlanFixture(t, s, "team-delegation-revoked", "audit-team-delegation-revoked")
	repo := commitPGPlan(t, s, p, owner, requestDigest, "team-delegation-revoked-commit")
	var delegationID string
	for _, revision := range p.Payload.Revisions.Items {
		if revision.Domain == "delegation" || revision.Domain == "authorization-delegation" {
			delegationID = revision.Ref
			break
		}
	}
	if delegationID == "" {
		t.Fatal("Team delegation revision missing from committed Plan")
	}
	if _, err := s.AuthorizationBackend().RevokeDelegation(context.Background(), delegationID, 1,
		"revoke-team-delegation", "audit-revoke-team-delegation"); err != nil {
		t.Fatalf("revoke Team delegation: %v", err)
	}
	if err := repo.ValidateForExecution(context.Background(), owner, p); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("execution accepted Plan after Team delegation revoke: %v", err)
	}
}

func TestPostgresPlanCommitAllowsOrganizationGrantForOrganizationOwnedCluster(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: s.orgID}
	p, planOwner, requestDigest := pgPlanFixtureWithOwners(
		t, s, "organization-cluster-plan", "audit-organization-cluster-plan",
		owner, clusterOwner, identity.PrincipalService,
	)
	if planOwner != owner {
		t.Fatalf("fixture changed Plan Owner: %+v", planOwner)
	}
	commitPGPlan(t, s, p, owner, requestDigest, "organization-cluster-plan-key")
}

func TestPostgresOrganizationPlanCanUseTeamPrincipalOnItsOwnTeamCluster(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: s.orgID, TeamID: s.teamID}
	p, planOwner, requestDigest := pgPlanFixtureWithOwners(
		t, s, "organization-plan-team-principal", "audit-organization-plan-team-principal",
		owner, clusterOwner, identity.PrincipalTeam,
	)
	commitPGPlan(t, s, p, planOwner, requestDigest, "organization-plan-team-principal-key")
}

func TestPostgresTeamPlanCanUseOrganizationOwnedClusterWithOrganizationGrant(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: s.orgID, TeamID: s.teamID}
	clusterOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: s.orgID}
	p, _, requestDigest := pgPlanFixtureWithOwners(
		t, s, "team-plan-organization-cluster", "audit-team-plan-organization-cluster",
		owner, clusterOwner, identity.PrincipalService,
	)
	commitPGPlan(t, s, p, owner, requestDigest, "team-plan-organization-cluster-key")
}

// legacyDiagnosticPlanActionValidator keeps the pre-Phase-5 semantics for the synthetic diagnostic
// Plans used by the revision-vector tests: the Action Inputs name the same object as the Snapshot.
// Phase 5 mutating Actions are covered by the Catalog-backed validator tests, not by this helper.
func legacyDiagnosticPlanActionValidator(_ plan.OperationPayload, in plan.ActionInput,
	resolved target.ResolvedTarget, _ plan.ApprovalRequirements, _ bool) error {
	input := map[string]any{}
	if err := json.Unmarshal(in.CanonicalInputs, &input); err != nil ||
		input["kind"] != resolved.Identity.Kind || input["namespace"] != resolved.Identity.Namespace ||
		input["name"] != resolved.Identity.Name {
		return plan.ErrConflict
	}
	return nil
}
