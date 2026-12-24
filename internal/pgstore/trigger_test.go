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
	"github.com/24DSO-lab/kubron/internal/target"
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
		TargetBindings: map[string]trigger.TargetBinding{
			"external/deployment/42": {SnapshotRef: "snapshot-" + id},
		},
		MaxEventAge: time.Hour, RateLimitPerMinute: rate, State: trigger.SourceEnabled,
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
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()

	var organizationB string
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO organizations (name) VALUES ($1) RETURNING id`,
		"trigger-tenant-b").Scan(&organizationB); err != nil {
		t.Fatalf("create second organization: %v", err)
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

func TestPostgresTriggerPendingScannerReturnsAcceptedAndExpiredLeasesOnly(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	source, actor := pgTriggerSource(t, s, "trigger-source-pending-scan", 10)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	event := pgTriggerEvent(source, "trigger-event-pending-scan", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	accepted, err := backend.Accept(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	status, err := backend.GetReceiptByID(ctx, source.OrganizationID, accepted.ID)
	if err != nil || status.ID != accepted.ID || status.State != trigger.ReceiptAccepted {
		t.Fatalf("tenant receipt status lookup: %+v %v", status, err)
	}
	if _, err := backend.GetReceiptByID(ctx, "another-org", accepted.ID); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("cross-tenant receipt status lookup = %v, want not found", err)
	}
	pending, err := backend.ListPending(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].State != trigger.ReceiptAccepted {
		t.Fatalf("accepted pending scan: %+v %v", pending, err)
	}
	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 25*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	pending, err = backend.ListPending(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("active lease was listed as pending: %+v %v", pending, err)
	}
	time.Sleep(time.Until(claimed.LeaseUntil.Add(10 * time.Millisecond)))
	pending, err = backend.ListPending(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].State != trigger.ReceiptProcessing {
		t.Fatalf("expired lease was not listed for reclaim: %+v %v", pending, err)
	}
	reclaimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", time.Minute)
	if err != nil || reclaimed.FencingEpoch != 2 {
		t.Fatalf("expired lease reclaim: %+v %v", reclaimed, err)
	}
	if _, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", 2,
		"plan-pending", "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "run-pending"); err != nil {
		t.Fatal(err)
	}
	status, err = backend.GetReceiptByID(ctx, source.OrganizationID, accepted.ID)
	if err != nil || status.State != trigger.ReceiptCompleted || status.PlanID != "plan-pending" || status.RunID != "run-pending" {
		t.Fatalf("completed receipt status lookup: %+v %v", status, err)
	}
	pending, err = backend.ListPending(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("terminal receipt was listed as pending: %+v %v", pending, err)
	}
}

func TestPostgresTriggerManagementCanReadDisabledSources(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	source, actor := pgTriggerSource(t, s, "trigger-source-management", 10)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	ids := target.RandomIDs{}
	mutationID, err := ids.NewID("mutation-disable")
	if err != nil {
		t.Fatal(err)
	}
	auditEventID, err := ids.NewID("audit-disable")
	if err != nil {
		t.Fatal(err)
	}
	source.State = trigger.SourceDisabled
	source.Revision = 2
	source.MutationID = mutationID
	source.LastAuditEventID = auditEventID
	source.UpdatedAt = time.Now().UTC()
	source = pgPutTriggerSource(t, s, source, 1, actor)
	if _, err := s.TriggerBackend().GetSourceByKeyID(ctx, source.KeyID); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("ingress lookup exposed disabled source: %v", err)
	}
	managed, err := s.TriggerBackend().GetSourceForManagement(ctx, source.KeyID)
	if err != nil || managed.State != trigger.SourceDisabled || managed.Revision != 2 {
		t.Fatalf("management lookup failed for disabled source: %+v %v", managed, err)
	}
	listed, err := s.TriggerBackend().ListSources(ctx, 10)
	if err != nil || len(listed) != 1 || listed[0].State != trigger.SourceDisabled {
		t.Fatalf("management list omitted disabled source: %+v %v", listed, err)
	}
}

func TestPostgresTriggerRegistryAndDurableInbox(t *testing.T) {
	t.Parallel()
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
	mappingDigest, digestErr := source.MappingDigest()
	if digestErr != nil || first.SourceRevision != source.Revision || first.MappingDigest != mappingDigest ||
		first.SourcePrincipal != source.Principal || first.SourceMutationID != source.MutationID || first.SourceAuditID != source.LastAuditEventID ||
		first.SourcePrincipalAuditID == "" {
		t.Fatalf("durable receipt lost immutable source provenance: %+v (%v)", first, digestErr)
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

	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 10*time.Second)
	if err != nil || claimed.State != trigger.ReceiptProcessing || claimed.FencingEpoch != 1 {
		t.Fatalf("first Claim: %+v %v", claimed, err)
	}
	processing, err := (&trigger.Ingress{Registry: backend, Inbox: backend}).ProcessingContext(ctx, claimed)
	if err != nil || processing.MappingDigest() != mappingDigest || processing.FencingEpoch() != claimed.FencingEpoch {
		t.Fatalf("recovered processing context: %+v %v", processing, err)
	}
	secondStore := openSecondStore(t, s)
	secondStore.orgID = s.orgID // Open creates a pool only; bind the second replica to the same tenant.
	backend2 := secondStore.TriggerBackend()
	planTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer planTx.Rollback(context.Background())
	if err := backend.ValidateProcessingContextTx(ctx, planTx, processing); err != nil {
		t.Fatalf("transaction-bound context: %v", err)
	}
	takeoverDone := make(chan error, 1)
	go func() {
		_, err := backend2.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-racing", time.Minute)
		takeoverDone <- err
	}()
	select {
	case err := <-takeoverDone:
		t.Fatalf("Claim takeover did not wait for Plan provenance lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := planTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-takeoverDone:
		if !errors.Is(err, trigger.ErrConflict) {
			t.Fatalf("racing Claim after Plan lock returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Claim remained blocked after Plan transaction committed")
	}
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", time.Minute); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("active lease was stolen: %v", err)
	}
	time.Sleep(time.Until(claimed.LeaseUntil.Add(100 * time.Millisecond)))
	if _, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 1, "plan-expired", "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd", "run-expired"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("expired worker completed without a new claimant: %v", err)
	}
	reclaimed, err := backend2.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", time.Minute)
	if err != nil || reclaimed.FencingEpoch != 2 {
		t.Fatalf("expired lease reclaim: %+v %v", reclaimed, err)
	}
	planDigest := "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if _, err := backend.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-a", 1, "plan-pg", planDigest, "run-pg"); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("stale worker completed receipt: %v", err)
	}
	completed, err := backend2.Complete(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-b", 2, "plan-pg", planDigest, "run-pg")
	if err != nil || completed.State != trigger.ReceiptCompleted || completed.FencingEpoch != 2 {
		t.Fatalf("Complete: %+v %v", completed, err)
	}
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-c", time.Minute); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("terminal receipt was reclaimed: %v", err)
	}
}

func TestPostgresTriggerClaimRejectsSourceOrMappingMutationAfterAccept(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	source, actor := pgTriggerSource(t, s, "trigger-source-mutation-after-accept", 10)
	source.TargetBindings = map[string]trigger.TargetBinding{"production": {SnapshotRef: "snapshot-production"}}
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	storedSource, err := backend.GetSourceForManagement(ctx, source.KeyID)
	if err != nil || storedSource.TargetBindings["production"].SnapshotRef != "snapshot-production" {
		t.Fatalf("Source TargetBinding did not survive PostgreSQL persistence: %+v %v", storedSource.TargetBindings, err)
	}
	event := pgTriggerEvent(source, "trigger-event-mutation-after-accept", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	event.TargetReference.Reference = "production"
	if _, err := backend.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-before-mutation", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ingress := &trigger.Ingress{Registry: backend, Inbox: backend}
	processing, err := ingress.ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	validTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.ValidateProcessingContextTx(ctx, validTx, processing); err != nil {
		t.Fatalf("fresh transaction-bound provenance rejected: %v", err)
	}
	if err := validTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	source.Mappings["deployment.changed@1"][0].Version++
	source.TargetBindings["production"] = trigger.TargetBinding{SnapshotRef: "snapshot-replacement"}
	source.Revision++
	source.MutationID = "mutation-map-change"
	source.LastAuditEventID = "audit-map-change"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	source = pgPutTriggerSource(t, s, source, 1, actor)
	staleTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.ValidateProcessingContextTx(ctx, staleTx, processing); !errors.Is(err, trigger.ErrSourceDisabled) {
		_ = staleTx.Rollback(ctx)
		t.Fatalf("transaction-bound Plan check accepted changed Source mappings/TargetBindings: %v", err)
	}
	_ = staleTx.Rollback(ctx)
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-after-mutation", time.Minute); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("Claim accepted an event against changed Source mappings/TargetBindings: %v", err)
	}
	replayed, err := backend.Accept(ctx, event)
	if err != nil || !replayed.Replay || replayed.SourceRevision != 1 || replayed.ID != claimed.ID {
		t.Fatalf("identical retry did not return the original receipt after mapping mutation: %+v %v", replayed, err)
	}
	stored, err := backend.Get(ctx, source.OrganizationID, source.ID, event.TriggerID)
	if err != nil || stored.SourceRevision != 1 || stored.MappingDigest == "" {
		t.Fatalf("original receipt provenance was overwritten: %+v %v", stored, err)
	}
}

func TestPostgresTriggerClaimRejectsDisableOrRevokeAfterAccept(t *testing.T) {
	t.Parallel()
	for _, state := range []trigger.SourceState{trigger.SourceDisabled, trigger.SourceRevoked} {
		t.Run(string(state), func(t *testing.T) {
			s := newTestStore(t, keyString("k1"))
			ctx := context.Background()
			source, actor := pgTriggerSource(t, s, "trigger-source-"+string(state), 10)
			source = pgPutTriggerSource(t, s, source, 0, actor)
			backend := s.TriggerBackend()
			event := pgTriggerEvent(source, "trigger-event-"+string(state), "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			if _, err := backend.Accept(ctx, event); err != nil {
				t.Fatal(err)
			}
			claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-before-state-change", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			processing, err := (&trigger.Ingress{Registry: backend, Inbox: backend}).ProcessingContext(ctx, claimed)
			if err != nil {
				t.Fatal(err)
			}
			source.State = state
			source.Revision++
			source.MutationID = "mutation-" + string(state)
			source.LastAuditEventID = "audit-" + string(state)
			source.UpdatedAt = source.UpdatedAt.Add(time.Second)
			source = pgPutTriggerSource(t, s, source, 1, actor)
			staleTx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := backend.ValidateProcessingContextTx(ctx, staleTx, processing); !errors.Is(err, trigger.ErrSourceDisabled) {
				_ = staleTx.Rollback(ctx)
				t.Fatalf("Plan check accepted %s source: %v", state, err)
			}
			_ = staleTx.Rollback(ctx)
			if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-after-disable", time.Minute); !errors.Is(err, trigger.ErrSourceDisabled) {
				t.Fatalf("Claim accepted disabled/revoked source: %v", err)
			}
			replayed, err := backend.Accept(ctx, event)
			if err != nil || !replayed.Replay || replayed.SourceRevision != 1 {
				t.Fatalf("identical retry did not acknowledge the original receipt after %s: %+v %v", state, replayed, err)
			}
		})
	}
}

func TestPostgresTriggerSourceLifecycleIsAuditedAndRevocationIsTerminal(t *testing.T) {
	t.Parallel()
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
	if _, err := backend.GetSourceByKeyID(context.Background(), source.KeyID); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("ingress lookup of a disabled source: %v; want ErrSourceDisabled", err)
	}
	loaded, err := backend.GetSourceForManagement(context.Background(), source.KeyID)
	if err != nil || loaded.State != trigger.SourceDisabled {
		t.Fatalf("management lookup of a disabled source: %+v %v", loaded, err)
	}

	source.State = trigger.SourceRevoked
	source.Revision = 4
	source.MutationID = "mutation-revoke"
	source.LastAuditEventID = "audit-revoke"
	source.UpdatedAt = source.UpdatedAt.Add(time.Second)
	source = pgPutTriggerSource(t, s, source, 3, actor)
	if _, err := backend.GetSourceForManagement(context.Background(), source.KeyID); err != nil {
		t.Fatalf("revoked source remains readable for management: %v", err)
	}
	if _, err := backend.GetSourceByKeyID(context.Background(), source.KeyID); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("revoked source remained available for ingress: %v", err)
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
	revoked, err := backend.GetSourceByID(context.Background(), source.OrganizationID, source.ID)
	if err != nil || revoked.State != trigger.SourceRevoked {
		t.Fatalf("revoked source did not remain terminal in management readback: %+v %v", revoked, err)
	}
	if _, err := backend.GetSourceByKeyID(context.Background(), source.KeyID); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("revoked source must remain unavailable for ingress: %v", err)
	}
}

func TestPostgresTriggerSourceMutationDigestIsStable(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	var acceptedWindow time.Time
	if err := s.pool.QueryRow(ctx, `SELECT window_start FROM trigger_source_rate_limits WHERE organization_id=$1 AND source_id=$2`,
		s.orgID, source.ID).Scan(&acceptedWindow); err != nil {
		t.Fatalf("read initial quota window: %v", err)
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

	// The quota uses a database fixed-minute window. If the concurrent duplicate
	// deliveries straddle its boundary, one new key is valid in the next window;
	// keep checking distinct keys until one is rejected in its current window.
	for _, triggerID := range []string{"trigger-event-quota-2", "trigger-event-quota-3", "trigger-event-quota-4"} {
		newEvent := pgTriggerEvent(source, triggerID, digest)
		if _, err := backend.Accept(ctx, newEvent); errors.Is(err, trigger.ErrRateLimited) {
			return
		} else if err != nil {
			t.Fatalf("accept distinct event %s: %v", triggerID, err)
		}
		var currentWindow time.Time
		if err := s.pool.QueryRow(ctx, `SELECT window_start FROM trigger_source_rate_limits WHERE organization_id=$1 AND source_id=$2`,
			s.orgID, source.ID).Scan(&currentWindow); err != nil {
			t.Fatalf("read quota window after distinct event %s: %v", triggerID, err)
		}
		if !currentWindow.After(acceptedWindow) {
			t.Fatalf("new event %s exceeded quota in unchanged window %s", triggerID, currentWindow)
		}
		acceptedWindow = currentWindow
	}
	t.Fatalf("new events continued to exceed quota after fixed-window rollover; last window %s", acceptedWindow)
}

func TestPostgresTriggerClaimRejectsPrincipalMutationAfterAccept(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("principal-provenance"))
	ctx := context.Background()
	source, actor := pgTriggerSource(t, s, "trigger-principal-provenance", 10)
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	event := pgTriggerEvent(source, "event-principal-provenance", "sha256:"+strings.Repeat("a", 64))
	if _, err := backend.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-before-principal-change", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ingress := &trigger.Ingress{Registry: backend, Inbox: backend}
	processing, err := ingress.ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatal(err)
	}
	principalTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer principalTx.Rollback(context.Background())
	if err := backend.ValidateProcessingContextTx(ctx, principalTx, processing); err != nil {
		t.Fatalf("fresh principal provenance rejected: %v", err)
	}
	if err := principalTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	principal, err := s.IdentityBackend().Get(ctx, source.Principal)
	if err != nil {
		t.Fatal(err)
	}
	mutationID, auditID := "mutation-principal-change", "audit-principal-change"
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{EventID: auditID, MutationID: mutationID,
		RequestDigest: "sha256:" + strings.Repeat("c", 64), ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: source.OrganizationID,
		Action: "identity.update", ResourceType: "identity", ResourceID: source.Principal.ID, OccurredAt: now}); err != nil {
		t.Fatal(err)
	}
	updated, err := s.IdentityBackend().UpdateDisplayName(ctx, source.Principal, principal.Revision, "changed principal", mutationID, auditID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{EventID: auditID, Result: audit.CriticalSucceeded,
		ResourceRevision: updated.Revision, CompletedAt: now}); err != nil {
		t.Fatal(err)
	}
	staleTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.ValidateProcessingContextTx(ctx, staleTx, processing); !errors.Is(err, trigger.ErrSourceDisabled) {
		_ = staleTx.Rollback(ctx)
		t.Fatalf("transaction-bound Plan check accepted changed principal: %v", err)
	}
	_ = staleTx.Rollback(ctx)
	if _, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-after-principal-change", time.Minute); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("Claim accepted an event after its principal provenance changed: %v", err)
	}
}

// TestPostgresTriggerCriticalOutcomeCannotCrossTenantIntent proves a succeeded
// outcome belonging to another Organization's Critical Intent cannot validate the
// service principal referenced by this tenant's Source.
func TestPostgresTriggerCriticalOutcomeCannotCrossTenantIntent(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("trigger-critical-tenant"))
	ctx := context.Background()
	source, _ := pgTriggerSource(t, s, "trigger-source-critical-tenant", 10)
	var organizationB string
	if err := s.pool.QueryRow(ctx, `INSERT INTO organizations (name) VALUES ($1) RETURNING id`, "trigger-critical-tenant-b").Scan(&organizationB); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	foreignEventID := "audit-foreign-tenant-only"
	foreignRecorder := (&Store{pool: s.pool, keys: s.keys, orgID: organizationB}).CriticalRecorder()
	if err := foreignRecorder.AppendIntent(ctx, audit.CriticalIntent{
		EventID: foreignEventID, MutationID: "mutation-foreign-tenant", RequestDigest: "sha256:" + strings.Repeat("a", 64),
		ActorKind: "user", ActorID: "operator", OrgID: organizationB,
		Action: "identity.create", ResourceType: "identity", ResourceID: "foreign-service", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := foreignRecorder.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: foreignEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// Model a corrupted/stale principal document that points at the foreign event.
	// The tenant-scoped join must still reject it.
	if _, err := s.pool.Exec(ctx, `UPDATE technical_identities
		SET document=jsonb_set(document,'{LastAuditEventID}',to_jsonb($1::text),true)
		WHERE principal_kind='service' AND principal_id=$2 AND org_id=$3 AND team_id=''`,
		foreignEventID, source.Principal.ID, s.orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TriggerBackend().GetPrincipalProvenance(ctx, source.Principal); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("foreign-tenant succeeded outcome validated local principal: %v", err)
	}
}
