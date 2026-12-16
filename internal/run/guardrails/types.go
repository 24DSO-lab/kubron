// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package guardrails contains pure budget/time enforcement contracts. It deliberately
// does not own workers, dispatch, Run/Step state transitions, or Action admission.
package guardrails

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

var (
	ErrInvalid     = errors.New("guardrails: invalid")
	ErrUnavailable = errors.New("guardrails: unavailable")
	ErrExhausted   = errors.New("guardrails: exhausted")
	ErrConflict    = errors.New("guardrails: conflict")
	ErrNotFound    = errors.New("guardrails: not found")
)

type ReservationState string

const (
	ReservationReserved    ReservationState = "reserved"
	ReservationConsumed    ReservationState = "consumed"
	ReservationReleased    ReservationState = "released"
	ReservationHeldUnknown ReservationState = "held_unknown"
)

type ReservationKey struct {
	OrganizationID string
	Owner          autonomy.OwnerScope // budget owner scope
	RunOwner       autonomy.OwnerScope // immutable Run owner scope
	Action         autonomy.ActionRef
	TargetDigest   string
	PlanID         string
	PlanDigest     string
	RunID          string
	StepID         string
	AttemptID      string
	BudgetID       string
	BudgetRevision uint64
	Dimension      autonomy.BudgetDimension
}

func (k ReservationKey) Validate() error {
	if k.Owner.Validate() != nil || k.OrganizationID == "" || k.OrganizationID != k.Owner.OrganizationID ||
		(k.RunOwner != (autonomy.OwnerScope{}) && (k.RunOwner.Validate() != nil || k.OrganizationID != k.RunOwner.OrganizationID)) ||
		(k.Action != (autonomy.ActionRef{}) && k.Action.Validate() != nil) ||
		((k.Action == (autonomy.ActionRef{})) != (k.TargetDigest == "")) ||
		(k.TargetDigest != "" && !digest(k.TargetDigest)) ||
		k.PlanID == "" || !digest(k.PlanDigest) || k.RunID == "" || k.BudgetID == "" ||
		k.BudgetRevision == 0 || !knownDimension(k.Dimension) {
		return ErrInvalid
	}
	if k.Dimension == autonomy.BudgetActionAttempts && (k.StepID == "" || k.AttemptID == "") {
		return ErrInvalid
	}
	if k.StepID != "" && k.AttemptID == "" {
		return ErrInvalid
	}
	return nil
}

