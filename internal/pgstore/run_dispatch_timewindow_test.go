// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func planWithEffective(e *autonomy.EffectiveConstraints) plan.Plan {
	action := plan.ActionRef{ID: "action.test", Version: 1}
	return plan.Plan{Payload: plan.Payload{Policy: plan.PolicyDecision{ActionDecisions: []plan.ActionPolicyDecision{{Action: action, Effective: e}}}}}
}

// The boundary evaluates the window at the PostgreSQL instant taken after every decision lock, so
// a window that closes while the boundary waits for locks denies the dispatch.
func TestBoundaryTimeWindowEvaluatedAtTheFinalInstant(t *testing.T) {
	t.Parallel()
	action := plan.ActionRef{ID: "action.test", Version: 1}
	// Legacy UTC minute-of-day window 10:00-11:00 every day.
	legacy := planWithEffective(&autonomy.EffectiveConstraints{Mode: autonomy.Autonomous,
		AllowedTimeWindows: []autonomy.TimeWindow{{StartMinute: 600, EndMinute: 660}}})
	open := time.Date(2026, 12, 21, 10, 59, 0, 0, time.UTC)
	closed := open.Add(2 * time.Minute) // 11:01: the window closed while locks were awaited
	if err := checkPlanTimeWindows(legacy, action, open, true); err != nil {
		t.Fatalf("inside the window: %v", err)
	}
	if err := checkPlanTimeWindows(legacy, action, closed, true); err == nil {
		t.Fatal("window closed while waiting for locks, the dispatch must be denied")
	}
	// IANA rule set: 09:00-17:00 Europe/Amsterdam on weekdays.
	rule := autonomy.TimeWindowRule{SchemaVersion: 1, ID: "tw-1", Revision: 1, TimeZone: "Europe/Amsterdam",
		Days: []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}, StartMinute: 540, EndMinute: 1020, CrossMidnight: autonomy.NoCrossMidnight}
	sets := planWithEffective(&autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, TimeWindowSets: [][]autonomy.TimeWindowRule{{rule}}})
	monday10 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) // 10:00 in Amsterdam
	monday18 := time.Date(2026, 12, 21, 17, 30, 0, 0, time.UTC)
	sunday10 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if err := checkPlanTimeWindows(sets, action, monday10, true); err != nil {
		t.Fatalf("inside the local window: %v", err)
	}
	for name, at := range map[string]time.Time{"after hours": monday18, "weekend": sunday10} {
		if err := checkPlanTimeWindows(sets, action, at, true); err == nil {
			t.Fatalf("%s must be denied", name)
		}
	}
}

func TestBoundaryTimeWindowFailsClosedOnMissingFacts(t *testing.T) {
	t.Parallel()
	action := plan.ActionRef{ID: "action.test", Version: 1}
	now := time.Now().UTC()
	if err := checkPlanTimeWindows(plan.Plan{}, action, now, true); err == nil {
		t.Fatal("an Autonomous boundary without an Action decision must be denied")
	}
	if err := checkPlanTimeWindows(planWithEffective(&autonomy.EffectiveConstraints{Mode: autonomy.Assisted}), action, now, true); err == nil {
		t.Fatal("an Autonomous boundary over a non-Autonomous decision must be denied")
	}
	bad := planWithEffective(&autonomy.EffectiveConstraints{Mode: autonomy.Autonomous,
		TimeWindowSets: [][]autonomy.TimeWindowRule{{{SchemaVersion: 1, ID: "tw", Revision: 1, TimeZone: "Not/AZone", StartMinute: 1, EndMinute: 2, CrossMidnight: autonomy.NoCrossMidnight}}}})
	if err := checkPlanTimeWindows(bad, action, now, true); err == nil {
		t.Fatal("an unknown timezone must be denied, not ignored")
	}
	// A manual Plan without constraints keeps its Phase 5 behaviour.
	if err := checkPlanTimeWindows(plan.Plan{}, action, now, false); err != nil {
		t.Fatalf("manual Plan without a decision must not be affected: %v", err)
	}
}
