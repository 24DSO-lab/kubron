// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

const (
	f1ClusterID = "f1-cluster"
	f1ObjectUID = "deployment-uid-d3" // the UID served by the shared fake Kubernetes API
)

// f1Options select the one fault a scenario injects before the Plan is created.
type f1Options struct {
	initiatorRole  auth.Role // Team role of the local initiator; Admin when empty
	noGrant        bool
	service        bool // ServicePrincipal (Organization-owned) instead of a TeamPrincipal
	noDelegation   bool
	snapshotUID    string // UID recorded in the Target Snapshot; defaults to the live object UID
	noPolicy       bool
	inactivePrinc  bool
	bindingRevoked bool
}

type f1Env struct {
	t          *testing.T
	ctx        context.Context
	pg         *pgstore.Store
	keys       *secretbox.Keyring
	root       *App
	initiator  *App
	reviewer   *App
	catalog    *actioncatalog.Catalog
	team       *auth.Team
	teamID     string
	initiatorU *auth.UserInfo
	actor      identity.ActorRef
	owner      plan.OwnerScope
	identities *identity.Service
	grants     *authorization.Service
	delegSvc   *authorization.Service
	grant      authorization.Grant
	delegation authorization.Delegation
	principal  identity.Identity
	binding    identity.CredentialBinding
	group      target.Group
	snapshot   target.TargetSnapshot
}

func f1Operation(t *testing.T, catalog *actioncatalog.Catalog, inputs string) plan.OperationPayload {
	t.Helper()
	op, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(context.Background(),
		plan.OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}, CanonicalInputs: []byte(inputs)}})
	if err != nil {
		t.Fatalf("normalize Scale Operation %s: %v", inputs, err)
	}
	return op
}

func f1Login(t *testing.T, root *App, source, user string, role auth.Role, teamID string) *App {
	t.Helper()
	// The global role is never Organization Admin: Team administration comes from the Team role,
	// and an Organization Admin is deliberately not a Team administrator for identity management.
	global := auth.RoleOperator
	if role == auth.RoleUser {
		global = auth.RoleUser
	}
	if _, err := root.auth.CreateUser(user, lifecyclePassword, global); err != nil {
		t.Fatalf("create user %s: %v", user, err)
	}
	var id string
	for _, u := range root.auth.UserBriefs() {
		if u.Username == user {
			id = u.ID
		}
	}
	if id == "" {
		t.Fatalf("user %s missing from directory", user)
	}
	if err := root.SetTeamMember(teamID, id, string(role)); err != nil {
		t.Fatalf("assign %s to team: %v", user, err)
	}
	view := NewSessionView(root, source)
	if _, err := view.Login(user, lifecyclePassword); err != nil {
		t.Fatalf("login %s: %v", user, err)
	}
	if err := view.auth.ChangePassword(context.Background(), lifecyclePassword, lifecyclePassword+"-changed"); err != nil {
		t.Fatalf("first-login password change for %s: %v", user, err)
	}
	t.Cleanup(func() { ReleaseView(view) })
	return view
}

