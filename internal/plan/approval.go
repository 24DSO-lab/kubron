// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"sort"
	"time"
)

type ApprovalDecision string

const (
	DecisionApprove ApprovalDecision = "approve"
	DecisionReject  ApprovalDecision = "reject"
	DecisionRevoke  ApprovalDecision = "revoke"
	DecisionExpire  ApprovalDecision = "expire"
)

type ApprovalEvent struct {
	ID                    string           `json:"id"`
	AuditEventID          string           `json:"audit_event_id"`
	PlanID                string           `json:"plan_id"`
	PlanDigest            string           `json:"plan_digest"`
	Owner                 OwnerScope       `json:"owner"`
	Approver              ActorRef         `json:"approver"`
	Decision              ApprovalDecision `json:"decision"`
	Scope                 []string         `json:"scope"`
	TargetDigest          string           `json:"target_digest"`
	PolicyRef             string           `json:"policy_ref,omitempty"`
	PolicyRevision        uint64           `json:"policy_revision,omitempty"`
	PolicyDecisionVersion uint32           `json:"policy_decision_version,omitempty"`
	PolicyDecisionDigest  string           `json:"policy_decision_digest,omitempty"`
	Risk                  uint8            `json:"risk"`
	OccurredAt            time.Time        `json:"occurred_at"`
	ExpiresAt             time.Time        `json:"expires_at,omitempty"`
	RevokesEventID        string           `json:"revokes_event_id,omitempty"`
}

func (e ApprovalEvent) Validate() error {
	if !validID(e.ID) || !validID(e.AuditEventID) || !validID(e.PlanID) || !validDigest(e.PlanDigest) || !validDigest(e.TargetDigest) ||
		e.Risk > 100 || e.OccurredAt.IsZero() {
		return invalid("approval_event")
	}
	switch e.PolicyDecisionVersion {
	case 0:
		if !validID(e.PolicyRef) || e.PolicyRevision == 0 || e.PolicyDecisionDigest != "" {
			return invalid("approval_policy_binding")
		}
	case PolicyDecisionVersion:
		if e.PolicyRef != "" || e.PolicyRevision != 0 || !validDigest(e.PolicyDecisionDigest) {
			return invalid("approval_policy_binding")
		}
	default:
		return invalid("approval_policy_version")
	}
	if err := e.Owner.Validate(); err != nil {
		return err
	}
	if err := e.Approver.Validate(); err != nil {
		return err
	}
	switch e.Decision {
	case DecisionApprove, DecisionReject:
		if e.RevokesEventID != "" {
			return invalid("approval_revokes_event")
		}
	case DecisionRevoke:
		if !validID(e.RevokesEventID) {
			return invalid("approval_revokes_event")
		}
	case DecisionExpire:
		if e.RevokesEventID != "" {
			return invalid("approval_expire_event")
		}
	default:
		return invalid("approval_decision")
	}
	if !e.ExpiresAt.IsZero() && !e.ExpiresAt.After(e.OccurredAt) {
		return invalid("approval_expiry")
	}
	seenScope := map[string]bool{}
	for _, s := range e.Scope {
		if !validID(s) || seenScope[s] {
			return invalid("approval_scope")
		}
		seenScope[s] = true
	}
	return nil
}

type ApprovalState string

const (
	ApprovalNotRequired ApprovalState = "not_required"
	ApprovalPending     ApprovalState = "pending"
	ApprovalApproved    ApprovalState = "approved"
	ApprovalRejected    ApprovalState = "rejected"
	ApprovalRevoked     ApprovalState = "revoked"
	ApprovalExpired     ApprovalState = "expired"
)

type ApprovalSummary struct {
	State         ApprovalState
	ApprovedBy    []ActorRef
	ApprovedCount int
	Required      int
}

