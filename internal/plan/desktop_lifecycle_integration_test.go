// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/k8s"
	. "github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

type lifecycleTargetReader struct{ backend target.Backend }

type lifecycleAuthorizer struct {
	owner OwnerScope
	users map[string]auth.UserInfo
}

func (a lifecycleAuthorizer) ResolveOwnerAndAuthorizePlan(ctx context.Context, actor ActorRef, requested OwnerScope, action string) (OwnerScope, error) {
	if ctx.Err() != nil {
		return OwnerScope{}, ErrUnavailable
	}
	if actor.Kind != "user" || actor.Validate() != nil || requested != a.owner {
		return OwnerScope{}, ErrForbidden
	}
	user, ok := a.users[actor.ID]
	if !ok || user.Disabled || user.MustChangePassword {
		return OwnerScope{}, ErrForbidden
	}
	required := auth.PermRead
	switch action {
	case ActionDraftCreate, ActionDraftUpdate, ActionCommit, ActionApprovalAppend:
		required = auth.PermOperate
	case ActionPlanRead, ActionApprovalRead:
	default:
		return OwnerScope{}, ErrForbidden
	}
	for _, permission := range user.Permissions {
		if permission == required {
			return a.owner, nil
		}
	}
	return OwnerScope{}, ErrForbidden
}

type lifecycleOwners struct {
	clusters k8s.ClusterStore
	coord    *revisioncoord.Coordinator
}

func (o lifecycleOwners) ResolveClusterOwner(ctx context.Context, clusterID string) (target.ClusterOwner, error) {
	if ctx.Err() != nil || o.coord == nil || !o.coord.Held(ctx) {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	meta, err := o.clusters.Get(clusterID)
	if err != nil || meta == nil || meta.ID != clusterID || meta.TeamID != "" {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	return target.ClusterOwner{OrgID: target.LocalOrgID}, nil
}

func (r lifecycleTargetReader) GetSnapshot(ctx context.Context, _ target.Actor, id string) (target.TargetSnapshot, error) {
	return r.backend.GetSnapshot(ctx, target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}, id)
}
func (r lifecycleTargetReader) GetGroup(ctx context.Context, _ target.Actor, id string) (target.Group, error) {
	return r.backend.GetGroup(ctx, target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}, id)
}

func lifecycleCatalog(t *testing.T) (*actioncatalog.Catalog, CatalogAdapter, OperationPayload, string) {
	t.Helper()
	schema := actioncatalog.Schema{
		Version: 1, Type: actioncatalog.TypeObject,
		Properties: map[string]actioncatalog.Schema{
			"kind":        {Version: 1, Type: actioncatalog.TypeString},
			"namespace":   {Version: 1, Type: actioncatalog.TypeString},
			"name":        {Version: 1, Type: actioncatalog.TypeString},
			"disableLogs": {Version: 1, Type: actioncatalog.TypeBoolean, HasDefault: true, Default: true},
		},
		Required: []string{"kind", "namespace", "name"},
	}
	action := actioncatalog.ActionDefinition{
		ID: "incident.open", Version: 1, ContractVersion: actioncatalog.SupportedActionContractVersion,
		Execution:   actioncatalog.ExecutionPlanning,
		Risk:        actioncatalog.Risk{Score: 5, Level: "low", Impact: "diagnostic", BlastRadius: "single-object"},
		InputSchema: schema,
		Targets: &actioncatalog.TargetConstraints{
			Scope: actioncatalog.ResourceScopeObject, RequireUID: true,
			AllowedKinds: []actioncatalog.ResourceKind{{Version: "v1", Kind: "Pod", Resource: "pods", Scope: actioncatalog.ResourceScopeNamespace}},
		},
		Authorization: &actioncatalog.AuthorizationRequirements{RequiredLocalPermissions: []string{"read"}},
		Approvals:     &actioncatalog.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Budget:        &actioncatalog.ExecutionBudget{TimeoutMillis: 120000, MaxTargets: 1, MaxRequests: 32},
		Audit:         &actioncatalog.AuditRequirements{Events: []string{"incident.open"}},
	}
	op := actioncatalog.OperationDefinition{ID: "incident.investigate", Version: 1,
		ActionRefs: []actioncatalog.Ref{{ID: action.ID, Version: action.Version}}}
	catalog, err := actioncatalog.New(actioncatalog.Definition{Action: &action}, actioncatalog.Definition{Operation: &op})
	if err != nil {
		t.Fatal(err)
	}
	adapter := CatalogAdapter{Catalog: catalog}
	raw, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	if err != nil {
		t.Fatal(err)
	}
	operation, version, err := adapter.NormalizeOperation(context.Background(),
		OperationRef{ID: op.ID, Version: op.Version},
		[]ActionInput{{Action: ActionRef{ID: action.ID, Version: action.Version}, CanonicalInputs: raw}})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, adapter, operation, version
}

