// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

func autonomyReplayFixture(t *testing.T) (idempotencyIDs, autonomy.Actor, autonomyMutationRequest, audit.CriticalIntent, uint64) {
	t.Helper()
	ids := idempotencyIDs{key: "autonomy-command-key-0001"}
	actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: "user-1"}
	input := autonomyMutationRequest{
		Operation: "update", Resource: "policy", ID: "policy-1", ExpectedRevision: 7,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, MaxRisk: 40},
	}
	digest, err := autonomyMutationDigest(input)
	if err != nil {
		t.Fatal(err)
	}
	intent, revision, err := autonomyExpectedIntent(ids, actor, "org-1", input, digest)
	if err != nil {
		t.Fatal(err)
	}
	intent.OccurredAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	return ids, actor, input, intent, revision
}

func TestPrepareAutonomyCommandAcceptsOnlyExactSuccessfulReplay(t *testing.T) {
	_, _, _, expected, revision := autonomyReplayFixture(t)
	recorder := &fakeCriticalAPIRecorder{
		intent: expected,
		outcome: audit.CriticalOutcome{EventID: expected.EventID, Result: audit.CriticalSucceeded,
			ResourceRevision: revision, CompletedAt: expected.OccurredAt.Add(time.Second)},
	}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, proceed := h.prepareAutonomyCommand(httptest.NewRecorder(), httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), expected, revision)
	if !proceed || clock == nil || !clock().Equal(expected.OccurredAt) || !clock().Equal(expected.OccurredAt) || !clock().Equal(recorder.outcome.CompletedAt) {
		t.Fatalf("confirmed command replay did not preserve original time: proceed=%v", proceed)
	}
}

func TestPrepareAutonomyCommandRejectsChangedCommandWithSameKey(t *testing.T) {
	_, actor, input, original, revision := autonomyReplayFixture(t)
	recorder := &fakeCriticalAPIRecorder{intent: original, outcome: audit.CriticalOutcome{
		EventID: original.EventID, Result: audit.CriticalSucceeded, ResourceRevision: revision, CompletedAt: original.OccurredAt.Add(time.Second),
	}}
	input.Constraints.MaxRisk++
	digest, err := autonomyMutationDigest(input)
	if err != nil {
		t.Fatal(err)
	}
	changed, changedRevision, err := autonomyExpectedIntent(idempotencyIDs{key: "autonomy-command-key-0001"}, actor, "org-1", input, digest)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	if _, proceed := h.prepareAutonomyCommand(w, httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), changed, changedRevision); proceed || w.Code != 409 {
		t.Fatalf("changed command was accepted: proceed=%v status=%d", proceed, w.Code)
	}
}

func TestPrepareAutonomyCommandRejectsEveryIntentIdentityMismatch(t *testing.T) {
	_, _, _, expected, revision := autonomyReplayFixture(t)
	mutations := map[string]func(*audit.CriticalIntent){
		"mutation id":       func(v *audit.CriticalIntent) { v.MutationID += "-other" },
		"actor kind":        func(v *audit.CriticalIntent) { v.ActorKind = "service" },
		"actor id":          func(v *audit.CriticalIntent) { v.ActorID = "user-2" },
		"organization":      func(v *audit.CriticalIntent) { v.OrgID = "org-2" },
		"action":            func(v *audit.CriticalIntent) { v.Action = "autonomy-policy-deactivate" },
		"resource type":     func(v *audit.CriticalIntent) { v.ResourceType = "autonomy_profile" },
		"resource id":       func(v *audit.CriticalIntent) { v.ResourceID = "policy-2" },
		"expected revision": func(v *audit.CriticalIntent) { v.ExpectedRevision++ },
		"request digest":    func(v *audit.CriticalIntent) { v.RequestDigest = strings.Repeat("0", 64) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			got := expected
			mutate(&got)
			recorder := &fakeCriticalAPIRecorder{intent: got, outcome: audit.CriticalOutcome{
				EventID: expected.EventID, Result: audit.CriticalSucceeded, ResourceRevision: revision, CompletedAt: expected.OccurredAt.Add(time.Second),
			}}
			h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
			w := httptest.NewRecorder()
			if _, proceed := h.prepareAutonomyCommand(w, httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), expected, revision); proceed || w.Code != 409 {
				t.Fatalf("mismatched intent accepted: proceed=%v status=%d", proceed, w.Code)
			}
		})
	}
}

func TestPrepareAutonomyCommandRejectsSuccessfulOutcomeRevisionMismatch(t *testing.T) {
	_, _, _, expected, revision := autonomyReplayFixture(t)
	recorder := &fakeCriticalAPIRecorder{intent: expected, outcome: audit.CriticalOutcome{
		EventID: expected.EventID, Result: audit.CriticalSucceeded, ResourceRevision: revision + 1, CompletedAt: expected.OccurredAt.Add(time.Second),
	}}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	w := httptest.NewRecorder()
	if _, proceed := h.prepareAutonomyCommand(w, httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), expected, revision); proceed || w.Code != 503 {
		t.Fatalf("revision-mismatched outcome was accepted: proceed=%v status=%d", proceed, w.Code)
	}
}

