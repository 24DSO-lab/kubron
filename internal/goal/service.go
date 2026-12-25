// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"context"
	"errors"
	"strings"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// Repository serializes create and compare-and-swap. Implementations must
// persist the immutable input, proposal and Plan correlation before returning.
type Repository interface {
	Create(context.Context, Record) error
	Get(context.Context, plan.OwnerScope, string) (Record, error)
	Swap(context.Context, uint64, Record) error
}

// PlanService is the ordinary Plan service. It has no execution capabilities.
type PlanService interface {
	CreateDraft(context.Context, plan.ActorRef, plan.OwnerScope, string, plan.Payload) (plan.Draft, error)
	GetDraft(context.Context, plan.ActorRef, plan.OwnerScope, string) (plan.Draft, error)
	CommitDraft(context.Context, plan.ActorRef, plan.OwnerScope, string, uint64, string) (plan.Plan, error)
	ApprovalState(context.Context, plan.ActorRef, plan.OwnerScope, string) (plan.ApprovalSummary, error)
}

// CommitLookup is used only to reconcile a lost CommitDraft response.
type CommitLookup interface {
	GetCommitByIdempotency(context.Context, plan.OwnerScope, string) (plan.CommitReceipt, error)
}

type Service struct {
	Planner          *Planner
	Records          Repository
	Plans            PlanService
	Commits          CommitLookup
	VerificationRuns VerificationRuns
}

func (s *Service) authorize(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, action string) error {
	if s == nil || s.Planner == nil || s.Planner.Access == nil || s.Records == nil ||
		s.Plans == nil || s.Commits == nil {
		return dependency("service_unavailable")
	}
	if actor.Validate() != nil || actor.Kind != "user" || owner.Validate() != nil {
		return reject("owner_denied")
	}
	resolved, err := s.Planner.Access.ResolveOwnerAndAuthorizePlan(ctx, actor, owner, action)
	if err != nil || resolved != owner {
		return reject("owner_denied")
	}
	return nil
}

func reason(err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Code
	}
	return "planning_unavailable"
}

func nextRecord(r Record, state State) Record {
	r.Version++
	r.State = state
	return r
}

func correlation(r Record) (string, string, error) {
	d, err := digest(struct {
		Owner           plan.OwnerScope
		ID, InputDigest string
		Actor           plan.ActorRef
		Principal       string
	}{r.Input.Owner, r.Input.ID, r.InputDigest, r.Actor, r.PrincipalSelector})
	if err != nil {
		return "", "", err
	}
	suffix := strings.TrimPrefix(d, "sha256:")
	return "gdr-" + suffix, "gpc-" + suffix, nil
}

// PlanGoal accepts a declarative request and stops at an ordinary committed
// Plan. The principal selector is an explicit operator selection outside the
// Goal schema; the existing Plan facts resolver authenticates it independently.
func (s *Service) PlanGoal(ctx context.Context, actor plan.ActorRef, input GoalInput, principal string) (Record, error) {
	if err := s.authorize(ctx, actor, input.Owner, plan.ActionDraftCreate); err != nil {
		return Record{}, err
	}
	if !validID(input.ID) || !validID(principal) {
		return Record{}, reject("request_invalid")
	}
	in, err := clone(input)
	if err != nil {
		return Record{}, reject("goal_schema")
	}
	d, err := digest(in)
	if err != nil {
		return Record{}, reject("goal_schema")
	}
	r := Record{Input: in, InputDigest: d, State: Validating, Version: 1, Actor: actor, PrincipalSelector: principal}
	if err := s.Records.Create(ctx, r); err != nil {
		if !errors.Is(err, ErrConflict) {
			return Record{}, err
		}
		r, err = s.Records.Get(ctx, in.Owner, in.ID)
		if err != nil {
			return Record{}, err
		}
		if r.InputDigest != d || r.Actor != actor || r.PrincipalSelector != principal {
			return Record{}, ErrConflict
		}
	}
	if r.State == Validating {
		next := nextRecord(r, Planning)
		if err := s.Records.Swap(ctx, r.Version, next); err != nil {
			return Record{}, err
		}
		r = next
	}
	if r.State == Planning {
		proposal, err := s.Planner.Propose(ctx, actor, r.Input, principal, nil)
		if err == nil {
			err = validateGraph(r.Input, proposal)
		}
		if err != nil {
			state := Rejected
			if errors.Is(err, ErrUnsupported) {
				state = Unsupported
			}
			next := nextRecord(r, state)
			next.ReasonCode = reason(err)
			if saveErr := s.Records.Swap(ctx, r.Version, next); saveErr != nil {
				return Record{}, saveErr
			}
			return next, err
		}
		draftID, _, err := correlation(r)
		if err != nil {
			return Record{}, dependency("correlation_unavailable")
		}
		next := nextRecord(r, Proposed)
		next.Proposal, next.DraftID = &proposal, draftID
		next.ReasonCode = proposal.ReasonCode
		if err := s.Records.Swap(ctx, r.Version, next); err != nil {
			return Record{}, err
		}
		r = next
	}
	if r.State == Proposed {
		return s.commit(ctx, r)
	}
	if r.State == Rejected || r.State == Unsupported {
		return r, &Failure{map[bool]error{true: ErrUnsupported, false: ErrRejected}[r.State == Unsupported], r.ReasonCode}
	}
	return r, nil
}

