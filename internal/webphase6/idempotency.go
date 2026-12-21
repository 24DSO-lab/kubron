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

func (h *HTTPHandler) prepareControlCommand(w http.ResponseWriter, r *http.Request, eventID string) (autonomy.Clock, bool) {
	if h == nil || h.criticalAudit == nil || !identity.ValidID(h.auditOrganizationID) {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	outcome, outcomeErr := h.criticalAudit.GetOutcome(r.Context(), h.auditOrganizationID, eventID)
	switch {
	case outcomeErr == nil:
		switch outcome.Result {
		case audit.CriticalFailed:
			writeAPIJSON(w, 409, commandStatus{CommandID: eventID, State: "failed", ReasonCode: outcome.ReasonCode})
			return nil, false
		case audit.CriticalUnknown:
			writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown", ReasonCode: outcome.ReasonCode})
			return nil, false
		case audit.CriticalSucceeded:
			// A repeated command is allowed through the domain service so its intent digest
			// can reject reuse of the same key with a different payload.
		default:
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return nil, false
		}
	case errors.Is(outcomeErr, audit.ErrCriticalNotFound):
		reader, ok := h.criticalAudit.(audit.CriticalIntentReader)
		if !ok {
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return nil, false
		}
		_, intentErr := reader.GetIntent(r.Context(), h.auditOrganizationID, eventID)
		if errors.Is(intentErr, audit.ErrCriticalNotFound) {
			return nil, true
		}
		if intentErr == nil {
			// Durable intent without a proven outcome is ambiguous. Never replay it blindly.
			writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown"})
			return nil, false
		}
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	default:
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}

	reader, ok := h.criticalAudit.(audit.CriticalIntentReader)
	if !ok {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	intent, err := reader.GetIntent(r.Context(), h.auditOrganizationID, eventID)
	if err != nil || intent.EventID != eventID || intent.OrgID != h.auditOrganizationID || intent.OccurredAt.IsZero() {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	var first sync.Once
	return func() time.Time {
		var original time.Time
		first.Do(func() { original = intent.OccurredAt.UTC() })
		if !original.IsZero() {
			return original
		}
		return time.Now().UTC()
	}, true
}
