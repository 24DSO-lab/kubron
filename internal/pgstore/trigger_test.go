// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type pgTriggerAuthorizer struct{}

func (pgTriggerAuthorizer) AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error {
	return nil
}

// pgRecordIdentityCreateOutcome записывает durable intent и succeeded outcome для create-события
// service-principal. Источник триггеров включается только если аудит создания его принципала
// завершился успешно, а pgTechnicalIdentity создаёт только строку идентичности.
func pgRecordIdentityCreateOutcome(t *testing.T, s *Store, principal identity.Identity, actor identity.ActorRef) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	digest := "sha256:" + strings.Repeat("b", 64)
	if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: principal.LastAuditEventID, MutationID: principal.LastMutationID, RequestDigest: digest,
		ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: principal.Ref.OrgID,
		Action: "identity.create", ResourceType: "identity", ResourceID: principal.Ref.ID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("AppendIntent(identity create): %v", err)
	}
	if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: principal.LastAuditEventID, Result: audit.CriticalSucceeded, ResourceRevision: principal.Revision, CompletedAt: now,
	}); err != nil {
		t.Fatalf("AppendOutcome(identity create): %v", err)
	}
}

func pgTriggerSource(t *testing.T, s *Store, id string, rate int) (trigger.Source, identity.ActorRef) {
	t.Helper()
	principal, actor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-"+id)
	pgRecordIdentityCreateOutcome(t, s, principal, actor)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	source := trigger.Source{
		ID: id, OrganizationID: s.orgID, SourceType: "monitor",
		Principal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: principal.Ref.ID, OrgID: s.orgID}, KeyID: "key-" + id, PublicKey: pub,
		AllowedEvents: []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings:      map[string][]trigger.ActionCandidate{"deployment.changed@1": {{CatalogID: "observe", Version: 1}}},
		MaxEventAge:   time.Hour, RateLimitPerMinute: rate, State: trigger.SourceEnabled,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
		MutationID: "mutation-create-" + id, LastAuditEventID: "audit-create-" + id,
	}
	return source, actor
}

func pgPutTriggerSource(t *testing.T, s *Store, source trigger.Source, expected uint64, actor identity.ActorRef) trigger.Source {
	t.Helper()
	manager := trigger.RegistryManager{
		Authorizer: pgTriggerAuthorizer{}, Repository: s.TriggerBackend(), Audit: s.CriticalRecorder(),
	}
	got, err := manager.Put(context.Background(), source, expected, actor, source.MutationID, source.LastAuditEventID)
	if err != nil {
		t.Fatalf("RegistryManager.Put: %v", err)
	}
	return got
}

func pgTriggerEvent(source trigger.Source, triggerID, digest string) trigger.Trigger {
	now := time.Now().UTC()
	return trigger.Trigger{
		SourceID: source.ID, SourceType: source.SourceType, OrganizationID: source.OrganizationID,
		TriggerID: triggerID, EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: now, TargetReference: trigger.TargetReference{Reference: "external/deployment/42"},
		CorrelationID: "correlation-" + triggerID, PayloadDigest: digest,
		SourceRevision: source.Revision, KeyID: source.KeyID, AuthenticatedAt: now,
	}
}

func TestPostgresTriggerKeyLookupIsTenantScoped(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()

	var organizationB string
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO organizations (name) VALUES ($1) RETURNING id`,
		"trigger-tenant-b").Scan(&organizationB); err != nil {
		t.Fatalf("create second organization: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO organization_revision_fences (organization_id, revision) VALUES ($1, 1)
	`, organizationB); err != nil {
		t.Fatalf("create second organization revision fence: %v", err)
	}

	// Both backends share the real PostgreSQL pool but carry independent tenant scopes.
	otherStore := &Store{pool: s.pool, keys: s.keys, orgID: organizationB}
	source, actor := pgTriggerSource(t, otherStore, "trigger-source-tenant-b", 10)
	source = pgPutTriggerSource(t, otherStore, source, 0, actor)

	backendA := s.TriggerBackend()
	backendB := otherStore.TriggerBackend()
	if got, err := backendA.GetSourceByKeyID(ctx, source.KeyID); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("tenant A lookup of tenant B KeyID returned %+v, %v; want not found", got, err)
	}
	if got, err := backendB.GetSourceByKeyID(ctx, source.KeyID); err != nil || got.ID != source.ID ||
		got.OrganizationID != organizationB || got.KeyID != source.KeyID {
		t.Fatalf("tenant B could not read its own source: %+v, %v", got, err)
	}
	if got, err := backendA.GetSourceByKeyID(ctx, "key-unknown-trigger-source"); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("unknown KeyID returned %+v, %v; want not found", got, err)
	}

	// A database/pool failure must not be collapsed into ErrNotFound.
	s.pool.Close()
	if got, err := backendA.GetSourceByKeyID(ctx, source.KeyID); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("closed PostgreSQL pool returned %+v, %v; want unavailable", got, err)
	}
}

