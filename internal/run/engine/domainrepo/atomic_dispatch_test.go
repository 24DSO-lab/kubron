// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

type stubBoundary struct {
	err     error
	command *run.DispatchBoundaryCommand
}

func (s stubBoundary) CommitDispatchBoundary(_ context.Context, command run.DispatchBoundaryCommand) (run.DispatchBoundaryResult, error) {
	if s.command != nil {
		*s.command = command
	}
	return run.DispatchBoundaryResult{}, s.err
}
func (s stubBoundary) ReadDispatchBoundary(context.Context, run.OwnerScope, run.CommandID) (run.DispatchBoundaryResult, bool, error) {
	return run.DispatchBoundaryResult{}, false, nil
}

type nopRuns struct{ run.RunRepository }
type nopSteps struct{ run.StepRepository }
type nopRecovery struct{ run.RecoveryRepository }
type nopPlans struct{ engine.PlanReader }

func boundaryRepo(t *testing.T, b run.AtomicDispatchBoundaryRepository) *Repository {
	t.Helper()
	r, err := New(Config{Runs: nopRuns{}, Steps: nopSteps{}, Recovery: nopRecovery{}, Plans: nopPlans{}, Clock: time.Now, Boundary: b})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCommitDispatchMapsBoundaryErrorsFailClosed(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
		not  error
	}{
		{"denied", fmt.Errorf("%w: %w", run.ErrDispatchDenied, run.ErrUnavailable), engine.ErrBlocked, engine.ErrUnknown},
		{"cancel", run.ErrRunNotDispatchable, engine.ErrCancelled, nil},
		{"lost commit", run.ErrOutcomeUnknown, engine.ErrUnknown, nil},
		{"fenced", run.ErrLeaseLost, engine.ErrFenced, nil},
		{"conflict", run.ErrVersionConflict, engine.ErrConflict, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := boundaryRepo(t, stubBoundary{err: tc.err}).CommitDispatch(context.Background(), engine.AtomicDispatchRequest{})
			if !errors.Is(err, tc.want) || (tc.not != nil && errors.Is(err, tc.not)) {
				t.Fatalf("err=%v want %v (and not %v)", err, tc.want, tc.not)
			}
		})
	}
}

func TestCommitDispatchWithoutBoundaryIsBlocked(t *testing.T) {
	if _, err := boundaryRepo(t, nil).CommitDispatch(context.Background(), engine.AtomicDispatchRequest{}); !errors.Is(err, engine.ErrBlocked) {
		t.Fatalf("missing boundary must block: %v", err)
	}
}


func TestCommitDispatchRequiresBudgetForAutonomousBoundary(t *testing.T) {
	var captured run.DispatchBoundaryCommand
	repo := boundaryRepo(t, stubBoundary{err: run.ErrDispatchDenied, command: &captured})
	_, err := repo.CommitDispatch(context.Background(), engine.AtomicDispatchRequest{
		Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"},
		RunID: "run", StepID: "step", AttemptID: "attempt", WorkerID: "worker",
		FencingToken: 1, LeaseRevision: 1, ExpectedVersion: 1, CommandID: "command",
		PlanID: "plan", PlanDigest: "digest", IntentAuditEventID: "audit",
		Trust: engine.DispatchTrust{Autonomous: true},
	})
	if !errors.Is(err, engine.ErrBlocked) {
		t.Fatalf("boundary denial must remain blocked: %v", err)
	}
	if !captured.Autonomous || !captured.RequireBudget {
		t.Fatalf("Autonomous dispatch must carry both Autonomous and RequireBudget: %+v", captured)
	}
}
