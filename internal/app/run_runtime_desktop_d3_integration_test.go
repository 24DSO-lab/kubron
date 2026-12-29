// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const (
	d3ClusterID            = "d3-cluster"
	d3SnapshotID           = "d3-snapshot"
	d3CredentialEvent      = "evt-d3-credential"
	d3AdminPassword        = "phase5-d3-admin-password"
	d3ReviewerTempPassword = "phase5-d3-reviewer-temp"
	d3ReviewerPassword     = "phase5-d3-reviewer-password"
)

type d3Broker struct {
	*credential.Service
	versionErr error
}

func (b *d3Broker) Describe([]byte, string) (credential.Descriptor, error) {
	return credential.Descriptor{Kind: credential.KindOIDC}, nil
}

func (b *d3Broker) TokenAtVersion(_ context.Context, _ credential.Subject, _ credential.Descriptor, version uint64) (credential.Token, error) {
	if b.versionErr != nil {
		return credential.Token{}, b.versionErr
	}
	if version != 1 {
		return credential.Token{}, credential.ErrVersionConflict
	}
	return credential.Token{Value: "test-plan-bound-token"}, nil
}

type d3GrantAdmin struct{}

func (d3GrantAdmin) AuthorizeGrantAdmin(context.Context, identity.ActorRef, identity.PrincipalRef, authorization.AdminAction) error {
	return nil
}
func (d3GrantAdmin) AuthorizeDelegationAdmin(context.Context, identity.ActorRef, string, authorization.AdminAction) error {
	return nil
}

type d3RecordingClientProvider struct {
	inner      *planidentity.ClientProvider
	mu         sync.Mutex
	identities []scale.PlanBoundIdentity
}

func (p *d3RecordingClientProvider) ClientForPlanIdentity(ctx context.Context, id scale.PlanBoundIdentity) (scale.K8sClientInterface, error) {
	p.mu.Lock()
	p.identities = append(p.identities, id)
	p.mu.Unlock()
	return p.inner.ClientForPlanIdentity(ctx, id)
}

func (p *d3RecordingClientProvider) snapshot() []scale.PlanBoundIdentity {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]scale.PlanBoundIdentity(nil), p.identities...)
}

type d3CountingScaleAdapter struct {
	*scale.ScaleAdapter
	auditConfirmed  func() bool
	clients         *d3RecordingClientProvider
	preflights      atomic.Int32
	dispatches      atomic.Int32
	failDispatch    atomic.Bool
	orderViolations atomic.Int32
}

func (a *d3CountingScaleAdapter) PreflightDeploymentScale(ctx context.Context, call engine.ActionCall) (engine.DeploymentScalePreflight, error) {
	a.preflights.Add(1)
	return a.ScaleAdapter.PreflightDeploymentScale(ctx, call)
}

func (a *d3CountingScaleAdapter) Dispatch(ctx context.Context, call engine.ActionCall) (engine.InvocationResult, error) {
	if a.preflights.Load() == 0 || a.auditConfirmed == nil || !a.auditConfirmed() {
		a.orderViolations.Add(1)
	}
	a.dispatches.Add(1)
	if a.failDispatch.Load() {
		return engine.InvocationResult{}, errors.New("test: adapter transport failed before Kubernetes mutation")
	}
	return a.ScaleAdapter.Dispatch(ctx, call)
}

type d3PlanManager struct {
	mu    sync.Mutex
	conn  *k8s.ClusterConnection
	plans []k8s.ConnPlan
}

func (m *d3PlanManager) ConnectionForPlan(p k8s.ConnPlan) (*k8s.ClusterConnection, error) {
	m.mu.Lock()
	m.plans = append(m.plans, p)
	m.mu.Unlock()
	return m.conn, nil
}

func (m *d3PlanManager) snapshot() []k8s.ConnPlan {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]k8s.ConnPlan(nil), m.plans...)
}

type d3RecordingReviewer struct {
	inner            engineReviewer
	auditConfirmed   func() bool
	mu               sync.Mutex
	reviews          []engine.PlanBoundKubernetesRBACReview
	reviewAfterAudit []bool
}

func (r *d3RecordingReviewer) ReviewPlanBoundKubernetesRBAC(ctx context.Context, req engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error) {
	review, err := r.inner.ReviewPlanBoundKubernetesRBAC(ctx, req)
	if err == nil {
		afterAudit := r.auditConfirmed != nil && r.auditConfirmed()
		r.mu.Lock()
		r.reviews = append(r.reviews, review)
		r.reviewAfterAudit = append(r.reviewAfterAudit, afterAudit)
		r.mu.Unlock()
	}
	return review, err
}

func (r *d3RecordingReviewer) snapshot() []engine.PlanBoundKubernetesRBACReview {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]engine.PlanBoundKubernetesRBACReview(nil), r.reviews...)
}

