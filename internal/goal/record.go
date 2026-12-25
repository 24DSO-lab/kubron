// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/run"
)

// ValidateRecord checks storage invariants, including the immutable input
// digest. Rejected records may contain an invalid Goal schema for diagnosis.
func ValidateRecord(r Record) error {
	d, err := digest(r.Input)
	if err != nil || d != r.InputDigest || !validID(r.Input.ID) ||
		r.Input.Owner.Validate() != nil || r.Actor.Validate() != nil || r.Actor.Kind != "user" ||
		!validID(r.PrincipalSelector) || r.Version == 0 {
		return reject("record_invalid")
	}
	switch r.State {
	case Validating, Planning:
		if r.Proposal != nil || r.DraftID != "" || r.PlanID != "" || r.PlanDigest != "" {
			return reject("record_invalid")
		}
	case Unsupported, Rejected:
		if r.Proposal != nil || r.DraftID != "" || r.PlanID != "" || r.PlanDigest != "" || !validID(r.ReasonCode) {
			return reject("record_invalid")
		}
	case Proposed, AwaitingApproval, Ready, Verifying, Succeeded, PartiallySucceeded, Failed:
		if r.Proposal == nil || r.Proposal.InputDigest != r.InputDigest ||
			r.Proposal.PlannerVersion != PlannerVersion || !validDigest(r.Proposal.SecurityDigest) ||
			!validDigest(r.Proposal.ProfileDigest) || !validID(r.DraftID) ||
			!validID(r.Proposal.ProfileID) || !validID(r.Proposal.ProfileVersion) ||
			!validID(r.Proposal.ProfileValidationRef) || !validLimits(r.Proposal.EffectiveLimits, false) ||
			r.Proposal.Candidate.SnapshotRef != r.Input.SnapshotRef ||
			!validDigest(r.Proposal.Candidate.SnapshotDigest) || !validDigest(r.Proposal.Candidate.CatalogVersion) ||
			r.Proposal.Candidate.Operation.Validate() != nil || r.Proposal.CostUnits == 0 {
			return reject("record_invalid")
		}
		observationDigest, err := digest(r.Proposal.Observation)
		if err != nil || observationDigest != r.Proposal.ObservationDigest {
			return reject("record_invalid")
		}
		draft, _, err := correlation(r)
		if err != nil || draft != r.DraftID {
			return reject("record_invalid")
		}
		if r.State == Proposed {
			if r.PlanID != "" || r.PlanDigest != "" {
				return reject("record_invalid")
			}
		} else if !validID(r.PlanID) || !validDigest(r.PlanDigest) {
			return reject("record_invalid")
		}
	default:
		return reject("record_invalid")
	}
	if r.State != Verifying && r.State != Succeeded && r.State != PartiallySucceeded && r.State != Failed {
		if len(r.Verification) != 0 {
			return reject("record_invalid")
		}
		return nil
	}
	if r.Proposal == nil || validateGraph(r.Input, *r.Proposal) != nil || len(r.Verification) == 0 {
		return reject("verification_invalid")
	}
	for i, v := range r.Verification {
		d, err := decisionDigest(v)
		if err != nil || d != v.Digest || !validID(string(v.RunID)) || v.RunID != r.Verification[0].RunID ||
			v.CriterionID != r.Input.Criteria[0].ID || v.Postcondition != r.Input.Criteria[0].Postcondition ||
			v.DecidedAt.IsZero() || !validID(v.ReasonCode) ||
			(i > 0 && (r.Verification[i-1].Result != ConditionUnknown || v.DecidedAt.Before(r.Verification[i-1].DecidedAt))) {
			return reject("verification_invalid")
		}
		switch v.Result {
		case ConditionUnknown:
			if v.Evidence != nil || v.EvidenceDigest != "" {
				return reject("verification_invalid")
			}
		case ConditionMet, ConditionUnmet:
			if v.Evidence == nil || v.RunVersion == 0 || v.StepVersion == 0 || !validID(string(v.StepID)) ||
				!v.RunState.Terminal() || v.StepFinishedAt.IsZero() || v.StepFinishedAt.After(v.DecidedAt) ||
				v.Evidence.Target != r.Proposal.Observation.Target || v.Evidence.SnapshotRef != r.Input.SnapshotRef ||
				v.Evidence.SnapshotDigest != r.Proposal.Candidate.SnapshotDigest ||
				v.Evidence.SourceRef != r.Proposal.Observation.SourceRef || v.Evidence.SourceVersion != r.Proposal.Observation.SourceVersion ||
				v.Evidence.ObservedAt.IsZero() || v.Evidence.ObservedAt.Before(v.StepFinishedAt) || v.Evidence.ObservedAt.After(v.DecidedAt) ||
				v.DecidedAt.Sub(v.Evidence.ObservedAt) > scaleObservationMaxAge ||
				uint64(v.DecidedAt.Sub(v.Evidence.ObservedAt)/time.Millisecond) > r.Input.Criteria[0].MaxAgeMillis ||
				v.Evidence.ResourceVersion == "" ||
				v.Evidence.Deleting || !v.Evidence.HPAListComplete || v.Evidence.MatchingHPA ||
				(v.Result == ConditionMet) != (v.Evidence.Replicas == r.Input.Outcome.Replicas) {
				return reject("verification_invalid")
			}
			ed, err := digest(v.Evidence)
			if err != nil || ed != v.EvidenceDigest {
				return reject("verification_invalid")
			}
		default:
			return reject("verification_invalid")
		}
	}
	last := r.Verification[len(r.Verification)-1]
	switch r.State {
	case Verifying:
		if last.Result != ConditionUnknown {
			return reject("verification_invalid")
		}
	case Succeeded:
		if last.Result != ConditionMet || last.RunState != run.RunSucceeded {
			return reject("verification_invalid")
		}
	case PartiallySucceeded:
		if last.Result != ConditionMet || last.RunState == run.RunSucceeded {
			return reject("verification_invalid")
		}
	case Failed:
		if last.Result != ConditionUnmet {
			return reject("verification_invalid")
		}
	}
	return nil
}