func TestPostgresTriggerRegistryAndDurableInbox(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	source, actor := pgTriggerSource(t, s, "trigger-source-pg", 100)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()

	loaded, err := backend.GetSourceByKeyID(ctx, source.KeyID)
	if err != nil || loaded.ID != source.ID || loaded.Principal != source.Principal {
		t.Fatalf("GetSourceByKeyID: %+v %v", loaded, err)
	}
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	event := pgTriggerEvent(source, "trigger-event-pg", digest)
	first, err := backend.Accept(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := backend.Accept(ctx, event)
	if err != nil || !duplicate.Replay || duplicate.ID != first.ID {
		t.Fatalf("identical duplicate: %+v %v", duplicate, err)
	}
	lookup, err := backend.Lookup(ctx, event)
	if err != nil || !lookup.Replay || lookup.ID != first.ID {
		t.Fatalf("authenticated receipt lookup: %+v %v", lookup, err)
	}
	conflict := event
	conflict.TargetReference.Reference = "different-target"
	conflict.PayloadDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, err := backend.Accept(ctx, conflict); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("same tenant key with changed digest = %v, want conflict", err)
	}
	if _, err := backend.Get(ctx, "another-org", source.ID, event.TriggerID); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("cross-tenant receipt read = %v, want not found", err)
	}

	// Concurrent writers contend on the unique tenant-scoped key and all observe one receipt.
	concurrent := pgTriggerEvent(source, "trigger-event-concurrent", digest)
	const writers = 12
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	receiptIDs := make(chan string, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := backend.Accept(ctx, concurrent)
			if err != nil {
				errs <- err
				return
			}
			receiptIDs <- got.ID
		}()
	}
	wg.Wait()
	close(errs)
	close(receiptIDs)
	for err := range errs {
		t.Errorf("concurrent inbox insert: %v", err)
	}
	var receiptID string
	for id := range receiptIDs {
		if receiptID == "" {
			receiptID = id
		} else if receiptID != id {
			t.Fatalf("competing receipts: %s / %s", receiptID, id)
		}
	}

	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", time.Second)
	if err != nil || claimed.State != trigger.ReceiptProcessing || claimed.FencingEpoch != 1 {
		t.Fatalf("first Claim: %+v %v", claimed, err)
	}
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", time.Minute); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("active lease was stolen: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 1, "plan-expired", "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", "run-expired"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("expired worker completed without a new claimant: %v", err)
	}
	reclaimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", time.Minute)
	if err != nil || reclaimed.FencingEpoch != 2 {
		t.Fatalf("expired lease reclaim: %+v %v", reclaimed, err)
	}
	planDigest := "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if _, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 1, "plan-pg", planDigest, "run-pg"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("stale worker completed receipt: %v", err)
	}
	completed, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", 2, "plan-pg", planDigest, "run-pg")
	if err != nil || completed.State != trigger.ReceiptCompleted || completed.FencingEpoch != 2 {
		t.Fatalf("Complete: %+v %v", completed, err)
	}
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-c", time.Minute); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("terminal receipt was reclaimed: %v", err)
	}
}

