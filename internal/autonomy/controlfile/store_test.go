// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package controlfile

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type controlTestOutcomeReader struct {
	outcomes map[string]audit.CriticalOutcome
	pending  []audit.CriticalIntent
}

func (r *controlTestOutcomeReader) GetOutcome(_ context.Context, _, eventID string) (audit.CriticalOutcome, error) {
	outcome, ok := r.outcomes[eventID]
	if !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	return outcome, nil
}

func (r *controlTestOutcomeReader) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return r.pending, nil
}

func TestDesktopControlsPersistHistoryAndObserveUnderSharedFence(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(filepath.Join(root, "controls"), coord)
	if err != nil {
		t.Fatal(err)
	}
	reader := store.ControlsReader()
	outcomes := &controlTestOutcomeReader{outcomes: map[string]audit.CriticalOutcome{}}
	if err := store.SetAuditReader(outcomes, "org-1"); err != nil {
		t.Fatal(err)
	}
	facts := autonomy.DispatchFacts{
		DeploymentID: "desktop-deployment", Organization: "org-1", Cluster: "cluster-1",
		ActionID: "kubernetes.deployment.scale", ActionVersion: 1, ProfileID: "profile-1", ProfileRevision: 1,
		Target: autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "app", UID: "target-uid"},
	}
	scopes, err := facts.KillScopes()
	if err != nil {
		t.Fatal(err)
	}
	rolloutScope := autonomy.RolloutScope{DeploymentID: facts.DeploymentID, OrganizationID: facts.Organization, ClusterID: facts.Cluster}
	initial, err := reader.Observe(context.Background(), scopes, rolloutScope)
	if err != nil || len(initial.Switches) != len(scopes) || initial.Rollout.Revision != 0 {
		t.Fatalf("initial complete controls snapshot: %+v %v", initial, err)
	}
	manualProof, err := store.EvaluateKillSwitchControls(context.Background(), facts, nil)
	if err != nil || manualProof.RolloutRevision != 0 || len(manualProof.Switches) != len(scopes) {
		t.Fatalf("manual dispatch must obtain a complete Kill Switch proof without a Rollout: %+v %v", manualProof, err)
	}
	proof, err := autonomy.EvaluateDispatchControls(facts, initial, nil)
	if !errors.Is(err, autonomy.ErrRolloutDenied) || proof.RolloutRevision != 0 {
		t.Fatalf("missing rollout must deny: %+v %v", proof, err)
	}
	actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: "admin-1"}
	global := scopes[0]
	active, err := store.KillSwitchStore().Apply(context.Background(), autonomy.KillSwitchCommand{
		Scope: global, Active: true, ExpectedRevision: 0, Actor: actor, ReasonCode: "incident.test", EventID: "kill-enable-1",
	})
	if err != nil || active.Revision != 1 || !active.Active {
		t.Fatalf("activate global switch: %+v %v", active, err)
	}
	if _, err := reader.Observe(context.Background(), scopes, rolloutScope); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("control without a confirmed Critical Audit outcome must be unavailable: %v", err)
	}
	outcomes.outcomes[active.AuditEventID] = audit.CriticalOutcome{EventID: active.AuditEventID, Result: audit.CriticalSucceeded, ResourceRevision: active.Revision}
	observed, err := reader.Observe(context.Background(), scopes, rolloutScope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := autonomy.EvaluateDispatchControls(facts, observed, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
		t.Fatalf("active global switch must deny: %v", err)
	}
	if _, err := store.KillSwitchStore().Apply(context.Background(), autonomy.KillSwitchCommand{
		Scope: global, Active: false, ExpectedRevision: 1, Actor: actor, ReasonCode: "incident.resolved", EventID: "kill-disable-1",
	}); err != nil {
		t.Fatal(err)
	}
	disabled, err := store.KillSwitchStore().Read(context.Background(), global)
	if err != nil {
		t.Fatal(err)
	}
	outcomes.outcomes[disabled.AuditEventID] = audit.CriticalOutcome{EventID: disabled.AuditEventID, Result: audit.CriticalSucceeded, ResourceRevision: disabled.Revision}
	if _, err := store.EvaluateKillSwitchControls(context.Background(), facts, &manualProof); !errors.Is(err, autonomy.ErrKillSwitchStale) {
		t.Fatalf("manual dispatch must reject a stale Kill Switch proof after a switch revision changes: %v", err)
	}
	target := facts.Target
	config := autonomy.RolloutConfig{
		Scope: rolloutScope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: facts.ActionID, Version: facts.ActionVersion}},
		Targets: []autonomy.TargetRef{target},
		Stop:    autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 60},
	}
	rollout, err := store.RolloutStore().Apply(context.Background(), autonomy.RolloutCommand{
		Config: config, ExpectedRevision: 0, Actor: actor, ReasonCode: "canary.approved", EventID: "rollout-canary-1",
	})
	if err != nil || rollout.Revision != 1 {
		t.Fatalf("write rollout: %+v %v", rollout, err)
	}
	outcomes.outcomes[rollout.AuditEventID] = audit.CriticalOutcome{EventID: rollout.AuditEventID, Result: audit.CriticalSucceeded, ResourceRevision: rollout.Revision}
	outcomes.pending = []audit.CriticalIntent{{ResourceType: "autonomy_rollout"}}
	if _, err := reader.Observe(context.Background(), scopes, rolloutScope); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("unresolved control Critical Audit intent must block dispatch: %v", err)
	}
	outcomes.pending = nil
	observed, err = reader.Observe(context.Background(), scopes, rolloutScope)
	if err != nil {
		t.Fatal(err)
	}
	proof, err = autonomy.EvaluateDispatchControls(facts, observed, nil)
	if err != nil || proof.RolloutRevision != 1 {
		t.Fatalf("canary controls should admit exact target: %+v %v", proof, err)
	}
	if _, err = store.RolloutStore().Apply(context.Background(), autonomy.RolloutCommand{
		Config: config, ExpectedRevision: 0, Actor: actor, ReasonCode: "canary.approved", EventID: "rollout-canary-stale",
	}); !errors.Is(err, autonomy.ErrConflict) {
		t.Fatalf("stale rollout CAS must fail: %v", err)
	}
	reopened, err := Open(filepath.Join(root, "controls"), coord)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.SetAuditReader(outcomes, "org-1"); err != nil {
		t.Fatal(err)
	}
	restored, err := reopened.ControlsReader().Observe(context.Background(), scopes, rolloutScope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := autonomy.EvaluateDispatchControls(facts, restored, &proof); err != nil {
		t.Fatalf("reopened control state should preserve proof revisions: %v", err)
	}
	history, err := reopened.KillSwitchStore().History(context.Background(), global, 0, 10)
	if err != nil || len(history) != 2 || !history[0].Active || history[1].Active {
		t.Fatalf("kill switch history should be append-only and ordered: %+v %v", history, err)
	}
}