func payloadSecurity(owner plan.OwnerScope, payload plan.Payload) (string, error) {
	return securityDigest(plan.TrustedPlanFacts{Owner: owner, Target: payload.Target, Identities: payload.Identities,
		Revisions: payload.Revisions, Policy: payload.Policy, Approvals: payload.Approvals})
}

func matchesPayload(r Record, owner plan.OwnerScope, payload plan.Payload) bool {
	if r.Proposal == nil || owner != r.Input.Owner || payload.Provenance.Initiator != r.Actor ||
		payload.Target.SnapshotRef != r.Input.SnapshotRef ||
		payload.Target.SnapshotDigest != r.Proposal.Candidate.SnapshotDigest ||
		payload.CatalogVersion != r.Proposal.Candidate.CatalogVersion {
		return false
	}
	a, e1 := digest(payload.Operation)
	b, e2 := digest(r.Proposal.Candidate.Operation)
	security, e3 := payloadSecurity(owner, payload)
	return e1 == nil && e2 == nil && e3 == nil && a == b && security == r.Proposal.SecurityDigest
}

func (s *Service) revalidate(ctx context.Context, r Record) error {
	if r.Proposal == nil || validateGraph(r.Input, *r.Proposal) != nil {
		return reject("proposal_missing")
	}
	fresh, err := s.Planner.Propose(ctx, r.Actor, r.Input, r.PrincipalSelector, &r.Proposal.Candidate)
	if err != nil {
		return err
	}
	old := r.Proposal
	if fresh.SecurityDigest != old.SecurityDigest || fresh.ProfileDigest != old.ProfileDigest ||
		fresh.CostUnits != old.CostUnits || fresh.Observation.SourceRef != old.Observation.SourceRef ||
		fresh.Observation.SourceVersion != old.Observation.SourceVersion {
		return reject("proposal_stale")
	}
	return nil
}

func (s *Service) commit(ctx context.Context, r Record) (Record, error) {
	if err := s.authorize(ctx, r.Actor, r.Input.Owner, plan.ActionCommit); err != nil {
		return r, err
	}
	draftID, key, err := correlation(r)
	if err != nil || draftID != r.DraftID || r.Proposal == nil {
		return r, reject("correlation_invalid")
	}
	// A prior commit may have succeeded before the Goal record was updated.
	// Only the original key can reconcile it, and CommitDraft confirms audit.
	receipt, lookupErr := s.Commits.GetCommitByIdempotency(ctx, r.Input.Owner, key)
	if lookupErr != nil && !errors.Is(lookupErr, plan.ErrNotFound) {
		return r, dependency("commit_outcome_unknown")
	}
	if lookupErr == nil {
		if !matchesPayload(r, receipt.Plan.Owner, receipt.Plan.Payload) {
			return r, reject("commit_binding_mismatch")
		}
	} else {
		if err := s.revalidate(ctx, r); err != nil {
			return r, err
		}
	}
	draft, err := s.Plans.GetDraft(ctx, r.Actor, r.Input.Owner, draftID)
	if errors.Is(err, plan.ErrNotFound) && lookupErr != nil {
		payload := plan.Payload{Operation: r.Proposal.Candidate.Operation,
			Target:     plan.TargetBinding{SnapshotRef: r.Input.SnapshotRef},
			Identities: []plan.IdentityBinding{{PrincipalRef: r.PrincipalSelector}}}
		draft, err = s.Plans.CreateDraft(ctx, r.Actor, r.Input.Owner, draftID, payload)
		if errors.Is(err, plan.ErrConflict) {
			draft, err = s.Plans.GetDraft(ctx, r.Actor, r.Input.Owner, draftID)
		}
	}
	if err != nil {
		return r, err
	}
	if !matchesPayload(r, draft.Owner, draft.Payload) {
		return r, reject("draft_binding_mismatch")
	}
	if lookupErr != nil {
		if err := s.revalidate(ctx, r); err != nil {
			return r, err
		}
	}
	p, err := s.Plans.CommitDraft(ctx, r.Actor, r.Input.Owner, draftID, draft.Revision, key)
	if err != nil {
		return r, err
	}
	if p.Validate() != nil || !matchesPayload(r, p.Owner, p.Payload) {
		return r, reject("commit_binding_mismatch")
	}
	next := nextRecord(r, Ready)
	if p.Payload.Approvals.Quorum > 0 {
		next.State = AwaitingApproval
	}
	next.PlanID, next.PlanDigest = p.ID, p.Digest
	if err := s.Records.Swap(ctx, r.Version, next); err != nil {
		return r, err
	}
	return next, nil
}

// RefreshApproval reads the normal Plan approval stream. It cannot append
// approvals or start execution. Ready is a snapshot, never a dispatch grant.
func (s *Service) RefreshApproval(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, id string) (Record, error) {
	if err := s.authorize(ctx, actor, owner, plan.ActionApprovalRead); err != nil {
		return Record{}, err
	}
	r, err := s.Records.Get(ctx, owner, id)
	if err != nil {
		return Record{}, err
	}
	if r.Actor != actor || r.State != AwaitingApproval {
		return r, ErrConflict
	}
	summary, err := s.Plans.ApprovalState(ctx, actor, owner, r.PlanID)
	if err != nil {
		return r, err
	}
	if summary.State != plan.ApprovalApproved && summary.State != plan.ApprovalNotRequired {
		return r, nil
	}
	next := nextRecord(r, Ready)
	if err := s.Records.Swap(ctx, r.Version, next); err != nil {
		return r, err
	}
	return next, nil
}