func newF1Env(t *testing.T, o f1Options) *f1Env {
	t.Helper()
	ctx := context.Background()
	pg, _, keys := rrPostgresDB(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	root := NewApp(nil)
	SetStore(root, store.FromPostgres(pg))
	SetPlanCatalog(root, catalog)
	root.initAuthWith(root.store)
	root.initTarget()
	root.initAutonomy()
	root.initPlan()
	if root.authErr != nil || root.targetErr != nil || root.autonomyErr != nil {
		t.Fatalf("compose Web root: auth=%v target=%v autonomy=%v", root.authErr, root.targetErr, root.autonomyErr)
	}
	ensureWebPostgresTestAdmin(t, root, "f1-org-admin")
	team, err := root.CreateTeam("f1-team")
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	role := o.initiatorRole
	if role == "" {
		role = auth.RoleAdmin
	}
	e := &f1Env{t: t, ctx: ctx, pg: pg, keys: keys, root: root, catalog: catalog, team: team, teamID: team.ID}
	e.initiator = f1Login(t, root, "f1-initiator", "f1-initiator", role, team.ID)
	e.reviewer = f1Login(t, root, "f1-reviewer", "f1-reviewer", auth.RoleOperator, team.ID)
	user, err := e.initiator.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	e.initiatorU = user
	e.actor = identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	e.owner = plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID}
	targetActor := target.Actor{Kind: target.ActorUser, ID: user.ID}

	clusterTeam := team.ID
	if err := root.store.Clusters().Save(&k8s.ClusterMeta{
		ID: f1ClusterID, TeamID: clusterTeam, DisplayName: "f1", Mode: k8s.ModeKubeconfig, Environment: "test",
	}, webPlanIntegrationKubeconfig("https://127.0.0.1:6443", f1ClusterID)); err != nil {
		t.Fatalf("persist cluster: %v", err)
	}

	owners := store.NewTargetOwnership(e.initiator.store)
	teamOwner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: pg.OrgID(), TeamID: team.ID}
	group, err := e.initiator.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: teamOwner,
		Content: target.GroupContent{Name: "f1-target", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: f1ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create Target Group: %v", err)
	}
	e.group = group
	uid := o.snapshotUID
	if uid == "" {
		uid = f1ObjectUID
	}
	e.snapshot = target.TargetSnapshot{
		ID: "f1-snapshot", GroupID: group.ID, GroupRevision: group.Revision, Owner: teamOwner,
		RequestedBy: targetActor, ResolvedAt: time.Now().UTC(),
		Coverage: []target.ClusterCoverage{{ClusterID: f1ClusterID, Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: f1ClusterID, Owner: teamOwner}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: f1ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api", UID: uid,
		}, ResourceVersion: "41"}},
	}
	if err := e.snapshot.Validate(); err != nil {
		t.Fatalf("validate snapshot: %v", err)
	}
	if _, err := pg.TargetBackend().PublishSnapshot(ctx, e.snapshot); err != nil {
		t.Fatalf("publish snapshot: %v", err)
	}

	// Technical identity.
	rootUser, err := root.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	rootActor := identity.ActorRef{Kind: identity.ActorUser, ID: rootUser.ID}
	adminApp, adminActor := e.initiator, e.actor
	if o.service {
		adminApp, adminActor = root, rootActor
	}
	e.identities, err = identity.NewService(pg.IdentityBackend(), adminApp.criticalAudit,
		webIdentityAdminAuthorizer{app: adminApp}, webIdentityClusterOwner{owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	req := identity.CreateRequest{Actor: adminActor, Kind: identity.PrincipalTeam, OrgID: pg.OrgID(), TeamID: team.ID,
		DisplayName: "f1-principal", MutationID: "f1-principal-create"}
	if o.service {
		req = identity.CreateRequest{Actor: adminActor, Kind: identity.PrincipalService, OrgID: pg.OrgID(),
			DisplayName: "f1-principal", MutationID: "f1-principal-create"}
	}
	if e.principal, err = e.identities.Create(ctx, req); err != nil {
		t.Fatalf("create principal: %v", err)
	}
	if e.binding, err = e.identities.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: adminActor, Principal: e.principal.Ref, ClusterID: f1ClusterID, MutationID: "f1-binding-assign",
	}); err != nil {
		t.Fatalf("assign binding: %v", err)
	}
	now := time.Now().UTC()
	const credEvent = "evt-f1-credential"
	if err := adminApp.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: credEvent, MutationID: "f1-credential-seed", RequestDigest: plan.Digest([]byte("f1-credential-seed")),
		ActorKind: string(identity.ActorUser), ActorID: adminActor.ID, PrincipalKind: string(e.principal.Ref.Kind),
		PrincipalID: e.principal.Ref.ID, OrgID: pg.OrgID(), TeamID: team.ID, ClusterID: f1ClusterID,
		Action: "credential.provision", ResourceType: "principal-credential", ResourceID: e.binding.ID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("credential intent: %v", err)
	}
	if err := adminApp.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: credEvent, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatalf("credential outcome: %v", err)
	}
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta: credential.Meta{Key: credential.Key{ClusterID: f1ClusterID, Scope: credential.ScopePrincipal,
			Principal: e.principal.Ref, BindingID: e.binding.ID}, Kind: credential.KindOIDC, LastAuditEventID: credEvent},
		Secret: []byte("f1-opaque-principal-credential"),
	}, 0); err != nil {
		t.Fatalf("persist credential: %v", err)
	}
	if e.binding, err = e.identities.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: adminActor, Principal: e.principal.Ref, ClusterID: f1ClusterID,
		ExpectedRevision: e.binding.Revision, MutationID: "f1-binding-activate",
	}); err != nil {
		t.Fatalf("activate binding: %v", err)
	}

	// Technical authorization: exact Operation+Action Grant (and Team Delegation for ServicePrincipal).
	grantBackend := pg.AuthorizationBackend()
	scaleAction := []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}}
	scope := authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{f1ClusterID}}
	if !o.noGrant {
		grantsAdmin := e.initiator
		grantActor := e.actor
		if o.service {
			grantsAdmin, grantActor = root, rootActor
		}
		e.grants, err = authorization.NewService(grantBackend, grantBackend, grantsAdmin.criticalAudit,
			webPlanTestGrantAdminAuthorizer{access: grantsAdmin.auth},
			webAuthorizationOwners{app: grantsAdmin, owners: owners}, webIdentityStateReader{identities: e.identities})
		if err != nil {
			t.Fatal(err)
		}
		if e.grant, err = e.grants.CreateGrant(ctx, authorization.CreateGrantRequest{
			Actor: grantActor, Principal: e.principal.Ref, Actions: scaleAction, Targets: scope,
			ExpiresAt: now.Add(time.Hour), MutationID: "f1-grant-create",
		}); err != nil {
			t.Fatalf("create Grant: %v", err)
		}
	}
	if o.service && !o.noDelegation {
		teamGrants, err := authorization.NewService(grantBackend, grantBackend, e.initiator.criticalAudit,
			webPlanTestGrantAdminAuthorizer{access: e.initiator.auth},
			webAuthorizationOwners{app: e.initiator, owners: owners}, webIdentityStateReader{identities: e.identities})
		if err != nil {
			t.Fatal(err)
		}
		e.delegSvc = teamGrants
		if e.delegation, err = teamGrants.CreateDelegation(ctx, authorization.CreateDelegationRequest{
			Actor: e.actor, OrgID: pg.OrgID(), OwnerTeamID: team.ID, ServicePrincipal: e.principal.Ref,
			Actions: scaleAction, Targets: scope, ExpiresAt: now.Add(time.Hour), MutationID: "f1-delegation-create",
		}); err != nil {
			t.Fatalf("create Delegation: %v", err)
		}
	}

	// Assisted Autonomy Policy + Profile + Binding scoped to the exact Scale Action and object.
	if !o.noPolicy {
		ao := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID}
		aa := autonomy.Actor{Kind: autonomy.ActorUser, ID: user.ID}
		sc := autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: pg.OrgID(), TeamID: team.ID,
			ClusterID: f1ClusterID, Namespace: "production", ObjectUID: uid,
			ActionID: "kubernetes.deployment.scale", ActionVersion: 1, TargetGroupID: group.ID}
		assisted := autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100,
			RequireVerification: true, RequireRecovery: true, RequireAudit: true}
		if _, err := e.initiator.autonomy.CreatePolicy(ctx, aa, ao, autonomy.PolicyInput{Scope: sc, Constraints: assisted}); err != nil {
			t.Fatalf("create Assisted policy: %v", err)
		}
		profile, err := e.initiator.autonomy.CreateProfile(ctx, aa, ao, autonomy.ProfileInput{Constraints: assisted})
		if err != nil {
			t.Fatalf("create Assisted profile: %v", err)
		}
		if _, err := e.initiator.autonomy.CreateBinding(ctx, aa, ao, autonomy.BindingInput{ProfileID: profile.ID, Scope: sc}); err != nil {
			t.Fatalf("bind Assisted profile: %v", err)
		}
	}
	if o.inactivePrinc {
		e.suspendPrincipal()
	}
	if o.bindingRevoked {
		e.revokeBinding()
	}
	return e
}