// EffectiveApproval derives state from append-only events. Input order is durable append order
// (oldest first), as guaranteed by CommitRepository.ListApprovals. Revoke/expire events apply only
// to earlier approvals; events are never rewritten and their IDs must be unique.
func EffectiveApproval(p Plan, events []ApprovalEvent, now time.Time) (ApprovalSummary, error) {
	if err := p.Validate(); err != nil {
		return ApprovalSummary{}, err
	}
	req := p.Payload.Approvals
	out := ApprovalSummary{Required: int(req.Quorum)}
	if req.Quorum == 0 {
		out.State = ApprovalNotRequired
		return out, nil
	}
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) || (!p.Payload.Expiry.ApprovalExpiresAt.IsZero() && !now.Before(p.Payload.Expiry.ApprovalExpiresAt)) {
		out.State = ApprovalExpired
		return out, nil
	}
	seen := map[string]bool{}
	approvalsTarget := map[string]struct{}{}
	revoked := map[string]bool{}
	expired := map[string]bool{}
	transitioned := map[string]bool{}
	active := make([]ApprovalEvent, 0, len(events))
	for _, e := range events {
		if err := e.Validate(); err != nil {
			return ApprovalSummary{}, err
		}
		if e.PlanID != p.ID || e.PlanDigest != p.Digest || !e.Owner.Equal(p.Owner) ||
			e.TargetDigest != p.Payload.Target.SnapshotDigest || !approvalPolicyBindingMatches(p.Payload.Policy, e) ||
			e.Risk != p.Payload.Policy.Risk {
			return ApprovalSummary{}, ErrApproval
		}
		if seen[e.ID] {
			return ApprovalSummary{}, ErrConflict
		}
		if e.Decision == DecisionRevoke || e.Decision == DecisionExpire {
			target, ok := seen[e.RevokesEventID]
			if !ok || !target {
				return ApprovalSummary{}, ErrApproval
			}
			if _, ok := approvalsTarget[e.RevokesEventID]; !ok {
				return ApprovalSummary{}, ErrApproval
			}
			if transitioned[e.RevokesEventID] {
				return ApprovalSummary{}, ErrApproval
			}
			transitioned[e.RevokesEventID] = true
		}
		seen[e.ID] = true
		switch e.Decision {
		case DecisionRevoke:
			revoked[e.RevokesEventID] = true
		case DecisionExpire:
			expired[e.RevokesEventID] = true
		default:
			active = append(active, e)
			if e.Decision == DecisionApprove {
				approvalsTarget[e.ID] = struct{}{}
			}
		}
	}
	approvals := map[string]ApprovalEvent{}
	rejected := false
	for _, e := range active {
		if revoked[e.ID] || expired[e.ID] || (!e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)) {
			continue
		}
		if e.Decision == DecisionReject {
			rejected = true
			continue
		}
		if e.Decision != DecisionApprove {
			continue
		}
		if req.RequireApproverDistinctFromInitiator && e.Approver == p.Payload.Provenance.Initiator {
			continue
		}
		if len(req.AllowedApproverKinds) > 0 && !contains(req.AllowedApproverKinds, e.Approver.Kind) {
			continue
		}
		if !containsAll(e.Scope, req.RequiredScopes) {
			continue
		}
		key := e.Approver.Kind + "/" + e.Approver.ID
		approvals[key] = e
	}
	if rejected {
		out.State = ApprovalRejected
		return out, nil
	}
	for _, e := range approvals {
		out.ApprovedBy = append(out.ApprovedBy, e.Approver)
	}
	sort.Slice(out.ApprovedBy, func(i, j int) bool {
		if out.ApprovedBy[i].Kind != out.ApprovedBy[j].Kind {
			return out.ApprovedBy[i].Kind < out.ApprovedBy[j].Kind
		}
		return out.ApprovedBy[i].ID < out.ApprovedBy[j].ID
	})
	out.ApprovedCount = len(out.ApprovedBy)
	if out.ApprovedCount >= int(req.Quorum) {
		out.State = ApprovalApproved
	} else if out.ApprovedCount == 0 {
		out.State = ApprovalPending
		for _, e := range active {
			if e.Decision == DecisionApprove && !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt) {
				out.State = ApprovalExpired
				break
			}
		}
	} else {
		out.State = ApprovalPending
	}
	if req.RequireDistinctApprovers && out.ApprovedCount < int(req.Quorum) {
		out.State = ApprovalPending
	}
	return out, nil
}
func contains(in []string, v string) bool {
	for _, x := range in {
		if x == v {
			return true
		}
	}
	return false
}
func containsAll(have, required []string) bool {
	for _, x := range required {
		if !contains(have, x) {
			return false
		}
	}
	return true
}