func (k ReservationKey) Canonical() string {
	legacy := []string{k.OrganizationID, string(k.Owner.Kind), k.Owner.OrganizationID, k.Owner.TeamID,
		k.PlanID, k.PlanDigest, k.RunID, k.StepID, k.AttemptID, k.BudgetID, fmt.Sprint(k.BudgetRevision), string(k.Dimension)}
	if k.RunOwner == (autonomy.OwnerScope{}) && k.Action == (autonomy.ActionRef{}) && k.TargetDigest == "" {
		return strings.Join(legacy, "\x00") // preserve existing File-ledger keys on disk
	}
	return strings.Join(append([]string{"reservation-v2"}, []string{k.OrganizationID, string(k.Owner.Kind), k.Owner.OrganizationID, k.Owner.TeamID,
		string(k.RunOwner.Kind), k.RunOwner.OrganizationID, k.RunOwner.TeamID, k.PlanID, k.PlanDigest, k.RunID,
		k.StepID, k.AttemptID, k.BudgetID, fmt.Sprint(k.BudgetRevision), string(k.Dimension),
		k.Action.ID, fmt.Sprint(k.Action.Version), k.TargetDigest}...), "\x00")
}
func (k ReservationKey) Digest() string {
	sum := sha256.Sum256([]byte(k.Canonical()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// IdempotencyDigest identifies the logical budget reservation independently of
// mutable request facts (Action and target). Those facts remain part of Digest()
// and are checked against the stored reservation when an idempotency key replays.
func (k ReservationKey) IdempotencyDigest() string {
	fields := []string{
		"reservation-idempotency-v2",
		k.OrganizationID, string(k.Owner.Kind), k.Owner.OrganizationID, k.Owner.TeamID,
		string(k.RunOwner.Kind), k.RunOwner.OrganizationID, k.RunOwner.TeamID,
		k.PlanID, k.PlanDigest, k.RunID, k.StepID, k.AttemptID,
		k.BudgetID, fmt.Sprint(k.BudgetRevision), string(k.Dimension),
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// TargetIdentity is the exact, trusted identity of one Kubernetes object
// (ADR-0073, implementation contract "Trusted triggers"): ClusterID + API Group +
// API Version + Kind + API Resource + Namespace + Name + UID.
//
// APIGroup is empty only for the core group and Namespace is empty only for
// cluster-scoped resources; both are therefore the only components that may be
// empty. Every other component, including UID, is mandatory. There is no fallback
// by name or by namespace/name: two identities are the same target only when all
// eight components are byte-for-byte equal.
type TargetIdentity struct {
	ClusterID   string
	APIGroup    string // "" is the core group
	APIVersion  string
	Kind        string
	APIResource string
	Namespace   string // "" is a cluster-scoped resource
	Name        string
	UID         string
}

const (
	maxTargetComponentLen = 253 // Kubernetes DNS-subdomain upper bound (names, groups, resources)
	maxTargetUIDLen       = 128

	// targetDigestDomain versions the canonical encoding. A digest produced for an
	// older, narrower identity can therefore never equal a current digest, so a
	// stale persisted digest is counted as a different target (more restrictive)
	// and is never mistaken for a match.
	targetDigestDomain = "kubron.guardrails.target-identity.v2"
)

// Validate rejects an identity with a missing mandatory component or with a
// component that could make the canonical form ambiguous or unsafe to persist.
func (t TargetIdentity) Validate() error {
	required := []struct {
		value string
		max   int
	}{
		{t.ClusterID, maxTargetComponentLen},
		{t.APIVersion, maxTargetComponentLen},
		{t.Kind, maxTargetComponentLen},
		{t.APIResource, maxTargetComponentLen},
		{t.Name, maxTargetComponentLen},
		{t.UID, maxTargetUIDLen},
	}
	for _, c := range required {
		if c.value == "" || !validTargetComponent(c.value, c.max) {
			return ErrInvalid
		}
	}
	for _, c := range []string{t.APIGroup, t.Namespace} {
		if c != "" && !validTargetComponent(c, maxTargetComponentLen) {
			return ErrInvalid
		}
	}
	return nil
}

// Digest returns the canonical sha256 digest of the complete identity. Every
// component is encoded as a label plus a length-prefixed value, so no choice of
// component contents can shift a boundary between two fields.
func (t TargetIdentity) Digest() (string, error) {
	if t.Validate() != nil {
		return "", ErrInvalid
	}
	fields := []struct{ label, value string }{
		{"cluster", t.ClusterID},
		{"group", t.APIGroup},
		{"version", t.APIVersion},
		{"kind", t.Kind},
		{"resource", t.APIResource},
		{"namespace", t.Namespace},
		{"name", t.Name},
		{"uid", t.UID},
	}
	var b strings.Builder
	b.WriteString(targetDigestDomain)
	for _, f := range fields {
		fmt.Fprintf(&b, "|%s=%d:%s", f.label, len(f.value), f.value)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func validTargetComponent(v string, max int) bool {
	if len(v) > max || v != strings.TrimSpace(v) || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type ImpactEvidence struct {
	Contract    autonomy.ImpactContractRef
	Estimate    uint64
	ObservedAt  time.Time
	FreshUntil  time.Time
	EvidenceRef string
}

func (i ImpactEvidence) Validate(rule autonomy.BudgetRule, at time.Time) error {
	if rule.Dimension != autonomy.BudgetBlastRadius || i.Contract != rule.ImpactContract || i.Estimate == 0 ||
		i.ObservedAt.IsZero() || i.FreshUntil.Before(at) || i.ObservedAt.After(at) || i.EvidenceRef == "" {
		return ErrInvalid
	}
	return nil
}

type WindowIdentity struct {
	StartUTC time.Time
	EndUTC   time.Time
	TimeZone string
	TzdataID string
}

func (w WindowIdentity) Validate() error {
	if w.StartUTC.IsZero() || w.EndUTC.IsZero() || !w.EndUTC.After(w.StartUTC) {
		return ErrInvalid
	}
	if (w.TimeZone == "" && w.TzdataID != "") || (w.TimeZone != "" && w.TzdataID != autonomy.PinnedTimeZoneDatabaseID) {
		return ErrInvalid
	}
	if w.StartUTC.Location() != time.UTC || w.EndUTC.Location() != time.UTC {
		return ErrInvalid
	}
	return nil
}

type FrequencyIdentity struct {
	SourceID string
	Owner    autonomy.OwnerScope
	Action   autonomy.ActionRef
}

func (f FrequencyIdentity) Validate() error {
	if strings.TrimSpace(f.SourceID) == "" || len(f.SourceID) > 128 || f.Owner.Validate() != nil || f.Action.Validate() != nil {
		return ErrInvalid
	}
	return nil
}
func (f FrequencyIdentity) Key() string {
	canonical := strings.Join([]string{f.SourceID, string(f.Owner.Kind), f.Owner.OrganizationID, f.Owner.TeamID, f.Action.ID, fmt.Sprint(f.Action.Version)}, "\x00")
	sum := sha256.Sum256([]byte(canonical))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type BudgetCharge struct {
	Rule         autonomy.BudgetRule
	Amount       uint64
	Window       WindowIdentity
	TargetDigest string
	Frequency    FrequencyIdentity
	Impact       *ImpactEvidence
}

func (c BudgetCharge) Validate(at time.Time) error {
	if c.Rule.Validate() != nil || c.Amount == 0 || c.Amount > uint64(^uint64(0)>>1) {
		return ErrInvalid
	}
	if c.Rule.Window.Kind == autonomy.BudgetWindowNone {
		if !c.Window.StartUTC.IsZero() || !c.Window.EndUTC.IsZero() || c.Window.TimeZone != "" || c.Window.TzdataID != "" {
			return ErrInvalid
		}
	} else if c.Window.Validate() != nil || (c.Rule.Window.Kind == autonomy.BudgetWindowFixed && c.Window.TimeZone != "") || (c.Rule.Window.Kind == autonomy.BudgetWindowCalendar && (c.Window.TimeZone != c.Rule.Window.TimeZone || c.Window.TzdataID != autonomy.PinnedTimeZoneDatabaseID)) {
		return ErrInvalid
	}
	switch c.Rule.Dimension {
	case autonomy.BudgetRunsPerWindow, autonomy.BudgetActionAttempts, autonomy.BudgetConcurrentRuns, autonomy.BudgetUniqueTargets, autonomy.BudgetMinimumInterval:
		if c.Amount != 1 {
			return ErrInvalid
		}
	}
	if c.Rule.Dimension == autonomy.BudgetUniqueTargets && !digest(c.TargetDigest) {
		return ErrInvalid
	}
	if c.Rule.Dimension == autonomy.BudgetMinimumInterval && c.Frequency.Validate() != nil {
		return ErrInvalid
	}
	if c.Rule.Dimension != autonomy.BudgetMinimumInterval && c.Frequency != (FrequencyIdentity{}) {
		return ErrInvalid
	}
	if c.Rule.Dimension == autonomy.BudgetBlastRadius {
		if c.Impact == nil || c.Impact.Validate(c.Rule, at) != nil || c.Amount != c.Impact.Estimate {
			return ErrInvalid
		}
	} else if c.Impact != nil {
		return ErrInvalid
	}
	return nil
}

type ReservationCommand struct {
	KeyBase        ReservationKey // BudgetID/revision/dimension are copied from each Charge.Rule.
	PlanDigest     string
	Action         autonomy.ActionRef
	Target         TargetIdentity
	PolicyRevision uint64
	At             time.Time
	Charges        []BudgetCharge
	AuditRef       string

	// PlanTargetGroup and TargetGroupEvidence are supplied by the trusted dispatch
	// boundary from the Plan. They are required only for TargetGroup-scoped charges;
	// evidence that is present must always verify. Never populate them from a trigger
	// payload, a request or an API caller.
	PlanTargetGroup     TargetGroupPin
	TargetGroupEvidence *TargetGroupEvidence
}

func (c ReservationCommand) Validate() error {
	if c.KeyBase.Owner.Validate() != nil || c.KeyBase.OrganizationID == "" || c.KeyBase.OrganizationID != c.KeyBase.Owner.OrganizationID ||
		c.KeyBase.PlanID == "" || !digest(c.PlanDigest) || c.KeyBase.PlanDigest != c.PlanDigest || c.KeyBase.RunID == "" ||
		c.At.IsZero() || c.PolicyRevision == 0 || c.Action.Validate() != nil || len(c.Charges) == 0 || c.AuditRef == "" {
		return ErrInvalid
	}
	if c.Target.Validate() != nil || (c.TargetGroupEvidence != nil && c.TargetGroupEvidence.Verify() != nil) {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, charge := range c.Charges {
		key := string(charge.Rule.Owner.Kind) + "/" + charge.Rule.Owner.OrganizationID + "/" + charge.Rule.Owner.TeamID + "/" + charge.Rule.ID + "/" + fmt.Sprint(charge.Rule.Revision) + "/" + string(charge.Rule.Dimension)
		resolvedWindow, windowErr := ResolveBudgetWindow(charge.Rule, c.At)
		if seen[key] || windowErr != nil || resolvedWindow != charge.Window || charge.Validate(c.At) != nil {
			return ErrInvalid
		}
		seen[key] = true
		if charge.Rule.Owner.OrganizationID != c.KeyBase.Owner.OrganizationID {
			return ErrInvalid
		}
		if charge.Rule.Owner.Kind == autonomy.OwnerTeam && (c.KeyBase.Owner.Kind != autonomy.OwnerTeam || charge.Rule.Owner.TeamID != c.KeyBase.Owner.TeamID) {
			return ErrInvalid
		}
		if charge.Rule.Scope.TeamID != "" && (c.KeyBase.Owner.Kind != autonomy.OwnerTeam || charge.Rule.Scope.TeamID != c.KeyBase.Owner.TeamID) {
			return ErrInvalid
		}
		if charge.Rule.Scope.Kind == autonomy.ScopeTargetGroup {
			if !c.authorizesGroupScope(charge.Rule.Scope) {
				return ErrInvalid
			}
		} else if !scopeMatches(charge.Rule.Scope, c.Target, c.Action) {
			return ErrInvalid
		}
		if charge.Rule.Dimension == autonomy.BudgetUniqueTargets {
			targetDigest, _ := c.Target.Digest()
			if charge.TargetDigest != targetDigest {
				return ErrInvalid
			}
		}
		if charge.Rule.Dimension == autonomy.BudgetBlastRadius && (charge.Impact.Contract.ActionID != c.Action.ID || charge.Impact.Contract.ActionVersion != c.Action.Version) {
			return ErrInvalid
		}
		if charge.Rule.Dimension == autonomy.BudgetMinimumInterval && (charge.Frequency.Owner != charge.Rule.Owner || charge.Frequency.Action != c.Action) {
			return ErrInvalid
		}
	}
	return nil
}

type Reservation struct {
	ID             string
	Key            ReservationKey
	Rule           autonomy.BudgetRule
	Action         autonomy.ActionRef
	TargetDigest   string
	PolicyRevision uint64
	Amount         uint64
	Window         WindowIdentity
	State          ReservationState
	Charged        bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	AuditRef       string
}

type ReservationTransition struct {
	ReservationID string
	From          ReservationState
	To            ReservationState
	At            time.Time
	EvidenceRef   string
	ReasonCode    string
}

type ReservationReceipt struct {
	Reservations []Reservation
	Replayed     bool
}

type SettlementKind string

const (
	SettlementDispatchCommitted       SettlementKind = "dispatch_committed"
	SettlementPreDispatchBlocked      SettlementKind = "pre_dispatch_blocked"
	SettlementUnknown                 SettlementKind = "unknown"
	SettlementReconciledDispatched    SettlementKind = "reconciled_dispatched"
	SettlementReconciledNotDispatched SettlementKind = "reconciled_not_dispatched"
	SettlementRunTerminal             SettlementKind = "run_terminal"
)

type SettlementCommand struct {
	Keys                []ReservationKey
	Kind                SettlementKind
	At                  time.Time
	EvidenceRef         string
	ProvesNotDispatched bool
	NoFurtherDispatch   bool
}

func (c SettlementCommand) Validate() error {
	if len(c.Keys) == 0 || c.At.IsZero() {
		return ErrInvalid
	}
	switch c.Kind {
	case SettlementDispatchCommitted, SettlementPreDispatchBlocked, SettlementUnknown, SettlementReconciledDispatched, SettlementReconciledNotDispatched, SettlementRunTerminal:
	default:
		return ErrInvalid
	}
	if (c.Kind == SettlementPreDispatchBlocked || c.Kind == SettlementReconciledNotDispatched) && (!c.ProvesNotDispatched || c.EvidenceRef == "") {
		return ErrInvalid
	}
	if c.Kind == SettlementRunTerminal && (!c.NoFurtherDispatch || c.EvidenceRef == "") {
		return ErrInvalid
	}
	return nil
}

type BudgetRepository interface {
	Reserve(context.Context, ReservationCommand) (ReservationReceipt, error)
	Get(context.Context, []ReservationKey) (ReservationReceipt, error)
	Settle(context.Context, SettlementCommand) (ReservationReceipt, error)
}

type WindowEvaluation struct {
	Allowed     bool
	EvaluatedAt time.Time
	Results     []autonomy.TimeWindowResult
	ReasonCode  string
}

// EvaluateWindowSets applies OR within each Policy/Profile and AND across them.
func EvaluateWindowSets(at time.Time, sets [][]autonomy.TimeWindowRule, tzdataID string) (WindowEvaluation, error) {
	out := WindowEvaluation{EvaluatedAt: at.UTC(), Allowed: true}
	if at.IsZero() || tzdataID == "" {
		return WindowEvaluation{ReasonCode: "time_window_unknown"}, ErrInvalid
	}
	for _, set := range sets {
		matched := false
		for _, rule := range set {
			result, err := autonomy.EvaluateTimeWindow(at, rule, tzdataID)
			out.Results = append(out.Results, result)
			if err != nil {
				return WindowEvaluation{EvaluatedAt: at.UTC(), Results: out.Results, ReasonCode: "time_window_unknown"}, ErrUnavailable
			}
			if result.Allowed {
				matched = true
			}
		}
		if !matched {
			out.Allowed = false
			out.ReasonCode = "time_window_closed"
			return out, nil
		}
	}
	out.ReasonCode = "time_window_open"
	return out, nil
}

func ResolveBudgetWindow(rule autonomy.BudgetRule, at time.Time) (WindowIdentity, error) {
	if rule.Validate() != nil || at.IsZero() {
		return WindowIdentity{}, ErrInvalid
	}
	w := rule.Window
	switch w.Kind {
	case autonomy.BudgetWindowNone:
		return WindowIdentity{}, nil
	case autonomy.BudgetWindowFixed:
		n := at.UTC().UnixNano()
		d := int64(w.Duration)
		q := n / d
		if n < 0 && n%d != 0 {
			q--
		}
		start := time.Unix(0, q*d).UTC()
		return WindowIdentity{StartUTC: start, EndUTC: start.Add(w.Duration)}, nil
	case autonomy.BudgetWindowCalendar:
		loc, err := autonomy.LoadTimeZone(w.TimeZone)
		if err != nil {
			return WindowIdentity{}, ErrUnavailable
		}
		local := at.In(loc)
		y, m, d := local.Date()
		anchor := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
		startDate := anchor
		var endDate time.Time // assigned by every supported unit below; the default branch returns
		switch w.CalendarUnit {
		case autonomy.BudgetCalendarDay:
			endDate = anchor.AddDate(0, 0, 1)
		case autonomy.BudgetCalendarWeek:
			back := (int(local.Weekday()) + 6) % 7
			startDate = anchor.AddDate(0, 0, -back)
			endDate = startDate.AddDate(0, 0, 7)
		case autonomy.BudgetCalendarMonth:
			startDate = time.Date(y, m, 1, 12, 0, 0, 0, time.UTC)
			endDate = startDate.AddDate(0, 1, 0)
		default:
			return WindowIdentity{}, ErrInvalid
		}
		sy, sm, sd := startDate.Date()
		ey, em, ed := endDate.Date()
		startUTC, err := autonomy.ResolveLocalBoundary(sy, sm, sd, 0, 0, loc, true)
		if err != nil {
			return WindowIdentity{}, ErrUnavailable
		}
		endUTC, err := autonomy.ResolveLocalBoundary(ey, em, ed, 0, 0, loc, false)
		if err != nil || !endUTC.After(startUTC) {
			return WindowIdentity{}, ErrUnavailable
		}
		return WindowIdentity{StartUTC: startUTC, EndUTC: endUTC, TimeZone: w.TimeZone, TzdataID: autonomy.PinnedTimeZoneDatabaseID}, nil
	default:
		return WindowIdentity{}, ErrInvalid
	}
}

func knownDimension(d autonomy.BudgetDimension) bool {
	switch d {
	case autonomy.BudgetRunsPerWindow, autonomy.BudgetActionAttempts, autonomy.BudgetConcurrentRuns, autonomy.BudgetUniqueTargets, autonomy.BudgetBlastRadius, autonomy.BudgetMinimumInterval:
		return true
	}
	return false
}
func digest(v string) bool {
	if len(v) != 71 || !strings.HasPrefix(v, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(v[7:])
	return err == nil
}
func SortReservations(xs []Reservation) {
	sort.Slice(xs, func(i, j int) bool { return xs[i].Key.Canonical() < xs[j].Key.Canonical() })
}

func scopeMatches(scope autonomy.ScopeRef, target TargetIdentity, action autonomy.ActionRef) bool {
	switch scope.Kind {
	case autonomy.ScopeOrganization:
		return true
	case autonomy.ScopeCluster:
		return scope.ClusterID == target.ClusterID
	case autonomy.ScopeNamespace:
		return scope.ClusterID == target.ClusterID && scope.Namespace == target.Namespace
	case autonomy.ScopeWorkload:
		return scope.WorkloadUID != "" && scope.ClusterID == target.ClusterID && scope.Namespace == target.Namespace && scope.WorkloadUID == target.UID
	case autonomy.ScopeObject:
		return scope.ClusterID == target.ClusterID && scope.ObjectUID == target.UID
	case autonomy.ScopeAction:
		return scope.ClusterID == target.ClusterID && scope.ObjectUID == target.UID && scope.ActionID == action.ID && scope.ActionVersion == action.Version
	case autonomy.ScopeTargetGroup:
		return false // never authorized here: membership arrives only as verified TargetGroupEvidence (see authorizesGroupScope)
	default:
		return false
	}
}