func (e *f1Env) suspendPrincipal() {
	e.t.Helper()
	cur, err := e.identities.Resolve(e.ctx, e.principal.Ref)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.identities.Suspend(e.ctx, identity.TransitionRequest{
		Actor: e.adminActor(), Ref: e.principal.Ref, ExpectedRevision: cur.Revision, MutationID: "f1-principal-suspend",
	}); err != nil {
		e.t.Fatalf("suspend principal: %v", err)
	}
}

func (e *f1Env) renamePrincipal() {
	e.t.Helper()
	cur, err := e.identities.Resolve(e.ctx, e.principal.Ref)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.identities.UpdateDisplayName(e.ctx, e.adminActor(), e.principal.Ref, cur.Revision, "f1-renamed", "f1-principal-rename"); err != nil {
		e.t.Fatalf("rename principal: %v", err)
	}
}

func (e *f1Env) revokeBinding() {
	e.t.Helper()
	cur, err := e.identities.ResolveBinding(e.ctx, e.principal.Ref, f1ClusterID)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.identities.RevokeBinding(e.ctx, identity.BindingTransitionRequest{
		Actor: e.adminActor(), Principal: e.principal.Ref, ClusterID: f1ClusterID,
		ExpectedRevision: cur.Revision, MutationID: "f1-binding-revoke",
	}); err != nil {
		e.t.Fatalf("revoke binding: %v", err)
	}
}

// adminActor is the actor that manages the technical identity: the Organization admin for a
// ServicePrincipal, the Team admin initiator for a TeamPrincipal.
func (e *f1Env) adminActor() identity.ActorRef {
	if e.principal.Ref.Kind == identity.PrincipalService {
		u, err := e.root.auth.Current()
		if err != nil {
			e.t.Fatal(err)
		}
		return identity.ActorRef{Kind: identity.ActorUser, ID: u.ID}
	}
	return e.actor
}

func (e *f1Env) revokeGrant() {
	e.t.Helper()
	if _, err := e.grants.RevokeGrant(e.ctx, authorization.RevokeGrantRequest{
		Actor: e.adminActor(), ID: e.grant.ID, ExpectedRevision: e.grant.Revision, MutationID: "f1-grant-revoke",
	}); err != nil {
		e.t.Fatalf("revoke Grant: %v", err)
	}
}

func (e *f1Env) revokeDelegation() {
	e.t.Helper()
	if _, err := e.delegSvc.RevokeDelegation(e.ctx, authorization.DelegationTransitionRequest{
		Actor: e.actor, ID: e.delegation.ID, ExpectedRevision: e.delegation.Revision, MutationID: "f1-delegation-revoke",
	}); err != nil {
		e.t.Fatalf("revoke Delegation: %v", err)
	}
}

