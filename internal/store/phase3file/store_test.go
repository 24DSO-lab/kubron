// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package phase3file

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/authorization/authorizationtest"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	credentialfile "github.com/24DSO-lab/kubron/internal/credential/filestore"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/identity/identitytest"
	"github.com/24DSO-lab/kubron/internal/plan"
	planfile "github.com/24DSO-lab/kubron/internal/plan/filestore"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/store/filetarget"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

type testRevisionValidator struct{}

func (testRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
}

func TestOpenRepositoriesWithLockLeavesOwnershipWithApp(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-external-lock"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := OpenRepositoriesWithLock(root, credential.NewSealer(envelope), lock)
	if err != nil {
		_ = lock.Close()
		t.Fatalf("open with App-owned process lock: %v", err)
	}
	if err := graph.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fileprocesslock.Open(root); !errors.Is(err, fileprocesslock.ErrAlreadyHeld) {
		t.Fatalf("graph shutdown released App-owned lock prematurely: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatalf("App shutdown did not release root lock: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRepositoriesWithLockRejectsWrongOrReleasedLock(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-invalid-lock"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	other := t.TempDir()
	lock, err := fileprocesslock.Open(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepositoriesWithLock(root, credential.NewSealer(envelope), lock); err == nil {
		t.Fatal("accepted a process lock for a different data root")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepositoriesWithLock(other, credential.NewSealer(envelope), lock); err == nil {
		t.Fatal("accepted a released process lock")
	}
}

func TestOpenInjectsOneCoordinatorIntoEveryRepository(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	store, err := Open(root, credential.NewSealer(envelope), testRevisionValidator{}, time.Now)
	if err != nil {
		t.Fatalf("open Phase 3 File graph: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if store.Coord == nil {
		t.Fatal("shared coordinator is nil")
	}
	if store.Runs == nil {
		t.Fatal("durable Run repository is not part of the Phase 3 graph")
	}
	if _, err := os.Stat(filepath.Join(root, "target")); err != nil {
		t.Fatalf("existing target data directory was not opened: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "targets")); !os.IsNotExist(err) {
		t.Fatalf("unexpected parallel target data directory: %v", err)
	}
	want := reflect.ValueOf(store.Coord).UnsafePointer()
	components := []struct {
		name  string
		value any
	}{
		{name: "Target", value: store.Target},
		{name: "Autonomy", value: store.Autonomy},
		{name: "Identity", value: store.Identity},
		{name: "Authorization", value: store.Authorization},
		{name: "Credentials", value: store.Credentials},
		{name: "Plans", value: store.Plans},
		{name: "Runs", value: store.Runs},
		{name: "Budgets", value: store.Budgets},
		{name: "Controls", value: store.Controls},
	}
	for _, component := range components {
		field := reflect.ValueOf(component.value).Elem().FieldByName("coord")
		if !field.IsValid() || field.Kind() != reflect.Pointer || field.IsNil() {
			t.Fatalf("%s has no injected coordinator", component.name)
		}
		if got := field.UnsafePointer(); got != want {
			t.Fatalf("%s does not use the shared coordinator instance", component.name)
		}
	}
}

type blockingRevisionValidator struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (v *blockingRevisionValidator) ValidateRevisionVector(ctx context.Context, _ plan.OwnerScope, _ plan.RevisionVector) error {
	v.once.Do(func() { close(v.entered) })
	select {
	case <-v.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type observedCoordinatorContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func newObservedCoordinatorContext() *observedCoordinatorContext {
	return newObservedCoordinatorContextFrom(context.Background())
}

func newObservedCoordinatorContextFrom(base context.Context) *observedCoordinatorContext {
	return &observedCoordinatorContext{Context: base, entered: make(chan struct{})}
}

func (c *observedCoordinatorContext) Value(key any) any {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Value(key)
}

func validCoordinatorCommit(t *testing.T, now time.Time) plan.CommitRequest {
	t.Helper()
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"a": {Version: 1, Type: actioncatalog.TypeInteger},
		"b": {Version: 1, Type: actioncatalog.TypeString},
	}, Required: []string{"a", "b"}}
	values, inputDigest, err := actioncatalog.NormalizeAndDigest(schema, map[string]any{"a": json.Number("1"), "b": "x"})
	if err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "op.test", Version: 1}, Actions: []plan.ActionInput{{
			Action: plan.ActionRef{ID: "act.test", Version: 1}, SchemaVersion: 1, CanonicalInputs: input, InputDigest: inputDigest,
		}}},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target:         plan.TargetBinding{SnapshotRef: "snap-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities:     []plan.IdentityBinding{{PrincipalRef: "svc-1", PrincipalRevision: 1, CredentialBindingRef: "cred-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "user-1"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:      plan.RevisionVector{FenceDomain: "local", FenceRevision: 1, Items: []plan.Revision{{Domain: "autonomy-policy", Ref: "policy-coordinator", Value: 1}, {Domain: "identity", Ref: "svc-1", Value: 1}, {Domain: "target", Ref: "snap-1", Value: 1}}},
		Policy:         plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals:      plan.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour), ApprovalExpiresAt: now.Add(30 * time.Minute)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: "plan-coordinator", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-coordinator"}
	return plan.CommitRequest{Owner: owner, IdempotencyKey: "coordinator-key", RequestDigest: plan.Digest([]byte("request")), ExpectedRevisions: payload.Revisions, Plan: p, AuditEventID: p.AuditEventID}
}

func TestCommitPlanCoordinatorBlocksEveryTrustedFactsWriter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	validator := &blockingRevisionValidator{entered: make(chan struct{}), release: make(chan struct{})}
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-coordinator-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir(), credential.NewSealer(envelope), validator, func() time.Time { return now })
	if err != nil {
		t.Fatalf("open Phase 3 graph: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	principalForBinding := identitytest.TeamRef("org-1", "team-1", "principal-binding")
	if _, err := store.Identity.Create(context.Background(), identitytest.NewIdentity(principalForBinding)); err != nil {
		t.Fatalf("seed principal for CredentialBinding/Grant: %v", err)
	}
	servicePrincipal := identitytest.ServiceRef("org-1", "service-coordinator")
	if _, err := store.Identity.Create(context.Background(), identitytest.NewIdentity(servicePrincipal)); err != nil {
		t.Fatalf("seed service principal for Delegation: %v", err)
	}

	request := validCoordinatorCommit(t, now)
	if err := store.Coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		revision, err := store.Coord.Current(ctx)
		if err != nil {
			return err
		}
		request.ExpectedRevisions.FenceDomain = "local"
		request.ExpectedRevisions.FenceRevision = revision
		request.Plan.Payload.Revisions = request.ExpectedRevisions
		request.Plan.Digest, err = plan.PayloadDigest(request.Plan.Payload)
		return err
	}); err != nil {
		t.Fatalf("read current fence for commit fixture: %v", err)
	}
	commitDone := make(chan error, 1)
	go func() {
		_, err := store.Plans.CommitPlan(context.Background(), request)
		commitDone <- err
	}()
	<-validator.entered // CommitPlan is inside its trusted-facts boundary while holding Coord.

	type pendingMutation struct {
		name string
		done <-chan error
	}
	startMutation := func(name string, run func(context.Context) error) pendingMutation {
		ctx := newObservedCoordinatorContext()
		done := make(chan error, 1)
		go func() { done <- run(ctx) }()
		<-ctx.entered // The repository reached WithExclusive and is waiting on the same Coord.
		return pendingMutation{name: name, done: done}
	}

	provenance, err := autonomy.NewProvenance("user", "owner", now)
	if err != nil {
		t.Fatal(err)
	}
	policy := autonomy.Policy{
		ID: "policy-coordinator", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	mutations := []pendingMutation{
		startMutation("Target", func(ctx context.Context) error {
			_, err := store.Target.CreateGroup(ctx, targettest.ValidGroup("group-coordinator", target.OrganizationOwner("org-1")))
			return err
		}),
		startMutation("Autonomy", func(ctx context.Context) error { return store.Autonomy.CreatePolicy(ctx, policy) }),
		startMutation("Identity", func(ctx context.Context) error {
			_, err := store.Identity.Create(ctx, identitytest.NewIdentity(identitytest.TeamRef("org-1", "team-1", "principal-coordinator")))
			return err
		}),
		startMutation("CredentialBinding", func(ctx context.Context) error {
			_, err := store.Identity.PutBinding(ctx, identitytest.NewBinding(principalForBinding, "cluster-1"), 0, "mut-binding", "audit-binding")
			return err
		}),
		startMutation("Authorization Grant", func(ctx context.Context) error {
			_, err := store.Authorization.CreateGrant(ctx, authorizationtest.NewGrant(principalForBinding))
			return err
		}),
		startMutation("Authorization Delegation", func(ctx context.Context) error {
			_, err := store.Authorization.CreateDelegation(ctx, authorizationtest.NewDelegation(servicePrincipal, "team-1"))
			return err
		}),
		startMutation("Credential", func(ctx context.Context) error {
			record := credential.Record{
				Meta: credential.Meta{
					Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: "credential-owner"},
					Kind: credential.KindOIDC, Principal: "credential-subject",
				},
				Secret: []byte("credential-secret"),
			}
			_, err := store.Credentials.Put(ctx, record, 0)
			return err
		}),
	}
	for _, mutation := range mutations {
		select {
		case err := <-mutation.done:
			close(validator.release)
			t.Fatalf("%s writer bypassed the CommitPlan coordinator: %v", mutation.name, err)
		default:
		}
	}
	close(validator.release)
	if err := <-commitDone; err != nil {
		t.Fatalf("CommitPlan: %v", err)
	}
	for _, mutation := range mutations {
		if err := <-mutation.done; err != nil {
			t.Errorf("%s mutation after CommitPlan released coordinator: %v", mutation.name, err)
		}
	}
	if err := store.Coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := store.Coord.Current(ctx)
		if err != nil {
			return err
		}
		if got != 10 {
			t.Errorf("durable local fence = %d, want 10 after initial epoch, two seed writes and seven protected mutations", got)
		}
		return nil
	}); err != nil {
		t.Errorf("read durable local fence: %v", err)
	}
}

type blockingAtomicFS struct {
	atomicfile.OS
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (fs *blockingAtomicFS) CreateTemp(dir string) (atomicfile.TempFile, error) {
	fs.once.Do(func() {
		close(fs.entered)
		<-fs.release
	})
	return fs.OS.CreateTemp(dir)
}

type readAutonomyRevisionValidator struct {
	path        string
	gotRevision uint64
}

func (v *readAutonomyRevisionValidator) ValidateRevisionVector(_ context.Context, _ plan.OwnerScope, expected plan.RevisionVector) error {
	found := false
	for _, item := range expected.Items {
		if item.Domain == "autonomy-policy" && item.Ref == "policy-coordinator" && item.Value == 1 {
			found = true
		}
	}
	if !found {
		return plan.ErrConflict
	}
	raw, err := os.ReadFile(v.path)
	if err != nil {
		return err
	}
	var doc struct {
		Policies [][]autonomy.Policy `json:"policies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	for _, history := range doc.Policies {
		if len(history) > 0 && history[len(history)-1].ID == "policy-coordinator" {
			v.gotRevision = history[len(history)-1].Revision
			if v.gotRevision != 1 {
				return plan.ErrConflict
			}
			return nil
		}
	}
	return plan.ErrConflict
}

func TestAutonomyMutationCoordinatorBlocksCommitPlanUntilDurableWrite(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	coord := revisioncoord.New()
	fs := &blockingAtomicFS{entered: make(chan struct{}), release: make(chan struct{})}
	autonomyStore, err := autonomyrepo.OpenFile(filepath.Join(root, "autonomy"), autonomyrepo.WithRevisionCoordinator(coord), autonomyrepo.WithFS(fs))
	if err != nil {
		t.Fatalf("open autonomy repository: %v", err)
	}
	validator := &readAutonomyRevisionValidator{path: filepath.Join(root, "autonomy", "autonomy.json")}
	plans, err := planfile.Open(filepath.Join(root, "plans"), coord, validator, planfile.Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("open Plan repository: %v", err)
	}
	// The same production repository implementations and exact shared coordinator are
	// used by phase3file.Open; this focused graph adds only a deterministic FS pause.
	_ = &Store{Coord: coord, Autonomy: autonomyStore, Plans: plans}

	provenance, err := autonomy.NewProvenance("user", "owner", now)
	if err != nil {
		t.Fatal(err)
	}
	policy := autonomy.Policy{
		ID: "policy-coordinator", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	mutationDone := make(chan error, 1)
	go func() { mutationDone <- autonomyStore.CreatePolicy(context.Background(), policy) }()
	<-fs.entered // The real mutation has acquired Coord and reached its durable temp-file write.

	commitCtx := newObservedCoordinatorContext()
	request := validCoordinatorCommit(t, now)
	commitDone := make(chan error, 1)
	go func() {
		_, err := plans.CommitPlan(commitCtx, request)
		commitDone <- err
	}()
	<-commitCtx.entered // CommitPlan is waiting for the mutation to release Coord.
	select {
	case err := <-commitDone:
		close(fs.release)
		t.Fatalf("CommitPlan passed the mutation's protected durable write: %v", err)
	default:
	}
	close(fs.release)
	if err := <-mutationDone; err != nil {
		t.Fatalf("Autonomy mutation: %v", err)
	}
	if err := <-commitDone; err != nil {
		t.Fatalf("CommitPlan after mutation: %v", err)
	}
	if validator.gotRevision != 1 {
		t.Fatalf("CommitPlan observed autonomy revision %d, want the durable revision 1", validator.gotRevision)
	}
}

func TestWriterCancellationWhileWaitingForCommitPlanCoordinator(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	validator := &blockingRevisionValidator{entered: make(chan struct{}), release: make(chan struct{})}
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-cancel-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir(), credential.NewSealer(envelope), validator, func() time.Time { return now })
	if err != nil {
		t.Fatalf("open Phase 3 graph: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	request := validCoordinatorCommit(t, now)
	commitDone := make(chan error, 1)
	go func() {
		_, err := store.Plans.CommitPlan(context.Background(), request)
		commitDone <- err
	}()
	<-validator.entered

	base, cancel := context.WithCancel(context.Background())
	observed := newObservedCoordinatorContextFrom(base)
	provenance, err := autonomy.NewProvenance("user", "owner", now)
	if err != nil {
		t.Fatal(err)
	}
	policy := autonomy.Policy{
		ID: "policy-cancelled", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	mutationDone := make(chan error, 1)
	go func() { mutationDone <- store.Autonomy.CreatePolicy(observed, policy) }()
	<-observed.entered
	cancel()
	mutationErr := <-mutationDone
	close(validator.release)
	if err := <-commitDone; err != nil {
		t.Fatalf("CommitPlan after cancellation: %v", err)
	}
	if !errors.Is(mutationErr, autonomy.ErrUnavailable) {
		t.Fatalf("waiting writer cancellation = %v, want autonomy.ErrUnavailable", mutationErr)
	}
	if _, err := store.Autonomy.GetPolicy(context.Background(), policy.Owner, policy.ID); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatalf("cancelled mutation changed durable state: %v", err)
	}
}

func TestIncompleteRevisionCoordinatorWiringFailsClosed(t *testing.T) {
	ctx := context.Background()
	provenance, err := autonomy.NewProvenance("user", "owner", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	policy := autonomy.Policy{
		ID: "policy-no-coordinator", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision:    1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	targetStore, err := filetarget.Open(t.TempDir(), filetarget.WithRevisionCoordinator(nil))
	if err != nil {
		t.Fatalf("open Target store: %v", err)
	}
	if _, err := targetStore.CreateGroup(ctx, targettest.ValidGroup("no-coordinator", target.OrganizationOwner("org-1"))); err == nil {
		t.Fatalf("Target without coordinator = %v, want fail closed", err)
	}
	autonomyStore, err := autonomyrepo.OpenFile(t.TempDir(), autonomyrepo.WithRevisionCoordinator(nil))
	if err != nil {
		t.Fatalf("open Autonomy store: %v", err)
	}
	if err := autonomyStore.CreatePolicy(ctx, policy); err == nil {
		t.Fatalf("Autonomy without coordinator = %v, want fail closed", err)
	}
	identityStore, err := identity.OpenFile(t.TempDir(), identity.WithRevisionCoordinator(nil))
	if err != nil {
		t.Fatalf("open Identity store: %v", err)
	}
	if _, err := identityStore.Create(ctx, identitytest.NewIdentity(identitytest.TeamRef("org-1", "team-1", "no-coordinator"))); err == nil {
		t.Fatalf("Identity without coordinator = %v, want fail closed", err)
	}
	authorizationStore, err := authorization.OpenFile(t.TempDir(), authorization.WithRevisionCoordinator(nil))
	if err != nil {
		t.Fatalf("open Authorization store: %v", err)
	}
	if _, err := authorizationStore.CreateGrant(ctx, authorizationtest.NewGrant(authorizationtest.TeamPrincipal("org-1", "team-1", "no-coordinator"))); err == nil {
		t.Fatalf("Authorization without coordinator = %v, want fail closed", err)
	}
	if _, err := planfile.Open(t.TempDir(), nil, testRevisionValidator{}, planfile.Options{}); err == nil {
		t.Fatalf("Plan store without coordinator = %v, want fail closed", err)
	}
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-no-coordinator-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	credentialStore, err := credentialfile.New(t.TempDir(), credential.NewSealer(envelope), credentialfile.WithRevisionCoordinator(nil))
	if err != nil {
		t.Fatalf("open Credential store: %v", err)
	}
	record := credential.Record{Meta: credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: "credential-owner"},
		Kind: credential.KindOIDC, Principal: "credential-subject",
	}, Secret: []byte("credential-secret")}
	if _, err := credentialStore.Put(ctx, record, 0); err == nil {
		t.Fatalf("Credential store without coordinator = %v, want fail closed", err)
	}
}

func TestOpenRepositoriesStagesPlanPersistenceUntilValidatorExists(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-staged-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}

	store, err := OpenRepositories(t.TempDir(), credential.NewSealer(envelope))
	if err != nil {
		t.Fatalf("open domain repositories: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if store.Plans != nil {
		t.Fatal("Plan persistence must not open before the trusted validator exists")
	}
	coord := store.Coord
	if err := store.OpenPlans(testRevisionValidator{}, time.Now); err != nil {
		t.Fatalf("open Plan persistence: %v", err)
	}
	if store.Plans == nil || store.Coord != coord {
		t.Fatal("Plan persistence was not attached to the original graph")
	}
	if err := store.OpenPlans(testRevisionValidator{}, time.Now); err == nil {
		t.Fatal("Plan persistence must only be attached once")
	}
}

func TestFileGraphOwnsRootExclusivelyUntilClose(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-exclusive"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	first, err := OpenRepositories(root, credential.NewSealer(envelope))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepositories(root, credential.NewSealer(envelope)); err == nil {
		t.Fatal("second File graph opened the same data root")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close must be idempotent: %v", err)
	}
	second, err := OpenRepositories(root, credential.NewSealer(envelope))
	if err != nil {
		t.Fatalf("open after orderly shutdown: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFileGraphStartupFailureReleasesProcessLock(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-startup-failure"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "target"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepositories(root, credential.NewSealer(envelope)); err == nil {
		t.Fatal("startup unexpectedly succeeded with an invalid target path")
	}
	if err := os.Remove(filepath.Join(root, "target")); err != nil {
		t.Fatal(err)
	}
	graph, err := OpenRepositories(root, credential.NewSealer(envelope))
	if err != nil {
		t.Fatalf("process lock leaked after partial startup failure: %v", err)
	}
	if err := graph.Close(); err != nil {
		t.Fatal(err)
	}
}
