// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package phase3file

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/authorization/authorizationtest"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity/identitytest"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

type testRevisionValidator struct{}

func (testRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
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
	store, err := Open(t.TempDir(), credential.NewSealer(envelope), testRevisionValidator{}, time.Now)
	if err != nil {
		t.Fatalf("open Phase 3 File graph: %v", err)
	}
	if store.Coord == nil {
		t.Fatal("shared coordinator is nil")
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
	return &observedCoordinatorContext{Context: context.Background(), entered: make(chan struct{})}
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
		Target: plan.TargetBinding{SnapshotRef: "snap-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities: []plan.IdentityBinding{{PrincipalRef: "svc-1", PrincipalRevision: 1, CredentialBindingRef: "cred-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance: plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "user-1"}, TriggerKind: "manual", CreatedAt: now},
		Revisions: plan.RevisionVector{FenceDomain: "org", FenceRevision: 1, Items: []plan.Revision{{Domain: "identity", Ref: "svc-1", Value: 1}, {Domain: "target", Ref: "snap-1", Value: 1}}},
		Policy: plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals: plan.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Expiry: plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour), ApprovalExpiresAt: now.Add(30 * time.Minute)},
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

	commitDone := make(chan error, 1)
	go func() {
		_, err := store.Plans.CommitPlan(context.Background(), validCoordinatorCommit(t, now))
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
		Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, AllowedActions: []autonomy.ActionRef{}, MaxRisk: 10},
		Revision: 1, Lifecycle: autonomy.Active, Provenance: provenance,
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
		startMutation("Authorization", func(ctx context.Context) error {
			_, err := store.Authorization.CreateGrant(ctx, authorizationtest.NewGrant(authorizationtest.TeamPrincipal("org-1", "team-1", "principal-coordinator")))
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
}
