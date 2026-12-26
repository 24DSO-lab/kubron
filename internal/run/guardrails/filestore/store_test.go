// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

func TestConcurrentReservationsNeverExceedLimit(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	const workers = 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	success, exhausted := 0, 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := command(t, fmt.Sprintf("run-%d", i), autonomy.BudgetConcurrentRuns, 3, autonomy.BudgetWindowNone, time.Time{})
			_, err := store.Reserve(context.Background(), cmd)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				success++
			} else if errors.Is(err, guardrails.ErrExhausted) {
				exhausted++
			} else {
				t.Errorf("reserve: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if success != 3 || exhausted != workers-3 {
		t.Fatalf("success=%d exhausted=%d", success, exhausted)
	}
}

func TestUnknownAttemptRemainsChargedAcrossReplayAndRestart(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(root, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	cmd := command(t, "run-1", autonomy.BudgetActionAttempts, 1, autonomy.BudgetWindowFixed, at)
	cmd.KeyBase.StepID = "step-1"
	cmd.KeyBase.AttemptID = "attempt-1"
	first, err := store.Reserve(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := store.Reserve(context.Background(), cmd)
	if err != nil || !replay.Replayed || len(replay.Reservations) != 1 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	_, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{first.Reservations[0].Key}, Kind: guardrails.SettlementUnknown, At: at.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	// Reopen against the same durable coordinator and file: held_unknown is still charged.
	store, err = Open(root, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	second := cmd
	second.KeyBase.AttemptID = "attempt-2"
	second.KeyBase.RunID = "run-2"
	second.KeyBase.PlanID = "plan-2"
	if _, err = store.Reserve(context.Background(), second); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("Unknown reservation was refunded: %v", err)
	}
}

func TestPreDispatchReleaseIsIdempotentAndAllowsNewAttempt(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	cmd := command(t, "run-1", autonomy.BudgetActionAttempts, 1, autonomy.BudgetWindowFixed, at)
	cmd.KeyBase.StepID = "step-1"
	cmd.KeyBase.AttemptID = "attempt-1"
	first, err := store.Reserve(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	settle := guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{first.Reservations[0].Key}, Kind: guardrails.SettlementPreDispatchBlocked, At: at.Add(time.Second), EvidenceRef: "dispatch-not-started", ProvesNotDispatched: true}
	if _, err = store.Settle(context.Background(), settle); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Settle(context.Background(), settle); err != nil {
		t.Fatalf("idempotent settlement: %v", err)
	}
	cmd.KeyBase.AttemptID = "attempt-2"
	cmd.KeyBase.RunID = "run-2"
	cmd.KeyBase.PlanID = "plan-2"
	if _, err = store.Reserve(context.Background(), cmd); err != nil {
		t.Fatalf("released pre-dispatch reservation still consumes attempt budget: %v", err)
	}
}

func command(t *testing.T, runID string, dimension autonomy.BudgetDimension, limit uint64, windowKind autonomy.BudgetWindowKind, at time.Time) guardrails.ReservationCommand {
	t.Helper()
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	now := at
	if now.IsZero() {
		now = time.Now().UTC()
	}
	window := autonomy.BudgetWindow{Kind: windowKind}
	if windowKind == autonomy.BudgetWindowFixed {
		window.Duration = time.Hour
	}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "budget-" + string(dimension), Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Dimension: dimension, Limit: limit, Window: window, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance(now)}
	target := guardrails.TargetIdentity{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "app", UID: "uid-1"}
	charge := guardrails.BudgetCharge{Rule: rule, Amount: 1}
	if dimension == autonomy.BudgetUniqueTargets {
		charge.TargetDigest, _ = target.Digest()
	}
	if windowKind == autonomy.BudgetWindowFixed {
		w, err := guardrails.ResolveBudgetWindow(rule, now)
		if err != nil {
			t.Fatal(err)
		}
		charge.Window = w
	}
	return guardrails.ReservationCommand{KeyBase: guardrails.ReservationKey{OrganizationID: "org-1", Owner: owner, PlanID: "plan-" + runID, PlanDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", RunID: runID}, PlanDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Action: autonomy.ActionRef{ID: "action.test", Version: 1}, Target: target, PolicyRevision: 1, At: now, Charges: []guardrails.BudgetCharge{charge}, AuditRef: "audit-1"}
}
func provenance(at time.Time) autonomy.Provenance {
	return autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user", UpdatedByID: "user-1", CreatedAt: at, UpdatedAt: at}
}

func TestReconciledNotDispatchedDoesNotRefundAttemptAfterBoundary(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	cmd := command(t, "run-1", autonomy.BudgetActionAttempts, 1, autonomy.BudgetWindowFixed, at)
	cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = "step-1", "attempt-1"
	first, err := store.Reserve(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	key := first.Reservations[0].Key
	if _, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{key}, Kind: guardrails.SettlementUnknown, At: at.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{key}, Kind: guardrails.SettlementReconciledNotDispatched, At: at.Add(2 * time.Second), EvidenceRef: "runner-proof", ProvesNotDispatched: true}); err != nil {
		t.Fatal(err)
	}
	cmd.KeyBase.RunID, cmd.KeyBase.PlanID, cmd.KeyBase.AttemptID = "run-2", "plan-run-2", "attempt-2"
	if _, err = store.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("boundary attempt was refunded: %v", err)
	}
}

func TestConcurrentRunUnknownRemainsHeldUntilTerminalSettlement(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := command(t, "run-1", autonomy.BudgetConcurrentRuns, 1, autonomy.BudgetWindowNone, time.Time{})
	at := cmd.At
	first, err := store.Reserve(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	key := first.Reservations[0].Key
	if _, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{key}, Kind: guardrails.SettlementUnknown, At: at}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{key}, Kind: guardrails.SettlementReconciledDispatched, At: at.Add(time.Second), EvidenceRef: "reconciled"}); err != nil {
		t.Fatal(err)
	}
	second := command(t, "run-2", autonomy.BudgetConcurrentRuns, 1, autonomy.BudgetWindowNone, time.Time{})
	if _, err = store.Reserve(context.Background(), second); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("concurrency released before terminal Run: %v", err)
	}
	if _, err = store.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{key}, Kind: guardrails.SettlementRunTerminal, At: at.Add(2 * time.Second), EvidenceRef: "run-terminal", NoFurtherDispatch: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Reserve(context.Background(), second); err != nil {
		t.Fatalf("terminal Run did not release concurrency: %v", err)
	}
}

