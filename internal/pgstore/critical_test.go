// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/audit/criticaltest"
)

func TestCriticalRecorderContract(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	criticaltest.Run(t, func(t *testing.T) audit.CriticalRecorder {
		// The Plan persistence migration adds restrictive FKs from both Plan tables
		// to the original Critical Audit intent. Truncate the complete dependent set.
		resetEvidenceTables(t, s, `trigger_source_rate_limits, trigger_inbox, trigger_sources, plan_approval_idempotency, plan_approval_events, plan_idempotency, goal_planning_records, committed_plans, critical_outcomes, critical_intents`)
		return s.CriticalRecorder()
	})
}

// Записи неизменяемы на уровне БД: даже прямой UPDATE/DELETE отклоняется.
func TestCriticalHistoryIsTenantAndTeamScoped(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.CriticalRecorder()
	one := criticaltest.Intent("org-a", "history-one")
	one.TeamID = "team-a"
	one.OccurredAt = one.OccurredAt.Add(time.Second)
	two := criticaltest.Intent("org-a", "history-two")
	two.TeamID = "team-b"
	two.OccurredAt = two.OccurredAt.Add(2 * time.Second)
	foreign := criticaltest.Intent("org-b", "history-foreign")
	foreign.TeamID = "team-a"
	organization := criticaltest.Intent("org-a", "history-organization")
	organization.TeamID = ""
	if err := r.AppendIntent(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendOutcome(ctx, criticaltest.Outcome("history-one", audit.CriticalSucceeded)); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendIntent(ctx, two); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendOutcome(ctx, criticaltest.Outcome("history-two", audit.CriticalUnknown)); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendIntent(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendIntent(ctx, organization); err != nil {
		t.Fatal(err)
	}
	reader, ok := r.(audit.CriticalHistoryReader)
	if !ok {
		t.Fatal("PostgreSQL critical recorder does not implement CriticalHistoryReader")
	}
	all, err := reader.ListHistory(ctx, "org-a", "", 10)
	if err != nil || len(all) != 1 || all[0].Intent.EventID != organization.EventID || all[0].Outcome != nil {
		t.Fatalf("organization scope included a Team record: %+v, %v", all, err)
	}
	team, err := reader.ListHistory(ctx, "org-a", "team-a", 10)
	if err != nil || len(team) != 1 || team[0].Intent.EventID != one.EventID {
		t.Fatalf("team history crossed scope: %+v, %v", team, err)
	}
	otherTeam, err := reader.ListHistory(ctx, "org-a", "team-b", 10)
	if err != nil || len(otherTeam) != 1 || otherTeam[0].Intent.EventID != two.EventID {
		t.Fatalf("second team history crossed scope: %+v, %v", otherTeam, err)
	}
	pending, err := reader.ListHistory(ctx, "org-b", "team-a", 10)
	if err != nil || len(pending) != 1 || pending[0].Outcome != nil {
		t.Fatalf("pending history = %+v, %v", pending, err)
	}
}

func TestCriticalRecordsAreImmutableInDB(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.CriticalRecorder()
	if err := r.AppendIntent(ctx, criticaltest.Intent("org-a", "1")); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendOutcome(ctx, criticaltest.Outcome("1", audit.CriticalSucceeded)); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`UPDATE critical_intents SET action = 'x'`, `DELETE FROM critical_intents`,
		`UPDATE critical_outcomes SET result = 'failed'`, `DELETE FROM critical_outcomes`,
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Errorf("%q was accepted", sql)
		}
	}
	got, err := r.GetOutcome(ctx, "org-a", "ev-1")
	if err != nil || got.Result != audit.CriticalSucceeded {
		t.Fatalf("outcome after rejected tampering: %+v, %v", got, err)
	}
}