func TestPostgresTriggerSourceLifecycleIsAuditedAndRevocationIsTerminal(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	source, actor := pgTriggerSource(t, s, "trigger-source-life", 10)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()

	oldKeyID := source.KeyID
	newPublicKey, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	source.KeyID = "key-rotated-" + source.ID
	source.PublicKey = newPublicKey
	source.Revision = 2
	source.MutationID = "mutation-rotate"
	source.LastAuditEventID = "audit-rotate"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	source = pgPutTriggerSource(t, s, source, 1, actor)
	if _, err := backend.GetSourceByKeyID(context.Background(), oldKeyID); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("old signing key remained active after rotation: %v", err)
	}
	if _, err := backend.GetSourceByKeyID(context.Background(), source.KeyID); err != nil {
		t.Fatalf("rotated signing key was not registered: %v", err)
	}

	source.State = trigger.SourceDisabled
	source.Revision = 3
	source.MutationID = "mutation-disable"
	source.LastAuditEventID = "audit-disable"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	source = pgPutTriggerSource(t, s, source, 2, actor)
	loaded, err := backend.GetSourceByKeyID(context.Background(), source.KeyID)
	if err != nil || loaded.State != trigger.SourceDisabled {
		t.Fatalf("disabled source lookup: %+v %v", loaded, err)
	}

	source.State = trigger.SourceRevoked
	source.Revision = 4
	source.MutationID = "mutation-revoke"
	source.LastAuditEventID = "audit-revoke"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	source = pgPutTriggerSource(t, s, source, 3, actor)
	if _, err := backend.GetSourceByKeyID(context.Background(), source.KeyID); err != nil {
		t.Fatalf("revoked source remains readable for fail-closed rejection: %v", err)
	}

	source.State = trigger.SourceEnabled
	source.Revision = 5
	source.MutationID = "mutation-unrevoke"
	source.LastAuditEventID = "audit-unrevoke"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	manager := trigger.RegistryManager{Authorizer: pgTriggerAuthorizer{}, Repository: backend, Audit: s.CriticalRecorder()}
	if _, err := manager.Put(context.Background(), source, 4, actor, source.MutationID, source.LastAuditEventID); err == nil {
		t.Fatal("revoked source was re-enabled")
	}
	revoked, err := backend.GetSourceByKeyID(context.Background(), source.KeyID)
	if err != nil || revoked.State != trigger.SourceRevoked {
		t.Fatalf("revoked source did not remain terminal: %+v %v", revoked, err)
	}
}

func TestPostgresTriggerSourceMutationDigestIsStable(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	source, _ := pgTriggerSource(t, s, "trigger-source-digest", 10)
	a, err := trigger.MutationDigest(source)
	if err != nil {
		t.Fatal(err)
	}
	b, err := trigger.MutationDigest(source)
	if err != nil || a != b || !trigger.ValidDigest(a) {
		t.Fatalf("mutation digest: %q %q %v", a, b, err)
	}
	source.Mappings["deployment.changed@1"][0].CatalogID = "changed"
	c, err := trigger.MutationDigest(source)
	if err != nil || c == a {
		t.Fatal("mapping change was not bound into audit digest")
	}
	if !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("unexpected digest format: %s", a)
	}
}

func TestPostgresTriggerQuotaCountsOnlyNewInboxKeys(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	source, actor := pgTriggerSource(t, s, "trigger-source-quota", 1)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	ctx := context.Background()
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	event := pgTriggerEvent(source, "trigger-event-quota", digest)
	first, err := backend.Accept(ctx, event)
	if err != nil {
		t.Fatal(err)
	}

	const duplicates = 8
	var wg sync.WaitGroup
	errs := make(chan error, duplicates)
	ids := make(chan string, duplicates)
	for i := 0; i < duplicates; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := backend.Accept(ctx, event)
			if err != nil {
				errs <- err
				return
			}
			ids <- got.ID
		}()
	}
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		t.Errorf("duplicate delivery consumed quota: %v", err)
	}
	for id := range ids {
		if id != first.ID {
			t.Fatalf("duplicate receipt changed: %s", id)
		}
	}

	newEvent := pgTriggerEvent(source, "trigger-event-quota-2", digest)
	if _, err := backend.Accept(ctx, newEvent); !errors.Is(err, trigger.ErrRateLimited) {
		t.Fatalf("new event exceeded quota: %v", err)
	}
}
