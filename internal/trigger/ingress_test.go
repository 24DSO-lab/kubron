// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
)

type testRegistry struct {
	source           Source
	principalAuditID string
}

func (r testRegistry) GetSourceByKeyID(_ context.Context, key string) (Source, error) {
	if key != r.source.KeyID {
		return Source{}, ErrNotFound
	}
	return r.source, nil
}

func (r testRegistry) GetPrincipalProvenance(_ context.Context, ref identity.PrincipalRef) (PrincipalProvenance, error) {
	if ref != r.source.Principal {
		return PrincipalProvenance{}, ErrSourceDisabled
	}
	auditID := r.principalAuditID
	if auditID == "" {
		auditID = "principal-audit"
	}
	return PrincipalProvenance{State: identity.IdentityActive, AuditEventID: auditID}, nil
}

type testInbox struct {
	mu               sync.Mutex
	rows             map[string]Receipt
	source           Source
	principalAuditID string
	ambiguous        bool
}

func (i *testInbox) Accept(_ context.Context, event Trigger) (Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := event.OrganizationID + "/" + event.SourceID + "/" + event.TriggerID
	if old, ok := i.rows[key]; ok {
		if old.PayloadDigest != event.PayloadDigest {
			return Receipt{}, ErrConflict
		}
		old.Replay = true
		return old, nil
	}
	digest, err := i.source.MappingDigest()
	if err != nil {
		return Receipt{}, ErrInvalid
	}
	principalAuditID := i.principalAuditID
	if principalAuditID == "" {
		principalAuditID = "principal-audit"
	}
	got := Receipt{
		SourceType: event.SourceType, KeyID: event.KeyID, SourceRevision: event.SourceRevision, MappingDigest: digest,
		SourcePrincipal: i.source.Principal, SourceMutationID: i.source.MutationID, SourceAuditID: i.source.LastAuditEventID,
		SourcePrincipalAuditID: principalAuditID, EventType: event.EventType, EventVersion: event.EventVersion,
		ObservedAt: event.ObservedAt, TargetReference: event.TargetReference, CorrelationID: event.CorrelationID,
		ID: ReceiptID(event.OrganizationID, event.SourceID, event.TriggerID), OrganizationID: event.OrganizationID,
		SourceID: event.SourceID, TriggerID: event.TriggerID, PayloadDigest: event.PayloadDigest,
		State: ReceiptAccepted, CreatedAt: event.AuthenticatedAt, UpdatedAt: event.AuthenticatedAt,
	}
	i.rows[key] = got
	if i.ambiguous {
		i.ambiguous = false
		return Receipt{}, ErrUnavailable
	}
	return got, nil
}
func (i *testInbox) Get(_ context.Context, org, source, id string) (Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	got, ok := i.rows[org+"/"+source+"/"+id]
	if !ok {
		return Receipt{}, ErrNotFound
	}
	return got, nil
}
func (i *testInbox) Lookup(ctx context.Context, event Trigger) (Receipt, error) {
	got, err := i.Get(ctx, event.OrganizationID, event.SourceID, event.TriggerID)
	if err != nil {
		return Receipt{}, err
	}
	if got.PayloadDigest != event.PayloadDigest {
		return Receipt{}, ErrConflict
	}
	return got, nil
}