func openLifecycleGraph(t *testing.T, root string, sealer *credential.Sealer, user auth.UserInfo,
	catalog *actioncatalog.Catalog, adapter CatalogAdapter, owners lifecycleOwners, now time.Time) (*phase3file.Store, *DesktopTrustedPlanFactsResolver, *audit.FileCriticalRecorder) {
	t.Helper()
	graph, err := phase3file.OpenRepositories(root, sealer)
	if err != nil {
		t.Fatalf("OpenRepositories: %v", err)
	}
	t.Cleanup(func() { _ = graph.Close() })
	owners.coord = graph.Coord
	current := func() (*auth.UserInfo, error) { copy := user; return &copy, nil }
	validator := SharedFenceRevisionValidator{
		Coordinator: graph.Coord, CurrentUser: current, RequireLocalUser: true,
		CatalogVersion: catalog.Version,
	}
	resolver, err := NewDesktopTrustedPlanFactsResolver(DesktopTrustedPlanFactsDeps{
		Coordinator: graph.Coord, Targets: lifecycleTargetReader{backend: graph.Target},
		Owners: owners, Credentials: graph.Credentials, Autonomy: graph.Autonomy,
		CurrentUser: current, Catalog: adapter, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("create production DesktopTrustedPlanFactsResolver: %v", err)
	}
	if err := graph.OpenPlans(validator, func() time.Time { return now }); err != nil {
		t.Fatalf("OpenPlans: %v", err)
	}
	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "critical-audit"))
	if err != nil {
		t.Fatalf("open Critical Audit recorder: %v", err)
	}
	return graph, resolver, recorder
}

