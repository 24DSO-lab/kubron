// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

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
	case Proposed, AwaitingApproval, Ready:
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