// ValidateTransition is enforced inside the repository's CAS boundary.
func ValidateTransition(old, next Record) error {
	if ValidateRecord(old) != nil || ValidateRecord(next) != nil ||
		old.Version == ^uint64(0) || next.Version != old.Version+1 ||
		old.InputDigest != next.InputDigest || old.Input.ID != next.Input.ID ||
		old.Input.Owner != next.Input.Owner || old.Actor != next.Actor ||
		old.PrincipalSelector != next.PrincipalSelector {
		return ErrConflict
	}
	switch old.State {
	case Validating:
		if next.State != Planning {
			return ErrConflict
		}
	case Planning:
		if next.State != Proposed && next.State != Unsupported && next.State != Rejected {
			return ErrConflict
		}
	case Proposed:
		if next.State != AwaitingApproval && next.State != Ready {
			return ErrConflict
		}
	case AwaitingApproval:
		if next.State != Ready {
			return ErrConflict
		}
	case Ready, Verifying:
		if next.State != Verifying && next.State != Succeeded && next.State != PartiallySucceeded && next.State != Failed {
			return ErrConflict
		}
		if len(next.Verification) != len(old.Verification)+1 {
			return ErrConflict
		}
		if len(old.Verification) > 0 {
			a, e1 := digest(old.Verification)
			b, e2 := digest(next.Verification[:len(old.Verification)])
			if e1 != nil || e2 != nil || a != b {
				return ErrConflict
			}
		}
	default:
		return ErrConflict
	}
	if old.Proposal != nil {
		a, e1 := digest(old.Proposal)
		b, e2 := digest(next.Proposal)
		if e1 != nil || e2 != nil || a != b || old.DraftID != next.DraftID {
			return ErrConflict
		}
	}
	if old.PlanID != "" && (old.PlanID != next.PlanID || old.PlanDigest != next.PlanDigest) {
		return ErrConflict
	}
	return nil
}