// TestPlanServiceFileGraphLifecycleWithTestPorts is a focused repository/service contract test.
// The production App composition and public Desktop API lifecycle are covered by
// internal/app/app_plan_integration_test.go.
func TestPlanServiceFileGraphLifecycleWithTestPorts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	k8s.SetKubronDir(root)
	defer k8s.SetKubronDir("")
	clusters := k8s.NewFileClusterStore()
	if err := clusters.Save(&k8s.ClusterMeta{ID: "c1"}, nil); err != nil {
		t.Fatalf("persist local cluster metadata: %v", err)
	}
	owners := lifecycleOwners{clusters: clusters}
	user := auth.UserInfo{ID: "local-user-1", Permissions: []auth.Permission{auth.PermRead, auth.PermOperate}}
	actor := ActorRef{Kind: "user", ID: user.ID}
	reviewer := ActorRef{Kind: "user", ID: "local-reviewer"}
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "plan-lifecycle-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	sealer := credential.NewSealer(envelope)
	catalog, adapter, operation, catalogVersion := lifecycleCatalog(t)

	graph, resolver, recorder := openLifecycleGraph(t, root, sealer, user, catalog, adapter, owners, now)
	defer func() { _ = recorder.Close() }()
	group, err := graph.Target.CreateGroup(ctx, targettest.ValidGroup("lifecycle-group", target.OrganizationOwner(target.LocalOrgID)))
	if err != nil {
		t.Fatalf("create file-backed Target Group: %v", err)
	}
	snapshot := target.TargetSnapshot{
		ID: "lifecycle-snapshot", GroupID: group.ID, GroupRevision: group.Revision,
		Owner:       target.OrganizationOwner(target.LocalOrgID),
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: user.ID}, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "c1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "c1", Owner: target.OrganizationOwner(target.LocalOrgID)}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: "c1", Version: "v1", Kind: "Pod", Resource: "pods",
			Namespace: "default", Name: "api", UID: "pod-uid-1",
		}, ResourceVersion: "1"}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate snapshot: %v", err)
	}
	if _, err := graph.Target.PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("publish file-backed Target Snapshot: %v", err)
	}
	credentialKey := credential.Key{ClusterID: "c1", Scope: credential.ScopeUser, OwnerID: user.ID}
	if _, err := graph.Credentials.Put(ctx, credential.Record{
		Meta: credential.Meta{Key: credentialKey, Kind: credential.KindStatic}, Secret: []byte("integration-secret"),
	}, 0); err != nil {
		t.Fatalf("persist local user credential: %v", err)
	}

	access := lifecycleAuthorizer{owner: owner, users: map[string]auth.UserInfo{
		user.ID: user, reviewer.ID: {ID: reviewer.ID, Permissions: []auth.Permission{auth.PermRead, auth.PermOperate}},
	}}
	service, err := NewService(ServiceDeps{
		Drafts: graph.Plans, Commits: graph.Plans, Catalog: adapter, Facts: resolver,
		Access: access, Audit: recorder, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := Payload{
		Operation: operation, Target: TargetBinding{SnapshotRef: snapshot.ID, SnapshotDigest: Digest([]byte("forged"))},
		CatalogVersion: Digest([]byte("forged-catalog")), CanonicalizationVersion: 999,
		Policy:     PolicyDecision{PolicyRef: "forged-policy", PolicyRevision: 999, Decision: "autonomous", Risk: 99},
		Identities: []IdentityBinding{{PrincipalRef: "forged", PrincipalRevision: 999, CredentialBindingRef: "forged", CredentialBindingRevision: 999, ClusterID: "forged"}},
		Revisions:  RevisionVector{FenceDomain: "forged", FenceRevision: 999, Items: []Revision{{Domain: "forged", Ref: "forged", Value: 999}}},
		Provenance: Provenance{Initiator: ActorRef{Kind: "user", ID: "forged"}, TriggerKind: "forged"},
	}
	draft, err := service.CreateDraft(ctx, actor, owner, "lifecycle-draft", payload)
	if err != nil {
		t.Fatalf("CreateDraft through production resolver: %v", err)
	}
	if draft.Payload.Target.SnapshotDigest == payload.Target.SnapshotDigest ||
		draft.Payload.Policy.PolicyRef == "forged-policy" || draft.Payload.Revisions.FenceDomain != "local" ||
		draft.Payload.Provenance.Initiator != actor || draft.Payload.CatalogVersion != catalogVersion ||
		len(draft.Payload.Identities) != 1 || draft.Payload.Identities[0].ClusterID != "c1" {
		t.Fatalf("client security facts were not replaced by production resolution: %+v", draft.Payload)
	}
	storedDraft, err := graph.Plans.GetDraft(ctx, owner, draft.ID)
	if err != nil || storedDraft.Revision != draft.Revision || storedDraft.Payload.Target.SnapshotDigest != draft.Payload.Target.SnapshotDigest {
		t.Fatalf("read persisted Draft: %+v, %v", storedDraft, err)
	}

	committed, err := service.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, "lifecycle-commit-key")
	if err != nil {
		t.Fatalf("CommitDraft: %v", err)
	}
	replayedCommit, err := service.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, "lifecycle-commit-key")
	if err != nil || replayedCommit.ID != committed.ID || replayedCommit.Digest != committed.Digest {
		t.Fatalf("idempotent Commit replay = %+v, %v", replayedCommit, err)
	}
	if pending, err := recorder.ListPending(ctx, owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("Critical Audit has unresolved commit intents: %+v, %v", pending, err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close Critical Audit before restart: %v", err)
	}
	if err := graph.Close(); err != nil {
		t.Fatalf("close File repository graph before restart: %v", err)
	}

	graph2, resolver2, recorder2 := openLifecycleGraph(t, root, sealer, user, catalog, adapter, owners, now)
	defer func() { _ = recorder2.Close() }()
	service2, err := NewService(ServiceDeps{
		Drafts: graph2.Plans, Commits: graph2.Plans, Catalog: adapter, Facts: resolver2,
		Access: access, Audit: recorder2, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := service2.GetPlan(ctx, actor, owner, committed.ID)
	if err != nil {
		t.Fatalf("authorized GetPlan after restart: %v", err)
	}
	replayedAfterRestart, err := service2.CommitDraft(ctx, actor, owner, draft.ID, draft.Revision, "lifecycle-commit-key")
	if err != nil || replayedAfterRestart.ID != committed.ID || replayedAfterRestart.Digest != committed.Digest {
		t.Fatalf("idempotent Commit replay after restart = %+v, %v", replayedAfterRestart, err)
	}
	reopenedPolicyDigest, err := PolicyDecisionDigest(reopened.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	committedPolicyDigest, err := PolicyDecisionDigest(committed.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.ID != committed.ID || reopened.Digest != committed.Digest ||
		reopenedPolicyDigest != committedPolicyDigest ||
		!reflect.DeepEqual(reopened.Payload.Revisions, committed.Payload.Revisions) {
		t.Fatalf("immutable Plan changed after restart: got=%+v want=%+v", reopened, committed)
	}
	for i := range committed.Payload.Revisions.Items {
		if reopened.Payload.Revisions.Items[i] != committed.Payload.Revisions.Items[i] {
			t.Fatalf("Revision Vector item %d changed: got=%+v want=%+v", i, reopened.Payload.Revisions.Items[i], committed.Payload.Revisions.Items[i])
		}
	}

	policyDigest, err := PolicyDecisionDigest(reopened.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	approvalRequest := ApprovalEvent{
		PlanID: reopened.ID, PlanDigest: reopened.Digest, Decision: DecisionApprove,
		Scope: []string{}, TargetDigest: reopened.Payload.Target.SnapshotDigest,
		PolicyDecisionVersion: PolicyDecisionVersion, PolicyDecisionDigest: policyDigest,
		Risk: reopened.Payload.Policy.Risk,
	}
	approval, err := service2.AppendApproval(ctx, reviewer, owner, "lifecycle-approval-key", approvalRequest)
	if err != nil {
		t.Fatalf("AppendApproval: %v", err)
	}
	if pending, err := recorder2.ListPending(ctx, owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("Critical Audit has unresolved approval intents: %+v, %v", pending, err)
	}
	if err := recorder2.Close(); err != nil {
		t.Fatalf("close Critical Audit before second restart: %v", err)
	}
	if err := graph2.Close(); err != nil {
		t.Fatalf("close second File repository graph before restart: %v", err)
	}

	graph3, resolver3, recorder3 := openLifecycleGraph(t, root, sealer, user, catalog, adapter, owners, now)
	defer func() { _ = recorder3.Close() }()
	service3, err := NewService(ServiceDeps{
		Drafts: graph3.Plans, Commits: graph3.Plans, Catalog: adapter, Facts: resolver3,
		Access: access, Audit: recorder3, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	approvalReplay, err := service3.AppendApproval(ctx, reviewer, owner, "lifecycle-approval-key", approvalRequest)
	if err != nil || approvalReplay.ID != approval.ID || approvalReplay.AuditEventID != approval.AuditEventID {
		t.Fatalf("idempotent Approval replay = %+v, %v", approvalReplay, err)
	}
	state, err := service3.ApprovalState(ctx, reviewer, owner, reopened.ID)
	if err != nil || state.State != ApprovalApproved || state.ApprovedCount != 1 {
		t.Fatalf("Approval state after restart = %+v, %v", state, err)
	}
	if events, err := graph3.Plans.ListApprovals(ctx, owner, reopened.ID); err != nil || len(events) != 1 {
		t.Fatalf("idempotent Approval created duplicate records: %+v, %v", events, err)
	}
	if _, err := service3.UpdateDraft(ctx, actor, owner, draft.ID, draft.Revision, storedDraft.Payload); err != nil {
		t.Fatalf("update Draft after Commit: %v", err)
	}
	unchanged, err := service3.GetPlan(ctx, actor, owner, committed.ID)
	if err != nil || unchanged.Digest != committed.Digest || unchanged.Payload.Target.SnapshotDigest != committed.Payload.Target.SnapshotDigest {
		t.Fatalf("updating Draft changed the committed Plan: %+v, %v", unchanged, err)
	}

	missingSource := SharedFenceRevisionValidator{Coordinator: graph3.Coord, CurrentUser: func() (*auth.UserInfo, error) { return &user, nil }, RequireLocalUser: true}
	missingErr := graph3.Coord.WithExclusive(ctx, func(locked context.Context) error {
		return missingSource.ValidateRevisionVector(locked, owner, reopened.Payload.Revisions)
	})
	if !errors.Is(missingErr, ErrUnavailable) {
		t.Fatalf("missing catalog revision source = %v, want ErrUnavailable", missingErr)
	}
	unavailableSource := SharedFenceRevisionValidator{
		Coordinator: graph3.Coord, CurrentUser: func() (*auth.UserInfo, error) { return &user, nil }, RequireLocalUser: true,
		CatalogVersion: func() (string, error) { return "", errors.New("catalog source unavailable") },
	}
	unavailableErr := graph3.Coord.WithExclusive(ctx, func(locked context.Context) error {
		return unavailableSource.ValidateRevisionVector(locked, owner, reopened.Payload.Revisions)
	})
	if !errors.Is(unavailableErr, ErrUnavailable) {
		t.Fatalf("unavailable catalog revision source = %v, want ErrUnavailable", unavailableErr)
	}
}
