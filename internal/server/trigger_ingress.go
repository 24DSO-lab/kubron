// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/24DSO-lab/kubron/internal/trigger"
)

// TriggerIngressHandler exposes only authenticated, durable event acceptance.
// Router registration and Web runtime composition are owned by Lane E.
type TriggerIngressHandler struct {
	ingress *trigger.Ingress
}

func NewTriggerIngressHandler(ingress *trigger.Ingress) http.Handler {
	return &TriggerIngressHandler{ingress: ingress}
}

func (h *TriggerIngressHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method_not_allowed", http.StatusMethodNotAllowed)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "unsupported_media_type", http.StatusUnsupportedMediaType)
		return
	}
	if h == nil || h.ingress == nil || r.Body == nil {
		http.Error(w, "service_unavailable", http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, trigger.MaxEnvelopeBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request_too_large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid_request", http.StatusBadRequest)
		return
	}
	result, err := h.ingress.Accept(r.Context(), body)
	if err != nil {
		switch {
		case errors.Is(err, trigger.ErrStale), errors.Is(err, trigger.ErrInvalid):
			http.Error(w, "invalid_event", http.StatusBadRequest)
		case errors.Is(err, trigger.ErrConflict):
			http.Error(w, "event_conflict", http.StatusConflict)
		case errors.Is(err, trigger.ErrRateLimited):
			http.Error(w, "rate_limited", http.StatusTooManyRequests)
		case errors.Is(err, trigger.ErrUnauthenticated), errors.Is(err, trigger.ErrSourceDisabled):
			http.Error(w, "unauthorized_source", http.StatusUnauthorized)
		default:
			http.Error(w, "service_unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(struct {
		ReceiptID string               `json:"receiptId"`
		State     trigger.ReceiptState `json:"state"`
	}{ReceiptID: result.Receipt.ID, State: result.Receipt.State})
}