func (i *testInbox) ListPending(_ context.Context, limit int) ([]Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	now := time.Now().UTC()
	out := make([]Receipt, 0, limit)
	for _, receipt := range i.rows {
		if receipt.State == ReceiptAccepted || (receipt.State == ReceiptProcessing && !receipt.LeaseUntil.After(now)) {
			out = append(out, receipt)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (i *testInbox) Claim(_ context.Context, org, source, id, worker string, lease time.Duration) (Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	got, ok := i.rows[org+"/"+source+"/"+id]
	if !ok {
		return Receipt{}, ErrNotFound
	}
	now := time.Now().UTC()
	if got.State != ReceiptAccepted && !(got.State == ReceiptProcessing && !got.LeaseUntil.After(now)) {
		return Receipt{}, ErrConflict
	}
	got.State = ReceiptProcessing
	got.LeaseOwner = worker
	got.LeaseUntil = now.Add(lease)
	got.FencingEpoch++
	got.UpdatedAt = now
	i.rows[org+"/"+source+"/"+id] = got
	return got, nil
}
func (i *testInbox) Complete(_ context.Context, org, source, id, worker string, epoch uint64, planID, digest, runID string) (Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := org + "/" + source + "/" + id
	got, ok := i.rows[key]
	if !ok {
		return Receipt{}, ErrNotFound
	}
	if got.State == ReceiptCompleted && got.PlanID == planID && got.PlanDigest == digest && got.RunID == runID {
		return got, nil
	}
	if got.State != ReceiptProcessing || got.LeaseOwner != worker || got.FencingEpoch != epoch {
		return Receipt{}, ErrConflict
	}
	got.State = ReceiptCompleted
	got.PlanID = planID
	got.PlanDigest = digest
	got.RunID = runID
	got.LeaseOwner = ""
	got.LeaseUntil = time.Time{}
	i.rows[key] = got
	return got, nil
}
func (i *testInbox) Reject(_ context.Context, org, source, id, worker string, epoch uint64, reason string) (Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := org + "/" + source + "/" + id
	got, ok := i.rows[key]
	if !ok {
		return Receipt{}, ErrNotFound
	}
	if got.State != ReceiptProcessing || got.LeaseOwner != worker || got.FencingEpoch != epoch {
		return Receipt{}, ErrConflict
	}
	got.State = ReceiptRejected
	got.ReasonCode = reason
	got.LeaseOwner = ""
	got.LeaseUntil = time.Time{}
	i.rows[key] = got
	return got, nil
}

func fixture(t *testing.T, now time.Time) (*Ingress, ed25519.PrivateKey, Envelope, *testInbox) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	source := Source{ID: "source-1", OrganizationID: "org-1", SourceType: "monitor",
		Principal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc-1", OrgID: "org-1"},
		KeyID:     "key-1", PublicKey: pub, AllowedEvents: []EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings:    map[string][]ActionCandidate{"deployment.changed@1": {{CatalogID: "observe", Version: 1}}},
		MaxEventAge: time.Hour, RateLimitPerMinute: 60, State: SourceEnabled, Revision: 1, MutationID: "mutation-1", LastAuditEventID: "audit-1", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)}
	inbox := &testInbox{rows: map[string]Receipt{}, source: source, principalAuditID: "principal-audit"}
	ingress := &Ingress{Registry: testRegistry{source: source}, Inbox: inbox, Now: func() time.Time { return now }}
	env := Envelope{ProtocolVersion: ProtocolVersion, KeyID: "key-1", SourceID: "source-1", OrganizationID: "org-1",
		TriggerID: "event-1", EventType: "deployment.changed", EventVersion: "1", ObservedAt: now.Add(-time.Second).UTC(),
		TargetReference: TargetReference{Reference: "external/deployment/42"}, CorrelationID: "corr-1"}
	env.PayloadDigest = canonicalDigest(env)
	env.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, signingBytes(env)))
	return ingress, priv, env, inbox
}

func TestIngressAcceptAndIdempotentDuplicate(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	raw, _ := json.Marshal(env)
	first, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if first.Receipt.ID != second.Receipt.ID || first.Receipt.PayloadDigest != second.Receipt.PayloadDigest || !second.Replay {
		t.Fatal("duplicate did not return the original durable receipt")
	}
}

