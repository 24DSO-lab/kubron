// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousTargetRegistryStub struct{ source trigger.Source }

func (r autonomousTargetRegistryStub) GetSourceByKeyID(_ context.Context, keyID string) (trigger.Source, error) {
	if keyID != r.source.KeyID {
		return trigger.Source{}, trigger.ErrNotFound
	}
	return r.source, nil
}

func (r autonomousTargetRegistryStub) GetPrincipalProvenance(_ context.Context, principal identity.PrincipalRef) (trigger.PrincipalProvenance, error) {
	if principal != r.source.Principal {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	return trigger.PrincipalProvenance{State: identity.IdentityActive, AuditEventID: "principal-audit"}, nil
}

type autonomousTargetInboxStub struct {
	mu     sync.Mutex
	source trigger.Source
	rows   map[string]trigger.Receipt
}

func (i *autonomousTargetInboxStub) key(org, source, id string) string {
	return org + "/" + source + "/" + id
}

func (i *autonomousTargetInboxStub) Accept(_ context.Context, event trigger.Trigger) (trigger.Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	digest, err := i.source.MappingDigest()
	if err != nil {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	receipt := trigger.Receipt{
		ID:             trigger.ReceiptID(event.OrganizationID, event.SourceID, event.TriggerID),
		OrganizationID: event.OrganizationID, SourceID: event.SourceID, TriggerID: event.TriggerID,
		PayloadDigest: event.PayloadDigest, SourceType: event.SourceType, KeyID: event.KeyID,
		SourceRevision: event.SourceRevision, MappingDigest: digest, SourcePrincipal: i.source.Principal,
		SourceMutationID: i.source.MutationID, SourceAuditID: i.source.LastAuditEventID,
		SourcePrincipalAuditID: "principal-audit", EventType: event.EventType, EventVersion: event.EventVersion,
		ObservedAt: event.ObservedAt, TargetReference: event.TargetReference, CorrelationID: event.CorrelationID,
		State: trigger.ReceiptAccepted, CreatedAt: event.AuthenticatedAt, UpdatedAt: event.AuthenticatedAt,
	}
	i.rows[i.key(event.OrganizationID, event.SourceID, event.TriggerID)] = receipt
	return receipt, nil
}

func (i *autonomousTargetInboxStub) Get(_ context.Context, org, source, id string) (trigger.Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	receipt, ok := i.rows[i.key(org, source, id)]
	if !ok {
		return trigger.Receipt{}, trigger.ErrNotFound
	}
	return receipt, nil
}

func (i *autonomousTargetInboxStub) Lookup(ctx context.Context, event trigger.Trigger) (trigger.Receipt, error) {
	receipt, err := i.Get(ctx, event.OrganizationID, event.SourceID, event.TriggerID)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if receipt.PayloadDigest != event.PayloadDigest {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	return receipt, nil
}

func (i *autonomousTargetInboxStub) Claim(_ context.Context, org, source, id, worker string, lease time.Duration) (trigger.Receipt, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := i.key(org, source, id)
	receipt, ok := i.rows[key]
	if !ok {
		return trigger.Receipt{}, trigger.ErrNotFound
	}
	receipt.State, receipt.LeaseOwner = trigger.ReceiptProcessing, worker
	receipt.LeaseUntil, receipt.UpdatedAt = time.Now().UTC().Add(lease), time.Now().UTC()
	receipt.FencingEpoch++
	i.rows[key] = receipt
	return receipt, nil
}

func (i *autonomousTargetInboxStub) Complete(context.Context, string, string, string, string, uint64, string, string, string) (trigger.Receipt, error) {
	return trigger.Receipt{}, trigger.ErrInvalid
}
func (i *autonomousTargetInboxStub) Reject(context.Context, string, string, string, string, uint64, string) (trigger.Receipt, error) {
	return trigger.Receipt{}, trigger.ErrInvalid
}

func autonomousTargetProcessing(t *testing.T, reference string, triggerIDs ...string) trigger.ProcessingContext {
	t.Helper()
	triggerID := "trigger-1"
	if len(triggerIDs) > 0 {
		triggerID = triggerIDs[0]
	}
	return autonomousTargetProcessingAtEpoch(t, reference, triggerID, 1)
}

func autonomousTargetProcessingAtEpoch(t *testing.T, reference, triggerID string, fencingEpoch uint64) trigger.ProcessingContext {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	source := trigger.Source{
		ID: "source-1", OrganizationID: "org-1", SourceType: "monitor",
		Principal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"},
		KeyID:     "key-1", PublicKey: pub, AllowedEvents: []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings:       map[string][]trigger.ActionCandidate{"deployment.changed@1": {{CatalogID: "observe", Version: 1}}},
		TargetBindings: map[string]trigger.TargetBinding{"production": {SnapshotRef: "snapshot-1"}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 60, State: trigger.SourceEnabled, Revision: 1,
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		MutationID: "source-mutation", LastAuditEventID: "source-audit",
	}
	inbox := &autonomousTargetInboxStub{source: source, rows: map[string]trigger.Receipt{}}
	ingress := &trigger.Ingress{Registry: autonomousTargetRegistryStub{source: source}, Inbox: inbox, Now: func() time.Time { return now }}
	envelope := trigger.Envelope{
		ProtocolVersion: trigger.ProtocolVersion, KeyID: source.KeyID, SourceID: source.ID, OrganizationID: source.OrganizationID,
		TriggerID: triggerID, EventType: "deployment.changed", EventVersion: "1", ObservedAt: now.Add(-time.Second),
		TargetReference: trigger.TargetReference{Reference: reference}, CorrelationID: "correlation-1",
	}
	fields := [][]byte{
		[]byte(envelope.ProtocolVersion), []byte(envelope.KeyID), []byte(envelope.SourceID), []byte(envelope.OrganizationID),
		[]byte(envelope.TriggerID), []byte(envelope.EventType), []byte(envelope.EventVersion),
		[]byte(envelope.ObservedAt.UTC().Format(time.RFC3339Nano)), []byte(envelope.TargetReference.Reference), []byte(envelope.CorrelationID),
	}
	var digestInput bytes.Buffer
	digestInput.WriteString("kubron/trigger/payload/v1\x00")
	for _, field := range fields {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		digestInput.Write(size[:])
		digestInput.Write(field)
	}
	digest := sha256.Sum256(digestInput.Bytes())
	envelope.PayloadDigest = "sha256:" + hex.EncodeToString(digest[:])
	var signingInput bytes.Buffer
	signingInput.WriteString("kubron/trigger/signature/v1\x00")
	for _, field := range fields {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		signingInput.Write(size[:])
		signingInput.Write(field)
	}
	var digestSize [4]byte
	binary.BigEndian.PutUint32(digestSize[:], uint32(len(envelope.PayloadDigest)))
	signingInput.Write(digestSize[:])
	signingInput.WriteString(envelope.PayloadDigest)
	envelope.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, signingInput.Bytes()))
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := ingress.Accept(context.Background(), raw)
	if err != nil {
		t.Fatalf("accept signed trigger: %v", err)
	}
	claimed, err := inbox.Claim(context.Background(), source.OrganizationID, source.ID, envelope.TriggerID, "worker-1", time.Minute)
	if err != nil {
		t.Fatalf("claim trigger: %v", err)
	}
	for claimed.FencingEpoch < fencingEpoch {
		claimed, err = inbox.Claim(context.Background(), source.OrganizationID, source.ID, envelope.TriggerID, "worker-reclaimed", time.Minute)
		if err != nil {
			t.Fatalf("reclaim trigger at epoch %d: %v", fencingEpoch, err)
		}
	}
	processing, err := ingress.ProcessingContext(context.Background(), claimed)
	if err != nil {
		t.Fatalf("build ProcessingContext: %v (accepted %s)", err, accepted.Receipt.ID)
	}
	return processing
}

type autonomousSnapshotReaderStub struct {
	snapshot target.TargetSnapshot
	err      error
}

func (r autonomousSnapshotReaderStub) ResolveSnapshot(context.Context, string) (target.TargetSnapshot, error) {
	return r.snapshot.Clone(), r.err
}

type autonomousOwnershipStub struct {
	owner target.ClusterOwner
	err   error
}

func (r autonomousOwnershipStub) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	return r.owner, r.err
}

type autonomousPrincipalObjectStub struct {
	object       target.ObservedObject
	err          error
	principal    identity.PrincipalRef
	auditEventID string
}

func (r *autonomousPrincipalObjectStub) GetObjectForPrincipal(_ context.Context, principal identity.PrincipalRef, auditEventID string, expected target.TargetIdentity) (target.ObservedObject, error) {
	r.principal, r.auditEventID = principal, auditEventID
	if r.object.Group == "" {
		r.object = target.ObservedObject{
			Group: expected.Group, Version: expected.Version, Kind: expected.Kind, Resource: expected.Resource,
			Namespace: expected.Namespace, Name: expected.Name, UID: expected.UID, ResourceVersion: "2",
		}
	}
	return r.object, r.err
}

func autonomousTargetSnapshot(count int) target.TargetSnapshot {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", GroupID: "group-1", GroupRevision: 1, Owner: target.OrganizationOwner("org-1"),
		RequestedBy: target.Actor{Kind: target.ActorSystem, ID: "autonomous-worker"}, ResolvedAt: now,
		Owners:   []target.OwnerObservation{{ClusterID: "cluster-1", Owner: target.OrganizationOwner("org-1")}},
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: count}},
	}
	for i := 0; i < count; i++ {
		snapshot.Targets = append(snapshot.Targets, target.ResolvedTarget{
			Identity: target.TargetIdentity{
				ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
				Namespace: "default", Name: fmt.Sprintf("workload-%d", i), UID: fmt.Sprintf("uid-%d", i),
			},
			ResourceVersion: "1",
		})
	}
	return snapshot
}