// createPlan creates a Draft and commits it through the production Web session services.
func (e *f1Env) createPlan(inputs string) (plan.Plan, error) {
	e.t.Helper()
	draft, err := e.initiator.CreatePlanDraft(plan.Payload{
		Operation: f1Operation(e.t, e.catalog, inputs), Target: plan.TargetBinding{SnapshotRef: e.snapshot.ID},
		// The shared Plan Service requires a technical selector for Scale (as on Desktop); the
		// Web resolver only uses it to narrow its trusted candidates.
		Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: e.selector()}},
	})
	if err != nil {
		return plan.Plan{}, fmt.Errorf("create draft: %w", err)
	}
	return e.initiator.CommitPlanDraft(draft.ID, draft.Revision, "f1-plan-commit")
}

func (e *f1Env) approve(p plan.Plan, key string) plan.ApprovalEvent {
	e.t.Helper()
	return e.approveUntil(p, key, time.Time{})
}

func (e *f1Env) approveUntil(p plan.Plan, key string, expires time.Time) plan.ApprovalEvent {
	e.t.Helper()
	ev, err := e.reviewer.AppendPlanApproval(PlanApprovalInput{
		PlanID: p.ID, Decision: plan.DecisionApprove, Scope: []string{}, ExpiresAt: expires, IdempotencyKey: key,
	})
	if err != nil {
		e.t.Fatalf("append distinct Plan approval: %v", err)
	}
	return ev
}

func (e *f1Env) revokeApproval(p plan.Plan, approved plan.ApprovalEvent) {
	e.t.Helper()
	if _, err := e.reviewer.AppendPlanApproval(PlanApprovalInput{
		PlanID: p.ID, Decision: plan.DecisionRevoke, Scope: []string{}, RevokesEventID: approved.ID,
		IdempotencyKey: "f1-approval-revoke",
	}); err != nil {
		e.t.Fatalf("revoke Plan approval: %v", err)
	}
}

func (e *f1Env) createRun(p plan.Plan, key string) (string, error) {
	e.t.Helper()
	receipt, err := e.initiator.CreateRun(e.ctx, p.ID, run.Digest(p.Digest), run.IdempotencyKey(key), "f1")
	if err != nil {
		return "", err
	}
	return string(receipt.Run().ID()), nil
}

// ---- observable infrastructure doubles ----

type f1ClientRecorder struct {
	inner      scale.PlanBoundK8sClientGetter
	mu         sync.Mutex
	identities []scale.PlanBoundIdentity
}

func (r *f1ClientRecorder) ClientForPlanIdentity(ctx context.Context, id scale.PlanBoundIdentity) (scale.K8sClientInterface, error) {
	r.mu.Lock()
	r.identities = append(r.identities, id)
	r.mu.Unlock()
	return r.inner.ClientForPlanIdentity(ctx, id)
}

func (r *f1ClientRecorder) snapshot() []scale.PlanBoundIdentity {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]scale.PlanBoundIdentity(nil), r.identities...)
}

type f1CountingAdapter struct {
	*scale.ScaleAdapter
	auditConfirmed  func() bool
	clients         *f1ClientRecorder
	preflights      atomic.Int32
	dispatches      atomic.Int32
	orderViolations atomic.Int32
}

func (a *f1CountingAdapter) PreflightDeploymentScale(ctx context.Context, call engine.ActionCall) (engine.DeploymentScalePreflight, error) {
	a.preflights.Add(1)
	return a.ScaleAdapter.PreflightDeploymentScale(ctx, call)
}

func (a *f1CountingAdapter) Dispatch(ctx context.Context, call engine.ActionCall) (engine.InvocationResult, error) {
	if a.preflights.Load() == 0 || a.auditConfirmed == nil || !a.auditConfirmed() {
		a.orderViolations.Add(1)
	}
	a.dispatches.Add(1)
	return a.ScaleAdapter.Dispatch(ctx, call)
}

type f1Runtime struct {
	runtime  *RunRuntime
	state    *d3KubeAPI
	adapter  *f1CountingAdapter
	reviewer *d3RecordingReviewer
	audit    *d3RecordingAudit
	broker   *d3Broker
	manager  *d3PlanManager
}