func TestIngressRejectsTamperingAndStaleEvents(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, stalePriv, env, _ := fixture(t, now)
	env.TargetReference.Reference = "other-target"
	raw, _ := json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered message: got %v", err)
	}
	stale := env
	stale.ObservedAt = now.Add(-2 * time.Hour)
	stale.PayloadDigest = canonicalDigest(stale)
	stale.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(stalePriv, signingBytes(stale)))
	raw, _ = json.Marshal(stale)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrStale) {
		t.Fatalf("stale message: got %v", err)
	}
}

func TestIngressRejectsDuplicateAndUnknownJSONFields(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	raw, _ := json.Marshal(env)
	duplicate := append([]byte(`{"protocolVersion":"bad",`), raw[1:]...)
	if _, err := ingress.Accept(context.Background(), duplicate); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate key: got %v", err)
	}
	unknown := append(raw[:len(raw)-1], []byte(`,"actionId":"arbitrary"}`)...)
	if _, err := ingress.Accept(context.Background(), unknown); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown field: got %v", err)
	}
	alias := append(raw[:len(raw)-1], []byte(`,"ProtocolVersion":"kubron-trigger-v1"}`)...)
	if _, err := ingress.Accept(context.Background(), alias); !errors.Is(err, ErrInvalid) {
		t.Fatalf("case-insensitive field alias: got %v", err)
	}
}

func TestIngressRejectsSourceSpoofingAndBadSignature(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	env.SourceID = "another-source"
	env.PayloadDigest = canonicalDigest(env)
	raw, _ := json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("spoofed source: got %v", err)
	}
	_, _, env, _ = fixture(t, now)
	env.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	raw, _ = json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("bad signature: got %v", err)
	}
}

func TestCanonicalDigestBindsTargetAndTenant(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	_, _, a, _ := fixture(t, now)
	b := a
	b.TargetReference.Reference = "other"
	if canonicalDigest(a) == canonicalDigest(b) {
		t.Fatal("target reference is not digest-bound")
	}
	b = a
	b.OrganizationID = "other-org"
	if canonicalDigest(a) == canonicalDigest(b) {
		t.Fatal("tenant is not digest-bound")
	}
}

func TestIngressRejectsDisabledSourceAndDigestConflict(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, priv, env, inbox := fixture(t, now)
	raw, _ := json.Marshal(env)
	registry := ingress.Registry.(testRegistry)
	registry.source.State = SourceDisabled
	ingress.Registry = registry
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrSourceDisabled) {
		t.Fatalf("disabled source: got %v", err)
	}
	registry.source.State = SourceRevoked
	ingress.Registry = registry
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrSourceDisabled) {
		t.Fatalf("revoked source: got %v", err)
	}
	registry.source.State = SourceEnabled
	ingress.Registry = registry
	changed := env
	changed.TargetReference.Reference = "changed-target"
	changed.PayloadDigest = canonicalDigest(changed)
	changed.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, signingBytes(changed)))
	raw, _ = json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	registry.source.State = SourceRevoked
	ingress.Registry = registry
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrSourceDisabled) {
		t.Fatalf("revoked source replayed an existing receipt: %v", err)
	}
	registry.source.State = SourceEnabled
	ingress.Registry = registry
	raw, _ = json.Marshal(changed)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrConflict) {
		t.Fatalf("same key with different digest: got %v", err)
	}
	if len(inbox.rows) != 1 {
		t.Fatalf("digest conflict changed inbox: rows=%d", len(inbox.rows))
	}
}

func TestIngressConcurrentDuplicateDelivery(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	raw, _ := json.Marshal(env)
	const deliveries = 24
	var wg sync.WaitGroup
	errs := make(chan error, deliveries)
	ids := make(chan string, deliveries)
	for n := 0; n < deliveries; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ingress.Accept(context.Background(), raw)
			if err != nil {
				errs <- err
				return
			}
			ids <- got.Receipt.ID
		}()
	}
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		t.Errorf("concurrent delivery: %v", err)
	}
	var first string
	for id := range ids {
		if first == "" {
			first = id
		} else if first != id {
			t.Fatalf("competing receipts: %q and %q", first, id)
		}
	}
}

