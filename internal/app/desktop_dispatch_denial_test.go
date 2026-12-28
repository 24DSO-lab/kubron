// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestDesktopDispatchDeniedPreservesDiagnosticCause(t *testing.T) {
	cause := errors.New("Autonomous evidence revision mismatch")
	err := desktopDispatchDenied("Autonomous evidence revalidation failed", cause)
	if !errors.Is(err, run.ErrDispatchDenied) || !errors.Is(err, cause) {
		t.Fatalf("dispatch denial must preserve the safe diagnostic cause: %v", err)
	}
}

type desktopDispatchFenceProbe struct {
	held  bool
	locks int
}

func (p *desktopDispatchFenceProbe) Held(context.Context) bool { return p.held }
func (p *desktopDispatchFenceProbe) WithExclusive(ctx context.Context, fn func(context.Context) error) error {
	p.locks++
	p.held = true
	defer func() { p.held = false }()
	return fn(ctx)
}

type desktopDispatchControlsProbe struct {
	killCalls     int
	dispatchCalls int
}

func (p *desktopDispatchControlsProbe) EvaluateKillSwitchControls(context.Context, autonomy.DispatchFacts,
	*autonomy.ControlsProof) (autonomy.ControlsProof, error) {
	p.killCalls++
	return autonomy.ControlsProof{Switches: []autonomy.ObservedRevision{{Key: "local", Revision: 0}}}, nil
}

func (p *desktopDispatchControlsProbe) EvaluateDispatchControls(context.Context, autonomy.DispatchFacts,
	*autonomy.ControlsProof) (autonomy.ControlsProof, error) {
	p.dispatchCalls++
	return autonomy.ControlsProof{
		Switches: []autonomy.ObservedRevision{{Key: "local", Revision: 0}}, RolloutRevision: 7,
	}, nil
}

func TestDesktopAutonomousDispatchProofIncludesRolloutRevision(t *testing.T) {
	fence := &desktopDispatchFenceProbe{}
	controls := &desktopDispatchControlsProbe{}
	proof, err := desktopDispatchControlsProof(context.Background(), fence, controls, autonomy.DispatchFacts{}, true)
	if err != nil || proof.RolloutRevision != 7 || controls.dispatchCalls != 1 ||
		controls.killCalls != 0 || fence.locks != 1 {
		t.Fatalf("Autonomous proof must include a fenced Rollout revision: proof=%+v err=%v controls=%+v fence=%+v",
			proof, err, controls, fence)
	}
}

func TestDesktopManualDispatchProofUsesKillSwitchesOnly(t *testing.T) {
	controls := &desktopDispatchControlsProbe{}
	proof, err := desktopDispatchControlsProof(context.Background(), nil, controls, autonomy.DispatchFacts{}, false)
	if err != nil || proof.RolloutRevision != 0 || controls.killCalls != 1 || controls.dispatchCalls != 0 {
		t.Fatalf("manual proof must remain Kill-Switch-only: proof=%+v err=%v controls=%+v", proof, err, controls)
	}
}

// executableCatalog makes the built-in incident.open read-only for TESTS ONLY, so the real Desktop Plan
// resolver, the production security gate and the Engine can be exercised against a counting adapter.
// Production code never sees it: the production allowlist stays empty and incident.open stays planning-only.
func executableCatalog(t *testing.T) *actioncatalog.Catalog {
	t.Helper()
	base, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	action, err := base.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	operation, err := base.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	action.Execution = actioncatalog.ExecutionReadOnly
	action.Retry, action.Idempotency, action.Verification, action.Recovery = "", nil, nil, nil
	c, err := actioncatalog.New(actioncatalog.Definition{Action: &action}, actioncatalog.Definition{Operation: &operation})
	if err != nil {
		t.Fatalf("derive the executable test catalog: %v", err)
	}
	return c
}