func TestAutonomousTargetResolverRequiresOneImmutableUIDBoundTarget(t *testing.T) {
	processing := autonomousTargetProcessing(t, "production")
	snapshot := autonomousTargetSnapshot(1)
	id := snapshot.Targets[0].Identity
	objects := &autonomousPrincipalObjectStub{}
	resolver, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
		Snapshots: autonomousSnapshotReaderStub{snapshot: snapshot},
		Owners:    autonomousOwnershipStub{owner: target.ClusterOwner{OrgID: "org-1"}},
		Objects:   objects,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolver.ResolveFresh(context.Background(), processing)
	if err != nil {
		t.Fatalf("resolve exact target: %v", err)
	}
	want := trigger.ExactTarget{
		SnapshotRef: snapshot.ID, ClusterID: id.ClusterID, APIGroup: id.Group, APIVersion: id.Version,
		Kind: id.Kind, Resource: id.Resource, Namespace: id.Namespace, Name: id.Name, UID: id.UID,
	}
	if got != want || objects.principal != processing.SourcePrincipal() || objects.auditEventID != processing.PrincipalAuditEventID() {
		t.Fatalf("resolved target/principal = %+v / %+v, want %+v / %+v", got, objects.principal, want, processing.SourcePrincipal())
	}
}

func TestAutonomousTargetResolverFailsClosedForTargetIdentityFailures(t *testing.T) {
	processing := autonomousTargetProcessing(t, "production")
	snapshot := autonomousTargetSnapshot(1)
	expected := snapshot.Targets[0].Identity
	observed := target.ObservedObject{
		Group: expected.Group, Version: expected.Version, Kind: expected.Kind, Resource: expected.Resource,
		Namespace: expected.Namespace, Name: expected.Name, UID: expected.UID, ResourceVersion: "2",
	}
	teamOwnedGroup := autonomousTargetSnapshot(1)
	teamOwnedGroup.Owner = target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"}
	tests := []struct {
		name        string
		snapshot    target.TargetSnapshot
		snapshotErr error
		owner       target.ClusterOwner
		ownerErr    error
		object      target.ObservedObject
		objectErr   error
		want        error
	}{
		{name: "deleted snapshot", snapshotErr: target.ErrNotFound, want: trigger.ErrNotFound},
		{name: "ambiguous snapshot", snapshot: autonomousTargetSnapshot(2), owner: target.ClusterOwner{OrgID: "org-1"}, object: observed, want: trigger.ErrConflict},
		{name: "changed UID", snapshot: snapshot, owner: target.ClusterOwner{OrgID: "org-1"},
			object: target.ObservedObject{Group: observed.Group, Version: observed.Version, Kind: observed.Kind, Resource: observed.Resource,
				Namespace: observed.Namespace, Name: observed.Name, UID: "uid-recreated"}, want: trigger.ErrConflict},
		{name: "deleted object", snapshot: snapshot, owner: target.ClusterOwner{OrgID: "org-1"}, objectErr: target.ErrNotFound, want: trigger.ErrNotFound},
		{name: "Kubernetes unavailable", snapshot: snapshot, owner: target.ClusterOwner{OrgID: "org-1"}, objectErr: target.ErrUnavailable, want: trigger.ErrUnavailable},
		{name: "ownership changed", snapshot: snapshot, owner: target.ClusterOwner{OrgID: "org-1", TeamID: "team-1"}, object: observed, want: trigger.ErrConflict},
		{name: "team-owned group is not visible to organization source", snapshot: teamOwnedGroup, owner: target.ClusterOwner{OrgID: "org-1"}, object: observed, want: trigger.ErrNotFound},
		{name: "ownership unavailable", snapshot: snapshot, ownerErr: target.ErrUnavailable, object: observed, want: trigger.ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			objects := &autonomousPrincipalObjectStub{object: tc.object, err: tc.objectErr}
			resolver, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
				Snapshots: autonomousSnapshotReaderStub{snapshot: tc.snapshot, err: tc.snapshotErr},
				Owners:    autonomousOwnershipStub{owner: tc.owner, err: tc.ownerErr}, Objects: objects,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = resolver.ResolveFresh(context.Background(), processing)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ResolveFresh error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAutonomousTargetResolverRejectsUnconfiguredSourceReference(t *testing.T) {
	processing := autonomousTargetProcessing(t, "staging")
	resolver, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
		Snapshots: autonomousSnapshotReaderStub{snapshot: autonomousTargetSnapshot(1)},
		Owners:    autonomousOwnershipStub{owner: target.ClusterOwner{OrgID: "org-1"}},
		Objects:   &autonomousPrincipalObjectStub{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.ResolveFresh(context.Background(), processing); !errors.Is(err, trigger.ErrNotFound) {
		t.Fatalf("unconfigured source reference error = %v, want ErrNotFound", err)
	}
}