func TestInboxProcessingLeaseFencesStaleWorker(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, inbox := fixture(t, now)
	raw, _ := json.Marshal(env)
	accepted, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	first, err := inbox.Claim(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first.FencingEpoch != 1 || first.State != ReceiptProcessing {
		t.Fatalf("unexpected first claim: %#v", first)
	}
	if _, err := inbox.Complete(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-b", first.FencingEpoch, "plan-1", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "run-1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong worker completed receipt: %v", err)
	}
	completed, err := inbox.Complete(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-a", first.FencingEpoch, "plan-1", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "run-1")
	if err != nil || completed.State != ReceiptCompleted {
		t.Fatalf("completion failed: %#v %v", completed, err)
	}
	if _, err := inbox.Claim(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-c", time.Minute); !errors.Is(err, ErrConflict) {
		t.Fatalf("terminal receipt was reclaimed: %v", err)
	}
	if accepted.Receipt.ID != completed.ID {
		t.Fatal("receipt identity changed during processing")
	}
}

type testAuthorizer struct{}

func (testAuthorizer) AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error {
	return nil
}

type testRepository struct{ source Source }

func (r testRepository) PutSource(_ context.Context, source Source, _ uint64, _ identity.ActorRef, _, _ string) (Source, error) {
	return source, nil
}

type testCriticalRecorder struct {
	intents  map[string]audit.CriticalIntent
	outcomes map[string]audit.CriticalOutcome
}

func (r *testCriticalRecorder) AppendIntent(_ context.Context, in audit.CriticalIntent) error {
	if r.intents == nil {
		r.intents = map[string]audit.CriticalIntent{}
	}
	r.intents[in.EventID] = in
	return nil
}
func (r *testCriticalRecorder) AppendOutcome(_ context.Context, out audit.CriticalOutcome) error {
	if r.outcomes == nil {
		r.outcomes = map[string]audit.CriticalOutcome{}
	}
	r.outcomes[out.EventID] = out
	return nil
}
func (r *testCriticalRecorder) GetOutcome(_ context.Context, _, eventID string) (audit.CriticalOutcome, error) {
	out, ok := r.outcomes[eventID]
	if !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	return out, nil
}
func (r *testCriticalRecorder) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}

func TestRegistryManagerAuditsSourceMutation(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, _, _ := fixture(t, now)
	source := ingress.Registry.(testRegistry).source
	recorder := &testCriticalRecorder{}
	manager := RegistryManager{Authorizer: testAuthorizer{}, Repository: testRepository{source}, Audit: recorder, Now: func() time.Time { return now }}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "admin-1"}
	got, err := manager.Put(context.Background(), source, 0, actor, source.MutationID, source.LastAuditEventID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 1 {
		t.Fatalf("unexpected source revision: %d", got.Revision)
	}
	intent, ok := recorder.intents[source.LastAuditEventID]
	if !ok || intent.Action != "trigger.source.put" || intent.RequestDigest == "" {
		t.Fatal("source mutation intent was not recorded")
	}
	outcome, ok := recorder.outcomes[source.LastAuditEventID]
	if !ok || outcome.Result != audit.CriticalSucceeded {
		t.Fatal("source mutation outcome was not recorded")
	}
}

func TestIngressResolvesAmbiguousReservationBySameKey(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, inbox := fixture(t, now)
	inbox.ambiguous = true
	raw, _ := json.Marshal(env)
	got, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Replay || got.Receipt.ID != ReceiptID(env.OrganizationID, env.SourceID, env.TriggerID) {
		t.Fatalf("ambiguous reservation was not recovered from same key: %#v", got)
	}
}

func TestTenantScopedReceiptIdentity(t *testing.T) {
	a := ReceiptID("org-a", "source-1", "event-1")
	b := ReceiptID("org-b", "source-1", "event-1")
	if a == b {
		t.Fatal("receipt key omitted organization scope")
	}
}

func TestIngressRejectsUnknownKey(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	env.KeyID = "unknown-key"
	raw, _ := json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("unknown key: got %v", err)
	}
}