// startRuntime composes the real Web Plan-bound runtime (production constructors); only the
// Kubernetes API server, the connection manager and the typed-Adapter registry are test seams.
func (e *f1Env) startRuntime(brokerFault func(*d3Broker), configure func(*d3KubeAPI)) *f1Runtime {
	e.t.Helper()
	execIdentities, err := NewWebExecutionIdentityService(e.pg)
	if err != nil {
		e.t.Fatal(err)
	}
	baseBroker, err := BuildBroker(BrokerOptions{
		Keyring: e.keys, Store: e.pg.Credentials(), Challenges: e.pg.Challenges(),
		Identities: execIdentities, Audit: e.pg.CriticalRecorder(),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { baseBroker.Close() })
	broker := &d3Broker{Service: baseBroker}
	if brokerFault != nil {
		brokerFault(broker)
	}
	rt := &f1Runtime{broker: broker}
	rt.audit = &d3RecordingAudit{CriticalRecorder: e.pg.CriticalRecorder()}
	server, client, _, state := newD3KubeAPI(e.t, rt.audit.actionConfirmed.Load)
	e.t.Cleanup(server.Close)
	rt.state = state
	if configure != nil {
		configure(state)
	}
	rt.manager = &d3PlanManager{conn: &k8s.ClusterConnection{Name: f1ClusterID, Client: client}}
	rt.reviewer = &d3RecordingReviewer{auditConfirmed: rt.audit.actionConfirmed.Load}
	// The Adapter gets its own client provider built exactly like the runtime's (same manager,
	// broker and trusted resolver), and every identity it asks for is recorded for comparison with
	// the Reviewer's. The Reviewer and Adapter therefore resolve through the same production path.
	trusted := planidentity.NewTrustedResolver(execIdentities, broker)
	recorder := &f1ClientRecorder{inner: planidentity.NewClientProvider(rt.manager, broker, trusted)}
	rt.adapter = &f1CountingAdapter{auditConfirmed: rt.audit.actionConfirmed.Load, clients: recorder,
		ScaleAdapter: scale.NewScaleAdapter(recorder, webWorkerSnapshots{pg: e.pg})}
	registry, err := production.NewRegistry(production.Entry{
		Action:  plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion},
		Adapter: rt.adapter,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	runtime, err := newWebPlanBoundRunRuntimeWithDependencies(e.pg, e.catalog, broker, execIdentities, registry,
		rt.manager, rt.audit, func(inner engineReviewer) engineReviewer {
			rt.reviewer.inner = &f1ErrLogReviewer{inner: inner, t: e.t}
			return rt.reviewer
		}, RunRuntimeTuning{PollInterval: 20 * time.Millisecond})
	if err != nil {
		e.t.Fatalf("compose Web Plan-bound runtime: %v", err)
	}
	rt.runtime = runtime
	rt.audit.CriticalRecorder = e.pg.CriticalRecorder()
	if err := runtime.Start(e.ctx); err != nil {
		e.t.Fatalf("start Web runtime: %v", err)
	}
	e.t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	return rt
}

func (e *f1Env) runState(runID string) run.RunState {
	runs, err := e.pg.RunRepository()
	if err != nil {
		e.t.Fatal(err)
	}
	return rrRunState(e.t, runs, e.owner, runID)
}

func f1Terminal(s run.RunState) bool {
	return s == run.RunSucceeded || s == run.RunBlocked || s == run.RunFailed || s == run.RunUnknown
}

func (e *f1Env) waitTerminal(runID string) run.RunState {
	e.t.Helper()
	var last run.RunState
	rrEventually(e.t, "the Web Run to reach a terminal or blocked state", func() bool {
		last = e.runState(runID)
		return f1Terminal(last)
	})
	return last
}

// ---- positive scenario ----

func TestWebF1PlanBoundAssistedScaleRunsThroughSharedEngine(t *testing.T) {
	e := newF1Env(t, f1Options{})
	committed, err := e.createPlan(`{"expectedReplicas":2,"replicas":3}`)
	if err != nil {
		t.Fatalf("create+commit Scale Plan through Web services: %v", err)
	}
	if len(committed.Payload.Operation.Actions) != 1 || len(committed.Payload.Identities) != 1 {
		t.Fatalf("Plan shape: %+v", committed.Payload)
	}
	ident := committed.Payload.Identities[0]
	if ident.PrincipalRevision == 0 || ident.CredentialBindingRevision == 0 || ident.CredentialVersion == 0 {
		t.Fatalf("Plan did not pin the full identity tuple: %+v", ident)
	}
	if committed.Payload.Provenance.Initiator.ID != e.initiatorU.ID || ident.PrincipalRef == e.initiatorU.ID {
		t.Fatal("local initiator must stay distinct from the technical Execution Identity")
	}
	if !committed.Payload.Policy.MutatingAllowed || committed.Payload.Policy.Decision != string(autonomy.Assisted) {
		t.Fatalf("Plan policy is not Restricted Assisted: %+v", committed.Payload.Policy)
	}
	e.approve(committed, "f1-approval")
	runID, err := e.createRun(committed, "f1-run")
	if err != nil {
		t.Fatalf("create Run with trusted Assisted provenance: %v", err)
	}
	rt := e.startRuntime(nil, nil)
	if got := e.waitTerminal(runID); got != run.RunSucceeded {
		t.Fatalf("Run ended %s; adapter preflights=%d dispatches=%d updates=%d reviews=%d",
			got, rt.adapter.preflights.Load(), rt.adapter.dispatches.Load(), rt.state.updates.Load(), len(rt.reviewer.snapshot()))
	}
	_ = rt.runtime.Stop(context.Background())

	if rt.adapter.preflights.Load() != 1 || rt.adapter.dispatches.Load() != 1 || rt.state.updates.Load() != 1 {
		t.Fatalf("preflights=%d dispatches=%d updates=%d, want exactly 1 each",
			rt.adapter.preflights.Load(), rt.adapter.dispatches.Load(), rt.state.updates.Load())
	}
	if rt.adapter.orderViolations.Load() != 0 || rt.state.unconfirmedDispatch.Load() != 0 {
		t.Fatal("Adapter dispatched before the Critical Audit intent was confirmed")
	}
	if got := rt.state.replicas.Load(); got != 3 {
		t.Fatalf("independent verification target replicas=%d, want 3", got)
	}
	reviews := rt.reviewer.snapshot()
	if len(reviews) < 2 {
		t.Fatalf("expected SecurityGate revalidation to review RBAC at least twice, got %d", len(reviews))
	}
	for _, r := range reviews {
		if !r.AllAllowed || len(r.Checks) != 5 {
			t.Fatalf("Reviewer did not check all five Kubernetes permissions: %+v", r)
		}
		if r.ClusterID != f1ClusterID || r.PrincipalRef != ident.PrincipalRef || r.PrincipalRevision != ident.PrincipalRevision ||
			r.CredentialBindingRef != e.binding.ID || r.CredentialBindingRevision != ident.CredentialBindingRevision ||
			r.CredentialVersion != ident.CredentialVersion {
			t.Fatalf("Reviewer used an identity outside the committed Plan: %+v", r)
		}
	}
	clientIDs := rt.adapter.clients.snapshot()
	if len(clientIDs) == 0 {
		t.Fatal("Adapter never requested a Plan-bound client")
	}
	for _, c := range clientIDs {
		if c.ClusterID != reviews[0].ClusterID || c.PrincipalRef != reviews[0].PrincipalRef ||
			c.PrincipalRevision != reviews[0].PrincipalRevision || c.CredentialBindingRef != reviews[0].CredentialBindingRef ||
			c.CredentialBindingRevision != reviews[0].CredentialBindingRevision || c.CredentialVersion != reviews[0].CredentialVersion {
			t.Fatalf("Adapter client identity differs from the Reviewer identity: %+v vs %+v", c, reviews[0])
		}
	}
	for _, p := range rt.manager.snapshot() {
		if p.ClusterID != f1ClusterID || p.Subject.Scope != credential.ScopePrincipal ||
			p.Subject.Principal != e.principal.Ref || p.Subject.BindingID != e.binding.ID ||
			!strings.HasSuffix(p.Key, "\x00v\x001") {
			t.Fatalf("Kubernetes connection was not bound to the Plan identity/credential version: %+v", p)
		}
	}
}

// selector is the untrusted technical-principal selector a client sends for a Scale Plan.
func (e *f1Env) selector() string {
	return base64.RawURLEncoding.EncodeToString([]byte(string(e.principal.Ref.Kind) + "\x00" + e.principal.Ref.ID))
}

// f1ErrLogReviewer surfaces Reviewer errors (the recording Reviewer only keeps successful reviews).
type f1ErrLogReviewer struct {
	inner engineReviewer
	t     *testing.T
}

func (r *f1ErrLogReviewer) ReviewPlanBoundKubernetesRBAC(ctx context.Context, req engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error) {
	review, err := r.inner.ReviewPlanBoundKubernetesRBAC(ctx, req)
	if err != nil {
		r.t.Logf("Plan-bound RBAC Reviewer refused: %v", err)
	}
	return review, err
}

// ---- negative scenarios ----

const f1ValidInputs = `{"expectedReplicas":2,"replicas":3}`

type f1RuntimeCase struct {
	name      string
	opts      f1Options
	approvals func(*f1Env, plan.Plan) plan.ApprovalEvent // nil: a normal distinct approval
	mutate    func(*f1Env, plan.Plan, plan.ApprovalEvent)
	broker    func(*d3Broker)
	configure func(*d3KubeAPI)
	audit     func(*d3RecordingAudit)
}

func (c f1RuntimeCase) runBlocked(t *testing.T) {
	e := newF1Env(t, c.opts)
	committed, err := e.createPlan(f1ValidInputs)
	if err != nil {
		t.Fatalf("scenario %q must reach a committed Plan before the fault: %v", c.name, err)
	}
	var approved plan.ApprovalEvent
	if c.approvals != nil {
		approved = c.approvals(e, committed)
	} else {
		approved = e.approve(committed, "f1-approval")
	}
	runID, err := e.createRun(committed, "f1-run")
	if err != nil {
		// Refusing Run creation is an equally safe outcome: nothing can dispatch.
		return
	}
	if c.mutate != nil {
		c.mutate(e, committed, approved)
	}
	rt := e.startRuntime(c.broker, c.configure)
	if c.audit != nil {
		c.audit(rt.audit)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if s := e.runState(runID); s == run.RunBlocked || s == run.RunFailed || s == run.RunUnknown || s == run.RunSucceeded {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := e.runState(runID); st != run.RunBlocked && st != run.RunFailed && st != run.RunUnknown {
		t.Fatalf("scenario %q: Run state=%s, updates=%d, dispatches=%d", c.name, st, rt.state.updates.Load(), rt.adapter.dispatches.Load())
	}
	_ = rt.runtime.Stop(context.Background())
	if got := rt.adapter.dispatches.Load(); got != 0 {
		t.Fatalf("scenario %q reached typed Adapter Dispatch %d time(s)", c.name, got)
	}
	if got := rt.state.updates.Load(); got != 0 {
		t.Fatalf("scenario %q mutated Kubernetes %d time(s)", c.name, got)
	}
	if rt.state.unconfirmedDispatch.Load() != 0 {
		t.Fatalf("scenario %q dispatched before Audit confirmation", c.name)
	}
}

func TestWebF1RuntimeBoundariesNeverMutateKubernetes(t *testing.T) {
	cases := []f1RuntimeCase{
		{name: "principal inactive", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.suspendPrincipal() }},
		{name: "principal revision changed", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.renamePrincipal() }},
		{name: "credential binding revoked", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.revokeBinding() }},
		{name: "credential version mismatch", broker: func(b *d3Broker) { b.versionErr = credential.ErrVersionConflict }},
		{name: "grant revoked", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.revokeGrant() }},
		{name: "local initiator loses operate", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) {
			if err := e.root.SetTeamMember(e.teamID, e.initiatorU.ID, string(auth.RoleUser)); err != nil {
				e.t.Fatal(err)
			}
		}},
		{name: "target group revision changed", mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) {
			content := e.group.GroupContent
			content.Name = "f1-target-changed"
			if _, err := e.initiator.target.UpdateGroup(e.ctx, target.Actor{Kind: target.ActorUser, ID: e.initiatorU.ID},
				e.group.ID, e.group.Revision, content); err != nil {
				e.t.Fatal(err)
			}
		}},
		{name: "approval revoked", mutate: func(e *f1Env, p plan.Plan, a plan.ApprovalEvent) { e.revokeApproval(p, a) }},
		{name: "approval expired", approvals: func(e *f1Env, p plan.Plan) plan.ApprovalEvent {
			return e.approveUntil(p, "f1-approval-short", time.Now().Add(1500*time.Millisecond))
		}, mutate: func(*f1Env, plan.Plan, plan.ApprovalEvent) { time.Sleep(2 * time.Second) }},
		{name: "RBAC denied", configure: func(s *d3KubeAPI) { s.rbacAllowed.Store(false) }},
		{name: "RBAC timeout or unavailable", configure: func(s *d3KubeAPI) { s.rbacError.Store(true) }},
		{name: "RBAC incomplete", configure: func(s *d3KubeAPI) { s.rbacIncomplete.Store(true) }},
		{name: "critical audit intent not confirmed", audit: func(a *d3RecordingAudit) { a.failIntent.Store(true) }},
		{name: "ActionPreflight failed: live replicas differ", configure: func(s *d3KubeAPI) { s.replicas.Store(5) }},
		{name: "target UID mismatch", opts: f1Options{snapshotUID: "some-other-uid"}},
		{name: "no applicable Assisted policy", opts: f1Options{noPolicy: true}},
		{name: "ServicePrincipal Team Delegation revoked", opts: f1Options{service: true},
			mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.revokeDelegation() }},
		{name: "ServicePrincipal Grant revoked", opts: f1Options{service: true},
			mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.revokeGrant() }},
		{name: "ServicePrincipal inactive", opts: f1Options{service: true},
			mutate: func(e *f1Env, _ plan.Plan, _ plan.ApprovalEvent) { e.suspendPrincipal() }},
	}
	for _, c := range cases {
		t.Run(c.name, c.runBlocked)
	}
}

