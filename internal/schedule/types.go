// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package schedule contains the durable, process-local Desktop schedule contract.
package schedule

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/robfig/cron/v3"
)

var (
	ErrInvalid     = errors.New("schedule: invalid")
	ErrNotFound    = errors.New("schedule: not found")
	ErrConflict    = errors.New("schedule: conflict")
	ErrUnavailable = errors.New("schedule: unavailable")
	ErrRejected    = errors.New("schedule: dispatch rejected")
)

type MissedPolicy string

const (
	MissedSkip     MissedPolicy = "skip"
	MissedCoalesce MissedPolicy = "coalesce"
)

type Mode string

const (
	ModeObserve    Mode = "observe"
	ModeAssisted   Mode = "assisted"
	ModeAutonomous Mode = "autonomous"
)

// Schedule is tenant-owned. Creator is provenance only; runtime authorization is
// resolved from Owner and the Plan's explicit per-cluster identity bindings.
type Schedule struct {
	ID         string          `json:"id"`
	Owner      plan.OwnerScope `json:"owner"`
	PlanID     string          `json:"plan_id"`
	PlanDigest string          `json:"plan_digest"`
	Cron       string          `json:"cron"`
	TimeZone   string          `json:"time_zone"`
	Mode       Mode            `json:"mode"`
	Missed     MissedPolicy    `json:"missed_policy"`
	Enabled    bool            `json:"enabled"`
	CreatedBy  plan.ActorRef   `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	Revision   uint64          `json:"revision"`
}

func (s Schedule) Validate() error {
	if !opaqueID(s.ID) || s.Owner.Validate() != nil || !opaqueID(s.PlanID) || !digest(s.PlanDigest) ||
		strings.TrimSpace(s.Cron) != s.Cron || s.Cron == "" || len(s.Cron) > 128 ||
		(s.Mode != ModeObserve && s.Mode != ModeAssisted && s.Mode != ModeAutonomous) ||
		(s.Missed != MissedSkip && s.Missed != MissedCoalesce) || s.CreatedBy.Validate() != nil || s.CreatedBy.Kind != "user" || s.CreatedAt.IsZero() || s.Revision == 0 {
		return ErrInvalid
	}
	if s.Missed == MissedCoalesce && s.Mode != ModeObserve {
		return ErrInvalid
	}
	if _, err := time.LoadLocation(s.TimeZone); err != nil {
		return ErrInvalid
	}
	if _, err := cron.ParseStandard(s.Cron); err != nil {
		return ErrInvalid
	}
	return nil
}

type OccurrenceState string

const (
	OccurrencePending     OccurrenceState = "pending"
	OccurrenceDispatching OccurrenceState = "dispatching"
	OccurrenceDispatched  OccurrenceState = "dispatched"
	OccurrenceSkipped     OccurrenceState = "skipped"
	OccurrenceUnknown     OccurrenceState = "unknown"
	OccurrenceBlocked     OccurrenceState = "blocked"
)

// Occurrence records one logical wall-clock firing. Key is stable across process restarts.
type Occurrence struct {
	ScheduleID string          `json:"schedule_id"`
	Key        string          `json:"key"`
	Scheduled  time.Time       `json:"scheduled_at"`
	State      OccurrenceState `json:"state"`
	RunID      string          `json:"run_id,omitempty"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Revision   uint64          `json:"revision"`
}

func (o Occurrence) Validate() error {
	if !opaqueID(o.ScheduleID) || !digest(o.Key) || o.Scheduled.IsZero() || o.Scheduled.Location() != time.UTC ||
		o.Key != OccurrenceKey(o.ScheduleID, o.Scheduled) || o.UpdatedAt.IsZero() || o.UpdatedAt.Location() != time.UTC || o.Revision == 0 {
		return ErrInvalid
	}
	switch o.State {
	case OccurrencePending, OccurrenceDispatching, OccurrenceSkipped, OccurrenceUnknown, OccurrenceBlocked:
		if o.RunID != "" {
			return ErrInvalid
		}
	case OccurrenceDispatched:
		if !opaqueID(o.RunID) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

func OccurrenceKey(scheduleID string, scheduled time.Time) string {
	stamp := scheduled.UTC().Format(time.RFC3339Nano)
	sum := sha256.Sum256([]byte("kubron.desktop.schedule.occurrence.v1\x00" + scheduleID + "\x00" + stamp))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Next returns the next cron instant strictly after after, interpreted in the IANA zone.
func (s Schedule) Next(after time.Time) (time.Time, error) {
	if s.Validate() != nil {
		return time.Time{}, ErrInvalid
	}
	loc, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return time.Time{}, ErrInvalid
	}
	parsed, err := cron.ParseStandard(s.Cron)
	if err != nil {
		return time.Time{}, ErrInvalid
	}
	anchor := after.In(loc)
	nextLocal := parsed.Next(anchor)
	// The autumn fold repeats a range of wall-clock minutes. Keep the original
	// wall-clock floor while advancing physical instants through the repeated
	// range; comparing only equal minutes (or limiting this to two iterations)
	// duplicates every matching minute for frequent cron expressions.
	floor := anchor.Format("2006-01-02 15:04")
	for !nextLocal.IsZero() && nextLocal.Format("2006-01-02 15:04") <= floor {
		nextLocal = parsed.Next(anchor)
		if !nextLocal.IsZero() {
			anchor = nextLocal
		}
	}
	next := nextLocal.UTC()
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("%w: no next occurrence", ErrInvalid)
	}
	return next, nil
}

func opaqueID(s string) bool {
	if len(s) == 0 || len(s) > 128 || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func digest(s string) bool {
	if len(s) != 71 || !strings.HasPrefix(s, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(s, "sha256:"))
	return err == nil
}