type d3RecordingAudit struct {
	audit.CriticalRecorder
	actionConfirmed atomic.Bool
	failIntent      atomic.Bool
}

func (r *d3RecordingAudit) AppendIntent(ctx context.Context, in audit.CriticalIntent) error {
	if r.failIntent.Load() {
		return errors.New("test: critical intent was not confirmed")
	}
	if err := r.CriticalRecorder.AppendIntent(ctx, in); err != nil {
		return err
	}
	reader, ok := r.CriticalRecorder.(audit.CriticalIntentReader)
	if !ok {
		return audit.ErrOutcomeUnknown
	}
	stored, err := reader.GetIntent(ctx, in.OrgID, in.EventID)
	if err != nil || stored.EventID != in.EventID {
		return audit.ErrOutcomeUnknown
	}
	if in.Action == engine.KubernetesDeploymentScaleActionID && in.ResourceType == "plan-step" {
		r.actionConfirmed.Store(true)
	}
	return nil
}

type d3KubeAPI struct {
	replicas            atomic.Int32
	resourceVersion     atomic.Int64
	updates             atomic.Int32
	rbacAllowed         atomic.Bool
	rbacChecks          atomic.Int32
	rbacError           atomic.Bool
	rbacIncomplete      atomic.Bool
	ignoreUpdate        atomic.Bool
	dropUpdateResponse  atomic.Bool
	failReadback        atomic.Bool
	targetUID           atomic.Value
	auditConfirmed      func() bool
	unconfirmedDispatch atomic.Int32
}

func newD3KubeAPI(t *testing.T, confirmed func() bool) (*httptest.Server, *kubernetes.Clientset, dynamic.Interface, *d3KubeAPI) {
	t.Helper()
	state := &d3KubeAPI{auditConfirmed: confirmed}
	state.targetUID.Store("deployment-uid-d3")
	state.replicas.Store(2)
	state.resourceVersion.Store(41)
	state.rbacAllowed.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "selfsubjectaccessreviews"):
			state.rbacChecks.Add(1)
			if state.rbacError.Load() {
				http.Error(w, "RBAC review unavailable", http.StatusServiceUnavailable)
				return
			}
			evaluationError := ""
			if state.rbacIncomplete.Load() {
				evaluationError = "incomplete review"
			}
			_ = json.NewEncoder(w).Encode(authorizationv1.SelfSubjectAccessReview{
				TypeMeta: metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: "SelfSubjectAccessReview"},
				Status:   authorizationv1.SubjectAccessReviewStatus{Allowed: state.rbacAllowed.Load(), EvaluationError: evaluationError},
			})
		case strings.HasSuffix(r.URL.Path, "/deployments/api") && r.Method == http.MethodGet:
			if state.failReadback.Load() {
				http.Error(w, "post-dispatch readback unavailable", http.StatusServiceUnavailable)
				return
			}
			replicas := int32(state.replicas.Load())
			_ = json.NewEncoder(w).Encode(appsv1.Deployment{
				TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
				ObjectMeta: metav1.ObjectMeta{
					Name: "api", Namespace: "production", UID: types.UID(state.targetUID.Load().(string)),
					ResourceVersion: fmt.Sprint(state.resourceVersion.Load()),
				},
				Spec:   appsv1.DeploymentSpec{Replicas: &replicas},
				Status: appsv1.DeploymentStatus{Replicas: replicas},
			})
		case strings.Contains(r.URL.Path, "/horizontalpodautoscalers"):
			_ = json.NewEncoder(w).Encode(autoscalingv1.HorizontalPodAutoscalerList{
				TypeMeta: metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "HorizontalPodAutoscalerList"},
				Items:    []autoscalingv1.HorizontalPodAutoscaler{},
			})
		case strings.HasSuffix(r.URL.Path, "/deployments/api/scale") && r.Method == http.MethodGet:
			if state.failReadback.Load() {
				http.Error(w, "post-dispatch readback unavailable", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(d3Scale(state))
		case strings.HasSuffix(r.URL.Path, "/deployments/api/scale") && r.Method == http.MethodPut:
			if state.auditConfirmed != nil && !state.auditConfirmed() {
				state.unconfirmedDispatch.Add(1)
			}
			var requested autoscalingv1.Scale
			if err := json.NewDecoder(r.Body).Decode(&requested); err != nil {
				http.Error(w, "invalid Scale", http.StatusBadRequest)
				return
			}
			if !state.ignoreUpdate.Load() {
				state.replicas.Store(requested.Spec.Replicas)
			}
			state.resourceVersion.Add(1)
			state.updates.Add(1)
			if state.dropUpdateResponse.Load() {
				// Model an ambiguous external result: the API applies the mutation, then
				// the connection is closed before the client can receive the response.
				state.failReadback.Store(true)
				hijacker, ok := w.(http.Hijacker)
				if !ok {
					http.Error(w, "response hijacking unavailable", http.StatusInternalServerError)
					return
				}
				conn, _, hijackErr := hijacker.Hijack()
				if hijackErr == nil {
					_ = conn.Close()
				}
				return
			}
			_ = json.NewEncoder(w).Encode(d3Scale(state))
		default:
			http.NotFound(w, r)
		}
	}))
	client, dynamicClient := d3KubeClientsForServer(t, server.URL)
	return server, client, dynamicClient, state
}