func TestIngressAcceptsOutOfOrderSignalsWithoutReplayingCommands(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, priv, first, _ := fixture(t, now)
	raw, _ := json.Marshal(first)
	if _, err := ingress.Accept(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	second := first
	second.TriggerID = "event-2"
	second.ObservedAt = now.Add(-10 * time.Minute)
	second.PayloadDigest = canonicalDigest(second)
	second.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, signingBytes(second)))
	raw, _ = json.Marshal(second)
	if _, err := ingress.Accept(context.Background(), raw); err != nil {
		t.Fatalf("fresh-state signal delivered out of order was rejected: %v", err)
	}
}

func TestStrictEnvelopeParserRejectsExcessiveNestingAndInvalidUTF8(t *testing.T) {
	deep := []byte(strings.Repeat("[", 20) + "0" + strings.Repeat("]", 20))
	if _, err := decodeEnvelope(deep); !errors.Is(err, ErrInvalid) {
		t.Fatalf("deep JSON: %v", err)
	}
	invalid := []byte{0xff, '{', '}'}
	if _, err := decodeEnvelope(invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid UTF-8: %v", err)
	}
}

func TestInboxExpiredLeaseAdvancesFencingEpoch(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, inbox := fixture(t, now)
	raw, _ := json.Marshal(env)
	if _, err := ingress.Accept(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	first, err := inbox.Claim(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	key := env.OrganizationID + "/" + env.SourceID + "/" + env.TriggerID
	inbox.mu.Lock()
	receipt := inbox.rows[key]
	receipt.LeaseUntil = time.Now().UTC().Add(-time.Second)
	inbox.rows[key] = receipt
	inbox.mu.Unlock()
	second, err := inbox.Claim(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-b", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if second.FencingEpoch != first.FencingEpoch+1 {
		t.Fatalf("fencing epoch did not advance: %d -> %d", first.FencingEpoch, second.FencingEpoch)
	}
	if _, err := inbox.Complete(context.Background(), env.OrganizationID, env.SourceID, env.TriggerID, "worker-a", first.FencingEpoch, "plan-1", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "run-1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expired worker completed receipt: %v", err)
	}
}

func TestIngressReturnsExistingReceiptForStaleSignedRetry(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ingress, _, env, _ := fixture(t, now)
	raw, _ := json.Marshal(env)
	first, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	ingress.Now = func() time.Time { return now.Add(2 * time.Hour) }
	retry, err := ingress.Accept(context.Background(), raw)
	if err != nil || !retry.Replay || retry.Receipt.ID != first.Receipt.ID {
		t.Fatalf("stale signed retry did not return durable receipt: %+v %v", retry, err)
	}
}

func TestProcessingContextBindsImmutableSourceAndMappingSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	ingress, _, _, inbox := fixture(t, now)
	source := ingress.Registry.(testRegistry).source
	mappingDigest, err := source.MappingDigest()
	if err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{ID: ReceiptID(source.OrganizationID, source.ID, "event-1"), OrganizationID: source.OrganizationID,
		SourceID: source.ID, TriggerID: "event-1", PayloadDigest: "sha256:" + strings.Repeat("a", 64),
		State: ReceiptProcessing, CreatedAt: now, UpdatedAt: now, LeaseOwner: "worker-1", LeaseUntil: now.Add(time.Minute), FencingEpoch: 2,
		SourceType: source.SourceType, KeyID: source.KeyID, SourceRevision: source.Revision, MappingDigest: mappingDigest,
		SourcePrincipal: source.Principal, SourceMutationID: source.MutationID, SourceAuditID: source.LastAuditEventID,
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1", ObservedAt: now.Add(-time.Second),
		TargetReference: TargetReference{Reference: "external/deployment/42"}, CorrelationID: "corr-1"}
	inbox.mu.Lock()
	inbox.rows[receipt.OrganizationID+"/"+receipt.SourceID+"/"+receipt.TriggerID] = receipt
	inbox.mu.Unlock()
	ctx, err := ingress.ProcessingContext(context.Background(), receipt)
	if err != nil {
		t.Fatalf("valid context rejected: %v", err)
	}
	if ctx.MappingDigest() != mappingDigest || ctx.SourcePrincipal() != source.Principal || ctx.FencingEpoch() != 2 || ctx.Trigger().SourceRevision != source.Revision ||
		len(ctx.MappingCandidates()) != 1 || ctx.MappingCandidates()[0].CatalogID != "observe" {
		t.Fatal("processing context lost its immutable provenance")
	}
	if err := ingress.ValidateProcessingContext(context.Background(), ctx); err != nil {
		t.Fatalf("fresh processing context failed revalidation: %v", err)
	}

	changed := source
	changed.Mappings = map[string][]ActionCandidate{"deployment.changed@1": {{CatalogID: "different-action", Version: 1}}}
	ingress.Registry = testRegistry{source: changed}
	if err := ingress.ValidateProcessingContext(context.Background(), ctx); !errors.Is(err, ErrSourceDisabled) {
		t.Fatalf("changed mapping was rebound to accepted event: %v", err)
	}
	ingress.Registry = testRegistry{source: source, principalAuditID: "principal-audit-new"}
	if err := ingress.ValidateProcessingContext(context.Background(), ctx); !errors.Is(err, ErrSourceDisabled) {
		t.Fatalf("changed principal provenance was rebound to accepted event: %v", err)
	}
}

