// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package controlfile

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func TestRolloutStopCriteriaLatchesByExactRevisionAndRollingWindow(t *testing.T) {
	scope := autonomy.RolloutScope{DeploymentID: "desktop-local", OrganizationID: "org-1", ClusterID: "cluster-1"}
	config := autonomy.RolloutConfig{
		Scope: scope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: "kubernetes.deployment.scale", Version: 1}},
		Targets: []autonomy.TargetRef{{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "default", Name: "app", UID: "target-uid"}},
		Stop: autonomy.StopCriteria{MaxFailedSteps: 2, MaxUnknownOutcomes: 2, WindowSeconds: 60},
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	doc := document{Version: fileVersion, KillSwitches: []autonomy.KillSwitchRecord{}, KillHistory: []autonomy.KillSwitchRecord{}, Rollouts: []autonomy.RolloutRecord{}, RolloutHistory: []autonomy.RolloutRecord{}, RolloutOutcomes: []rolloutOutcome{}, RolloutStops: []autonomy.RolloutStopState{}}
	first := rolloutOutcome{Scope: scope, Revision: 7, RunID: "run-1", StepID: "step-1", StepVersion: 4,
		PlanDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Outcome:    autonomy.RolloutStepFailed, RecordedAt: now.Add(-30 * time.Second)}
	doc.RolloutOutcomes = append(doc.RolloutOutcomes, first)
	updateRolloutStopState(&doc, config, first)
	if len(doc.RolloutStops) != 0 {
		t.Fatalf("one failed step must not trip a two-step threshold: %+v", doc.RolloutStops)
	}
	second := rolloutOutcome{Scope: scope, Revision: 7, RunID: "run-2", StepID: "step-2", StepVersion: 3,
		PlanDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Outcome:    autonomy.RolloutStepFailed, RecordedAt: now}
	doc.RolloutOutcomes = append(doc.RolloutOutcomes, second)
	updateRolloutStopState(&doc, config, second)
	if len(doc.RolloutStops) != 1 || !doc.RolloutStops[0].Stopped ||
		doc.RolloutStops[0].ReasonCode != "max_failed_steps" || doc.RolloutStops[0].FailedSteps != 2 {
		t.Fatalf("threshold should latch the exact rollout revision: %+v", doc.RolloutStops)
	}
	latchedAt := doc.RolloutStops[0].At
	resolved := first
	resolved.StepVersion++
	resolved.Outcome = autonomy.RolloutStepResolved
	resolved.RecordedAt = now.Add(time.Second)
	doc.RolloutOutcomes = append(doc.RolloutOutcomes, resolved)
	updateRolloutStopState(&doc, config, resolved)
	if len(doc.RolloutStops) != 1 || !doc.RolloutStops[0].Stopped ||
		doc.RolloutStops[0].ReasonCode != "max_failed_steps" || !doc.RolloutStops[0].At.Equal(latchedAt) {
		t.Fatalf("later resolution must not clear a tripped stop latch: %+v", doc.RolloutStops)
	}
}

func TestRolloutStopCriteriaUsesLatestStepOutcomeWithinWindow(t *testing.T) {
	scope := autonomy.RolloutScope{DeploymentID: "desktop-local", OrganizationID: "org-1", ClusterID: "cluster-1"}
	config := autonomy.RolloutConfig{
		Scope: scope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: "kubernetes.deployment.scale", Version: 1}},
		Targets: []autonomy.TargetRef{{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "default", Name: "app", UID: "target-uid"}},
		Stop: autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 60},
	}
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	digest := "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	old := rolloutOutcome{Scope: scope, Revision: 3, RunID: "run-1", StepID: "step-1", StepVersion: 1,
		PlanDigest: digest, Outcome: autonomy.RolloutStepFailed, RecordedAt: now.Add(-61 * time.Second)}
	newer := old
	newer.StepVersion = 2
	newer.Outcome = autonomy.RolloutStepResolved
	newer.RecordedAt = now.Add(-5 * time.Second)
	current := rolloutOutcome{Scope: scope, Revision: 3, RunID: "run-2", StepID: "step-2", StepVersion: 1,
		PlanDigest: digest, Outcome: autonomy.RolloutStepUnknown, RecordedAt: now}
	doc := document{Version: fileVersion, KillSwitches: []autonomy.KillSwitchRecord{}, KillHistory: []autonomy.KillSwitchRecord{}, Rollouts: []autonomy.RolloutRecord{}, RolloutHistory: []autonomy.RolloutRecord{}, RolloutOutcomes: []rolloutOutcome{old, newer, current}, RolloutStops: []autonomy.RolloutStopState{}}
	updateRolloutStopState(&doc, config, current)
	if len(doc.RolloutStops) != 1 || doc.RolloutStops[0].ReasonCode != "max_unknown_outcomes" ||
		doc.RolloutStops[0].FailedSteps != 0 || doc.RolloutStops[0].UnknownOutcomes != 1 {
		t.Fatalf("only the latest outcome per Step inside the window should count: %+v", doc.RolloutStops)
	}
}
