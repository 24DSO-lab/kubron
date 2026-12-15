// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import "time"

// BudgetDimension is a versioned accounting dimension. Unknown values are rejected,
// never silently treated as an advisory limit.
type BudgetDimension string

const (
	BudgetRunsPerWindow   BudgetDimension = "runs_per_window"
	BudgetActionAttempts  BudgetDimension = "action_attempts_per_window"
	BudgetConcurrentRuns  BudgetDimension = "concurrent_runs"
	BudgetUniqueTargets   BudgetDimension = "unique_targets_per_window"
	BudgetBlastRadius     BudgetDimension = "blast_radius"
	BudgetMinimumInterval BudgetDimension = "minimum_interval"
)

type BudgetWindowKind string

const (
	BudgetWindowNone     BudgetWindowKind = "none"
	BudgetWindowFixed    BudgetWindowKind = "fixed"
	BudgetWindowCalendar BudgetWindowKind = "calendar"
)

type BudgetCalendarUnit string

const (
	BudgetCalendarDay   BudgetCalendarUnit = "day"
	BudgetCalendarWeek  BudgetCalendarUnit = "week"
	BudgetCalendarMonth BudgetCalendarUnit = "month"
)

// BudgetWindow defines a stable accounting bucket. Calendar boundaries are local
// midnight in TimeZone; their persisted identity is always the resulting UTC interval.
type BudgetWindow struct {
	Kind         BudgetWindowKind
	Duration     time.Duration
	CalendarUnit BudgetCalendarUnit
	TimeZone     string
}

func (w BudgetWindow) Validate(d BudgetDimension) error {
	switch w.Kind {
	case BudgetWindowNone:
		if w.Duration != 0 || w.CalendarUnit != "" || w.TimeZone != "" ||
			(d != BudgetConcurrentRuns && d != BudgetBlastRadius) {
			return invalid("BudgetWindow")
		}
	case BudgetWindowFixed:
		if w.Duration <= 0 || w.CalendarUnit != "" || w.TimeZone != "" ||
			(d != BudgetRunsPerWindow && d != BudgetActionAttempts && d != BudgetUniqueTargets && d != BudgetMinimumInterval) {
			return invalid("BudgetWindow")
		}
	case BudgetWindowCalendar:
		if w.Duration != 0 || w.TimeZone == "" ||
			(d != BudgetRunsPerWindow && d != BudgetActionAttempts && d != BudgetUniqueTargets) {
			return invalid("BudgetWindow")
		}
		if _, err := LoadTimeZone(w.TimeZone); err != nil {
			return invalid("BudgetWindow.TimeZone")
		}
		switch w.CalendarUnit {
		case BudgetCalendarDay, BudgetCalendarWeek, BudgetCalendarMonth:
		default:
			return invalid("BudgetWindow.CalendarUnit")
		}
	default:
		return invalid("BudgetWindow.Kind")
	}
	return nil
}

// ImpactContractRef binds blast-radius accounting to an immutable exact Action contract.
type ImpactContractRef struct {
	ActionID      string
	ActionVersion uint64
	Revision      uint64
	Digest        string
	Unit          string
}

func (i ImpactContractRef) Validate() error {
	if !validID(i.ActionID) || i.ActionVersion == 0 || i.Revision == 0 ||
		!validDigestString(i.Digest) || !validID(i.Unit) {
		return invalid("ImpactContract")
	}
	return nil
}

// BudgetRule is an immutable, versioned declarative limit. PolicyRef/ProfileRef and
// their revisions preserve provenance without making usage counters part of the Plan fence.
type BudgetRule struct {
	SchemaVersion   uint16
	ID              string
	Owner           OwnerScope
	Scope           ScopeRef
	Dimension       BudgetDimension
	Limit           uint64
	Window          BudgetWindow
	Revision        uint64
	PolicyRef       string
	PolicyRevision  uint64
	ProfileRef      string
	ProfileRevision uint64
	ImpactContract  ImpactContractRef
	Lifecycle       Lifecycle
	Provenance      Provenance
}

func (b BudgetRule) Validate() error {
	if b.SchemaVersion != 1 || !validID(b.ID) || b.Owner.Validate() != nil || b.Scope.Validate() != nil ||
		!scopeWithinOwner(b.Scope, b.Owner) || b.Limit == 0 || b.Limit > uint64(^uint64(0)>>1) || b.Revision == 0 || b.Provenance.Validate() != nil || b.Lifecycle != Active {
		return invalid("BudgetRule")
	}
	if (b.PolicyRef == "") != (b.PolicyRevision == 0) || (b.PolicyRef != "" && !validID(b.PolicyRef)) ||
		(b.ProfileRef == "") != (b.ProfileRevision == 0) || (b.ProfileRef != "" && !validID(b.ProfileRef)) ||
		(b.PolicyRef == "" && b.ProfileRef == "") {
		return invalid("BudgetRule.Provenance")
	}
	switch b.Dimension {
	case BudgetRunsPerWindow, BudgetActionAttempts, BudgetConcurrentRuns, BudgetUniqueTargets, BudgetBlastRadius, BudgetMinimumInterval:
	default:
		return invalid("BudgetRule.Dimension")
	}
	if err := b.Window.Validate(b.Dimension); err != nil {
		return err
	}
	if b.Dimension == BudgetBlastRadius {
		if b.ImpactContract.Validate() != nil {
			return invalid("BudgetRule.ImpactContract")
		}
	} else if b.ImpactContract != (ImpactContractRef{}) {
		return invalid("BudgetRule.ImpactContract")
	}
	if b.Dimension == BudgetMinimumInterval && b.Window.Kind != BudgetWindowFixed {
		return invalid("BudgetRule.MinimumInterval")
	}
	return nil
}

func validDigestString(v string) bool {
	if len(v) != 71 || v[:7] != "sha256:" {
		return false
	}
	for _, r := range v[7:] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
