// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestTriggerReceiptStatusJSONIsMinimal(t *testing.T) {
	status := triggerReceiptStatus{
		ReceiptID: "trg_0123456789abcdef0123456789abcdef",
		SourceID:  "source-1", TriggerID: "trigger-1", State: trigger.ReceiptCompleted,
		FencingEpoch: 2, PlanID: "plan-1", RunID: "run-1",
		CreatedAt: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 12, 21, 0, 1, 0, 0, time.UTC),
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range [][]byte{
		[]byte("targetReference"), []byte("payloadDigest"), []byte("signature"),
		[]byte("publicKey"), []byte("leaseOwner"), []byte("leaseUntil"),
	} {
		if bytes.Contains(raw, forbidden) {
			t.Fatalf("receipt status leaked %q: %s", forbidden, raw)
		}
	}
	for _, expected := range [][]byte{
		[]byte(`"receiptId"`), []byte(`"sourceId"`), []byte(`"triggerId"`),
		[]byte(`"state":"completed"`), []byte(`"fencingEpoch":2`),
		[]byte(`"planId":"plan-1"`), []byte(`"runId":"run-1"`),
	} {
		if !bytes.Contains(raw, expected) {
			t.Fatalf("receipt status omitted %q: %s", expected, raw)
		}
	}
}