// A dispatch whose result cannot be verified must neither be retried nor reported as success.
func TestWebF1UnverifiedResultIsNotRetriedNorSuccessful(t *testing.T) {
	e := newF1Env(t, f1Options{})
	committed, err := e.createPlan(f1ValidInputs)
	if err != nil {
		t.Fatal(err)
	}
	e.approve(committed, "f1-approval")
	runID, err := e.createRun(committed, "f1-run")
	if err != nil {
		t.Fatal(err)
	}
	rt := e.startRuntime(nil, func(s *d3KubeAPI) { s.ignoreUpdate.Store(true) })
	rrEventually(t, "the Run to stop after an unverified result", func() bool {
		s := e.runState(runID)
		return s == run.RunFailed || s == run.RunUnknown || s == run.RunBlocked
	})
	time.Sleep(500 * time.Millisecond) // a retry would show up as a second update
	_ = rt.runtime.Stop(context.Background())
	if got := rt.state.updates.Load(); got != 1 {
		t.Fatalf("UpdateScale calls = %d, want exactly one (no automatic retry)", got)
	}
	if e.runState(runID) == run.RunSucceeded {
		t.Fatal("Run succeeded although independent verification did not confirm the result")
	}
}

type f1PlanRejectCase struct {
	name   string
	opts   f1Options
	inputs string
	// mutate may change the environment after setup but before the Plan is created.
	mutate func(*f1Env)
	// payload overrides parts of the Draft payload.
	payload func(*f1Env, *plan.Payload)
}

