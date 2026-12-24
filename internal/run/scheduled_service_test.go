// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/schedule"
)

func TestScheduledOccurrenceKeyMatchesDurableOccurrence(t *testing.T) {
	local := time.Date(2026, 11, 1, 1, 30, 0, 0, time.FixedZone("fold", -4*60*60))
	key, err := ScheduledOccurrenceKey("schedule-1", local)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(key), schedule.OccurrenceKey("schedule-1", local); got != want {
		t.Fatalf("Run idempotency key %q != occurrence key %q", got, want)
	}
	other, err := ScheduledOccurrenceKey("schedule-1", local.UTC())
	if err != nil {
		t.Fatal(err)
	}
	if key != other {
		t.Fatalf("same UTC instant produced different keys: %q != %q", key, other)
	}
}
