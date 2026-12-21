// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

type fakeCriticalAPIRecorder struct {
	intent       audit.CriticalIntent
	outcome      audit.CriticalOutcome
	intentErr    error
	outcomeErr   error
}

func (f *fakeCriticalAPIRecorder) AppendIntent(context.Context, audit.CriticalIntent) error { return nil }
func (f *fakeCriticalAPIRecorder) AppendOutcome(context.Context, audit.CriticalOutcome) error { return nil }
func (f *fakeCriticalAPIRecorder) GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error) {
	return f.outcome, f.outcomeErr
}
func (f *fakeCriticalAPIRecorder) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}
func (f *fakeCriticalAPIRecorder) GetIntent(context.Context, string, string) (audit.CriticalIntent, error) {
	return f.intent, f.intentErr
}

func TestReadCommandOutcomeNeverPromotesUnknownToSuccess(t *testing.T) {
	for _, tc := range []struct {
		name       string
		outcome    audit.CriticalOutcome
		err        error
		wantStatus int
		wantOK     bool
	}{
		{name: "not found", err: audit.ErrCriticalNotFound, wantStatus: 202},
		{name: "unknown", outcome: audit.CriticalOutcome{Result: audit.CriticalUnknown, ReasonCode: "write_outcome_unknown"}, wantStatus: 202},
		{name: "failed", outcome: audit.CriticalOutcome{Result: audit.CriticalFailed, ReasonCode: "revision_conflict"}, wantStatus: 409},
		{name: "succeeded", outcome: audit.CriticalOutcome{Result: audit.CriticalSucceeded, ResourceRevision: 3}, wantStatus: 200, wantOK: true},
		{name: "recorder unavailable", err: errors.New("storage detail"), wantStatus: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &fakeCriticalAPIRecorder{outcome: tc.outcome, outcomeErr: tc.err}
			h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
			w := httptest.NewRecorder()
			got, ok := h.readCommandOutcome(w, httptest.NewRequest("GET", "https://kubron.example.test/api/autonomy/kill-switches", nil), "event-1")
			if ok != tc.wantOK || w.Code != tc.wantStatus {
				t.Fatalf("readCommandOutcome = (%+v, %v), status=%d", got, ok, w.Code)
			}
			if !ok && w.Body.Len() == 0 {
				t.Fatal("unknown/failed outcomes must have an explicit response body")
			}
		})
	}
}

func TestControlsClockReusesIntentTimeOnlyForFirstCall(t *testing.T) {
	occurredAt := time.Date(2026, 12, 21, 1, 2, 3, 0, time.UTC)
	recorder := &fakeCriticalAPIRecorder{intent: audit.CriticalIntent{
		EventID: "event-1", OrgID: "org-1", OccurredAt: occurredAt,
	}}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, err := h.controlsClock(context.Background(), "event-1")
	if err != nil || clock == nil {
		t.Fatalf("controlsClock = (%v, %v)", clock, err)
	}
	first, second := clock(), clock()
	if !first.Equal(occurredAt) || !second.After(first) {
		t.Fatalf("clock calls = (%s, %s), want original intent then current time", first, second)
	}
}

func TestControlsClockTreatsMissingIntentAsNewCommand(t *testing.T) {
	recorder := &fakeCriticalAPIRecorder{intentErr: audit.ErrCriticalNotFound}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, err := h.controlsClock(context.Background(), "event-1")
	if err != nil || clock != nil {
		t.Fatalf("missing intent clock = (%v, %v), want nil clock", clock, err)
	}
}