func TestParentAndTeamBudgetsComposeWithoutChildExpansion(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	orgOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	teamOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	provenance := provenance(at)
	window := autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}
	parent := autonomy.BudgetRule{SchemaVersion: 1, ID: "org-runs", Owner: orgOwner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Dimension: autonomy.BudgetRunsPerWindow, Limit: 1, Window: window, Revision: 1, PolicyRef: "org-policy", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance}
	child := autonomy.BudgetRule{SchemaVersion: 1, ID: "team-runs", Owner: teamOwner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1", TeamID: "team-1"}, Dimension: autonomy.BudgetRunsPerWindow, Limit: 5, Window: window, Revision: 1, PolicyRef: "team-policy", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance}
	makeCommand := func(runID string) guardrails.ReservationCommand {
		base := guardrails.ReservationKey{OrganizationID: "org-1", Owner: teamOwner, PlanID: "plan-" + runID, PlanDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", RunID: runID}
		charges := make([]guardrails.BudgetCharge, 0, 2)
		for _, rule := range []autonomy.BudgetRule{parent, child} {
			w, err := guardrails.ResolveBudgetWindow(rule, at)
			if err != nil {
				t.Fatal(err)
			}
			charges = append(charges, guardrails.BudgetCharge{Rule: rule, Amount: 1, Window: w})
		}
		return guardrails.ReservationCommand{KeyBase: base, PlanDigest: base.PlanDigest, Action: autonomy.ActionRef{ID: "action.test", Version: 1}, Target: guardrails.TargetIdentity{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "app", UID: "uid-1"}, PolicyRevision: 1, At: at, Charges: charges, AuditRef: "audit-parent-child"}
	}
	if _, err := store.Reserve(context.Background(), makeCommand("run-parent-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(context.Background(), makeCommand("run-parent-2")); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("child limit expanded exhausted organization budget: %v", err)
	}
}

func TestUniqueTargetsUseExactUIDIdentity(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	first := command(t, "run-target-1", autonomy.BudgetUniqueTargets, 1, autonomy.BudgetWindowFixed, at)
	if _, err := store.Reserve(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	second := command(t, "run-target-2", autonomy.BudgetUniqueTargets, 1, autonomy.BudgetWindowFixed, at.Add(time.Minute))
	if _, err := store.Reserve(context.Background(), second); err != nil {
		t.Fatalf("same exact object should not consume another unique target: %v", err)
	}
	third := second
	third.KeyBase.RunID, third.KeyBase.PlanID = "run-target-3", "plan-run-target-3"
	third.Target.UID = "uid-2"
	third.Charges = append([]guardrails.BudgetCharge(nil), second.Charges...)
	third.Charges[0].TargetDigest, _ = third.Target.Digest()
	if _, err := store.Reserve(context.Background(), third); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("distinct UID bypassed unique target limit: %v", err)
	}
}

func TestBlastRadiusAndMinimumIntervalAreFailClosed(t *testing.T) {
	coord := revisioncoord.New()
	store, err := Open(t.TempDir(), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	base := command(t, "run-blast-1", autonomy.BudgetBlastRadius, 3, autonomy.BudgetWindowNone, at)
	contract := autonomy.ImpactContractRef{ActionID: "action.test", ActionVersion: 1, Revision: 2, Digest: "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", Unit: "pods"}
	blastRule := base.Charges[0].Rule
	blastRule.ImpactContract = contract
	blast := guardrails.BudgetCharge{Rule: blastRule, Amount: 2, Impact: &guardrails.ImpactEvidence{Contract: contract, Estimate: 2, ObservedAt: at.Add(-time.Second), FreshUntil: at.Add(time.Minute), EvidenceRef: "impact-estimate"}}
	base.Charges = []guardrails.BudgetCharge{blast}
	if _, err := store.Reserve(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	tooLarge := base
	tooLarge.KeyBase.RunID, tooLarge.KeyBase.PlanID = "run-blast-2", "plan-run-blast-2"
	tooLarge.Charges = []guardrails.BudgetCharge{{Rule: blastRule, Amount: 4, Impact: &guardrails.ImpactEvidence{Contract: contract, Estimate: 4, ObservedAt: at, FreshUntil: at.Add(time.Minute), EvidenceRef: "impact-estimate-2"}}}
	if _, err := store.Reserve(context.Background(), tooLarge); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("blast radius over limit was admitted: %v", err)
	}

	interval := command(t, "run-frequency-1", autonomy.BudgetMinimumInterval, 1, autonomy.BudgetWindowFixed, at)
	intervalRule := interval.Charges[0].Rule
	intervalRule.Window.Duration = 10 * time.Minute
	interval.Charges[0].Rule = intervalRule
	interval.Charges[0].Window, err = guardrails.ResolveBudgetWindow(intervalRule, at)
	if err != nil {
		t.Fatal(err)
	}
	interval.Charges[0].Frequency = guardrails.FrequencyIdentity{SourceID: "trigger-source-1", Owner: intervalRule.Owner, Action: interval.Action}
	if _, err := store.Reserve(context.Background(), interval); err != nil {
		t.Fatal(err)
	}
	next := interval
	next.KeyBase.RunID, next.KeyBase.PlanID = "run-frequency-2", "plan-run-frequency-2"
	next.At = at.Add(5 * time.Minute)
	next.Charges = append([]guardrails.BudgetCharge(nil), interval.Charges...)
	next.Charges[0].Window, err = guardrails.ResolveBudgetWindow(intervalRule, next.At)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(context.Background(), next); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("minimum interval was bypassed: %v", err)
	}
	next.At = at.Add(11 * time.Minute)
	next.Charges[0].Window, err = guardrails.ResolveBudgetWindow(intervalRule, next.At)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(context.Background(), next); err != nil {
		t.Fatalf("minimum interval did not reopen: %v", err)
	}
}

type syncDirFailFS struct {
	atomicfile.OS
	calls     int
	failAfter int
}

func (f *syncDirFailFS) SyncDir(dir string) error {
	f.calls++
	if f.calls > f.failAfter {
		return errors.New("simulated ambiguous directory sync")
	}
	return f.OS.SyncDir(dir)
}

func TestAmbiguousCommitPoisonsFileLedgerAndFailsClosed(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	fs := &syncDirFailFS{failAfter: 1}
	store, err := Open(root, coord, Options{FS: fs})
	if err != nil {
		t.Fatal(err)
	}
	cmd := command(t, "run-ambiguous", autonomy.BudgetConcurrentRuns, 2, autonomy.BudgetWindowNone, time.Time{})
	if _, err = store.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("ambiguous write did not fail closed: %v", err)
	}
	if _, err = store.Get(context.Background(), []guardrails.ReservationKey{{OrganizationID: "org-1", Owner: cmd.KeyBase.Owner, PlanID: cmd.KeyBase.PlanID, PlanDigest: cmd.PlanDigest, RunID: cmd.KeyBase.RunID, BudgetID: cmd.Charges[0].Rule.ID, BudgetRevision: 1, Dimension: autonomy.BudgetConcurrentRuns}}); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("poisoned ledger remained readable: %v", err)
	}
	if _, err = store.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("poisoned ledger accepted a later reservation: %v", err)
	}
}