func TestPrepareAutonomyCommandNeverReplaysPendingOrUnknownIntent(t *testing.T) {
	_, _, _, expected, revision := autonomyReplayFixture(t)
	for _, tc := range []struct {
		name       string
		outcome    audit.CriticalOutcome
		outcomeErr error
	}{
		{name: "pending", outcomeErr: audit.ErrCriticalNotFound},
		{name: "unknown", outcome: audit.CriticalOutcome{EventID: expected.EventID, Result: audit.CriticalUnknown, ReasonCode: "write_outcome_unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &fakeCriticalAPIRecorder{intent: expected, outcome: tc.outcome, outcomeErr: tc.outcomeErr}
			h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
			w := httptest.NewRecorder()
			if _, proceed := h.prepareAutonomyCommand(w, httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), expected, revision); proceed || w.Code != 202 {
				t.Fatalf("unresolved intent was replayed: proceed=%v status=%d", proceed, w.Code)
			}
		})
	}
}

func TestPrepareAutonomyCommandAllowsNewCommandWithoutIntent(t *testing.T) {
	_, _, _, expected, revision := autonomyReplayFixture(t)
	recorder := &fakeCriticalAPIRecorder{intentErr: audit.ErrCriticalNotFound, outcomeErr: audit.ErrCriticalNotFound}
	h := &HTTPHandler{criticalAudit: recorder, auditOrganizationID: "org-1"}
	clock, proceed := h.prepareAutonomyCommand(httptest.NewRecorder(), httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", nil), expected, revision)
	if !proceed || clock == nil {
		t.Fatalf("new command = proceed %v, clock %v", proceed, clock)
	}
	first, second, completed := clock(), clock(), clock()
	if !first.Equal(second) || completed.Before(first) {
		t.Fatalf("new command clock sequence is invalid: %s, %s, %s", first, second, completed)
	}
}

type autonomyReplayUsers struct{}

func (autonomyReplayUsers) Load() (*ext.UserData, error) {
	return &ext.UserData{Users: []ext.UserRecord{{ID: "user-1", Role: string(auth.RoleAdmin)}}}, nil
}
func (autonomyReplayUsers) Save(*ext.UserData) error { return nil }

func callAutonomyMutationHandler(t *testing.T, input autonomyMutationRequest, recorder *fakeCriticalAPIRecorder) (int, bool) {
	t.Helper()
	called := false
	h := &HTTPHandler{
		organizationID: "org-1", auditOrganizationID: "org-1", criticalAudit: recorder,
		access: &webControlsAccess{users: autonomyReplayUsers{}, orgID: "org-1"},
		autonomyServiceFactory: func(autonomy.IDGenerator, autonomy.Clock) (*autonomy.Service, error) {
			called = true
			return nil, autonomy.ErrUnavailable
		},
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https://kubron.example.test/api/autonomy/configuration", bytes.NewReader(body))
	r.Header.Set("Idempotency-Key", "autonomy-command-key-0001")
	w := httptest.NewRecorder()
	h.mutateAutonomyConfiguration(w, r, autonomy.Actor{Kind: autonomy.ActorUser, ID: "user-1"})
	return w.Code, called
}

func TestAutonomyMutationHTTPHandlerBlocksChangedCommandBeforeService(t *testing.T) {
	_, actor, input, intent, revision := autonomyReplayFixture(t)
	_ = actor
	original := input
	input.Constraints.MaxRisk++
	digest, err := autonomyMutationDigest(original)
	if err != nil {
		t.Fatal(err)
	}
	intent.RequestDigest = digest
	recorder := &fakeCriticalAPIRecorder{intent: intent, outcome: audit.CriticalOutcome{
		EventID: intent.EventID, Result: audit.CriticalSucceeded, ResourceRevision: revision, CompletedAt: intent.OccurredAt.Add(time.Second),
	}}
	status, called := callAutonomyMutationHandler(t, input, recorder)
	if status != 409 || called {
		t.Fatalf("changed command handler result: status=%d serviceCalled=%v, want conflict before service", status, called)
	}
}

func TestAutonomyMutationHTTPHandlerDoesNotRunServiceForPendingOrUnknown(t *testing.T) {
	_, _, input, intent, _ := autonomyReplayFixture(t)
	for _, tc := range []struct {
		name       string
		outcome    audit.CriticalOutcome
		outcomeErr error
	}{
		{name: "pending", outcomeErr: audit.ErrCriticalNotFound},
		{name: "unknown", outcome: audit.CriticalOutcome{EventID: intent.EventID, Result: audit.CriticalUnknown, ReasonCode: "write_outcome_unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &fakeCriticalAPIRecorder{intent: intent, outcome: tc.outcome, outcomeErr: tc.outcomeErr}
			status, called := callAutonomyMutationHandler(t, input, recorder)
			if status != 202 || called {
				t.Fatalf("unresolved command handler result: status=%d serviceCalled=%v", status, called)
			}
		})
	}
}

func TestAutonomyMutationHTTPHandlerAllowsExactSuccessfulReplayToDomainService(t *testing.T) {
	_, _, input, intent, revision := autonomyReplayFixture(t)
	recorder := &fakeCriticalAPIRecorder{intent: intent, outcome: audit.CriticalOutcome{
		EventID: intent.EventID, Result: audit.CriticalSucceeded, ResourceRevision: revision, CompletedAt: intent.OccurredAt.Add(time.Second),
	}}
	status, called := callAutonomyMutationHandler(t, input, recorder)
	if status != 503 || !called {
		t.Fatalf("exact replay did not pass the audit gate: status=%d serviceCalled=%v", status, called)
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