func d3KubeClientsForServer(t *testing.T, serverURL string) (*kubernetes.Clientset, dynamic.Interface) {
	t.Helper()
	// client-go sends built-in types as protobuf by default; this fake API decodes JSON only.
	config := &rest.Config{
		Host:          serverURL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	return client, dynamicClient
}

func d3Scale(state *d3KubeAPI) *autoscalingv1.Scale {
	return &autoscalingv1.Scale{
		TypeMeta: metav1.TypeMeta{APIVersion: "autoscaling/v1", Kind: "Scale"},
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "production", UID: types.UID(state.targetUID.Load().(string)),
			ResourceVersion: fmt.Sprint(state.resourceVersion.Load())},
		Spec: autoscalingv1.ScaleSpec{Replicas: state.replicas.Load()},
	}
}

type d3DenyGrantEvaluator struct {
	authorization.Evaluator
}

func (d3DenyGrantEvaluator) EvaluateKubronGrant(context.Context, authorization.GrantRequest) (authorization.GrantDecision, error) {
	return authorization.GrantDecision{ReasonCode: authorization.ReasonDelegationRevoked}, nil
}

type d3AuditOverride struct {
	audit.CriticalRecorder
	eventID string
	outcome audit.CriticalOutcome
	err     error
}

func (r d3AuditOverride) GetOutcome(ctx context.Context, orgID, eventID string) (audit.CriticalOutcome, error) {
	if eventID == r.eventID {
		if r.err != nil {
			return audit.CriticalOutcome{}, r.err
		}
		return r.outcome, nil
	}
	return r.CriticalRecorder.GetOutcome(ctx, orgID, eventID)
}

type d3Fixture struct {
	t            *testing.T
	root         string
	sealer       *credential.Sealer
	keyring      *secretbox.Keyring
	catalog      *actioncatalog.Catalog
	app          *App
	user         *auth.UserInfo
	actor        identity.ActorRef
	identities   *identity.Service
	broker       *d3Broker
	grantService *authorization.Service
	grant        authorization.Grant
	principal    identity.Identity
	binding      identity.CredentialBinding
	group        target.Group
	snapshot     target.TargetSnapshot
	committed    plan.Plan
	runID        string
}

func d3SealerAndKeyring(t *testing.T) (*credential.Sealer, *secretbox.Keyring) {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "desktop-d3-runtime-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	return credential.NewSealer(envelope), keyring
}

