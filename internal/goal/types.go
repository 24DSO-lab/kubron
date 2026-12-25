// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package goal plans bounded declarative goals. It has no execution ports.
package goal

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

var (
	ErrRejected    = errors.New("goal rejected")
	ErrUnsupported = errors.New("goal unsupported")
	ErrDependency  = errors.New("goal dependency unavailable")
	ErrConflict    = errors.New("goal version conflict")
	ErrNotFound    = errors.New("goal not found")
)

// Failure carries a stable, safe reason without including untrusted input.
type Failure struct {
	Kind error
	Code string
}

func (e *Failure) Error() string    { return fmt.Sprintf("%v: %s", e.Kind, e.Code) }
func (e *Failure) Unwrap() error    { return e.Kind }
func reject(code string) error      { return &Failure{ErrRejected, code} }
func unsupported(code string) error { return &Failure{ErrUnsupported, code} }
func dependency(code string) error  { return &Failure{ErrDependency, code} }

const PlannerVersion = "1"
const ScaleAction = "kubernetes.deployment.scale"
const ScalePostcondition = "deployment.replicas-verified"

type State string

const (
	Validating         State = "validating"
	Planning           State = "planning"
	Unsupported        State = "unsupported"
	Rejected           State = "rejected"
	Proposed           State = "proposed"
	AwaitingApproval   State = "awaiting_approval"
	Ready              State = "ready"
	Verifying          State = "verifying"
	Succeeded          State = "succeeded"
	PartiallySucceeded State = "partially_succeeded"
	Failed             State = "failed"
)

type Mode string

const (
	Observe  Mode = "observe"
	Assisted Mode = "assisted"
)

// Dimension names are the dimensions of ADR-0051 §2. Values use milliseconds
// for time and catalog units for cost. No platform ceilings are inferred here.
type Dimension string

const (
	Teams              Dimension = "teams"
	Clusters           Dimension = "clusters"
	Targets            Dimension = "targets"
	Parents            Dimension = "parent_runs"
	Children           Dimension = "child_runs"
	Operations         Dimension = "operations"
	Actions            Dimension = "actions"
	Steps              Dimension = "steps"
	Depth              Dimension = "depth"
	ConcurrentChildren Dimension = "concurrent_children"
	ConcurrentSteps    Dimension = "concurrent_steps"
	PlannerMillis      Dimension = "planner_millis"
	DeadlineMillis     Dimension = "deadline_millis"
	Cost               Dimension = "cost"
)

var dimensions = [...]Dimension{Teams, Clusters, Targets, Parents, Children, Operations, Actions, Steps, Depth, ConcurrentChildren, ConcurrentSteps, PlannerMillis, DeadlineMillis, Cost}

type Limits map[Dimension]uint64

// CapacityProfile is returned only by the backend-owned profile source. Each
// dimension must have its own validation provenance for this backend version.
type Measurement struct {
	Value         uint64
	SourceRef     string
	SourceVersion string
	ValidatedAt   time.Time
}
type CapacityProfile struct {
	SchemaVersion                              uint32
	ID, Version, BackendVersion, ValidationRef string
	Owner                                      plan.OwnerScope
	Validated                                  bool
	Measurements                               map[Dimension]Measurement
}

// GoalInput is a closed declarative schema. There is deliberately no command,
// patch, identity, permission, or executable text field.
type GoalInput struct {
	ID          string
	Owner       plan.OwnerScope
	SnapshotRef string
	Outcome     DesiredOutcome
	Mode        Mode
	Constraints Constraints
	Budget      Limits
	Criteria    []Criterion
	Evidence    []EvidenceRef
}
type DesiredOutcome struct {
	Kind     string
	Replicas int32
}
type Constraints struct {
	AllowedOperations []plan.OperationRef
	AllowedActions    []plan.ActionRef
	MaxRisk           uint8
}
type Criterion struct {
	ID            string
	Required      bool
	SnapshotRef   string
	Postcondition actioncatalog.ContractRef
	MaxAgeMillis  uint64
	TimeoutMillis uint64
}