// runtimeOnRealFacts is the production Desktop composition (real facts chain) with only the registry
// replaced by a counting test registry.
func (f *revalFixture) runtimeOnRealFacts(adapter *rrAdapter) (*RunRuntime, string) {
	f.t.Helper()
	ctx := context.Background()
	a := f.pa.app
	registry, err := production.NewRegistry(production.Entry{Action: plan.ActionRef{ID: "incident.open", Version: 1}, Adapter: adapter})
	if err != nil {
		f.t.Fatal(err)
	}
	receipt, err := a.createRun(ctx, f.plan.ID, run.Digest(f.plan.Digest), "dispatch-test", "")
	if err != nil {
		f.t.Fatalf("create the Run: %v", err)
	}
	recorder, err := store.OpenCriticalRecorder(store.NewFile(f.root))
	if err != nil {
		f.t.Fatal(err)
	}
	parts, err := desktopRunParts(DesktopRunRuntimeDeps{
		Graph: f.pa.graph, CurrentUser: func() (*auth.UserInfo, error) { return a.auth.Current() }, UserStore: a.auth,
		Autonomy: f.pa.graph.Autonomy, Profiles: f.pa.graph.Autonomy, Bindings: f.pa.graph.Autonomy,
		Recorder: recorder, Catalog: f.catalog,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	rt, err := buildRunRuntime(parts, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	if err != nil {
		f.t.Fatal(err)
	}
	return rt, string(receipt.Run().ID())
}

// Positive control: the same composition does reach the Action when every fact is current. Without it a
// zero dispatch count in the negative cases would prove nothing.
func TestDesktopRealFactsAllowDispatchWhenEveryFactIsCurrent(t *testing.T) {
	f := newRevalFixtureWith(t, executableCatalog(t))
	adapter := &rrAdapter{}
	rt, runID := f.runtimeOnRealFacts(adapter)
	rrStart(t, rt)
	defer rrStop(t, rt)
	rrEventually(t, "the Run to succeed on real facts", func() bool {
		return rrRunState(t, f.pa.graph.Runs, rrLocalOwner, runID) == run.RunSucceeded
	})
	if adapter.dispatches.Load() != 1 {
		t.Fatalf("dispatches = %d, want 1", adapter.dispatches.Load())
	}
}

// Every stale or revoked security fact must stop the worker before the Action is dispatched.
func TestDesktopStaleFactsNeverReachActionDispatch(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(f *revalFixture){
		"credential revoked": func(f *revalFixture) {
			if _, err := f.pa.graph.Credentials.Revoke(ctx, credential.RevokeFilter{ClusterID: "c1", OwnerID: f.user.ID, Scope: credential.ScopeUser}); err != nil {
				t.Fatal(err)
			}
		},
		"credential rotated": func(f *revalFixture) {
			if _, err := f.pa.graph.Credentials.Put(ctx, credential.Record{
				Meta: credential.Meta{Key: f.credKey, Kind: credential.KindStatic}, Secret: []byte("rotated")}, credential.AnyVersion); err != nil {
				t.Fatal(err)
			}
		},
		"target group deactivated": func(f *revalFixture) {
			if _, err := f.pa.app.target.DeactivateGroup(ctx, target.Actor{Kind: target.ActorUser, ID: f.user.ID}, f.group.ID, f.group.Revision); err != nil {
				t.Fatal(err)
			}
		},
		"user signed out": func(f *revalFixture) { f.pa.app.auth.Logout() },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRevalFixtureWith(t, executableCatalog(t))
			adapter := &rrAdapter{}
			rt, runID := f.runtimeOnRealFacts(adapter)
			mutate(f)
			rrStart(t, rt)
			rrEventually(t, "the stale-fact Run to reach a terminal state or an unexpected dispatch", func() bool {
				if adapter.dispatches.Load() != 0 {
					return true
				}
				switch rrRunState(t, f.pa.graph.Runs, rrLocalOwner, runID) {
				case run.RunBlocked, run.RunFailed, run.RunUnknown, run.RunCancelled, run.RunExpired, run.RunInterrupted:
					return true
				default:
					return false
				}
			})
			rrStop(t, rt)
			if n := adapter.dispatches.Load(); n != 0 {
				t.Fatalf("the Action was dispatched %d time(s) on a stale fact", n)
			}
			if got := rrRunState(t, f.pa.graph.Runs, rrLocalOwner, runID); got == run.RunSucceeded {
				t.Fatalf("the Run succeeded on a stale fact")
			}
		})
	}
}
