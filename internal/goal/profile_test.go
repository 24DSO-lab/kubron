// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func testCapacityProfile(now time.Time) CapacityProfile {
	p := CapacityProfile{SchemaVersion: 1, ID: "profile", Version: "1", BackendVersion: "backend-1",
		ValidationRef: "review-1", Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		Validated: true, Measurements: make(map[Dimension]Measurement)}
	for _, d := range dimensions {
		p.Measurements[d] = Measurement{Value: 1, SourceRef: "measurement", SourceVersion: "1", ValidatedAt: now}
	}
	return p
}

func TestCapacityProfileZeroAndBounds(t *testing.T) {
	now := time.Now().UTC()
	base := testCapacityProfile(now)
	check := func(p CapacityProfile, valid bool) {
		t.Helper()
		_, err := p.limits(base.Owner, base.BackendVersion, now)
		if (err == nil) != valid {
			t.Fatalf("valid=%t, error=%v", valid, err)
		}
	}
	check(base, true)
	for _, d := range dimensions {
		t.Run(string(d), func(t *testing.T) {
			p := testCapacityProfile(now)
			m := p.Measurements[d]
			m.Value = 0
			p.Measurements[d] = m
			check(p, d != PlannerMillis && d != DeadlineMillis)
		})
	}
	p := testCapacityProfile(now)
	delete(p.Measurements, Parents)
	check(p, false)
	for _, d := range []Dimension{PlannerMillis, DeadlineMillis} {
		p = testCapacityProfile(now)
		m := p.Measurements[d]
		m.Value = uint64(math.MaxInt64 / int64(time.Millisecond))
		p.Measurements[d] = m
		check(p, true)
		m.Value++
		p.Measurements[d] = m
		check(p, false)
	}
	p = testCapacityProfile(now)
	m := p.Measurements[Parents]
	m.Value, m.SourceRef = 0, ""
	p.Measurements[Parents] = m
	check(p, false)
	p = testCapacityProfile(now)
	p.Validated = false
	check(p, false)
	p = testCapacityProfile(now)
	p.BackendVersion = "other"
	check(p, false)
	p = testCapacityProfile(now)
	p.Owner.OrganizationID = "other"
	check(p, false)
}

func TestCapacityProfileRejectsInvalidJSONMeasurements(t *testing.T) {
	p := testCapacityProfile(time.Now().UTC())
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"negative":            strings.Replace(string(raw), `"Value":1`, `"Value":-1`, 1),
		"overflow":            strings.Replace(string(raw), `"Value":1`, `"Value":18446744073709551616`, 1),
		"duplicate dimension": strings.Replace(string(raw), `"parent_runs":`, `"parent_runs":{},"parent_runs":`, 1),
		"duplicate field":     strings.Replace(string(raw), `"Value":1`, `"Value":1,"Value":2`, 1),
		"unknown unit":        strings.Replace(string(raw), `"Value":1`, `"Unit":"seconds","Value":1`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			var decoded CapacityProfile
			if data == string(raw) || json.Unmarshal([]byte(data), &decoded) == nil {
				t.Fatal("invalid profile JSON accepted")
			}
		})
	}
	var decoded CapacityProfile
	if err := json.Unmarshal([]byte(strings.Replace(string(raw), `"planner_millis":`, `"planner_seconds":`, 1)), &decoded); err != nil {
		t.Fatal(err)
	}
	if _, err := decoded.limits(p.Owner, p.BackendVersion, time.Now().UTC()); err == nil {
		t.Fatal("unknown dimension accepted")
	}
}