// EvidenceRef from a caller is retained as provenance only. It never satisfies
// a precondition or criterion.
type EvidenceRef struct{ SourceRef, Digest string }

type ScaleObservation struct {
	SnapshotRef, SnapshotDigest            string
	Target                                 target.TargetIdentity
	ResourceVersion                        string
	Replicas                               int32
	Deleting, HPAListComplete, MatchingHPA bool
	ObservedAt                             time.Time
	SourceRef, SourceVersion               string
}

// Candidate is an untrusted proposal. The backend rebuilds and compares it
// against the Goal, catalog, snapshot and fresh observation.
type Candidate struct {
	CatalogVersion              string
	Operation                   plan.OperationPayload
	SnapshotRef, SnapshotDigest string
	Dependencies                []string
	Wave                        uint32
	CriterionID                 string
	Postcondition               actioncatalog.ContractRef
}
type Proposal struct {
	Candidate                                       Candidate
	PlannerVersion                                  string
	InputDigest                                     string
	Observation                                     ScaleObservation
	ObservationDigest                               string
	ProfileID, ProfileVersion, ProfileValidationRef string
	ProfileDigest                                   string
	EffectiveLimits                                 Limits
	InvocationCounts                                Limits
	Risk                                            actioncatalog.Risk
	ActionTimeoutMillis                             uint32
	CostUnits                                       uint64
	ReasonCode                                      string
	SecurityDigest                                  string
}

// Record is the durable correlation between the immutable input, proposal
// and ordinary Plan. Only backend commands may advance its version.
type Record struct {
	Input              GoalInput
	InputDigest        string
	State              State
	Version            uint64
	ReasonCode         string
	Proposal           *Proposal
	DraftID            string
	PlanID, PlanDigest string
	Actor              plan.ActorRef
	PrincipalSelector  string
	Verification       []VerificationDecision `json:",omitempty"`
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+=/-]{0,127}$`)
var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func validID(s string) bool     { return idPattern.MatchString(s) }
func validDigest(s string) bool { return digestPattern.MatchString(s) }
func digest(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return plan.Digest(b), nil
}
func clone[T any](v T) (T, error) {
	var out T
	b, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	return out, err
}
func validLimits(l Limits, positive bool) bool {
	if len(l) != len(dimensions) {
		return false
	}
	for _, d := range dimensions {
		v, ok := l[d]
		if !ok || !validDimensionValue(d, v) || (positive && v == 0) {
			return false
		}
	}
	return true
}

// Wall times must fit in time.Duration. Other dimensions are unsigned counts
// or catalog cost units, and zero explicitly disables the corresponding capacity.
func validDimensionValue(d Dimension, value uint64) bool {
	if d == PlannerMillis || d == DeadlineMillis {
		return value > 0 && value <= uint64(math.MaxInt64/int64(time.Millisecond))
	}
	return true
}

func (p CapacityProfile) limits(owner plan.OwnerScope, backend string, now time.Time) (Limits, error) {
	if p.SchemaVersion != 1 || !p.Validated || p.Owner != owner || p.BackendVersion != backend ||
		!validID(p.ID) || !validID(p.Version) || !validID(backend) || !validID(p.ValidationRef) ||
		len(p.Measurements) != len(dimensions) || now.IsZero() {
		return nil, dependency("capacity_profile_invalid")
	}
	out := make(Limits, len(dimensions))
	for _, d := range dimensions {
		m, ok := p.Measurements[d]
		if !ok || !validDimensionValue(d, m.Value) || !validID(m.SourceRef) || !validID(m.SourceVersion) ||
			m.ValidatedAt.IsZero() || m.ValidatedAt.After(now) {
			return nil, dependency("capacity_measurement_invalid")
		}
		out[d] = m.Value
	}
	return out, nil
}