func newD3Fixture(t *testing.T) *d3Fixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	k8s.SetKubronDir(root)
	t.Cleanup(func() { k8s.SetKubronDir("") })
	sealer, keyring := d3SealerAndKeyring(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	opened := openProductionPlanApp(t, root, sealer, catalog, "", d3AdminPassword)
	a := opened.app
	graph := opened.graph
	user, err := a.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	planActor := plan.ActorRef{Kind: "user", ID: user.ID}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	targetActor := target.Actor{Kind: target.ActorUser, ID: user.ID}

	kubeconfig := []byte(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://127.0.0.1:6443
  name: d3-cluster
contexts:
- context:
    cluster: d3-cluster
    user: d3-user
  name: d3-context
current-context: d3-context
users:
- name: d3-user
  user:
    token: test-only`)
	if err := a.store.Clusters().Save(&k8s.ClusterMeta{ID: d3ClusterID, Environment: "test"}, kubeconfig); err != nil {
		t.Fatalf("save Desktop target cluster and kubeconfig: %v", err)
	}
	baseBroker, err := BuildBroker(BrokerOptions{
		Desktop: true, Keyring: keyring, Store: graph.Credentials,
		Challenges: credential.NewMemoryChallengeStore(), Audit: a.criticalAudit, DataDir: root,
	})
	if err != nil {
		t.Fatalf("build production credential broker: %v", err)
	}
	broker := &d3Broker{Service: baseBroker}
	SetBroker(a, broker)
	a.initPlan()
	if a.planErr != nil || a.planService == nil || a.planTrustedIdentity == nil || a.planGrantEvaluator == nil {
		t.Fatalf("recompose production D1 Plan services: plan=%v identity=%v grant=%v", a.planErr, a.planTrustedIdentity, a.planGrantEvaluator)
	}

	owners := store.NewTargetOwnership(a.store)
	ids, err := identity.NewService(graph.Identity, a.criticalAudit,
		desktopIdentityAdminAuthorizer{app: a}, desktopIdentityClusterOwners{owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := ids.Create(ctx, identity.CreateRequest{
		Actor: actor, Kind: identity.PrincipalService, OrgID: target.LocalOrgID,
		DisplayName: "desktop-d3-service", MutationID: "d3-principal-create",
	})
	if err != nil {
		t.Fatalf("create technical principal: %v", err)
	}
	binding, err := ids.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: d3ClusterID, MutationID: "d3-binding-assign",
	})
	if err != nil {
		t.Fatalf("assign technical credential binding: %v", err)
	}
	if err := a.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: d3CredentialEvent, MutationID: "d3-credential-seed",
		RequestDigest: plan.Digest([]byte("d3-credential-seed")), ActorKind: string(identity.ActorUser), ActorID: user.ID,
		PrincipalKind: string(principal.Ref.Kind), PrincipalID: principal.Ref.ID, OrgID: target.LocalOrgID,
		ClusterID: d3ClusterID, Action: "credential.provision", ResourceType: "principal-credential",
		ResourceID: binding.ID, OccurredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("append credential Critical Audit intent: %v", err)
	}
	if err := a.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: d3CredentialEvent, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("append credential Critical Audit outcome: %v", err)
	}
	key := credential.Key{ClusterID: d3ClusterID, Scope: credential.ScopePrincipal, Principal: principal.Ref, BindingID: binding.ID}
	if _, err := graph.Credentials.Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: key, Kind: credential.KindOIDC, LastAuditEventID: d3CredentialEvent},
		Secret: []byte("d3-opaque-principal-credential"),
	}, 0); err != nil {
		t.Fatalf("persist technical credential: %v", err)
	}
	binding, err = ids.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: d3ClusterID,
		ExpectedRevision: binding.Revision, MutationID: "d3-binding-activate",
	})
	if err != nil {
		t.Fatalf("activate technical binding: %v", err)
	}

	grantBackend := graph.Authorization
	grantService, err := authorization.NewService(grantBackend, grantBackend, a.criticalAudit,
		d3GrantAdmin{}, desktopAuthorizationOwners{clusters: a.store.Clusters(), owners: owners, coord: graph.Coord},
		desktopIdentityStateReader{identities: ids})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := grantService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: principal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		Targets:   authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		ExpiresAt: time.Now().UTC().Add(time.Hour), MutationID: "d3-grant-create",
	})
	if err != nil {
		t.Fatalf("create action-specific technical Grant: %v", err)
	}

	group, err := a.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: target.OrganizationOwner(target.LocalOrgID),
		Content: target.GroupContent{Name: "desktop-d3-target", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: d3ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create production Target Group: %v", err)
	}
	snapshot := target.TargetSnapshot{
		ID: d3SnapshotID, GroupID: group.ID, GroupRevision: group.Revision,
		Owner: target.OrganizationOwner(target.LocalOrgID), RequestedBy: targetActor, ResolvedAt: time.Now().UTC(),
		Coverage: []target.ClusterCoverage{{ClusterID: d3ClusterID, Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: d3ClusterID, Owner: target.OrganizationOwner(target.LocalOrgID)}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: d3ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api", UID: "deployment-uid-d3",
		}, ResourceVersion: "41"}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate Target Snapshot: %v", err)
	}
	if _, err := graph.Target.PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("publish Target Snapshot: %v", err)
	}

	autonomyActor := autonomy.Actor{Kind: autonomy.ActorUser, ID: user.ID}
	autonomyOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	scaleScope := autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID,
		ClusterID: d3ClusterID, Namespace: "production", ObjectUID: "deployment-uid-d3",
		ActionID: "kubernetes.deployment.scale", ActionVersion: 1, TargetGroupID: group.ID}
	assisted := autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100,
		RequireVerification: true, RequireRecovery: true, RequireAudit: true}
	// The autonomy evaluator needs a Policy, a Profile and an active Binding of that Profile
	// to the Action scope; without the pair it stays at observe (policy_missing/profile_binding).
	if _, err := a.autonomy.CreatePolicy(ctx, autonomyActor, autonomyOwner,
		autonomy.PolicyInput{Scope: scaleScope, Constraints: assisted}); err != nil {
		t.Fatalf("create Assisted autonomy policy: %v", err)
	}
	profile, err := a.autonomy.CreateProfile(ctx, autonomyActor, autonomyOwner,
		autonomy.ProfileInput{Constraints: assisted})
	if err != nil {
		t.Fatalf("create Assisted autonomy profile: %v", err)
	}
	if _, err := a.autonomy.CreateBinding(ctx, autonomyActor, autonomyOwner,
		autonomy.BindingInput{ProfileID: profile.ID, Scope: scaleScope}); err != nil {
		t.Fatalf("bind Assisted autonomy profile to the Scale Action scope: %v", err)
	}

	operation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
			CanonicalInputs: []byte(`{"expectedReplicas":2,"replicas":3}`)}})
	if err != nil {
		t.Fatalf("normalize scale Operation: %v", err)
	}
	selector := base64.RawURLEncoding.EncodeToString([]byte(string(principal.Ref.Kind) + "\x00" + principal.Ref.ID))
	draft, err := a.planService.CreateDraft(ctx, planActor, owner, "d3-plan-draft",
		plan.Payload{Operation: operation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID},
			Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector}}})
	if err != nil {
		t.Fatalf("create committed-Plan draft through production Plan service: %v", err)
	}
	committed, err := a.planService.CommitDraft(ctx, planActor, owner, draft.ID, draft.Revision, "d3-plan-commit")
	if err != nil {
		t.Fatalf("commit Plan through production Plan service: %v", err)
	}

	if _, err := a.auth.CreateUser("d3-reviewer", d3ReviewerTempPassword, auth.RoleAdmin); err != nil {
		t.Fatalf("create distinct Plan approver: %v", err)
	}
	if _, err := a.auth.Login(ctx, "d3-reviewer", d3ReviewerTempPassword); err != nil {
		t.Fatalf("login Plan approver: %v", err)
	}
	if err := a.auth.ChangePassword(ctx, d3ReviewerTempPassword, d3ReviewerPassword); err != nil {
		t.Fatalf("complete approver first-login password change: %v", err)
	}
	if _, err := a.AppendPlanApproval(PlanApprovalInput{
		PlanID: committed.ID, Decision: plan.DecisionApprove, IdempotencyKey: "d3-plan-approval",
	}); err != nil {
		t.Fatalf("append distinct human Plan approval: %v", err)
	}
	// The Plan is approved by a distinct administrator; restore the initiating session
	// before starting the process-owned Desktop runtime.
	if _, err := a.auth.Login(ctx, "admin", d3AdminPassword); err != nil {
		t.Fatalf("restore initiating Desktop session: %v", err)
	}

	runID := d3CreateRunIn(t, graph, committed)
	f := &d3Fixture{t: t, root: root, sealer: sealer, keyring: keyring, catalog: catalog,
		app: a, user: user, actor: actor, identities: ids, broker: broker,
		grantService: grantService, grant: grant, principal: principal, binding: binding,
		group: group, snapshot: snapshot, committed: committed, runID: runID}

	return f
}

func d3CreateRunIn(t *testing.T, graph *phase3file.Store, p plan.Plan) string {
	t.Helper()
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{
		Plans: graph.Plans, Authorizer: rrAllowCreate{}, Actions: rrAllowCreate{},
		Runs: graph.Runs, Clock: time.Now,
	})
	if err != nil {
		t.Fatalf("compose Run creation service with production Plan repository: %v", err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{
		Owner: p.Owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: p.Payload.Provenance.Initiator, IdempotencyKey: "d3-run-create",
	})
	if err != nil {
		t.Fatalf("create Run using the committed Plan and persisted human Approval: %v", err)
	}
	return string(created.Run().ID())
}

func (f *d3Fixture) currentActor() identity.ActorRef {
	user, err := f.app.auth.Current()
	if err != nil {
		f.t.Fatal(err)
	}
	return identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
}

func (f *d3Fixture) start(t *testing.T, state *d3KubeAPI, manager *d3PlanManager, registry *production.Registry, auditRecorder *d3RecordingAudit) *d3RecordingReviewer {
	t.Helper()
	reviewer := &d3RecordingReviewer{auditConfirmed: auditRecorder.actionConfirmed.Load}
	f.app.criticalAudit = auditRecorder
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	f.app.startRunRuntime(desktopRunRuntimeTestOptions{
		registry:     registry,
		manager:      manager,
		tuning:       RunRuntimeTuning{PollInterval: 20 * time.Millisecond},
		wrapReviewer: func(inner engineReviewer) engineReviewer { reviewer.inner = inner; return reviewer },
		wrapTriggerProcessor: func(inner trigger.ReceiptProcessor) trigger.ReceiptProcessor {
			return &d3ApprovalProcessor{inner: inner, app: f.app, commits: graph.Plans}
		},
	})
	if f.app.runRuntime == nil {
		t.Fatal("App.startRunRuntime did not start the production-composed Desktop runtime")
	}
	return reviewer
}

func d3ManagerAndRegistry(t *testing.T, f *d3Fixture, confirmed func() bool) (*httptest.Server, *d3KubeAPI, *d3PlanManager, *production.Registry, *d3CountingScaleAdapter) {
	t.Helper()
	server, client, dynamicClient, state := newD3KubeAPI(t, confirmed)
	manager, registry, adapter := d3ManagerAndRegistryForClient(t, f, client, dynamicClient, confirmed)
	return server, state, manager, registry, adapter
}

func d3ManagerAndRegistryForClient(t *testing.T, f *d3Fixture, client *kubernetes.Clientset, dynamicClient dynamic.Interface, confirmed func() bool) (*d3PlanManager, *production.Registry, *d3CountingScaleAdapter) {
	t.Helper()
	manager := &d3PlanManager{conn: &k8s.ClusterConnection{Name: d3ClusterID, Client: client, DynamicClient: dynamicClient}}
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	provider, err := f.app.newDesktopPlanBoundClientProvider(graph, manager)
	if err != nil {
		t.Fatalf("compose production Plan-bound Client Provider: %v", err)
	}
	recordingProvider := &d3RecordingClientProvider{inner: provider}
	adapter := &d3CountingScaleAdapter{auditConfirmed: confirmed, clients: recordingProvider,
		ScaleAdapter: scale.NewScaleAdapter(recordingProvider, desktopPlanSnapshotResolver{graph: graph})}
	registry, err := production.NewRegistry(production.Entry{
		Action:  plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion},
		Adapter: adapter,
	})
	if err != nil {
		t.Fatalf("compose typed Scale Adapter test registry: %v", err)
	}
	return manager, registry, adapter
}

func TestDesktopRunRuntimeD3ProductionCompositionDispatchesTypedAdapterOnce(t *testing.T) {
	f := newD3Fixture(t)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, state, manager, registry, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
	defer server.Close()
	reviewer := f.start(t, state, manager, registry, recorder)

	runs := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph().Runs
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := runs.GetRun(context.Background(), f.committed.Owner, run.RunID(f.runID))
		if err != nil {
			t.Fatalf("read D3 Desktop Run while waiting for completion: %v", err)
		}
		if current.State() == run.RunSucceeded {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			step, stepErr := runs.GetStep(context.Background(), f.committed.Owner, current.StepIDs()[0])
			if stepErr != nil {
				t.Fatalf("timed out waiting for D3 Desktop Run: state=%s run=%+v step_read_error=%v adapter_preflights=%d adapter_dispatches=%d kube_updates=%d reviewer_calls=%d client_identities=%+v",
					current.State(), current, stepErr, adapter.preflights.Load(), adapter.dispatches.Load(),
					state.updates.Load(), len(reviewer.snapshot()), adapter.clients.snapshot())
			}
			graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
			parts, partsErr := desktopRunParts(DesktopRunRuntimeDeps{
				Graph: graph, CurrentUser: f.app.auth.Current, UserStore: f.app.auth,
				Autonomy: graph.Autonomy, Profiles: graph.Autonomy, Bindings: graph.Autonomy,
				Recorder: recorder, Catalog: f.app.planCatalog, KubernetesRBAC: reviewer,
			})
			var factsErr error
			if partsErr == nil {
				factsErr = parts.Facts.ValidateExecutionFacts(context.Background(), f.committed.Owner, f.committed)
			}
			events, approvalsErr := graph.Plans.ListApprovals(context.Background(), f.committed.Owner, f.committed.ID)
			var approvalSummary plan.ApprovalSummary
			var approvalErr error
			if approvalsErr == nil {
				approvalSummary, approvalErr = plan.EffectiveApproval(f.committed, events, time.Now())
			}
			registryAllowed := registry != nil && registry.Allowed(plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1})
			t.Fatalf("timed out waiting for D3 Desktop Run: state=%s run=%+v step_state=%s step_result_code=%s step_unknown_reason=%s facts_compose_error=%v facts_revalidation_error=%v approvals_read_error=%v approval_error=%v approval_summary=%+v policy=%+v plan_approvals=%+v registry_allowed=%t adapter_preflights=%d adapter_dispatches=%d kube_updates=%d reviewer_calls=%d client_identities=%+v",
				current.State(), current, step.State(), step.ResultCode(), step.UnknownReasonCode(), partsErr, factsErr,
				approvalsErr, approvalErr, approvalSummary, f.committed.Payload.Policy, f.committed.Payload.Approvals,
				registryAllowed, adapter.preflights.Load(), adapter.dispatches.Load(),
				state.updates.Load(), len(reviewer.snapshot()), adapter.clients.snapshot())
		}
	}
	f.app.stopRunRuntime()

	if got := adapter.preflights.Load(); got != 1 {
		t.Fatalf("ActionPreflight calls = %d, want exactly one", got)
	}
	if got := adapter.orderViolations.Load(); got != 0 {
		t.Fatalf("adapter ordering violations = %d", got)
	}
	if got := adapter.dispatches.Load(); got != 1 {
		t.Fatalf("typed Scale Adapter Dispatch calls = %d, want exactly one", got)
	}
	if got := state.updates.Load(); got != 1 {
		t.Fatalf("typed Scale Adapter UpdateScale calls = %d, want exactly one", got)
	}
	if got := state.unconfirmedDispatch.Load(); got != 0 {
		t.Fatalf("typed Adapter dispatched before Critical Audit intent confirmation %d time(s)", got)
	}
	reviews := reviewer.snapshot()
	if len(reviews) < 2 {
		t.Fatalf("final SecurityGate revalidation did not invoke the Plan-bound Reviewer twice: %d", len(reviews))
	}
	for _, review := range reviews {
		if !review.AllAllowed || len(review.Checks) != 5 {
			t.Fatalf("Reviewer did not approve the complete five-permission set: %+v", review)
		}
		if review.ClusterID != d3ClusterID || review.PrincipalRef != f.committed.Payload.Identities[0].PrincipalRef ||
			review.PrincipalRevision != f.committed.Payload.Identities[0].PrincipalRevision ||
			review.CredentialBindingRef != f.binding.ID || review.CredentialBindingRevision != f.binding.Revision ||
			review.CredentialVersion != f.committed.Payload.Identities[0].CredentialVersion {
			t.Fatalf("Reviewer used identity outside the committed Plan: %+v", review)
		}
	}
	clientIdentities := adapter.clients.snapshot()
	if len(clientIdentities) == 0 {
		t.Fatal("typed Adapter never requested a Plan-bound Client")
	}
	for _, clientIdentity := range clientIdentities {
		matched := false
		for _, review := range reviews {
			if clientIdentity.ClusterID == review.ClusterID && clientIdentity.PrincipalRef == review.PrincipalRef &&
				clientIdentity.PrincipalRevision == review.PrincipalRevision &&
				clientIdentity.CredentialBindingRef == review.CredentialBindingRef &&
				clientIdentity.CredentialBindingRevision == review.CredentialBindingRevision &&
				clientIdentity.CredentialVersion == review.CredentialVersion {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("Kubernetes Client Provider identity differs from every Reviewer identity: %+v", clientIdentity)
		}
	}
	plans := manager.snapshot()
	if len(plans) == 0 {
		t.Fatal("Plan-bound Client Provider never requested a Kubernetes connection")
	}
	for _, p := range plans {
		if p.ClusterID != d3ClusterID || p.Subject.Scope != credential.ScopePrincipal ||
			p.Subject.Principal != f.principal.Ref || p.Subject.BindingID != f.binding.ID ||
			!strings.HasSuffix(p.Key, "\x00v\x001") {
			t.Fatalf("Kubernetes Client Provider used a different identity or credential version: %+v", p)
		}
	}
	if f.committed.Payload.Provenance.Initiator.ID != f.user.ID || f.committed.Payload.Identities[0].PrincipalRef == f.user.ID {
		t.Fatal("Plan did not preserve a local initiator distinct from the technical Execution Identity")
	}
	if rrRunState(t, f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph().Runs, f.committed.Owner, f.runID) != run.RunSucceeded {
		t.Fatal("Run did not reach succeeded after independent result verification")
	}
}

func TestDesktopRunRuntimeD3NegativeBoundariesNeverDispatch(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*d3Fixture, *d3KubeAPI, *d3RecordingAudit)
	}{
		{name: "principal inactive", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			_, err := f.identities.Suspend(context.Background(), identity.TransitionRequest{
				Actor: f.currentActor(), Ref: f.principal.Ref, ExpectedRevision: f.principal.Revision, MutationID: "d3-principal-suspend",
			})
			if err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "binding revoked", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			_, err := f.identities.RevokeBinding(context.Background(), identity.BindingTransitionRequest{
				Actor: f.currentActor(), Principal: f.principal.Ref, ClusterID: d3ClusterID,
				ExpectedRevision: f.binding.Revision, MutationID: "d3-binding-revoke",
			})
			if err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "principal revision changed", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			_, err := f.identities.UpdateDisplayName(context.Background(), f.currentActor(), f.principal.Ref,
				f.principal.Revision, "desktop-d3-service-renamed", "d3-principal-rename")
			if err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential version mismatch", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			f.broker.versionErr = credential.ErrVersionConflict
		}},
		{name: "credential Audit failed", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent,
				outcome: audit.CriticalOutcome{EventID: d3CredentialEvent, Result: audit.CriticalFailed, ResourceRevision: 1},
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential Audit unknown", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent,
				outcome: audit.CriticalOutcome{EventID: d3CredentialEvent, Result: audit.CriticalUnknown, ResourceRevision: 1},
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential Audit revision mismatch", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent,
				outcome: audit.CriticalOutcome{EventID: d3CredentialEvent, Result: audit.CriticalSucceeded, ResourceRevision: 2},
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential Audit EventID mismatch", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent,
				outcome: audit.CriticalOutcome{EventID: "evt-d3-wrong-event", Result: audit.CriticalSucceeded, ResourceRevision: 1},
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential Audit missing", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent, err: audit.ErrCriticalNotFound,
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "credential Audit storage unavailable", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			if err := f.broker.ConfigurePrincipalIdentity(f.identities, d3AuditOverride{
				CriticalRecorder: f.app.criticalAudit, eventID: d3CredentialEvent, err: errors.New("audit storage unavailable"),
			}); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "Grant revoked", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			_, err := f.grantService.RevokeGrant(context.Background(), authorization.RevokeGrantRequest{
				Actor: f.actor, ID: f.grant.ID, ExpectedRevision: f.grant.Revision, MutationID: "d3-grant-revoke",
			})
			if err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "Grant/Delegation evaluator denies", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			f.app.planGrantEvaluator = d3DenyGrantEvaluator{Evaluator: f.app.planGrantEvaluator}
		}},
		{name: "target Group revision changed", mutate: func(f *d3Fixture, _ *d3KubeAPI, _ *d3RecordingAudit) {
			content := f.group.GroupContent
			content.Name = "desktop-d3-target-changed"
			current := f.currentActor()
			if _, err := f.app.target.UpdateGroup(context.Background(), target.Actor{Kind: target.ActorUser, ID: current.ID},
				f.group.ID, f.group.Revision, content); err != nil {
				f.t.Fatal(err)
			}
		}},
		{name: "RBAC deny", mutate: func(_ *d3Fixture, state *d3KubeAPI, _ *d3RecordingAudit) {
			state.rbacAllowed.Store(false)
		}},
		{name: "RBAC error", mutate: func(_ *d3Fixture, state *d3KubeAPI, _ *d3RecordingAudit) {
			state.rbacError.Store(true)
		}},
		{name: "RBAC incomplete", mutate: func(_ *d3Fixture, state *d3KubeAPI, _ *d3RecordingAudit) {
			state.rbacIncomplete.Store(true)
		}},
		{name: "Critical Audit intent not confirmed", mutate: func(_ *d3Fixture, _ *d3KubeAPI, recorder *d3RecordingAudit) {
			recorder.failIntent.Store(true)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newD3Fixture(t)
			recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
			server, state, manager, registry, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
			defer server.Close()
			tc.mutate(f, state, recorder)
			f.start(t, state, manager, registry, recorder)
			rrEventually(t, "the invalid D3 Run to be durably blocked or failed without dispatch", func() bool {
				s := rrRunState(t, f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph().Runs, f.committed.Owner, f.runID)
				return s == run.RunBlocked || s == run.RunFailed || s == run.RunUnknown
			})
			f.app.stopRunRuntime()
			if got := adapter.dispatches.Load(); got != 0 {
				t.Fatalf("negative scenario %q invoked typed Adapter Dispatch %d time(s)", tc.name, got)
			}
			if got := state.updates.Load(); got != 0 {
				t.Fatalf("negative scenario %q dispatched typed Adapter %d time(s)", tc.name, got)
			}
			if got := state.unconfirmedDispatch.Load(); got != 0 {
				t.Fatalf("negative scenario %q dispatched before Audit confirmation", tc.name)
			}
		})
	}
}

var _ planidentity.PlanConnectionManager = (*d3PlanManager)(nil)
var _ scale.PlanBoundK8sClientGetter = (*planidentity.ClientProvider)(nil)

func TestDesktopAutonomousEvidenceProductionCompositionUsesTrustedFileGraph(t *testing.T) {
	f := newD3Fixture(t)
	ctx := context.Background()
	processor, err := f.identities.Create(ctx, identity.CreateRequest{
		Actor: f.actor, Kind: identity.PrincipalService, OrgID: target.LocalOrgID,
		DisplayName: "desktop-d3-autonomous-processor", MutationID: "d3-autonomous-processor-create",
	})
	if err != nil {
		t.Fatalf("create Organization-owned Autonomous processor principal: %v", err)
	}
	outcomes, ok := f.app.criticalAudit.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("Critical Audit recorder does not expose authoritative outcomes")
	}
	if err := verifyDesktopTriggerProcessorPrincipal(ctx, f.identities, outcomes, processor.Ref.ID); err != nil {
		t.Fatalf("verify audited Autonomous processor principal: %v", err)
	}
	t.Setenv(desktopTriggerProcessorPrincipalEnv, processor.Ref.ID)

	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	if graph.Triggers == nil {
		if err := graph.OpenTriggers(f.app.criticalAudit); err != nil {
			t.Fatalf("open the production File Trigger inbox: %v", err)
		}
	}
	server, _, _, registry, _ := d3ManagerAndRegistry(t, f, func() bool { return true })
	defer server.Close()
	evidence, err := f.app.newDesktopAutonomousEvidence(graph, f.app.criticalAudit, registry.Runner())
	if err != nil {
		t.Fatalf("compose production Desktop Autonomous evidence from the File graph and Scale observer: %v", err)
	}
	if evidence == nil {
		t.Fatal("production Desktop Autonomous evidence composition returned nil")
	}
	if _, err := f.app.newDesktopAutonomousEvidence(graph, f.app.criticalAudit, nil); err == nil {
		t.Fatal("production evidence composition accepted a missing Scale observer")
	}
}
