// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
)

func receiptDigestFixture() Receipt {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	return Receipt{
		OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SourceType:    "webhook", KeyID: "key-1", SourceRevision: 7,
		MappingDigest:    "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		SourcePrincipal:  identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: "org-1"},
		SourceMutationID: "mutation-1", SourceAuditID: "audit-source-1", SourcePrincipalAuditID: "audit-principal-1",
		EventType: "deployment.completed", EventVersion: "1", ObservedAt: now,
		TargetReference: TargetReference{Reference: "cluster-a/deployment/api"}, CorrelationID: "correlation-1",
		ID: ReceiptID("org-1", "source-1", "trigger-1"), State: ReceiptProcessing,
		CreatedAt: now, UpdatedAt: now, LeaseOwner: "worker-1", LeaseUntil: now.Add(time.Minute), FencingEpoch: 1,
	}
}

func TestReceiptDigestBindsImmutableAcceptedProvenance(t *testing.T) {
	base := receiptDigestFixture()
	want, err := ReceiptDigest(base)
	if err != nil {
		t.Fatalf("ReceiptDigest: %v", err)
	}
	if !ValidDigest(want) {
		t.Fatalf("ReceiptDigest returned malformed digest %q", want)
	}

	mutations := map[string]func(*Receipt){
		"organization": func(r *Receipt) {
			r.OrganizationID = "org-2"
			r.SourcePrincipal.OrgID = "org-2"
			r.ID = ReceiptID(r.OrganizationID, r.SourceID, r.TriggerID)
		},
		"source": func(r *Receipt) { r.SourceID = "source-2"; r.ID = ReceiptID(r.OrganizationID, r.SourceID, r.TriggerID) },
		"trigger": func(r *Receipt) {
			r.TriggerID = "trigger-2"
			r.ID = ReceiptID(r.OrganizationID, r.SourceID, r.TriggerID)
		},
		"payload digest": func(r *Receipt) {
			r.PayloadDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		},
		"source type":     func(r *Receipt) { r.SourceType = "scheduler" },
		"key id":          func(r *Receipt) { r.KeyID = "key-2" },
		"source revision": func(r *Receipt) { r.SourceRevision++ },
		"mapping digest": func(r *Receipt) {
			r.MappingDigest = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		},
		"principal":        func(r *Receipt) { r.SourcePrincipal.ID = "source-principal-2" },
		"source mutation":  func(r *Receipt) { r.SourceMutationID = "mutation-2" },
		"source audit":     func(r *Receipt) { r.SourceAuditID = "audit-source-2" },
		"principal audit":  func(r *Receipt) { r.SourcePrincipalAuditID = "audit-principal-2" },
		"event type":       func(r *Receipt) { r.EventType = "deployment.failed" },
		"event version":    func(r *Receipt) { r.EventVersion = "2" },
		"observed at":      func(r *Receipt) { r.ObservedAt = r.ObservedAt.Add(time.Second) },
		"target reference": func(r *Receipt) { r.TargetReference.Reference = "cluster-a/deployment/other" },
		"correlation id":   func(r *Receipt) { r.CorrelationID = "correlation-2" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			got, err := ReceiptDigest(changed)
			if err != nil {
				t.Fatalf("ReceiptDigest: %v", err)
			}
			if got == want {
				t.Fatal("immutable receipt change did not change digest")
			}
		})
	}
}

func TestReceiptDigestIgnoresMutableProcessingState(t *testing.T) {
	base := receiptDigestFixture()
	want, err := ReceiptDigest(base)
	if err != nil {
		t.Fatal(err)
	}
	changed := base
	changed.State = ReceiptAccepted
	changed.LeaseOwner = ""
	changed.LeaseUntil = time.Time{}
	changed.FencingEpoch = 0
	changed.UpdatedAt = changed.UpdatedAt.Add(time.Hour)
	changed.PlanID = "plan-1"
	changed.PlanDigest = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	changed.RunID = "run-1"
	got, err := ReceiptDigest(changed)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("mutable processing changes changed immutable digest: got %s want %s", got, want)
	}
}

func TestReceiptDigestRejectsInvalidReceipt(t *testing.T) {
	r := receiptDigestFixture()
	r.MappingDigest = "not-a-digest"
	if _, err := ReceiptDigest(r); err == nil {
		t.Fatal("ReceiptDigest accepted invalid receipt")
	}
}

func FuzzReceiptDigestProperties(f *testing.F) {
	f.Add([]byte("alert fired"), []byte("worker-a"), uint64(1))
	f.Add([]byte{}, []byte{}, uint64(42))
	f.Fuzz(func(t *testing.T, payload, leaseOwner []byte, epoch uint64) {
		payloadSum := sha256.Sum256(payload)
		r := receiptDigestFixture()
		r.PayloadDigest = "sha256:" + hex.EncodeToString(payloadSum[:])

		first, err := ReceiptDigest(r)
		if err != nil {
			t.Fatalf("valid receipt digest failed: %v", err)
		}
		repeated, err := ReceiptDigest(r)
		if err != nil || repeated != first {
			t.Fatalf("receipt digest is not deterministic: first=%q repeated=%q err=%v", first, repeated, err)
		}

		// Lease, fencing epoch and receipt update time are mutable processing state. They
		// must not change the digest that names accepted, immutable source provenance.
		processing := r
		leaseSum := sha256.Sum256(leaseOwner)
		processing.LeaseOwner = "worker-" + hex.EncodeToString(leaseSum[:])
		processing.LeaseUntil = processing.LeaseUntil.Add(time.Duration(epoch%3600+1) * time.Second)
		processing.FencingEpoch = epoch | 1
		processing.UpdatedAt = processing.UpdatedAt.Add(time.Duration(epoch%3600+1) * time.Second)
		mutableDigest, err := ReceiptDigest(processing)
		if err != nil || mutableDigest != first {
			t.Fatalf("mutable processing fields changed digest: base=%q changed=%q err=%v", first, mutableDigest, err)
		}

		changedPayload := append(append([]byte(nil), payload...), 0)
		changedSum := sha256.Sum256(changedPayload)
		changed := r
		changed.PayloadDigest = "sha256:" + hex.EncodeToString(changedSum[:])
		changedDigest, err := ReceiptDigest(changed)
		if err != nil || changedDigest == first {
			t.Fatalf("immutable payload provenance did not change digest: base=%q changed=%q err=%v", first, changedDigest, err)
		}
	})
}
