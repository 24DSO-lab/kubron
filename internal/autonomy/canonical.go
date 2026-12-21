// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"strconv"
	"strings"
	"time"
)

// Canonical ordering of effective BudgetRules and TimeWindowSets.
//
// Rules merged from several Policies/Profiles can legitimately share an ID and
// Revision while differing in Owner, Scope, Limit, Window or time zone. Ordering
// only by those short keys leaves such rules tied, and sort.Slice is not stable,
// so the serialized Decision (and any digest taken over it) would depend on the
// order the inputs arrived in. The comparators below keep the historical leading
// keys, so every input that was already ordered unambiguously keeps its exact
// position (and digest), and add a tie-breaker over the complete canonical
// encoding of every field. Nothing is dropped, merged or reinterpreted: rules
// that differ in any field remain distinct elements and are all enforced.

// canonWriter encodes fields as length-prefixed text, so no field value can
// shift a boundary into its neighbour.
type canonWriter struct{ b strings.Builder }

func (w *canonWriter) str(s string) {
	w.b.WriteString(strconv.Itoa(len(s)))
	w.b.WriteByte(':')
	w.b.WriteString(s)
	w.b.WriteByte('|')
}
func (w *canonWriter) u64(v uint64) { w.str(strconv.FormatUint(v, 10)) }
func (w *canonWriter) i64(v int64)  { w.str(strconv.FormatInt(v, 10)) }

// time encodes the instant and its UTC offset: both are visible in the serialized
// Decision, so two renderings of one instant are distinct elements to order.
func (w *canonWriter) time(t time.Time) {
	_, offset := t.Zone()
	w.i64(t.Unix())
	w.i64(int64(t.Nanosecond()))
	w.i64(int64(offset))
}

func (w *canonWriter) owner(o OwnerScope) {
	w.str(string(o.Kind))
	w.str(o.OrganizationID)
	w.str(o.TeamID)
}

func (w *canonWriter) scope(s ScopeRef) {
	w.str(string(s.Kind))
	w.str(s.OrganizationID)
	w.str(s.TeamID)
	w.str(s.ClusterID)
	w.str(s.Namespace)
	w.str(s.Workload)
	w.str(s.WorkloadUID)
	w.str(s.ObjectUID)
	w.str(s.ActionID)
	w.u64(s.ActionVersion)
	w.str(s.TargetGroupID)
}

// canonicalBudgetRule encodes every field of a BudgetRule.
func canonicalBudgetRule(b BudgetRule) string {
	var w canonWriter
	w.str("kubron.autonomy.budget-rule.v1")
	w.u64(uint64(b.SchemaVersion))
	w.str(b.ID)
	w.owner(b.Owner)
	w.scope(b.Scope)
	w.str(string(b.Dimension))
	w.u64(b.Limit)
	w.str(string(b.Window.Kind))
	w.i64(int64(b.Window.Duration))
	w.str(string(b.Window.CalendarUnit))
	w.str(b.Window.TimeZone)
	w.u64(b.Revision)
	w.str(b.PolicyRef)
	w.u64(b.PolicyRevision)
	w.str(b.ProfileRef)
	w.u64(b.ProfileRevision)
	w.str(b.ImpactContract.ActionID)
	w.u64(b.ImpactContract.ActionVersion)
	w.u64(b.ImpactContract.Revision)
	w.str(b.ImpactContract.Digest)
	w.str(b.ImpactContract.Unit)
	w.str(string(b.Lifecycle))
	w.str(b.Provenance.CreatedByKind)
	w.str(b.Provenance.CreatedByID)
	w.str(b.Provenance.UpdatedByKind)
	w.str(b.Provenance.UpdatedByID)
	w.time(b.Provenance.CreatedAt)
	w.time(b.Provenance.UpdatedAt)
	return w.b.String()
}

// canonicalTimeWindowRule encodes every field of a TimeWindowRule. Days are encoded
// in the order given: callers sort them first (a weekday set has no other order).
func canonicalTimeWindowRule(r TimeWindowRule) string {
	var w canonWriter
	w.str("kubron.autonomy.time-window-rule.v1")
	w.u64(uint64(r.SchemaVersion))
	w.str(r.ID)
	w.u64(r.Revision)
	w.str(r.TimeZone)
	w.u64(uint64(len(r.Days)))
	for _, d := range r.Days {
		w.i64(int64(d))
	}
	w.i64(int64(r.StartMinute))
	w.i64(int64(r.EndMinute))
	w.str(string(r.CrossMidnight))
	return w.b.String()
}

// lessBudgetRule is a strict total order over BudgetRules: the historical
// (ID, Revision, Dimension) keys first, then the full canonical encoding.
func lessBudgetRule(a, b BudgetRule) bool {
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	if a.Revision != b.Revision {
		return a.Revision < b.Revision
	}
	if a.Dimension != b.Dimension {
		return a.Dimension < b.Dimension
	}
	return canonicalBudgetRule(a) < canonicalBudgetRule(b)
}

// lessTimeWindowRule is a strict total order over TimeWindowRules whose Days are
// already sorted: (ID, Revision) first, then the full canonical encoding.
func lessTimeWindowRule(a, b TimeWindowRule) bool {
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	if a.Revision != b.Revision {
		return a.Revision < b.Revision
	}
	return canonicalTimeWindowRule(a) < canonicalTimeWindowRule(b)
}

// LessBudgetRule exposes the canonical total order used by policy evaluation and Plan digests.
func LessBudgetRule(a, b BudgetRule) bool { return lessBudgetRule(a, b) }

// LessTimeWindowRule exposes the canonical total order used by policy evaluation and Plan digests.
// Days must already be sorted.
func LessTimeWindowRule(a, b TimeWindowRule) bool { return lessTimeWindowRule(a, b) }

// LessTimeWindowSet exposes the canonical ordering of two already-canonicalized time-window sets.
func LessTimeWindowSet(a, b []TimeWindowRule) bool { return lessTimeWindowSet(a, b) }

// lessTimeWindowSet orders two sets of already-sorted rules element by element,
// then by length. The historical order compared only the first element, so the
// sets that were distinguishable by it keep their position.
func lessTimeWindowSet(a, b []TimeWindowRule) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if lessTimeWindowRule(a[i], b[i]) {
			return true
		}
		if lessTimeWindowRule(b[i], a[i]) {
			return false
		}
	}
	return len(a) < len(b)
}
