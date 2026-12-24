// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func TestPrepareAutonomyCommandUsesStableTimeForExactReplay(t *testing.T) {
	occurred := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	recorder := &fakeCriticalAPIRecorder{
		intent:  audit.CriticalIntent{EventID: "ev-command", OrgID: "org-1", OccurredAt: occurred},
		outcome: audit.CriticalOutcome{Result: audit.CriticalSucceeded, CompletedAt: occurred.Add(time.Second)},
	}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, proceed := h.prepareAutonomyCommand(httptest.NewRecorder(), httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), "ev-command")
	if !proceed || clock == nil || !clock().Equal(occurred) || !clock().Equal(occurred) || !clock().Equal(occurred.Add(time.Second)) {
		t.Fatalf("confirmed command replay did not preserve original time: proceed=%v clock=%v", proceed, clock)
	}
}

func TestPrepareAutonomyCommandDoesNotReplayPendingIntent(t *testing.T) {
	recorder := &fakeCriticalAPIRecorder{
		intent:     audit.CriticalIntent{EventID: "ev-command", OrgID: "org-1", OccurredAt: time.Now().UTC()},
		outcomeErr: audit.ErrCriticalNotFound,
	}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	w := httptest.NewRecorder()
	if _, proceed := h.prepareAutonomyCommand(w, httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), "ev-command"); proceed || w.Code != 202 {
		t.Fatalf("pending intent was replayed: proceed=%v status=%d", proceed, w.Code)
	}
}

func TestPrepareAutonomyCommandCreatesStableFirstAttemptClock(t *testing.T) {
	recorder := &fakeCriticalAPIRecorder{intentErr: audit.ErrCriticalNotFound, outcomeErr: audit.ErrCriticalNotFound}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, proceed := h.prepareAutonomyCommand(httptest.NewRecorder(), httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), "ev-command")
	if !proceed || clock == nil {
		t.Fatalf("new command = proceed %v, clock %v", proceed, clock)
	}
	first, second, completed := clock(), clock(), clock()
	if !first.Equal(second) || completed.Before(first) {
		t.Fatalf("first attempt clock sequence is invalid: %s, %s, %s", first, second, completed)
	}
}

func TestAutonomyMutationDTODecodesDesktopCamelCaseWithoutServerOwnedFields(t *testing.T) {
	payload := []byte(`{"operation":"update","resource":"policy","id":"policy-1","expectedRevision":4,"scope":{"kind":"workload","organizationId":"org-1","clusterId":"cluster-1","namespace":"default","workloadUid":"uid-1"},"constraints":{"modeCeiling":"observe","allowedActions":null,"deniedActions":[],"maxRisk":50,"requiredApprovals":[],"budgets":[],"budgetRules":[],"allowedTimeWindows":[],"timeWindowRules":[],"requireVerification":true,"requireRecovery":false,"requireAudit":true}}`)
	var got autonomyMutationRequest
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.ExpectedRevision != 4 || got.Scope.WorkloadUID != "uid-1" || got.Constraints.ModeCeiling != autonomy.Observe || got.Constraints.AllowedActions != nil || len(got.Constraints.DeniedActions) != 0 {
		t.Fatalf("Desktop mutation DTO lost semantic fields: %+v", got)
	}
}
