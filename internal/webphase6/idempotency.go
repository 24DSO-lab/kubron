// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/sha256"
	"errors"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// idempotencyIDs maps a client command key to stable, domain-specific IDs. The raw
// key is never persisted or logged; only a truncated SHA-256 digest is used.
type idempotencyIDs struct {
	key string
}

func (g idempotencyIDs) NewID(prefix string) (string, error) {
	if !validIdempotencyKey(g.key) || !identity.ValidID(prefix) {
		return "", identity.ErrInvalid
	}
	sum := sha256.Sum256([]byte(g.key))
	return prefix + "-" + hex.EncodeToString(sum[:16]), nil
}

func validIdempotencyKey(key string) bool {
	return len(key) >= 16 && len(key) <= 128 && identity.ValidID(key)
}

func requireIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) != 1 || !validIdempotencyKey(values[0]) {
		writeAPIError(w, 400, "idempotency_key_required", "a valid Idempotency-Key header is required")
		return "", false
	}
	return values[0], true
}

func optionalIdempotencyKey(r *http.Request) (string, bool, bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", false, true
	}
	if len(values) != 1 || !validIdempotencyKey(values[0]) {
		return "", true, false
	}
	return values[0], true, true
}

func (h *HTTPHandler) controlsClock(ctx context.Context, eventID string) (autonomy.Clock, error) {
	reader, ok := h.criticalAudit.(audit.CriticalIntentReader)
	if !ok || !identity.ValidID(h.auditOrganizationID) {
		return nil, autonomy.ErrUnavailable
	}
	intent, err := reader.GetIntent(ctx, h.auditOrganizationID, eventID)
	if errors.Is(err, audit.ErrCriticalNotFound) {
		return nil, nil
	}
	if err != nil || intent.EventID != eventID || intent.OrgID != h.auditOrganizationID || intent.OccurredAt.IsZero() {
		return nil, autonomy.ErrUnavailable
	}
	var first sync.Once
	return func() time.Time {
		var original time.Time
		first.Do(func() { original = intent.OccurredAt.UTC() })
		if !original.IsZero() {
			return original
		}
		return time.Now().UTC()
	}, nil
}
