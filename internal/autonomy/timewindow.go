// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"sort"
	"time"
)

// CrossMidnightPolicy is explicit; a window never wraps implicitly.
type CrossMidnightPolicy string

const (
	NoCrossMidnight    CrossMidnightPolicy = "none"
	AllowCrossMidnight CrossMidnightPolicy = "allow"
)

// TimeWindowRule is the versioned IANA calendar-window contract.
type TimeWindowRule struct {
	SchemaVersion uint16
	ID            string
	Revision      uint64
	TimeZone      string
	Days          []time.Weekday
	StartMinute   int
	EndMinute     int
	CrossMidnight CrossMidnightPolicy
}

func (w TimeWindowRule) Validate() error {
	if w.SchemaVersion != 1 || !validID(w.ID) || w.Revision == 0 || w.TimeZone == "" ||
		w.StartMinute < 0 || w.StartMinute >= 1440 || w.EndMinute < 0 || w.EndMinute >= 1440 ||
		w.StartMinute == w.EndMinute {
		return invalid("TimeWindowRule")
	}
	if w.EndMinute < w.StartMinute && w.CrossMidnight != AllowCrossMidnight ||
		w.EndMinute > w.StartMinute && w.CrossMidnight != NoCrossMidnight {
		return invalid("TimeWindowRule.CrossMidnight")
	}
	seen := map[time.Weekday]bool{}
	for _, day := range w.Days {
		if day < time.Sunday || day > time.Saturday || seen[day] {
			return invalid("TimeWindowRule.Days")
		}
		seen[day] = true
	}
	if _, err := LoadTimeZone(w.TimeZone); err != nil {
		return invalid("TimeWindowRule.TimeZone")
	}
	return nil
}

// TimeWindowResult is an evaluation fact, not a reusable authorization token.
type TimeWindowResult struct {
	Allowed        bool
	EvaluatedAt    time.Time
	TimeZone       string
	WindowID       string
	WindowRevision uint64
	TzdataID       string
	ReasonCode     string
}

// EvaluateTimeWindow uses UTC instants and the pinned Go tzdata. A repeated local
// wall-clock minute is allowed only when both possible instants satisfy the rule.
func EvaluateTimeWindow(at time.Time, rule TimeWindowRule, tzdataID string) (TimeWindowResult, error) {
	out := TimeWindowResult{EvaluatedAt: at.UTC(), TimeZone: rule.TimeZone, WindowID: rule.ID, WindowRevision: rule.Revision, TzdataID: tzdataID}
	if at.IsZero() || tzdataID != PinnedTimeZoneDatabaseID || rule.Validate() != nil {
		out.ReasonCode = "time_window_unknown"
		return out, ErrInvalid
	}
	loc, err := LoadTimeZone(rule.TimeZone)
	if err != nil {
		out.ReasonCode = "timezone_unavailable"
		return out, ErrInvalid
	}
	local := at.In(loc)
	allowed := matchesLocal(rule, local.Weekday(), local.Hour()*60+local.Minute())
	if !allowed {
		out.ReasonCode = "time_window_closed"
		return out, nil
	}
	// Enumerate offsets around the instant and find every UTC instant represented by
	// this wall minute. Gaps have no candidate; folds have two and both must pass.
	candidates := wallClockCandidates(local, loc)
	if len(candidates) == 0 {
		out.ReasonCode = "timezone_ambiguous"
		return out, ErrInvalid
	}
	for _, candidate := range candidates {
		wall := candidate.In(loc)
		if !matchesLocal(rule, wall.Weekday(), wall.Hour()*60+wall.Minute()) {
			out.ReasonCode = "time_window_closed"
			return out, nil
		}
	}
	out.Allowed = true
	out.ReasonCode = "time_window_open"
	return out, nil
}

func matchesLocal(rule TimeWindowRule, day time.Weekday, minute int) bool {
	dayAllowed := func(d time.Weekday) bool {
		if len(rule.Days) == 0 {
			return true
		}
		for _, allowed := range rule.Days {
			if allowed == d {
				return true
			}
		}
		return false
	}
	if rule.EndMinute > rule.StartMinute {
		return minute >= rule.StartMinute && minute < rule.EndMinute && dayAllowed(day)
	}
	if minute >= rule.StartMinute {
		return dayAllowed(day)
	}
	if minute < rule.EndMinute {
		return dayAllowed((day + 6) % 7)
	}
	return false
}

// ResolveLocalBoundary resolves a local calendar boundary with conservative DST
// semantics. A fold chooses the later instant for a window start and the earlier
// instant for a window end. A gap resolves to the first real local minute after it;
// a skipped civil date fails closed.
func ResolveLocalBoundary(year int, month time.Month, day, hour, minute int, loc *time.Location, isStart bool) (time.Time, error) {
	if loc == nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return time.Time{}, ErrInvalid
	}
	candidates := wallClockCandidatesFor(year, month, day, hour, minute, 0, 0, loc)
	if len(candidates) == 0 {
		for nextMinute := hour*60 + minute + 1; nextMinute < 24*60; nextMinute++ {
			candidates = wallClockCandidatesFor(year, month, day, nextMinute/60, nextMinute%60, 0, 0, loc)
			if len(candidates) > 0 {
				break
			}
		}
	}
	if len(candidates) == 0 {
		return time.Time{}, ErrUnavailable
	}
	if isStart {
		return candidates[len(candidates)-1].UTC(), nil
	}
	return candidates[0].UTC(), nil
}

func wallClockCandidates(local time.Time, loc *time.Location) []time.Time {
	y, m, d := local.Date()
	h, min, sec := local.Clock()
	return wallClockCandidatesFor(y, m, d, h, min, sec, local.Nanosecond(), loc)
}

func wallClockCandidatesFor(y int, m time.Month, d, h, min, sec, nsec int, loc *time.Location) []time.Time {
	wall := time.Date(y, m, d, h, min, sec, nsec, time.UTC)
	offsets := map[int]struct{}{}
	for delta := -36 * time.Hour; delta <= 36*time.Hour; delta += 15 * time.Minute {
		_, offset := wall.Add(delta).In(loc).Zone()
		offsets[offset] = struct{}{}
	}
	seen := map[int64]struct{}{}
	var out []time.Time
	for offset := range offsets {
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		got := candidate.In(loc)
		gy, gm, gd := got.Date()
		gh, gmin, gs := got.Clock()
		if gy == y && gm == m && gd == d && gh == h && gmin == min && gs == sec && got.Nanosecond() == nsec {
			if _, ok := seen[candidate.UnixNano()]; !ok {
				seen[candidate.UnixNano()] = struct{}{}
				out = append(out, candidate)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func withinTimeWindowSets(at time.Time, sets [][]TimeWindowRule) bool {
	for _, set := range sets {
		matched := false
		for _, rule := range set {
			result, err := EvaluateTimeWindow(at, rule, PinnedTimeZoneDatabaseID)
			if err == nil && result.Allowed {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}
