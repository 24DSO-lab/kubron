// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"net/http/httptest"
	"testing"
)

func TestIdempotencyIDsAreStableAndDomainSeparated(t *testing.T) {
	key := "command-0123456789abcdef"
	ids := idempotencyIDs{key: key}
	first, err := ids.NewID("kill-switch")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := ids.NewID("kill-switch")
	if err != nil || retry != first {
		t.Fatalf("retry ID = %q, %v; want %q", retry, err, first)
	}
	otherKey, err := (idempotencyIDs{key: "command-fedcba9876543210"}).NewID("kill-switch")
	if err != nil || otherKey == first {
		t.Fatalf("different key collided: %q, %v", otherKey, err)
	}
	otherPrefix, err := ids.NewID("rollout")
	if err != nil || otherPrefix == first {
		t.Fatalf("different domain prefix collided: %q, %v", otherPrefix, err)
	}
}

func TestRequireIdempotencyKeyRejectsMissingDuplicateAndShortValues(t *testing.T) {
	for _, headers := range [][]string{nil, {"short"}, {"valid-command-key-012345", "valid-command-key-012345"}} {
		req := httptest.NewRequest("POST", "/api/autonomy/kill-switches", nil)
		for _, value := range headers {
			req.Header.Add("Idempotency-Key", value)
		}
		rec := httptest.NewRecorder()
		if _, ok := requireIdempotencyKey(rec, req); ok || rec.Code != 400 {
			t.Errorf("headers %q: ok=%v status=%d", headers, ok, rec.Code)
		}
	}
	req := httptest.NewRequest("POST", "/api/autonomy/kill-switches", nil)
	req.Header.Set("Idempotency-Key", "command-0123456789abcdef")
	if key, ok := requireIdempotencyKey(httptest.NewRecorder(), req); !ok || key != "command-0123456789abcdef" {
		t.Fatalf("valid idempotency key = %q, %v", key, ok)
	}
}