// Two objects that differ only in API Version or Kind are different targets, even
// when ClusterID, Group, Resource, Namespace, Name and UID are identical.
func TestUniqueTargetsDistinguishAPIVersionAndKind(t *testing.T) {
	store, err := Open(t.TempDir(), revisioncoord.New(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	reserve := func(runID string, mutate func(*guardrails.TargetIdentity)) error {
		cmd := command(t, runID, autonomy.BudgetUniqueTargets, 3, autonomy.BudgetWindowFixed, at)
		mutate(&cmd.Target)
		cmd.Charges = append([]guardrails.BudgetCharge(nil), cmd.Charges...)
		cmd.Charges[0].TargetDigest, _ = cmd.Target.Digest()
		_, err := store.Reserve(context.Background(), cmd)
		return err
	}
	same := func(*guardrails.TargetIdentity) {}
	version := func(i *guardrails.TargetIdentity) { i.APIVersion = "v1beta1" }
	kind := func(i *guardrails.TargetIdentity) { i.Kind = "ReplicaSet" }
	uid := func(i *guardrails.TargetIdentity) { i.UID = "uid-2" }
	for _, step := range []struct {
		run    string
		mutate func(*guardrails.TargetIdentity)
		want   error
	}{
		{"run-1", same, nil},
		{"run-2", version, nil}, // second distinct target
		{"run-3", kind, nil},    // third distinct target: the limit is now full
		{"run-4", uid, guardrails.ErrExhausted},
		{"run-5", same, nil},    // the exact first identity is not counted again
		{"run-6", version, nil}, // nor is the exact second one
	} {
		if err := reserve(step.run, step.mutate); !errors.Is(err, step.want) && !(err == nil && step.want == nil) {
			t.Fatalf("%s: got %v, want %v", step.run, err, step.want)
		}
	}
}

func TestReserveRejectsTargetWithoutUID(t *testing.T) {
	store, err := Open(t.TempDir(), revisioncoord.New(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := command(t, "run-no-uid", autonomy.BudgetUniqueTargets, 1, autonomy.BudgetWindowFixed, time.Now().UTC())
	cmd.Target.UID = ""
	if _, err := store.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrInvalid) {
		t.Fatalf("target without UID was accepted: %v", err)
	}
}

func groupScopedCommand(t *testing.T, runID string) guardrails.ReservationCommand {
	t.Helper()
	cmd := command(t, runID, autonomy.BudgetRunsPerWindow, 2, autonomy.BudgetWindowFixed, time.Now().UTC())
	cmd.Charges = append([]guardrails.BudgetCharge(nil), cmd.Charges...)
	cmd.Charges[0].Rule.Scope = autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: cmd.KeyBase.OrganizationID, TargetGroupID: "group-1"}
	e, err := guardrails.NewTargetGroupEvidence(cmd.KeyBase.OrganizationID, "group-1", 4, cmd.Target, cmd.KeyBase.PlanID, cmd.PlanDigest)
	if err != nil {
		t.Fatal(err)
	}
	cmd.PlanTargetGroup = guardrails.TargetGroupPin{ID: "group-1", Revision: 4}
	cmd.TargetGroupEvidence = &e
	return cmd
}

func TestTargetGroupBudgetRequiresTrustedEvidence(t *testing.T) {
	store, err := Open(t.TempDir(), revisioncoord.New(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reserve(context.Background(), groupScopedCommand(t, "run-ok")); err != nil {
		t.Fatalf("valid evidence: %v", err)
	}
	denied := groupScopedCommand(t, "run-denied")
	denied.TargetGroupEvidence = nil
	if _, err := store.Reserve(context.Background(), denied); !errors.Is(err, guardrails.ErrInvalid) {
		t.Fatalf("missing evidence: got %v, want ErrInvalid", err)
	}
	stale := groupScopedCommand(t, "run-stale")
	stale.PlanTargetGroup.Revision = 5
	if _, err := store.Reserve(context.Background(), stale); !errors.Is(err, guardrails.ErrInvalid) {
		t.Fatalf("stale revision: got %v, want ErrInvalid", err)
	}
	// Denied attempts consumed nothing: the second slot is still free.
	if _, err := store.Reserve(context.Background(), groupScopedCommand(t, "run-second")); err != nil {
		t.Fatalf("budget was charged by a denied command: %v", err)
	}
}


func TestSharedDataRootJournalPersistsBudgetLedger(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "budgets")
	opts := Options{JournalRoot: root}
	store, err := Open(dir, coord, opts)
	if err != nil {
		t.Fatal(err)
	}
	cmd := command(t, "run-shared-journal", autonomy.BudgetActionAttempts, 1, autonomy.BudgetWindowFixed, time.Now().UTC())
	cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = "step-shared", "attempt-shared"
	receipt, err := store.Reserve(context.Background(), cmd)
	if err != nil || len(receipt.Reservations) != 1 {
		t.Fatalf("reserve through shared journal: %+v %v", receipt, err)
	}
	reopened, err := Open(dir, coord, opts)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(context.Background(), []guardrails.ReservationKey{receipt.Reservations[0].Key})
	if err != nil || len(got.Reservations) != 1 || got.Reservations[0].ID != receipt.Reservations[0].ID {
		t.Fatalf("shared-journal state did not survive reopen: %+v %v", got, err)
	}
}


func TestPrepareDispatchConsumeIsCallerOwnedAndJournalRecoverable(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(filepath.Join(root, "budgets"), coord, Options{JournalRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	cmd := command(t, "run-atomic", autonomy.BudgetActionAttempts, 1, autonomy.BudgetWindowFixed, at)
	cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = "step-atomic", "attempt-atomic"
	reserved, err := store.Reserve(context.Background(), cmd)
	if err != nil || len(reserved.Reservations) != 1 {
		t.Fatalf("reserve: %+v %v", reserved, err)
	}
	var change filejournal.Change
	var refs []string
	err = coord.WithExclusive(context.Background(), func(locked context.Context) error {
		var prepareErr error
		change, refs, prepareErr = store.PrepareDispatchConsume(locked, []guardrails.ReservationKey{reserved.Reservations[0].Key}, at.Add(time.Second), "dispatch-command-1")
		if prepareErr != nil {
			return prepareErr
		}
		journal, openErr := filejournal.Open(root)
		if openErr != nil {
			return openErr
		}
		return journal.Apply([]filejournal.Change{change})
	})
	if err != nil || len(refs) != 1 {
		t.Fatalf("atomic preparation: refs=%v err=%v", refs, err)
	}
	reopened, err := Open(filepath.Join(root, "budgets"), coord, Options{JournalRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(context.Background(), []guardrails.ReservationKey{reserved.Reservations[0].Key})
	if err != nil || len(got.Reservations) != 1 || got.Reservations[0].State != guardrails.ReservationConsumed || !got.Reservations[0].Charged {
		t.Fatalf("dispatch consume did not persist: %+v %v", got, err)
	}
}