// Наносекундное время переживает запись и не ломает идемпотентный повтор (timestamptz округлил бы до микросекунд).
func TestCriticalNanosecondTimeIdempotentReplay(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.CriticalRecorder()
	in := criticaltest.Intent("org-a", "n")
	in.OccurredAt = time.Date(2026, 11, 28, 10, 0, 0, 123456789, time.UTC)
	if err := r.AppendIntent(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := r.AppendIntent(ctx, in); err != nil {
		t.Fatalf("replay of an identical intent = %v, want nil", err)
	}
	pend, err := r.ListPending(ctx, "org-a", 10)
	if err != nil || len(pend) != 1 || !pend[0].OccurredAt.Equal(in.OccurredAt) {
		t.Fatalf("pending: %+v, %v", pend, err)
	}
	// Максимальная ревизия uint64 не обрезается.
	big := criticaltest.Intent("org-a", "big")
	big.ExpectedRevision = ^uint64(0)
	if err := r.AppendIntent(ctx, big); err != nil {
		t.Fatal(err)
	}
	pend, _ = r.ListPending(ctx, "org-a", 10)
	if len(pend) != 2 || pend[1].ExpectedRevision != ^uint64(0) {
		t.Fatalf("uint64 revision was not preserved: %+v", pend)
	}
}

func TestCriticalCorruptionAndDriverErrorsFailClosed(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	r := s.CriticalRecorder()
	if err := r.AppendIntent(ctx, criticaltest.Intent("org-a", "1")); err != nil {
		t.Fatal(err)
	}
	// Повреждение вне API (владелец БД обошёл триггер): запись не читается, но и не «пропадает».
	if _, err := s.pool.Exec(ctx, `ALTER TABLE critical_intents DISABLE TRIGGER critical_intents_immutable`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE critical_intents SET occurred_at = 'not a time'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ListPending(ctx, "org-a", 10); !errors.Is(err, audit.ErrCriticalRecoveryRequired) {
		t.Fatalf("ListPending over a corrupted record = %v, want recovery_required", err)
	}
	if _, err := s.pool.Exec(ctx, `ALTER TABLE critical_intents ENABLE TRIGGER critical_intents_immutable`); err != nil {
		t.Fatal(err)
	}

	s2 := newTestStore(t, keyString("k1"))
	rec := s2.CriticalRecorder()
	s2.Close()
	for name, err := range map[string]error{
		"intent":  rec.AppendIntent(ctx, criticaltest.Intent("org-a", "2")),
		"outcome": rec.AppendOutcome(ctx, criticaltest.Outcome("2", audit.CriticalSucceeded)),
	} {
		if !errors.Is(err, audit.ErrCriticalDurability) {
			t.Errorf("%s on a closed store = %v, want durability", name, err)
			continue
		}
		for _, bad := range []string{"pgx", "pool", "closed", "critical_intents", "sql", "postgres"} {
			if strings.Contains(strings.ToLower(err.Error()), bad) {
				t.Errorf("%s leaks %q: %v", name, bad, err)
			}
		}
	}
}

func TestCriticalHistoryPageFiltersAndKeysetCursor(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("critical-history-page"))
	ctx := context.Background()
	recorder := s.CriticalRecorder()
	reader, ok := recorder.(audit.CriticalHistoryPageReader)
	if !ok {
		t.Fatal("PostgreSQL critical recorder does not implement CriticalHistoryPageReader")
	}
	entries := []struct {
		id, action, resourceType, resourceID, actor string
		result                                      audit.CriticalResult
	}{
		{"page-one", "identity.create", "principal", "principal-a", "user-a", audit.CriticalSucceeded},
		{"page-two", "target.update", "target_group", "target-a", "user-b", audit.CriticalFailed},
		{"page-three", "identity.revoke", "principal", "principal-b", "user-a", ""},
	}
	for i, entry := range entries {
		in := criticaltest.Intent("org-page", entry.id)
		in.TeamID, in.Action, in.ResourceType, in.ResourceID, in.ActorID = "team-page", entry.action, entry.resourceType, entry.resourceID, entry.actor
		in.OccurredAt = in.OccurredAt.Add(time.Duration(i) * time.Second)
		if err := recorder.AppendIntent(ctx, in); err != nil {
			t.Fatal(err)
		}
		if entry.result != "" {
			out := criticaltest.Outcome(entry.id, entry.result)
			if err := recorder.AppendOutcome(ctx, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, foreign := range []struct{ org, team, id string }{
		{"org-page", "team-other", "foreign-team"},
		{"org-other", "team-page", "foreign-org"},
	} {
		in := criticaltest.Intent(foreign.org, foreign.id)
		in.TeamID = foreign.team
		if err := recorder.AppendIntent(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	first, err := reader.ListHistoryPage(ctx, "org-page", "team-page", audit.CriticalHistoryQuery{}, 0, 2)
	if err != nil || len(first) != 2 || first[0].Intent.EventID != "ev-page-three" || first[1].Intent.EventID != "ev-page-two" {
		t.Fatalf("first newest page = %+v, %v", first, err)
	}
	second, err := reader.ListHistoryPage(ctx, "org-page", "team-page", audit.CriticalHistoryQuery{}, first[1].Sequence, 2)
	if err != nil || len(second) != 1 || second[0].Intent.EventID != "ev-page-one" {
		t.Fatalf("second keyset page = %+v, %v", second, err)
	}
	filtered, err := reader.ListHistoryPage(ctx, "org-page", "team-page", audit.CriticalHistoryQuery{
		Text: "revoke", ResourceType: "principal", ActorKind: "user", Result: "pending",
	}, 0, 10)
	if err != nil || len(filtered) != 1 || filtered[0].Intent.EventID != "ev-page-three" || filtered[0].Outcome != nil {
		t.Fatalf("server-side pending/text filters = %+v, %v", filtered, err)
	}
	byResource, err := reader.ListHistoryPage(ctx, "org-page", "team-page", audit.CriticalHistoryQuery{ResourceID: "target-a"}, 0, 10)
	if err != nil || len(byResource) != 1 || byResource[0].Intent.EventID != "ev-page-two" {
		t.Fatalf("resource id filter = %+v, %v", byResource, err)
	}
	if _, err := reader.ListHistoryPage(ctx, "org-page", "team-page", audit.CriticalHistoryQuery{Result: "success"}, 0, 10); !errors.Is(err, audit.ErrCriticalInvalid) {
		t.Fatalf("invalid result filter = %v, want ErrCriticalInvalid", err)
	}
}