func TestWebF1InvalidPlansAreRejectedBeforeAnyRun(t *testing.T) {
	cases := []f1PlanRejectCase{
		{name: "local initiator lacks operate", mutate: func(e *f1Env) {
			if err := e.root.SetTeamMember(e.teamID, e.initiatorU.ID, string(auth.RoleUser)); err != nil {
				e.t.Fatal(err)
			}
		}},
		{name: "no technical Grant", opts: f1Options{noGrant: true}},
		{name: "ServicePrincipal without Team Delegation", opts: f1Options{service: true, noDelegation: true}},
		{name: "principal inactive", opts: f1Options{inactivePrinc: true}},
		{name: "credential binding revoked", opts: f1Options{bindingRevoked: true}},
		{name: "Plan author belongs to another Team", mutate: func(e *f1Env) { e.switchToForeignTeamAdmin("f1-foreign-admin") }},
		{name: "cross-field delta exceeds limit", inputs: `{"expectedReplicas":1,"replicas":9}`},
		{name: "inputs carry a client target name", inputs: `{"expectedReplicas":2,"replicas":3,"name":"other"}`},
		{name: "inputs missing replicas", inputs: `{"expectedReplicas":2}`},
		{name: "principal selector names another principal", payload: func(_ *f1Env, p *plan.Payload) {
			p.Identities = []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical,
				PrincipalRef: base64.RawURLEncoding.EncodeToString([]byte("team\x00another-principal"))}}
		}},
		{name: "local user selector instead of technical", payload: func(e *f1Env, p *plan.Payload) {
			p.Identities = []plan.IdentityBinding{{Kind: plan.IdentityBindingLocalUser, LocalUserID: e.initiatorU.ID}}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newF1Env(t, c.opts)
			inputs := c.inputs
			if inputs == "" {
				inputs = f1ValidInputs
			}
			payload := plan.Payload{Target: plan.TargetBinding{SnapshotRef: e.snapshot.ID},
				Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: e.selector()}}}
			if strings.Contains(c.name, "inputs") || strings.Contains(c.name, "delta") {
				// Inputs that the strict Catalog contract rejects never reach a Plan; bypass the
				// adapter's own normalization failure by building the payload by hand.
				payload.Operation = plan.OperationPayload{
					Operation: plan.OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
					Actions: []plan.ActionInput{{Action: plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
						CanonicalInputs: []byte(inputs)}},
				}
			} else {
				payload.Operation = f1Operation(e.t, e.catalog, inputs)
			}
			if c.payload != nil {
				c.payload(e, &payload)
			}
			if c.mutate != nil {
				c.mutate(e)
			}
			draft, err := e.initiator.CreatePlanDraft(payload)
			if err == nil {
				if _, err = e.initiator.CommitPlanDraft(draft.ID, draft.Revision, "f1-reject-commit"); err == nil {
					t.Fatal("an invalid Scale Plan was committed")
				}
			}
			if !errors.Is(err, plan.ErrForbidden) && !errors.Is(err, plan.ErrInvalid) &&
				!errors.Is(err, plan.ErrUnavailable) && !errors.Is(err, plan.ErrConflict) {
				t.Fatalf("unexpected rejection class: %v", err)
			}
		})
	}
}

