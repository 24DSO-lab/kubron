// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

const (
	ctlDep = "dep-1"
	// ctlAuditOrg — доверенная Organization Critical Audit deployment (серверная конфигурация).
	ctlAuditOrg = "org-ops"
)

var ctlAuditTrust = DispatchAuditTrust{DeploymentOrganizationID: ctlAuditOrg}

var (
	ctlActor  = autonomy.Actor{Kind: autonomy.ActorUser, ID: "alice"}
	ctlTarget = autonomy.TargetRef{ClusterID: "cl-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "prod", Name: "web", UID: "uid-1"}
)

func ctlFacts() autonomy.DispatchFacts {
	return autonomy.DispatchFacts{DeploymentID: ctlDep, Organization: "org-a", Cluster: "cl-1", ActionID: "kubernetes.deployment.scale",
		ActionVersion: 1, Target: ctlTarget, ProfileID: "prof-1", ProfileRevision: 1}
}

func ctlScopes(t *testing.T) []autonomy.KillSwitchScope {
	t.Helper()
	sc, err := ctlFacts().KillScopes()
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func newControlsStore(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t, keyString("k1"))
	if m := migrationByVersion(t, 37); m.Name != "autonomy_controls" {
		t.Fatalf("migration 0037 = %q, want autonomy_controls", m.Name)
	}
	return s
}

func openSecondStore(t *testing.T, source *Store) *Store {
	t.Helper()
	s, err := Open(context.Background(), source.dsn, mustKeyring(t, keyString("k1")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

var ctlSeq atomic.Uint64

func ctlEvent() string { return fmt.Sprintf("evt-%d-%d", time.Now().UnixNano(), ctlSeq.Add(1)) }

func testAuditDigest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func testScopeDigest(key string) string { return testAuditDigest(key) }

func setSwitch(t *testing.T, s *Store, scope autonomy.KillSwitchScope, active bool, expected uint64) autonomy.KillSwitchRecord {
	t.Helper()
	eventID := ctlEvent()
	if !active {
		orgID := scope.OrganizationID
		if orgID == "" {
			orgID = "org-ops"
		}
		if err := s.CriticalRecorder().AppendIntent(context.Background(), audit.CriticalIntent{
			EventID: eventID, MutationID: eventID, RequestDigest: testAuditDigest(scope.Key(), "false", strconv.FormatUint(expected, 10), "test"), ActorKind: ctlActor.Kind,
			ActorID: ctlActor.ID, OrgID: orgID, ClusterID: scope.ClusterID, Action: "autonomy.killswitch.disable",
			ResourceType: "autonomy_kill_switch", ResourceID: "ks-" + testScopeDigest(scope.Key())[:32], ExpectedRevision: expected,
			OccurredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := s.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: scope, Active: active,
		ExpectedRevision: expected, Actor: ctlActor, ReasonCode: "test", EventID: eventID})
	if err != nil {
		t.Fatal(err)
	}
	if !active {
		if err := s.CriticalRecorder().AppendOutcome(context.Background(), audit.CriticalOutcome{
			EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: rec.Revision, CompletedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return rec
}

func canaryConfig(f autonomy.DispatchFacts) autonomy.RolloutConfig {
	return autonomy.RolloutConfig{Scope: autonomy.RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster},
		Stage: autonomy.RolloutCanary, Actions: []autonomy.ActionRef{{ID: f.ActionID, Version: f.ActionVersion}}, Targets: []autonomy.TargetRef{f.Target},
		Stop: autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 600}}
}

func setCanary(t *testing.T, s *Store, f autonomy.DispatchFacts, expected uint64) autonomy.RolloutRecord {
	t.Helper()
	rec, err := s.AutonomyControls().Rollouts.Apply(context.Background(), autonomy.RolloutCommand{Config: canaryConfig(f), ExpectedRevision: expected,
		Actor: ctlActor, ReasonCode: "canary", EventID: ctlEvent()})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// guardTx выполняет GuardDispatchTx в отдельной транзакции и коммитит/откатывает её (проверка без Step marker).
func guardTx(ctx context.Context, s *Store, f autonomy.DispatchFacts, expected *autonomy.ControlsProof) (autonomy.ControlsProof, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return autonomy.ControlsProof{}, autonomy.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	p, err := GuardDispatchTx(ctx, tx, f, expected, ctlAuditTrust)
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	return p, tx.Commit(ctx)
}

func TestDispatchBoundaryRequiresConfirmedDisableAudit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withIntent bool
		result     audit.CriticalResult
		action     string
	}{
		{name: "missing intent"},
		{name: "pending outcome", withIntent: true, action: "autonomy.killswitch.disable"},
		{name: "unknown outcome", withIntent: true, result: audit.CriticalUnknown, action: "autonomy.killswitch.disable"},
		{name: "failed outcome", withIntent: true, result: audit.CriticalFailed, action: "autonomy.killswitch.disable"},
		{name: "wrong action", withIntent: true, result: audit.CriticalSucceeded, action: "autonomy.killswitch.enable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newControlsStore(t)
			f := ctlFacts()
			setCanary(t, s, f, 0)
			scope := ctlScopes(t)[1]
			// A disable transition must follow an active revision; a first inactive
			// record is not a valid Kill Switch transition.
			setSwitch(t, s, scope, true, 0)
			eventID := ctlEvent()
			if tc.withIntent {
				if err := s.CriticalRecorder().AppendIntent(context.Background(), audit.CriticalIntent{
					EventID: eventID, MutationID: eventID, RequestDigest: testAuditDigest(scope.Key(), "false", "1", "test"), ActorKind: ctlActor.Kind,
					ActorID: ctlActor.ID, OrgID: scope.OrganizationID, Action: tc.action,
					ResourceType: "autonomy_kill_switch", ResourceID: "ks-" + testScopeDigest(scope.Key())[:32], ExpectedRevision: 1,
					OccurredAt: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			rec, err := s.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{
				Scope: scope, Active: false, ExpectedRevision: 1, Actor: ctlActor, ReasonCode: "test", EventID: eventID,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.result != "" {
				if err := s.CriticalRecorder().AppendOutcome(context.Background(), audit.CriticalOutcome{
					EventID: eventID, Result: tc.result, ResourceRevision: rec.Revision,
					ReasonCode:  map[audit.CriticalResult]string{audit.CriticalFailed: "test_failed", audit.CriticalUnknown: "test_unknown"}[tc.result],
					CompletedAt: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrControlsUnproven) {
				t.Fatalf("unconfirmed disable must fail closed, got %v", err)
			}
		})
	}
}

// ---- 1–2. Общее состояние -----------------------------------------------------------------------------------

type allowAccess struct{}

func (allowAccess) AuthorizeKillSwitch(context.Context, autonomy.Actor, autonomy.KillSwitchScope, bool) error {
	return nil
}
func (allowAccess) AuthorizeRollout(context.Context, autonomy.Actor, autonomy.RolloutScope) error {
	return nil
}

func controlsService(t *testing.T, s *Store) *autonomy.ControlsService {
	t.Helper()
	c := s.AutonomyControls()
	svc, err := autonomy.NewControlsService(autonomy.ControlsDeps{KillSwitches: c.KillSwitches, Rollouts: c.Rollouts, Access: allowAccess{},
		Audit: s.CriticalRecorder(), DeploymentID: ctlDep, DeploymentAuditOrganizationID: "org-ops"})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestKillSwitchIsSharedBetweenIndependentWebSessions(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	// Две независимые веб-сессии: у каждой свой сервис и свой guard, общего процессного состояния нет.
	sessA, sessB := controlsService(t, s), controlsService(t, s)
	guardB, err := autonomy.NewDispatchGuard(ctlDep, s.AutonomyControls().Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := ctlFacts()
	setCanary(t, s, f, 0)
	td := autonomy.TrustedDispatch{Organization: f.Organization, Cluster: f.Cluster, ActionID: f.ActionID, ActionVersion: f.ActionVersion,
		Target: f.Target, ProfileID: f.ProfileID, ProfileRevision: f.ProfileRevision}
	if _, err := guardB.Check(context.Background(), td); err != nil {
		t.Fatalf("before activation: %v", err)
	}
	if _, err := sessA.SetKillSwitch(context.Background(), ctlActor, ctlScopes(t)[1], true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	if _, err := guardB.Check(context.Background(), td); !errors.Is(err, autonomy.ErrKillSwitchActive) {
		t.Fatalf("session B must see session A's switch: %v", err)
	}
	// Другая сессия выключает — первая видит.
	if _, err := sessB.SetKillSwitch(context.Background(), ctlActor, ctlScopes(t)[1], false, 1, "resolved"); err != nil {
		t.Fatal(err)
	}
	if _, err := guardB.Check(context.Background(), td); err != nil {
		t.Fatalf("after disable: %v", err)
	}
}

func TestKillSwitchIsSharedBetweenWebRuntimeInstances(t *testing.T) {
	t.Parallel()
	s1 := newControlsStore(t)
	s2 := openSecondStore(t, s1) // вторая реплика Web Runtime: свой пул соединений к той же БД
	f := ctlFacts()
	setSwitch(t, s1, ctlScopes(t)[0], true, 0)
	if _, err := guardTx(context.Background(), s2, f, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
		t.Fatalf("replica 2 must see the global switch set through replica 1: %v", err)
	}
	rec, err := s2.AutonomyControls().KillSwitches.Read(context.Background(), ctlScopes(t)[0])
	if err != nil || !rec.Active || rec.Revision != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
	// Запись второй реплики с устаревшей ревизией отклоняется.
	_, err = s2.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: ctlScopes(t)[0], Active: false,
		ExpectedRevision: 0, Actor: ctlActor, ReasonCode: "stale", EventID: ctlEvent()})
	if !errors.Is(err, autonomy.ErrConflict) {
		t.Fatal(err)
	}
}

// ---- 3. Рестарт ---------------------------------------------------------------------------------------------

func TestControlsSurviveRestart(t *testing.T) {
	t.Parallel()
	s1 := newControlsStore(t)
	f := ctlFacts()
	setSwitch(t, s1, ctlScopes(t)[2], true, 0)
	setCanary(t, s1, f, 0)
	s1.Close() // рестарт процесса: пул закрыт, процессной памяти больше нет
	if _, err := s1.AutonomyControls().KillSwitches.Read(context.Background(), ctlScopes(t)[2]); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("closed store must be unavailable: %v", err)
	}
	s2 := openSecondStore(t, s1)
	rec, err := s2.AutonomyControls().KillSwitches.Read(context.Background(), ctlScopes(t)[2])
	if err != nil || !rec.Active || rec.Revision != 1 || rec.Actor != ctlActor {
		t.Fatalf("state after restart: %+v %v", rec, err)
	}
	if _, err := guardTx(context.Background(), s2, f, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
		t.Fatal(err)
	}
	ro, err := s2.AutonomyControls().Rollouts.Read(context.Background(), canaryConfig(f).Scope)
	if err != nil || ro.Revision != 1 || ro.Config.Stage != autonomy.RolloutCanary || len(ro.Config.Targets) != 1 {
		t.Fatalf("rollout after restart: %+v %v", ro, err)
	}
	hist, err := s2.AutonomyControls().KillSwitches.History(context.Background(), ctlScopes(t)[2], 0, 10)
	if err != nil || len(hist) != 1 {
		t.Fatalf("history after restart: %+v %v", hist, err)
	}
}

// ---- 4. История и монотонная ревизия ------------------------------------------------------------------------

func TestHistoryIsDurableMonotonicAndImmutable(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	sc := ctlScopes(t)[1]
	for i := 0; i < 6; i++ {
		rec := setSwitch(t, s, sc, i%2 == 0, uint64(i))
		if rec.Revision != uint64(i+1) || rec.Actor != ctlActor || rec.At.IsZero() || rec.ReasonCode != "test" || rec.AuditEventID == "" {
			t.Fatalf("record %d: %+v", i, rec)
		}
	}
	hist, err := s.AutonomyControls().KillSwitches.History(ctx, sc, 0, 100)
	if err != nil || len(hist) != 6 {
		t.Fatalf("%v %d", err, len(hist))
	}
	for i, h := range hist {
		if h.Revision != uint64(i+1) || h.Active != (i%2 == 0) || (i > 0 && h.At.Before(hist[i-1].At)) {
			t.Fatalf("history[%d] = %+v", i, h)
		}
	}
	if tail, _ := s.AutonomyControls().KillSwitches.History(ctx, sc, 4, 100); len(tail) != 2 || tail[0].Revision != 5 {
		t.Fatalf("history window: %+v", tail)
	}
	// Тихое удаление и правка истории невозможны даже прямым SQL; ревизия не перепрыгивает и не откатывается.
	for name, q := range map[string]string{
		"update history":   `UPDATE autonomy_kill_switch_history SET active = NOT active`,
		"delete history":   `DELETE FROM autonomy_kill_switch_history`,
		"truncate history": `TRUNCATE autonomy_kill_switch_history`,
		"delete head":      `DELETE FROM autonomy_kill_switches`,
		"truncate head":    `TRUNCATE autonomy_kill_switches CASCADE`,
		"revision jump":    `UPDATE autonomy_kill_switches SET revision = revision + 2`,
		"revision back":    `UPDATE autonomy_kill_switches SET revision = revision - 1`,
		"change scope":     `UPDATE autonomy_kill_switches SET scope_key = scope_key || 'x'`,
		"forge history":    `INSERT INTO autonomy_kill_switch_history SELECT scope_key, 99, true, 'user', 'x', 'r', 'forged', now() FROM autonomy_kill_switches`,
	} {
		if _, err := s.pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was allowed", name)
		}
	}
	if recs, _ := s.AutonomyControls().KillSwitches.History(ctx, sc, 0, 100); len(recs) != 6 {
		t.Fatal("history changed")
	}
}

func TestConcurrentWritersLoseByRevisionCAS(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	sc := ctlScopes(t)[3]
	var wins, conflicts atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: sc, Active: true,
				ExpectedRevision: 0, Actor: ctlActor, ReasonCode: "race", EventID: ctlEvent()})
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, autonomy.ErrConflict):
				conflicts.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != 7 {
		t.Fatalf("wins=%d conflicts=%d", wins.Load(), conflicts.Load())
	}
	if hist, _ := s.AutonomyControls().KillSwitches.History(context.Background(), sc, 0, 10); len(hist) != 1 {
		t.Fatalf("history: %+v", hist)
	}
}

func TestApplyIsIdempotentByEventID(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	repo := s.AutonomyControls().KillSwitches
	cmd := autonomy.KillSwitchCommand{Scope: ctlScopes(t)[1], Active: true, Actor: ctlActor, ReasonCode: "r", EventID: "evt-fixed-1"}
	a, err := repo.Apply(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	b, err := repo.Apply(ctx, cmd) // повтор после неоднозначного commit
	if err != nil || a.Revision != b.Revision || !a.At.Equal(b.At) {
		t.Fatalf("%+v %+v %v", a, b, err)
	}
	other := cmd
	other.ReasonCode = "different"
	if _, err := repo.Apply(ctx, other); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("same event, different content: %v", err)
	}
	if got, err := repo.ByEvent(ctx, cmd.Scope, "evt-fixed-1"); err != nil || got.Revision != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := repo.ByEvent(ctx, cmd.Scope, "evt-missing"); !errors.Is(err, autonomy.ErrNotFound) {
		t.Fatal(err)
	}
	// Переход в то же состояние — конфликт, а не пустая запись истории.
	if _, err := repo.Apply(ctx, autonomy.KillSwitchCommand{Scope: cmd.Scope, Active: true, ExpectedRevision: 1, Actor: ctlActor, ReasonCode: "r", EventID: ctlEvent()}); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatal(err)
	}
}

// ---- 5–6. Активный Kill Switch блокирует dispatch; все применимые scope --------------------------------------

func TestActiveKillSwitchBlocksDispatchWithEnabledRollout(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	for i, sc := range ctlScopes(t) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0) // rollout допускает именно эти Action и цель
		if _, err := guardTx(context.Background(), s, f, nil); err != nil {
			t.Fatalf("scope %d: canary alone must not deny: %v", i, err)
		}
		setSwitch(t, s, sc, true, 0)
		if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
			t.Fatalf("scope %d (%s): rollout must not bypass an active switch: %v", i, sc.Kind, err)
		}
	}
}

func TestGuardChecksEveryApplicableScopeAndOnlyThose(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	scopes := ctlScopes(t)
	for mask := 1; mask < 16; mask++ { // все комбинации одновременно активных родительских и дочерних
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		for i := range scopes {
			if mask&(1<<i) != 0 {
				setSwitch(t, s, scopes[i], true, 0)
			}
		}
		if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
			t.Fatalf("mask %04b: %v", mask, err)
		}
	}
	// Неприменимые scope не влияют: другая Organization, тот же Cluster ID в другой Organization,
	// префикс идентификатора, другая версия и другой Action, другой deployment.
	s := newControlsStore(t)
	setCanary(t, s, f, 0)
	for _, other := range []autonomy.KillSwitchScope{
		{Kind: autonomy.KillScopeOrganization, DeploymentID: ctlDep, OrganizationID: "org-b"},
		{Kind: autonomy.KillScopeOrganization, DeploymentID: ctlDep, OrganizationID: "org-a1"},
		{Kind: autonomy.KillScopeOrganization, DeploymentID: ctlDep, OrganizationID: "org"},
		{Kind: autonomy.KillScopeCluster, DeploymentID: ctlDep, OrganizationID: "org-b", ClusterID: "cl-1"},
		{Kind: autonomy.KillScopeCluster, DeploymentID: ctlDep, OrganizationID: "org-a", ClusterID: "cl-2"},
		{Kind: autonomy.KillScopeAction, DeploymentID: ctlDep, ActionID: f.ActionID, ActionVersion: 2},
		{Kind: autonomy.KillScopeAction, DeploymentID: ctlDep, ActionID: "kubernetes.deployment", ActionVersion: 1},
		{Kind: autonomy.KillScopeAction, DeploymentID: ctlDep, OrganizationID: "org-b", ActionID: f.ActionID, ActionVersion: 1},
		{Kind: autonomy.KillScopeGlobal, DeploymentID: "dep-2"},
	} {
		setSwitch(t, s, other, true, 0)
	}
	if _, err := guardTx(context.Background(), s, f, nil); err != nil {
		t.Fatalf("non-applicable switches must not deny: %v", err)
	}
	// Tenant-owned Action: применим только switch этого владельца.
	g := f
	g.ActionOwnerOrganization = "org-b"
	if _, err := guardTx(context.Background(), s, g, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
		t.Fatalf("tenant-owned action scope: %v", err)
	}
}

// ---- 7. Конкурентное включение и dispatch: линеаризация обеих очередностей, включая отсутствующие строки -------

const markerSchema = `
	CREATE TABLE test_steps (id text PRIMARY KEY, state text NOT NULL, fencing bigint NOT NULL, version bigint NOT NULL);
	CREATE TABLE test_markers (step_id text PRIMARY KEY, observed_revisions text NOT NULL)`

type markerOutcome struct {
	dispatched bool
	err        error
}

// dispatchBoundary моделирует контракт для Lane D на реальной БД: ОДНА транзакция — GuardDispatchTx первым классом
// блокировок, затем fenced CAS Step marker, затем commit. Runner вызывается только после успешного commit.
func dispatchBoundary(ctx context.Context, s *Store, f autonomy.DispatchFacts, expected *autonomy.ControlsProof, stepID string, fencing, version int64, hold func()) markerOutcome {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return markerOutcome{err: autonomy.ErrUnavailable}
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	proof, err := GuardDispatchTx(ctx, tx, f, expected, ctlAuditTrust)
	if err != nil {
		return markerOutcome{err: err}
	}
	if hold != nil {
		hold() // окно между проверкой и commit: конкурентная активация обязана упереться в блокировку
	}
	tag, err := tx.Exec(ctx, `UPDATE test_steps SET state = 'executing', version = version + 1 WHERE id = $1 AND fencing = $2 AND version = $3 AND state = 'precondition_check'`,
		stepID, fencing, version)
	if err != nil {
		return markerOutcome{err: autonomy.ErrUnavailable}
	}
	if tag.RowsAffected() != 1 {
		return markerOutcome{err: errors.New("fenced")}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO test_markers VALUES ($1, $2)`, stepID, fmt.Sprint(proof)); err != nil {
		return markerOutcome{err: autonomy.ErrUnavailable}
	}
	if err := tx.Commit(ctx); err != nil {
		return markerOutcome{err: autonomy.ErrUnavailable}
	}
	return markerOutcome{dispatched: true}
}

func seedStep(t *testing.T, s *Store, id string, fencing int64) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO test_steps VALUES ($1, 'precondition_check', $2, 1)`, id, fencing); err != nil {
		t.Fatal(err)
	}
}

func TestEnableRacesDispatchBoundaryInBothOrders(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	for i, sc := range ctlScopes(t) {
		t.Run(string(sc.Kind), func(t *testing.T) {
			s := newControlsStore(t)
			if _, err := s.pool.Exec(context.Background(), markerSchema); err != nil {
				t.Fatal(err)
			}
			setCanary(t, s, f, 0)
			// Строк Kill Switch для этих scope ещё НЕТ: сериализация обязана работать и на отсутствующих строках.
			var rows int
			_ = s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_kill_switches`).Scan(&rows)
			if rows != 0 {
				t.Fatal("scenario needs absent rows")
			}

			// Порядок 1: dispatch получил блокировки первым → он до активации; активация ждёт его commit.
			seedStep(t, s, "step-1", 1)
			inWindow, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			open := func() { once.Do(func() { close(release) }) }
			defer open() // упавшая проверка не должна оставить транзакцию dispatch открытой
			res := make(chan markerOutcome, 1)
			go func() {
				res <- dispatchBoundary(context.Background(), s, f, nil, "step-1", 1, 1, func() { close(inWindow); <-release })
			}()
			<-inWindow
			enabled := make(chan error, 1)
			go func() {
				_, err := s.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: sc, Active: true,
					Actor: ctlActor, ReasonCode: "incident", EventID: ctlEvent()})
				enabled <- err
			}()
			select {
			case err := <-enabled:
				t.Fatalf("activation completed inside the dispatch window (no linearization): %v", err)
			case <-time.After(400 * time.Millisecond):
			}
			open()
			if out := <-res; !out.dispatched {
				t.Fatalf("dispatch that won the order must commit: %+v", out)
			}
			if err := <-enabled; err != nil {
				t.Fatal(err)
			}
			// Активация, зафиксированная после boundary, не отменяет уже пересёкший её dispatch.
			var state string
			_ = s.pool.QueryRow(context.Background(), `SELECT state FROM test_steps WHERE id = 'step-1'`).Scan(&state)
			if state != "executing" {
				t.Fatalf("committed boundary was rewritten: %s", state)
			}
			// ...но следующий Step блокируется на своей границе.
			seedStep(t, s, "step-2", 1)
			if out := dispatchBoundary(context.Background(), s, f, nil, "step-2", 1, 1, nil); out.dispatched || !errors.Is(out.err, autonomy.ErrKillSwitchActive) {
				t.Fatalf("subsequent step must be blocked: %+v", out)
			}

			// Порядок 2: активация первой (выключаем и включаем заново на другом scope), dispatch после — запрещён, marker нет.
			s2 := newControlsStore(t)
			if _, err := s2.pool.Exec(context.Background(), markerSchema); err != nil {
				t.Fatal(err)
			}
			setCanary(t, s2, f, 0)
			setSwitch(t, s2, ctlScopes(t)[i], true, 0)
			seedStep(t, s2, "step-3", 1)
			if out := dispatchBoundary(context.Background(), s2, f, nil, "step-3", 1, 1, nil); out.dispatched || !errors.Is(out.err, autonomy.ErrKillSwitchActive) {
				t.Fatalf("dispatch after activation: %+v", out)
			}
			var n int
			_ = s2.pool.QueryRow(context.Background(), `SELECT count(*) FROM test_markers`).Scan(&n)
			if n != 0 {
				t.Fatal("a marker was committed although the switch was active")
			}
		})
	}
}

func TestObserveControlsUsesCanonicalCombinedScopeLockOrder(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	other := openSecondStore(t, s)
	facts := ctlFacts()
	scopes := ctlScopes(t)
	rollout := setCanary(t, s, facts, 0).Config.Scope
	ctx := context.Background()

	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := observeControlsTx(ctx, first, scopes, rollout); err != nil {
		t.Fatal(err)
	}

	second, err := other.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(context.WithoutCancel(ctx)) }()
	reversed := append([]autonomy.KillSwitchScope(nil), scopes...)
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}
	result := make(chan error, 1)
	go func() {
		_, err := observeControlsTx(ctx, second, reversed, rollout)
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("reverse-order observer should wait on the first transaction's combined scope locks, got %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("reverse-order observer failed after canonical locks released: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("combined scope observer remained blocked; possible lock-order inversion")
	}
	if err := second.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Стресс: любой dispatch, чья граница началась ПОСЛЕ возврата Apply активации, обязан быть запрещён.
func TestNoDispatchStartsAfterActivationReturned(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, markerSchema); err != nil {
		t.Fatal(err)
	}
	f := ctlFacts()
	setCanary(t, s, f, 0)
	const workers, perWorker = 6, 12
	for w := 0; w < workers; w++ {
		for i := 0; i < perWorker; i++ {
			seedStep(t, s, fmt.Sprintf("st-%d-%d", w, i), 1)
		}
	}
	var activated atomic.Bool
	var violations, dispatched, denied atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				after := activated.Load() // флаг читается ДО начала границы
				out := dispatchBoundary(ctx, s, f, nil, fmt.Sprintf("st-%d-%d", w, i), 1, 1, nil)
				switch {
				case out.dispatched:
					dispatched.Add(1)
					if after {
						violations.Add(1)
					}
				case errors.Is(out.err, autonomy.ErrKillSwitchActive):
					denied.Add(1)
				default:
					t.Errorf("unexpected: %v", out.err)
				}
			}
		}(w)
	}
	time.Sleep(30 * time.Millisecond)
	setSwitch(t, s, ctlScopes(t)[0], true, 0)
	activated.Store(true)
	wg.Wait()
	if violations.Load() != 0 {
		t.Fatalf("%d dispatches crossed the boundary after the activation had returned", violations.Load())
	}
	var markers int
	_ = s.pool.QueryRow(ctx, `SELECT count(*) FROM test_markers`).Scan(&markers)
	if int32(markers) != dispatched.Load() || dispatched.Load()+denied.Load() != workers*perWorker {
		t.Fatalf("markers=%d dispatched=%d denied=%d", markers, dispatched.Load(), denied.Load())
	}
	t.Logf("dispatched before activation: %d, denied after: %d", dispatched.Load(), denied.Load())
}

// ---- 8. Устаревшая ревизия ----------------------------------------------------------------------------------

func TestStaleRevisionBlocksDispatchAtBoundary(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	f := ctlFacts()
	setCanary(t, s, f, 0)
	guard, _ := autonomy.NewDispatchGuard(ctlDep, s.AutonomyControls().Reader)
	td := autonomy.TrustedDispatch{Organization: f.Organization, Cluster: f.Cluster, ActionID: f.ActionID, ActionVersion: f.ActionVersion,
		Target: f.Target, ProfileID: f.ProfileID, ProfileRevision: f.ProfileRevision}
	proof, err := guard.Check(context.Background(), td) // SecurityGate preflight: пока всё чисто
	if err != nil {
		t.Fatal(err)
	}
	// Между preflight и границей: включили и выключили. Состояние снова «неактивно», но решение устарело.
	sc := ctlScopes(t)[2]
	setSwitch(t, s, sc, true, 0)
	setSwitch(t, s, sc, false, 1)
	if _, err := guardTx(context.Background(), s, f, &proof); !errors.Is(err, autonomy.ErrKillSwitchStale) {
		t.Fatalf("stale proof must deny at the boundary: %v", err)
	}
	if _, err := guard.VerifyAtBoundary(context.Background(), td, proof); !errors.Is(err, autonomy.ErrKillSwitchStale) {
		t.Fatal(err)
	}
	// Свежий proof проходит.
	fresh, err := guardTx(context.Background(), s, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guardTx(context.Background(), s, f, &fresh); err != nil {
		t.Fatal(err)
	}
	// Изменение rollout тоже делает proof устаревшим.
	ro, _ := s.AutonomyControls().Rollouts.Read(context.Background(), canaryConfig(f).Scope)
	cfg := canaryConfig(f)
	cfg.Stop.WindowSeconds = 900
	if _, err := s.AutonomyControls().Rollouts.Apply(context.Background(), autonomy.RolloutCommand{Config: cfg, ExpectedRevision: ro.Revision,
		Actor: ctlActor, ReasonCode: "tune", EventID: ctlEvent()}); err != nil {
		t.Fatal(err)
	}
	if _, err := guardTx(context.Background(), s, f, &fresh); !errors.Is(err, autonomy.ErrKillSwitchStale) {
		t.Fatalf("rollout revision change: %v", err)
	}
}

// ---- 9. Недоступное, зависшее и повреждённое хранилище → deny -------------------------------------------------

func TestStorageFailuresDeny(t *testing.T) {
	f := ctlFacts()
	t.Run("unavailable", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		s.Close()
		c := s.AutonomyControls()
		sc := ctlScopes(t)[0]
		if _, err := c.KillSwitches.Read(context.Background(), sc); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatal(err)
		}
		if _, err := c.KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: sc, Active: true, Actor: ctlActor, ReasonCode: "x", EventID: ctlEvent()}); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatal(err)
		}
		g, _ := autonomy.NewDispatchGuard(ctlDep, c.Reader)
		if _, err := g.Check(context.Background(), autonomy.TrustedDispatch{Organization: f.Organization, Cluster: f.Cluster, ActionID: f.ActionID,
			ActionVersion: 1, Target: f.Target, ProfileID: f.ProfileID, ProfileRevision: 1}); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("guard must deny when the store is down: %v", err)
		}
	})
	t.Run("cancelled-context", func(t *testing.T) {
		s := newControlsStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := s.AutonomyControls().Reader.Observe(ctx, ctlScopes(t), canaryConfig(f).Scope); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatal(err)
		}
		if _, err := guardTx(ctx, s, f, nil); err == nil {
			t.Fatal("dispatch with a cancelled context must be denied")
		}
	})
	t.Run("lock-timeout", func(t *testing.T) {
		s := newControlsStore(t)
		old := controlLockTimeout
		controlLockTimeout = "300ms"
		defer func() { controlLockTimeout = old }()
		holder, err := s.pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(context.Background(), `SELECT pg_advisory_xact_lock($1)`, controlLockID(ctlScopes(t)[1].Key())); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = s.AutonomyControls().Reader.Observe(context.Background(), ctlScopes(t), canaryConfig(f).Scope)
		if !errors.Is(err, autonomy.ErrUnavailable) || time.Since(start) > 5*time.Second {
			t.Fatalf("a hung competitor must lead to deny, not to a wait: %v after %v", err, time.Since(start))
		}
		if _, err := s.AutonomyControls().KillSwitches.Apply(context.Background(), autonomy.KillSwitchCommand{Scope: ctlScopes(t)[1], Active: true,
			Actor: ctlActor, ReasonCode: "x", EventID: ctlEvent()}); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatal(err)
		}
	})
	t.Run("corrupted-row", func(t *testing.T) {
		s := newControlsStore(t)
		sc := ctlScopes(t)[1]
		// Строка с ключом одной Organization, но колонками другой: это повреждение, а не «нет записи».
		if _, err := s.pool.Exec(context.Background(), `
			INSERT INTO autonomy_kill_switches VALUES ($1,'organization',$2,'org-evil','','',0,false,1,'user','x','r','e',now())`, sc.Key(), ctlDep); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AutonomyControls().KillSwitches.Read(context.Background(), sc); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("corruption must fail closed: %v", err)
		}
		if _, err := guardTx(context.Background(), s, ctlFacts(), nil); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("guard on a corrupted row: %v", err)
		}
	})
	t.Run("corrupted-rollout", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		// Повреждение имитируем в обход триггеров (штатно прямой UPDATE head без шага ревизии запрещён).
		if _, err := s.pool.Exec(context.Background(), `ALTER TABLE autonomy_rollouts DISABLE TRIGGER USER;
			UPDATE autonomy_rollouts SET config = '{"stage":"canary","unknown":1}'`); err != nil {
			t.Fatal(err)
		}
		if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("%v", err)
		}
	})
}

// ---- 10. Fencing и повторная проверка непосредственно перед side effect ---------------------------------------

func TestFencingAndRecheckImmediatelyBeforeSideEffect(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, markerSchema); err != nil {
		t.Fatal(err)
	}
	f := ctlFacts()
	setCanary(t, s, f, 0)
	var runnerCalls atomic.Int32
	run := func(o markerOutcome) {
		if o.dispatched {
			runnerCalls.Add(1) // Runner вызывается только после commit boundary
		}
	}

	// 1) Preflight прошёл, затем включили Kill Switch: граница всё равно перепроверяет и запрещает.
	seedStep(t, s, "s1", 7)
	guard, _ := autonomy.NewDispatchGuard(ctlDep, s.AutonomyControls().Reader)
	td := autonomy.TrustedDispatch{Organization: f.Organization, Cluster: f.Cluster, ActionID: f.ActionID, ActionVersion: 1, Target: f.Target, ProfileID: f.ProfileID, ProfileRevision: 1}
	pre, err := guard.Check(ctx, td)
	if err != nil {
		t.Fatal(err)
	}
	setSwitch(t, s, ctlScopes(t)[3], true, 0)
	out := dispatchBoundary(ctx, s, f, &pre, "s1", 7, 1, nil)
	run(out)
	if out.dispatched || runnerCalls.Load() != 0 || !errors.Is(out.err, autonomy.ErrKillSwitchActive) {
		t.Fatalf("%+v calls=%d", out, runnerCalls.Load())
	}
	setSwitch(t, s, ctlScopes(t)[3], false, 1)

	// 2) Потерянный fence (другой воркер забрал lease с большим токеном): marker не коммитится, Runner не вызывается,
	//    даже когда Kill Switch не активен. Блокировки control-состояния откатываются вместе с транзакцией.
	if _, err := s.pool.Exec(ctx, `UPDATE test_steps SET fencing = 8 WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	out = dispatchBoundary(ctx, s, f, nil, "s1", 7, 1, nil)
	run(out)
	if out.dispatched || runnerCalls.Load() != 0 {
		t.Fatalf("stale fencing token dispatched: %+v", out)
	}
	if _, err := s.AutonomyControls().KillSwitches.Apply(ctx, autonomy.KillSwitchCommand{Scope: ctlScopes(t)[0], Active: true, Actor: ctlActor,
		ReasonCode: "x", EventID: ctlEvent()}); err != nil {
		t.Fatalf("locks must be released after a rolled-back boundary: %v", err)
	}
	setSwitch(t, s, ctlScopes(t)[0], false, 1)

	// 3) Нормальный путь: fence верен, controls чисты — marker коммитится, Runner вызывается один раз.
	out = dispatchBoundary(ctx, s, f, nil, "s1", 8, 1, nil)
	run(out)
	if !out.dispatched || runnerCalls.Load() != 1 {
		t.Fatalf("%+v calls=%d", out, runnerCalls.Load())
	}
	// 4) Повтор той же границы (повторная обработка команды) не диспатчит второй раз: Step уже executing.
	out = dispatchBoundary(ctx, s, f, nil, "s1", 8, 1, nil)
	run(out)
	if out.dispatched || runnerCalls.Load() != 1 {
		t.Fatalf("second dispatch of the same step: %+v", out)
	}
}

// ---- Rollout ------------------------------------------------------------------------------------------------

func TestRolloutIsDenyByDefaultVersionedAndRestrictOnly(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	f := ctlFacts()
	if _, err := guardTx(ctx, s, f, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatalf("no rollout row must mean observe_only: %v", err)
	}
	rec := setCanary(t, s, f, 0)
	if rec.Revision != 1 {
		t.Fatal(rec)
	}
	if _, err := guardTx(ctx, s, f, nil); err != nil {
		t.Fatalf("exact canary target: %v", err)
	}
	other := f
	other.Target.UID = "uid-other"
	if _, err := guardTx(ctx, s, other, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatalf("a target that is not listed: %v", err)
	}
	// Откат — только конфигурация: возврат в observe_only снова запрещает.
	back := autonomy.RolloutConfig{Scope: canaryConfig(f).Scope, Stage: autonomy.RolloutObserveOnly}
	if _, err := s.AutonomyControls().Rollouts.Apply(ctx, autonomy.RolloutCommand{Config: back, ExpectedRevision: 1, Actor: ctlActor, ReasonCode: "stop", EventID: ctlEvent()}); err != nil {
		t.Fatal(err)
	}
	if _, err := guardTx(ctx, s, f, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatal(err)
	}
	hist, err := s.AutonomyControls().Rollouts.History(ctx, back.Scope, 0, 10)
	if err != nil || len(hist) != 2 || hist[0].Config.Stage != autonomy.RolloutCanary || hist[1].Config.Stage != autonomy.RolloutObserveOnly {
		t.Fatalf("%+v %v", hist, err)
	}
	// CAS и неизменяемость истории.
	if _, err := s.AutonomyControls().Rollouts.Apply(ctx, autonomy.RolloutCommand{Config: canaryConfig(f), ExpectedRevision: 1, Actor: ctlActor, ReasonCode: "x", EventID: ctlEvent()}); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE autonomy_rollout_history SET stage = 'canary'`, `DELETE FROM autonomy_rollout_history`, `TRUNCATE autonomy_rollout_history`, `DELETE FROM autonomy_rollouts`} {
		if _, err := s.pool.Exec(ctx, q); err == nil {
			t.Errorf("%s was allowed", q)
		}
	}
	// Rollout одной Organization/Cluster не распространяется на другие.
	g := f
	g.Cluster = "cl-2"
	g.Target.ClusterID = "cl-2"
	if _, err := guardTx(ctx, s, g, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatal(err)
	}
}

// ---- Сервис поверх PostgreSQL и Critical Audit ---------------------------------------------------------------

func TestServiceWithCriticalAuditOnPostgres(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	svc := controlsService(t, s)
	sc := autonomy.KillSwitchScope{Kind: autonomy.KillScopeOrganization, DeploymentID: ctlDep, OrganizationID: s.OrgID()}
	rec, err := svc.SetKillSwitch(ctx, ctlActor, sc, true, 0, "incident")
	if err != nil || rec.Revision != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
	out, err := s.CriticalRecorder().GetOutcome(ctx, s.OrgID(), rec.AuditEventID)
	if err != nil || out.Result != audit.CriticalSucceeded || out.ResourceRevision != 1 {
		t.Fatalf("critical outcome: %+v %v", out, err)
	}
	in, err := s.CriticalRecorder().(audit.CriticalIntentReader).GetIntent(ctx, s.OrgID(), rec.AuditEventID)
	if err != nil || in.Action != "autonomy.killswitch.enable" || in.ActorID != "alice" {
		t.Fatalf("critical intent: %+v %v", in, err)
	}
	// Global scope пишется под доверенной Organization Critical Audit deployment, а не под Organization оператора.
	gl, err := svc.SetKillSwitch(ctx, ctlActor, autonomy.KillSwitchScope{Kind: autonomy.KillScopeGlobal, DeploymentID: ctlDep}, true, 0, "incident")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CriticalRecorder().GetOutcome(ctx, "org-ops", gl.AuditEventID); err != nil {
		t.Fatal(err)
	}
	// Конфликтующая мутация — определённый отказ с outcome failed.
	if _, err := svc.SetKillSwitch(ctx, ctlActor, sc, false, 0, "stale"); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatal(err)
	}
	// Секретов в audit-метаданных нет: только непрозрачные идентификаторы и безопасный код причины.
	if in.ResourceID == sc.OrganizationID || in.RequestDigest == "" {
		t.Fatalf("%+v", in)
	}
	// Rollout через сервис.
	f := ctlFacts()
	f.Organization = s.OrgID()
	ro, err := svc.SetRollout(ctx, ctlActor, canaryConfig(f), 0, "canary")
	if err != nil || ro.Revision != 1 {
		t.Fatalf("%+v %v", ro, err)
	}
}

// ---- Предложение схемы: up / down ---------------------------------------------------------------------------

func TestMigration0037DownRefusesToDropRecordedHistory(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	setSwitch(t, s, ctlScopes(t)[1], true, 0)
	m37 := migrationByVersion(t, 37)
	if _, err := s.pool.Exec(ctx, m37.Down); err == nil {
		t.Fatal("down migration must refuse to destroy recorded transition history")
	}
	// Схема цела после отказа.
	if recs, _ := s.AutonomyControls().KillSwitches.History(ctx, ctlScopes(t)[1], 0, 10); len(recs) != 1 {
		t.Fatal("history lost")
	}
	// Пустая схема откатывается и накатывается заново (up/down симметричны).
	s2 := newControlsStore(t)
	if _, err := s2.pool.Exec(ctx, m37.Down); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.pool.Exec(ctx, m37.Up); err != nil {
		t.Fatal(err)
	}
}

func TestRolloutStopCriteriaCountsOneTerminalStepAndDeniesNextDispatch(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	f := ctlFacts()
	rollout := setCanary(t, s, f, 0)
	ctx := context.Background()
	planDigest := "sha256:" + fmt.Sprintf("%064x", 1)
	initial, err := s.AutonomyControls().Rollouts.StopState(ctx, rollout.Config.Scope, rollout.Revision)
	if err != nil || initial.Stopped || initial.RolloutRevision != rollout.Revision {
		t.Fatalf("initial StopCriteria readback = %+v, %v; want an unstopped current revision", initial, err)
	}
	if _, err := s.AutonomyControls().Rollouts.StopState(ctx, rollout.Config.Scope, rollout.Revision+1); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale StopCriteria revision must be rejected, got %v", err)
	}

	record := func(store *Store, outcome autonomy.RolloutTerminalOutcome) autonomy.RolloutStopState {
		t.Helper()
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := LockRolloutOutcomeTx(ctx, tx, rollout.Config.Scope); err != nil {
			t.Fatalf("lock rollout outcome: %v", err)
		}
		state, err := RecordRolloutStepOutcomeTx(ctx, tx, rollout.Config.Scope, rollout.Revision, 1,
			"run-stop-1", "step-stop-1", planDigest, outcome)
		if err != nil {
			t.Fatalf("record terminal Step: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return state
	}

	state := record(s, autonomy.RolloutStepFailed)
	if !state.Stopped || state.FailedSteps != 1 || state.ReasonCode != "max_failed_steps" {
		t.Fatalf("StopCriteria did not latch at one failed Step: %+v", state)
	}
	observed, err := s.AutonomyControls().Rollouts.StopState(ctx, rollout.Config.Scope, rollout.Revision)
	if err != nil || !observed.Stopped || observed.ReasonCode != state.ReasonCode || observed.FailedSteps != state.FailedSteps ||
		observed.RolloutRevision != rollout.Revision || observed.Scope != rollout.Config.Scope {
		t.Fatalf("durable StopCriteria readback = %+v, %v; want the latched state %+v", observed, err, state)
	}
	// Replaying the same Step on an independent pool must not increment the count.
	other := openSecondStore(t, s)
	replay := record(other, autonomy.RolloutStepFailed)
	if !replay.Stopped || replay.FailedSteps != 1 {
		t.Fatalf("duplicate Step changed stop count: %+v", replay)
	}
	if _, err := guardTx(ctx, s, f, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatalf("dispatch after StopCriteria threshold: %v; want ErrRolloutDenied", err)
	}
}

func TestRolloutOutcomeConflictingStepReplayFailsClosed(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	f := ctlFacts()
	rollout := setCanary(t, s, f, 0)
	ctx := context.Background()
	record := func(outcome autonomy.RolloutTerminalOutcome) error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := LockRolloutOutcomeTx(ctx, tx, rollout.Config.Scope); err != nil {
			return err
		}
		_, err = RecordRolloutStepOutcomeTx(ctx, tx, rollout.Config.Scope, rollout.Revision, 1,
			"run-stop-2", "step-stop-2", "sha256:"+fmt.Sprintf("%064x", 2), outcome)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := record(autonomy.RolloutStepFailed); err != nil {
		t.Fatal(err)
	}
	if err := record(autonomy.RolloutStepUnknown); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("conflicting terminal Step replay returned %v; want ErrConflict", err)
	}
}

func TestRolloutOutcomeLockSerializesWithDispatchAcrossConnections(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	other := openSecondStore(t, s)
	f := ctlFacts()
	rollout := setCanary(t, s, f, 0)
	ctx := context.Background()
	holder, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockRolloutOutcomeTx(ctx, holder, rollout.Config.Scope); err != nil {
		t.Fatal(err)
	}

	guardDone := make(chan error, 1)
	go func() { _, err := guardTx(ctx, other, f, nil); guardDone <- err }()
	select {
	case err := <-guardDone:
		t.Fatalf("dispatch did not wait for rollout outcome lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if _, err := RecordRolloutStepOutcomeTx(ctx, holder, rollout.Config.Scope, rollout.Revision, 1,
		"run-lock-1", "step-lock-1", "sha256:"+fmt.Sprintf("%064x", 3), autonomy.RolloutStepUnknown); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-guardDone:
		if !errors.Is(err, autonomy.ErrRolloutDenied) {
			t.Fatalf("dispatch after committed threshold returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch remained blocked after outcome transaction committed")
	}
}

func TestRolloutStopCriteriaCountsLatestOutcomePerStepVersion(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	f := ctlFacts()
	config := canaryConfig(f)
	config.Stop.MaxFailedSteps = 2
	config.Stop.MaxUnknownOutcomes = 2
	rollout, err := s.AutonomyControls().Rollouts.Apply(context.Background(), autonomy.RolloutCommand{Config: config,
		ExpectedRevision: 0, Actor: ctlActor, ReasonCode: "canary", EventID: ctlEvent()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	write := func(stepID string, version uint64, outcome autonomy.RolloutTerminalOutcome) autonomy.RolloutStopState {
		t.Helper()
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := LockRolloutOutcomeTx(ctx, tx, rollout.Config.Scope); err != nil {
			t.Fatal(err)
		}
		state, err := RecordRolloutStepOutcomeTx(ctx, tx, rollout.Config.Scope, rollout.Revision, version,
			"run-latest", stepID, "sha256:"+fmt.Sprintf("%064x", 4), outcome)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if state := write("step-latest-a", 1, autonomy.RolloutStepUnknown); state.Stopped {
		t.Fatalf("one unknown Step tripped threshold two: %+v", state)
	}
	state := write("step-latest-a", 2, autonomy.RolloutStepResolved)
	if state.Stopped || state.UnknownOutcomes != 0 {
		t.Fatalf("resolved Step still counted as unknown: %+v", state)
	}
	state = write("step-latest-b", 1, autonomy.RolloutStepUnknown)
	if state.Stopped || state.UnknownOutcomes != 1 {
		t.Fatalf("latest distinct Step count is wrong: %+v", state)
	}
	state = write("step-latest-c", 1, autonomy.RolloutStepUnknown)
	if !state.Stopped || state.UnknownOutcomes != 2 {
		t.Fatalf("threshold did not count distinct terminal Steps: %+v", state)
	}
}

func TestRunStepOutcomeWriterUsesRolloutLockAndStopCriteria(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	owner, runID, stepID := insertRunFixture(t, s)
	f := rolloutFactsForFixture(s)
	f.ProfileID, f.ProfileRevision = "prof-1", 1
	rollout := setCanary(t, s, f, 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	claim := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "rollout-worker",
		ExpectedVersion: 1, CommandID: "rollout-claim", LeaseDuration: time.Minute, Purpose: runDomain.LeaseExecution}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	precondition, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "precondition", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	pre := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: claimed.Step().Version(),
		CommandID: "rollout-precondition", WorkerID: "rollout-worker", FencingToken: claimed.Step().Lease().FencingToken(),
		LeaseRevision: claimed.Step().Lease().Revision(), Transition: precondition}
	pre.CommandDigest, err = runDomain.TransitionStepCommandDigest(pre)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := repo.TransitionStep(ctx, pre)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := runDomain.NewStepTransition(runDomain.StepFailed, "provider_failed", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: prepared.Step().Version(),
		CommandID: "rollout-failed", WorkerID: "rollout-worker", FencingToken: prepared.Step().Lease().FencingToken(),
		LeaseRevision: prepared.Step().Lease().Revision(), Transition: failed}
	cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	rollbackTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStepWithRolloutTx(ctx, rollbackTx, cmd, binding); err != nil {
		_ = rollbackTx.Rollback(ctx)
		t.Fatalf("rollout-aware caller-tx transition: %v", err)
	}
	if err := rollbackTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	commitTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	committedReceipt, err := repo.TransitionStepWithRolloutTx(ctx, commitTx, cmd, binding)
	if err != nil {
		_ = commitTx.Rollback(ctx)
		t.Fatalf("rollout-aware terminal transition: %v", err)
	}
	if committedReceipt.Replayed() {
		t.Fatal("rolled-back caller transaction left a durable command receipt")
	}
	if err := commitTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wrongBinding := binding
	wrongBinding.Revision++
	if _, err := repo.TransitionStepWithRollout(ctx, cmd, wrongBinding); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("command replay accepted a different rollout binding: %v", err)
	}
	if _, err := guardTx(ctx, s, f, nil); !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatalf("next dispatch was not denied after Step failure: %v", err)
	}
}