// validateApprovalRevocation verifies a revoke against the existing append-only stream.
// The repository MUST repeat this check atomically with append; this service-side check provides
// an early rejection but is not the concurrency boundary.
func validateApprovalRevocation(p Plan, events []ApprovalEvent, event ApprovalEvent) error {
	if event.Decision != DecisionRevoke {
		return nil
	}
	if err := ValidateApprovalForPlan(p, event); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(events))
	approvals := make(map[string]struct{}, len(events))
	transitioned := make(map[string]struct{}, len(events))
	targetIndex := -1
	for i := range events {
		existing := events[i]
		if err := ValidateApprovalForPlan(p, existing); err != nil {
			return ErrApproval
		}
		if _, ok := seen[existing.ID]; ok {
			return ErrConflict
		}
		seen[existing.ID] = struct{}{}
		if existing.ID == event.RevokesEventID {
			targetIndex = i
		}
		switch existing.Decision {
		case DecisionApprove:
			approvals[existing.ID] = struct{}{}
		case DecisionRevoke, DecisionExpire:
			if _, earlierApproval := approvals[existing.RevokesEventID]; !earlierApproval {
				return ErrApproval
			}
			if _, alreadyTransitioned := transitioned[existing.RevokesEventID]; alreadyTransitioned {
				return ErrApproval
			}
			transitioned[existing.RevokesEventID] = struct{}{}
		}
	}
	if targetIndex < 0 {
		return ErrApproval
	}
	target := events[targetIndex]
	if target.Decision != DecisionApprove || target.PlanID != event.PlanID || target.PlanDigest != event.PlanDigest ||
		!target.Owner.Equal(event.Owner) {
		return ErrApproval
	}
	if _, alreadyTransitioned := transitioned[target.ID]; alreadyTransitioned {
		return ErrApproval
	}
	return nil
}

// ValidateApprovalForPlan checks an individual event against the exact committed Plan.
func ValidateApprovalForPlan(p Plan, e ApprovalEvent) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := e.Validate(); err != nil {
		return err
	}
	if e.PlanID != p.ID || e.PlanDigest != p.Digest || !e.Owner.Equal(p.Owner) ||
		e.TargetDigest != p.Payload.Target.SnapshotDigest || !approvalPolicyBindingMatches(p.Payload.Policy, e) ||
		e.Risk != p.Payload.Policy.Risk {
		return ErrApproval
	}
	if p.Payload.Approvals.Quorum == 0 {
		return ErrApproval
	}
	if !e.ExpiresAt.IsZero() {
		limit := p.Payload.Expiry.CommitExpiresAt
		if !p.Payload.Expiry.ApprovalExpiresAt.IsZero() {
			limit = p.Payload.Expiry.ApprovalExpiresAt
		}
		if e.ExpiresAt.After(limit) {
			return ErrApproval
		}
	}
	if e.Decision == DecisionApprove {
		r := p.Payload.Approvals
		if r.RequireApproverDistinctFromInitiator && e.Approver == p.Payload.Provenance.Initiator {
			return ErrApproval
		}
		if len(r.AllowedApproverKinds) > 0 && !contains(r.AllowedApproverKinds, e.Approver.Kind) {
			return ErrApproval
		}
		if !containsAll(e.Scope, r.RequiredScopes) {
			return ErrApproval
		}
	}
	return nil
}

func approvalPolicyBindingMatches(decision PolicyDecision, event ApprovalEvent) bool {
	switch decision.Version {
	case 0:
		return event.PolicyDecisionVersion == 0 &&
			event.PolicyRef == decision.PolicyRef && event.PolicyRevision == decision.PolicyRevision &&
			event.PolicyDecisionDigest == ""
	case PolicyDecisionVersion:
		digest, err := PolicyDecisionDigest(decision)
		return err == nil && event.PolicyDecisionVersion == PolicyDecisionVersion &&
			event.PolicyRef == "" && event.PolicyRevision == 0 && event.PolicyDecisionDigest == digest
	default:
		return false
	}
}