// switchToForeignTeamAdmin replaces the initiator session by an administrator of another Team.
// Cluster ownership is immutable in the database, so the realistic mismatch is a Plan author who
// does not belong to the cluster's Team.
func (e *f1Env) switchToForeignTeamAdmin(name string) {
	e.t.Helper()
	other, err := e.root.CreateTeam(name)
	if err != nil {
		e.t.Fatal(err)
	}
	e.initiator = f1Login(e.t, e.root, name, name, auth.RoleAdmin, other.ID)
}

// The client-supplied Snapshot digest is never trusted: the service replaces it with the digest of
// the trusted Snapshot, so a forged value cannot reach the committed Plan.
func TestWebF1ClientSnapshotDigestIsReplacedByTrustedDigest(t *testing.T) {
	e := newF1Env(t, f1Options{})
	forged := plan.Digest([]byte("forged-snapshot"))
	draft, err := e.initiator.CreatePlanDraft(plan.Payload{
		Operation:  f1Operation(t, e.catalog, f1ValidInputs),
		Target:     plan.TargetBinding{SnapshotRef: e.snapshot.ID, SnapshotDigest: forged},
		Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: e.selector()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if draft.Payload.Target.SnapshotDigest == forged || draft.Payload.Target.SnapshotDigest == "" {
		t.Fatalf("committed Target digest %q was taken from the client", draft.Payload.Target.SnapshotDigest)
	}
}

// A ServicePrincipal on a Team-owned cluster runs through the same path, with the Team Delegation.
func TestWebF1ServicePrincipalWithTeamDelegationRuns(t *testing.T) {
	e := newF1Env(t, f1Options{service: true})
	committed, err := e.createPlan(f1ValidInputs)
	if err != nil {
		t.Fatalf("create Scale Plan for ServicePrincipal: %v", err)
	}
	e.approve(committed, "f1-approval")
	runID, err := e.createRun(committed, "f1-run")
	if err != nil {
		t.Fatal(err)
	}
	rt := e.startRuntime(nil, nil)
	if got := e.waitTerminal(runID); got != run.RunSucceeded {
		t.Fatalf("Run ended %s", got)
	}
	_ = rt.runtime.Stop(context.Background())
	if rt.state.updates.Load() != 1 || rt.adapter.dispatches.Load() != 1 {
		t.Fatalf("updates=%d dispatches=%d, want 1/1", rt.state.updates.Load(), rt.adapter.dispatches.Load())
	}
	for _, r := range rt.reviewer.snapshot() {
		if r.PrincipalRef != committed.Payload.Identities[0].PrincipalRef {
			t.Fatalf("Reviewer principal %q differs from the Plan principal", r.PrincipalRef)
		}
	}
}
