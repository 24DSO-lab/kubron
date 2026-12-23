// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// sourceExecution is the durable execution identity of a Source ServicePrincipal: the exact
// IdentityBinding and the revision items an Autonomous Plan has to pin for it.
type sourceExecution struct {
	identity  plan.IdentityBinding
	revisions []plan.Revision
}

// apply replaces the execution-identity items of the base vector with those of the Source.
func (e sourceExecution) apply(base plan.RevisionVector) plan.RevisionVector {
	out := base
	out.Items = append([]plan.Revision(nil), e.revisions...)
	for _, item := range base.Items {
		switch item.Domain {
		case "identity", "credential-binding", "credential", "grant", "delegation":
		default:
			out.Items = append(out.Items, item)
		}
	}
	return out
}

// pgSeedSourceExecution writes the CredentialBinding, credential, exact Action Grant and, on a
// Team-owned cluster, Delegation of an already created Source ServicePrincipal, each with a
// successful Critical Audit outcome.
func pgSeedSourceExecution(t *testing.T, s *Store, principal identity.PrincipalRef) sourceExecution {
	t.Helper()
	ctx := context.Background()
	const clusterID = "cluster-1"
	var team string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(team_id,'') FROM clusters WHERE id=$1`, clusterID).Scan(&team); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "pgstore-actor"}
	bindingID, grantID, delegationID := "source-binding", "source-grant", "source-delegation"
	outcome := func(eventID, mutationID, action, resourceType, resourceID, auditTeam string) {
		if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
			EventID: eventID, MutationID: mutationID, RequestDigest: plan.Digest([]byte(eventID)),
			ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: s.orgID, TeamID: auditTeam, ClusterID: clusterID,
			Action: action, ResourceType: resourceType, ResourceID: resourceID, OccurredAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
			EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	doc := func(v interface{ Validate() error }) string {
		if err := v.Validate(); err != nil {
			t.Fatalf("source execution fixture invalid: %v", err)
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	exec := func(sql string, args ...any) {
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}

	outcome("audit-source-binding", "mutation-source-binding", "identity.assign-credential", "binding", bindingID, "")
	binding := identity.CredentialBinding{ID: bindingID, Principal: principal, ClusterID: clusterID,
		State: identity.BindingActive, Revision: 1, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "mutation-source-binding", LastAuditEventID: "audit-source-binding"}
	exec(`INSERT INTO identity_credential_bindings
		(binding_id,principal_kind,principal_id,org_id,team_id,cluster_id,state,revision,created_at,document)
		VALUES ($1,'service',$2,$3,'',$4,'active',1,$5,$6::jsonb)`,
		bindingID, principal.ID, principal.OrgID, clusterID, now, doc(binding))

	outcome("audit-source-credential", "mutation-source-credential", "credential.put", "credential", bindingID, "")
	meta, err := s.Credentials().Put(ctx, credential.Record{
		Meta: credential.Meta{Key: credential.Key{ClusterID: clusterID, Scope: credential.ScopePrincipal, Principal: principal, BindingID: bindingID},
			Kind: credential.KindStatic, LastAuditEventID: "audit-source-credential"},
		Secret: []byte("fixture-only-secret"),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	scope := authorization.TargetScope{OrgID: s.orgID, ClusterIDs: []string{clusterID}}
	if team != "" {
		scope = authorization.TargetScope{OrgID: s.orgID, TeamIDs: []string{team}}
	}
	actions := []authorization.OperationAction{{OperationID: "op.test", ActionID: "action.test"}}
	outcome("audit-source-grant", "mutation-source-grant", "authorization.grant.create", "authorization-grant", grantID, "")
	grant := authorization.Grant{ID: grantID, Principal: principal, PrincipalRevision: 1, Actions: actions, Targets: scope,
		State: authorization.GrantActive, Revision: 1, ExpiresAt: now.Add(24 * time.Hour), CreatedBy: actor,
		LastMutationID: "mutation-source-grant", LastAuditEventID: "audit-source-grant"}
	exec(`INSERT INTO authorization_grants
		(grant_id,principal_kind,principal_id,org_id,team_id,state,revision,principal_revision,document)
		VALUES ($1,'service',$2,$3,'','active',1,1,$4::jsonb)`, grantID, principal.ID, principal.OrgID, doc(grant))

	encoded := testEncodePrincipalRef(principal)
	out := sourceExecution{
		identity: plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: encoded, PrincipalRevision: 1,
			CredentialBindingRef: bindingID, CredentialBindingRevision: 1, CredentialVersion: uint64(meta.Version), ClusterID: clusterID},
		revisions: []plan.Revision{
			{Domain: "identity", Ref: encoded, Value: 1},
			{Domain: "credential-binding", Ref: bindingID, Value: 1},
			{Domain: "credential", Ref: bindingID, Value: uint64(meta.Version)},
			{Domain: "grant", Ref: grantID, Value: 1},
		},
	}
	if team != "" {
		outcome("audit-source-delegation", "mutation-source-delegation", "authorization.delegation.create", "authorization-delegation", delegationID, team)
		delegation := authorization.Delegation{ID: delegationID, OrgID: s.orgID, OwnerTeamID: team, ServicePrincipal: principal,
			PrincipalRevision: 1, Actions: actions, Targets: scope, State: authorization.DelegationActive, Revision: 1,
			ExpiresAt: now.Add(24 * time.Hour), CreatedBy: actor,
			LastMutationID: "mutation-source-delegation", LastAuditEventID: "audit-source-delegation"}
		exec(`INSERT INTO authorization_delegations
			(delegation_id,org_id,owner_team_id,service_principal_id,state,revision,principal_revision,document)
			VALUES ($1,$2,$3,$4,'active',1,1,$5::jsonb)`, delegationID, s.orgID, team, principal.ID, doc(delegation))
		out.revisions = append(out.revisions, plan.Revision{Domain: "delegation", Ref: delegationID, Value: 1})
	}
	return out
}

func requireOperate(string, uint64, string, uint64) ([]string, error) {
	return []string{"operate"}, nil
}

// The Source holds an exact, live Action Grant; the Action additionally requires the local
// permission operate, which the model cannot express for a ServicePrincipal.
func TestAutonomousPlanCommitDeniesLocalPermissionDespiteActionGrant(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "local-permission")
	e.repo.actionPermissions = requireOperate
	if _, err := e.svc.CreateAutonomousPlan(context.Background(), e.command); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("an Action Grant must not satisfy a local permission: %v", err)
	}
	if committedPlanCount(t, e.s) != 0 {
		t.Fatal("a Plan requiring a local permission was committed for a ServicePrincipal")
	}
}

func TestAutonomousPlanCommitRefusesStaleOrganizationFence(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "stale-fence")
	e.facts.tamper = func(f *plan.AutonomousPlanFacts) { f.Revisions.FenceRevision-- }
	if _, err := e.svc.CreateAutonomousPlan(context.Background(), e.command); err == nil || committedPlanCount(t, e.s) != 0 {
		t.Fatalf("facts of an older Organization revision were committed: %v", err)
	}
}

// Every change below happens after a valid Plan commit. The dispatch boundary runs the same
// revalidation (ValidateForExecutionTx) before it lets an Attempt start.
func TestAutonomousExecutionRevalidationRefusesLaterChanges(t *testing.T) {
	t.Parallel()
	sql := func(statement string) func(*testing.T, *autoEnv) {
		return func(t *testing.T, e *autoEnv) {
			t.Helper()
			tag, err := e.s.pool.Exec(context.Background(), statement)
			if err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("change fixture: rows=%d err=%v", tag.RowsAffected(), err)
			}
		}
	}
	cases := map[string]func(*testing.T, *autoEnv){
		"action grant revoked": sql(`UPDATE authorization_grants SET state='revoked', revision=2,
			document=jsonb_set(jsonb_set(document,'{State}','"revoked"'),'{Revision}','2') WHERE grant_id='source-grant'`),
		"action grant revision": sql(`UPDATE authorization_grants SET revision=2,
			document=jsonb_set(document,'{Revision}','2') WHERE grant_id='source-grant'`),
		"action grant audit missing": sql(`UPDATE authorization_grants SET document=jsonb_set(document,'{LastAuditEventID}','"audit-absent"') WHERE grant_id='source-grant'`),
		"source principal suspended": sql(`UPDATE technical_identities SET state='suspended', revision=2,
			document=jsonb_set(jsonb_set(document,'{State}','"suspended"'),'{Revision}','2') WHERE principal_id LIKE 'service-src-%'`),
		"credential binding revoked": sql(`UPDATE identity_credential_bindings SET state='revoked', revision=2,
			document=jsonb_set(jsonb_set(document,'{State}','"revoked"'),'{Revision}','2') WHERE binding_id='source-binding'`),
		"credential version":          sql(`UPDATE principal_credentials SET version=version+1 WHERE binding_id='source-binding'`),
		"autonomy policy revision":    sql(`UPDATE autonomy_heads SET revision=2 WHERE kind='policy'`),
		"local permission now needed": func(_ *testing.T, e *autoEnv) { e.repo.actionPermissions = requireOperate },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			e := newAutoEnv(t, fmt.Sprintf("revalidate-%d", seq.Add(1)))
			committed, err := e.svc.CreateAutonomousPlan(ctx, e.command)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.repo.ValidateForExecution(ctx, e.owner, committed); err != nil {
				t.Fatalf("unchanged facts must validate: %v", err)
			}
			change(t, e)
			if err := e.repo.ValidateForExecution(ctx, e.owner, committed); err == nil {
				t.Fatal("the committed Plan is still executable after the change")
			}
		})
	}
}