func TestEvidenceContextAcceptsCompletedReceiptWithoutChangingItsSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	ingress, _, _, inbox := fixture(t, now)
	source := ingress.Registry.(testRegistry).source
	mappingDigest, err := source.MappingDigest()
	if err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{ID: ReceiptID(source.OrganizationID, source.ID, "event-evidence"), OrganizationID: source.OrganizationID,
		SourceID: source.ID, TriggerID: "event-evidence", PayloadDigest: "sha256:" + strings.Repeat("a", 64),
		State: ReceiptCompleted, CreatedAt: now, UpdatedAt: now, FencingEpoch: 2,
		PlanID: "plan-evidence", PlanDigest: "sha256:" + strings.Repeat("b", 64), RunID: "run-evidence",
		SourceType: source.SourceType, KeyID: source.KeyID, SourceRevision: source.Revision, MappingDigest: mappingDigest,
		SourcePrincipal: source.Principal, SourceMutationID: source.MutationID, SourceAuditID: source.LastAuditEventID,
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1", ObservedAt: now.Add(-time.Second),
		TargetReference: TargetReference{Reference: "external/deployment/42"}, CorrelationID: "corr-evidence"}
	inbox.mu.Lock()
	inbox.rows[receipt.OrganizationID+"/"+receipt.SourceID+"/"+receipt.TriggerID] = receipt
	inbox.mu.Unlock()

	ctx, err := ingress.EvidenceContext(context.Background(), receipt)
	if err != nil {
		t.Fatalf("valid completed receipt evidence rejected: %v", err)
	}
	if ctx.Receipt().State != ReceiptCompleted || ctx.Receipt().PlanID != receipt.PlanID ||
		ctx.Receipt().PlanDigest != receipt.PlanDigest || ctx.Receipt().RunID != receipt.RunID || ctx.FencingEpoch() != receipt.FencingEpoch {
		t.Fatal("evidence context lost the durable completed handoff")
	}

	changed := receipt
	changed.PlanDigest = "sha256:" + strings.Repeat("c", 64)
	if _, err := ingress.EvidenceContext(context.Background(), changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("receipt handoff mutation was accepted as the same durable snapshot: %v", err)
	}
}
