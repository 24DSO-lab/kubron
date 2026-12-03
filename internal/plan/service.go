// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

const (
	ActionDraftCreate    = "plan-draft-create"
	ActionDraftUpdate    = "plan-draft-update"
	ActionCommit         = "plan-commit"
	ActionApprovalAppend = "plan-approval-append"
	ActionApprovalRead   = "plan-approval-read"
)

type ServiceDeps struct {
	Drafts  DraftRepository
	Commits CommitRepository
	Catalog CatalogReader
	Facts   TrustedPlanFactsResolver
	Access  Authorizer
	Audit   CriticalAudit
	Clock   ServiceClock
}
type Service struct {
	drafts  DraftRepository
	commits CommitRepository
	catalog CatalogReader
	facts   TrustedPlanFactsResolver
	access  Authorizer
	audit   CriticalAudit
	clock   ServiceClock
}

func NewService(d ServiceDeps) (*Service, error) {
	if d.Drafts == nil || d.Commits == nil || d.Catalog == nil || d.Facts == nil || d.Access == nil || d.Audit == nil {
		return nil, invalid("service_dependencies")
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &Service{drafts: d.Drafts, commits: d.Commits, catalog: d.Catalog, facts: d.Facts, access: d.Access, audit: d.Audit, clock: d.Clock}, nil
}

// CreateDraft validates and normalizes through the trusted catalog before storing a mutable preview.
func (s *Service) CreateDraft(ctx context.Context, actor ActorRef, owner OwnerScope, id string, payload Payload) (Draft, error) {
	var err error
	owner, err = s.begin(ctx, actor, owner, ActionDraftCreate)
	if err != nil {
		return Draft{}, err
	}
	if !validID(id) {
		return Draft{}, invalid("draft_id")
	}
	op, catalogVersion, err := s.catalog.NormalizeOperation(ctx, payload.Operation.Operation, payload.Operation.Actions)
	if err != nil {
		return Draft{}, normalize(err)
	}
	payload.Operation = op
	payload.CatalogVersion = catalogVersion
	payload.CanonicalizationVersion = CanonicalizationVersion
	facts, err := s.facts.ResolvePlanFacts(ctx, owner, actor, op)
	if err != nil {
		return Draft{}, normalize(err)
	}
	if !facts.Owner.Equal(owner) || facts.Provenance.Initiator != actor {
		return Draft{}, ErrForbidden
	}
	facts.apply(&payload)
	if err := payload.Validate(); err != nil {
		return Draft{}, err
	}
	d := Draft{ID: id, Owner: owner, Revision: 1, Payload: payload.canonical(), UpdatedAt: s.clock().UTC().Round(0)}
	if err := s.drafts.CreateDraft(ctx, d); err != nil {
		return Draft{}, normalize(err)
	}
	return d, nil
}

// UpdateDraft is CAS-protected. Draft remains non-authorizing and cannot be approved or executed.
func (s *Service) UpdateDraft(ctx context.Context, actor ActorRef, owner OwnerScope, id string, expected uint64, payload Payload) (Draft, error) {
	var err error
	owner, err = s.begin(ctx, actor, owner, ActionDraftUpdate)
	if err != nil {
		return Draft{}, err
	}
	cur, err := s.drafts.GetDraft(ctx, owner, id)
	if err != nil {
		return Draft{}, normalize(err)
	}
	if !cur.Owner.Equal(owner) {
		return Draft{}, ErrForbidden
	}
	if cur.Revision != expected {
		return Draft{}, ErrConflict
	}
	op, catalogVersion, err := s.catalog.NormalizeOperation(ctx, payload.Operation.Operation, payload.Operation.Actions)
	if err != nil {
		return Draft{}, normalize(err)
	}
	payload.Operation = op
	payload.CatalogVersion = catalogVersion
	payload.CanonicalizationVersion = CanonicalizationVersion
	facts, err := s.facts.ResolvePlanFacts(ctx, owner, actor, op)
	if err != nil {
		return Draft{}, normalize(err)
	}
	if !facts.Owner.Equal(owner) || facts.Provenance.Initiator != actor {
		return Draft{}, ErrForbidden
	}
	payload.Provenance = cur.Payload.Provenance
	facts.apply(&payload)
	if err := payload.Validate(); err != nil {
		return Draft{}, err
	}
	next := Draft{ID: cur.ID, Owner: cur.Owner, Revision: expected + 1, Payload: payload.canonical(), UpdatedAt: s.clock().UTC().Round(0)}
	return s.drafts.UpdateDraft(ctx, owner, id, expected, next)
}

// CommitDraft writes durable audit intent before the atomic repository CommitPlan operation.
// A lost/unknown outcome never returns a success-shaped Plan; replay reconciles the original audit event.
func (s *Service) CommitDraft(ctx context.Context, actor ActorRef, owner OwnerScope, draftID string, expectedRevision uint64, idempotencyKey string) (Plan, error) {
	var err error
	owner, err = s.begin(ctx, actor, owner, ActionCommit)
	if err != nil {
		return Plan{}, err
	}
	if !validID(idempotencyKey) {
		return Plan{}, invalid("idempotency_key")
	}
	d, err := s.drafts.GetDraft(ctx, owner, draftID)
	if err != nil {
		return Plan{}, normalize(err)
	}
	if !d.Owner.Equal(owner) {
		return Plan{}, ErrForbidden
	}
	if d.Revision != expectedRevision {
		return Plan{}, ErrConflict
	}
	if d.Payload.Provenance.Initiator != actor {
		return Plan{}, ErrForbidden
	}
	if err := d.Validate(); err != nil {
		return Plan{}, err
	}
	digest, err := PayloadDigest(d.Payload)
	if err != nil {
		return Plan{}, err
	}
	requestDigest := Digest([]byte(draftID + "\x00" + fmt.Sprint(expectedRevision) + "\x00" + digest))
	// Resolve an earlier attempt before writing a new audit intent. This is the only safe
	// replay path after a caller lost the response to a durable commit.
	prior, lookupErr := s.commits.GetCommitByIdempotency(ctx, owner, idempotencyKey)
	if lookupErr == nil {
		if prior.RequestDigest != requestDigest {
			return Plan{}, ErrConflict
		}
		if err := s.confirmAudit(ctx, prior.AuditEventID, prior.Plan); err != nil {
			return Plan{}, err
		}
		return prior.Plan, nil
	}
	if !errors.Is(lookupErr, ErrNotFound) {
		return Plan{}, audit.ErrOutcomeUnknown
	}
	// Derive stable IDs from the owner-scoped idempotency key. Concurrent retries and
	// retries after restart therefore address the same audit intent and the same Plan.
	eventID := stableCommitID("aud", owner, idempotencyKey)
	planID := stableCommitID("pln", owner, idempotencyKey)
	now := s.clock().UTC().Round(0)
	p := Plan{ID: planID, Owner: owner, Digest: digest, Payload: d.Payload.canonical(), CommittedAt: now, AuditEventID: eventID}
	intent := audit.CriticalIntent{
		EventID: eventID, MutationID: planID, RequestDigest: requestDigest, ActorKind: actor.Kind, ActorID: actor.ID,
		OrgID: owner.OrganizationID, TeamID: owner.TeamID, Action: ActionCommit, ResourceType: "plan", ResourceID: planID, ExpectedRevision: d.Revision, OccurredAt: now,
	}
	intentReader, ok := s.audit.(audit.CriticalIntentReader)
	if !ok {
		return Plan{}, audit.ErrOutcomeUnknown
	}
	priorIntent, intentErr := intentReader.GetIntent(ctx, owner.OrganizationID, eventID)
	if intentErr == nil {
		if !sameCommitIntent(priorIntent, intent) {
			return Plan{}, ErrConflict
		}
		outcome, outcomeErr := s.audit.GetOutcome(ctx, owner.OrganizationID, eventID)
		if outcomeErr == nil {
			if outcome.Result == audit.CriticalFailed {
				return Plan{}, commitFailureFromAudit(outcome.ReasonCode)
			}
			// A succeeded/unknown outcome without the repository idempotency receipt is
			// an inconsistent state. Never execute the mutation again.
			return Plan{}, audit.ErrOutcomeUnknown
		}
		// The original attempt has no confirmed terminal audit outcome. Do not
		// execute CommitPlan again; reconciliation must resolve this exact intent first.
		return Plan{}, audit.ErrOutcomeUnknown
	} else if errors.Is(intentErr, audit.ErrCriticalNotFound) {
		if err := s.audit.AppendIntent(ctx, intent); err != nil {
			// Another identical request may have durably appended the deterministic
			// EventID between GetIntent and AppendIntent. Accept only the same intent.
			stored, lookupErr := intentReader.GetIntent(context.WithoutCancel(ctx), owner.OrganizationID, eventID)
			if lookupErr != nil || !sameCommitIntent(stored, intent) {
				return Plan{}, ErrUnavailable
			}
		}
	} else {
		return Plan{}, audit.ErrOutcomeUnknown
	}
	req := CommitRequest{Owner: owner, IdempotencyKey: idempotencyKey, RequestDigest: requestDigest,
		ExpectedRevisions: d.Payload.Revisions.canonical(), Plan: p, AuditEventID: eventID}
	receipt, err := s.commits.CommitPlan(ctx, req)
	if err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
			if auditErr := s.appendAuditOutcome(ctx, owner.OrganizationID, eventID, audit.CriticalFailed, 0, commitFailureReason(err)); auditErr != nil {
				return Plan{}, audit.ErrOutcomeUnknown
			}
			return Plan{}, normalize(err)
		}
		// Commit may have crossed its linearization point. Reconcile by tenant + key;
		// never retry CommitPlan blindly and never return a success-shaped Plan.
		committed, reconcileErr := s.commits.GetCommitByIdempotency(context.WithoutCancel(ctx), owner, idempotencyKey)
		if reconcileErr != nil {
			return Plan{}, audit.ErrOutcomeUnknown
		}
		if committed.RequestDigest != requestDigest {
			return Plan{}, ErrConflict
		}
		if confirmErr := s.confirmAudit(ctx, committed.AuditEventID, committed.Plan); confirmErr != nil {
			return Plan{}, confirmErr
		}
		return committed.Plan, nil
	}
	if receipt.AuditEventID == "" || receipt.Plan.ID == "" || receipt.RequestDigest != requestDigest {
		return Plan{}, audit.ErrOutcomeUnknown
	}
	if err := s.confirmAudit(ctx, receipt.AuditEventID, receipt.Plan); err != nil {
		return Plan{}, err
	}
	return receipt.Plan, nil
}

// AppendApproval appends an idempotent decision after authorization. The owner-scoped key
// makes an uncertain append recoverable without creating a second event.
func (s *Service) AppendApproval(ctx context.Context, actor ActorRef, requestedOwner OwnerScope, idempotencyKey string, event ApprovalEvent) (ApprovalEvent, error) {
	owner, err := s.begin(ctx, actor, requestedOwner, ActionApprovalAppend)
	if err != nil {
		return ApprovalEvent{}, err
	}
	if !validID(idempotencyKey) {
		return ApprovalEvent{}, invalid("approval_idempotency_key")
	}
	event.Owner, event.Approver = owner, actor
	event.ID, event.AuditEventID = "", ""
	event.OccurredAt = time.Time{}
	requestDigest, err := approvalRequestDigest(event)
	if err != nil {
		return ApprovalEvent{}, ErrInvalid
	}

	prior, lookupErr := s.commits.GetApprovalByIdempotency(ctx, owner, idempotencyKey)
	if lookupErr == nil {
		if prior.RequestDigest != requestDigest {
			return ApprovalEvent{}, ErrConflict
		}
		if err := s.confirmApprovalAudit(ctx, prior.Event); err != nil {
			return ApprovalEvent{}, err
		}
		return prior.Event, nil
	}
	if !errors.Is(lookupErr, ErrNotFound) {
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}

	p, err := s.commits.GetPlan(ctx, owner, event.PlanID)
	if err != nil {
		return ApprovalEvent{}, normalize(err)
	}
	if !p.Owner.Equal(owner) {
		return ApprovalEvent{}, ErrForbidden
	}
	event.ID, err = newID("apv")
	if err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}
	event.AuditEventID, err = newID("aud")
	if err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}
	event.OccurredAt = s.clock().UTC().Round(0)
	if err := ValidateApprovalForPlan(p, event); err != nil {
		return ApprovalEvent{}, err
	}
	if err := event.Validate(); err != nil {
		return ApprovalEvent{}, err
	}
	if event.Decision == DecisionRevoke {
		existing, listErr := s.commits.ListApprovals(ctx, owner, event.PlanID)
		if listErr != nil {
			return ApprovalEvent{}, normalize(listErr)
		}
		if err := validateApprovalRevocation(p, existing, event); err != nil {
			return ApprovalEvent{}, err
		}
	}

	intent := audit.CriticalIntent{
		EventID: event.AuditEventID, MutationID: event.ID, RequestDigest: requestDigest,
		ActorKind: actor.Kind, ActorID: actor.ID, OrgID: owner.OrganizationID, TeamID: owner.TeamID,
		Action: ActionApprovalAppend, ResourceType: "plan-approval", ResourceID: event.ID, OccurredAt: event.OccurredAt,
	}
	if err := s.audit.AppendIntent(ctx, intent); err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}

	receipt, appendErr := s.commits.AppendApproval(ctx, owner, idempotencyKey, requestDigest, event)
	if appendErr != nil {
		reconciled, reconcileErr := s.commits.GetApprovalByIdempotency(context.WithoutCancel(ctx), owner, idempotencyKey)
		if reconcileErr == nil {
			if reconciled.RequestDigest != requestDigest {
				return ApprovalEvent{}, ErrConflict
			}
			if reconciled.Event.AuditEventID != event.AuditEventID {
				if err := s.appendAuditOutcome(ctx, owner.OrganizationID, event.AuditEventID, audit.CriticalFailed, 0, "approval_idempotent_replay"); err != nil {
					return ApprovalEvent{}, audit.ErrOutcomeUnknown
				}
			}
			if err := s.confirmApprovalAudit(ctx, reconciled.Event); err != nil {
				return ApprovalEvent{}, err
			}
			return reconciled.Event, nil
		}
		if !errors.Is(reconcileErr, ErrNotFound) {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		if err := s.appendAuditOutcome(ctx, owner.OrganizationID, event.AuditEventID, audit.CriticalFailed, 0, "approval_append_failed"); err != nil {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		return ApprovalEvent{}, normalize(appendErr)
	}
	if receipt.RequestDigest != requestDigest || receipt.Event.ID == "" || receipt.Event.AuditEventID == "" {
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	if receipt.Event.AuditEventID != event.AuditEventID {
		// Another concurrent request won the same owner-scoped idempotency key.
		// Close this attempt's unused intent, then reconcile the winner's original audit event.
		if err := s.appendAuditOutcome(ctx, owner.OrganizationID, event.AuditEventID, audit.CriticalFailed, 0, "approval_idempotent_replay"); err != nil {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
	}
	if err := s.confirmApprovalAudit(ctx, receipt.Event); err != nil {
		return ApprovalEvent{}, err
	}
	return receipt.Event, nil
}

func (s *Service) ApprovalState(ctx context.Context, actor ActorRef, requestedOwner OwnerScope, planID string) (ApprovalSummary, error) {
	owner, err := s.begin(ctx, actor, requestedOwner, ActionApprovalRead)
	if err != nil {
		return ApprovalSummary{}, err
	}
	// Authorization and tenant resolution precede every repository read.
	p, err := s.commits.GetPlan(ctx, owner, planID)
	if err != nil {
		return ApprovalSummary{}, normalize(err)
	}
	if !p.Owner.Equal(owner) {
		return ApprovalSummary{}, ErrForbidden
	}
	events, err := s.commits.ListApprovals(ctx, owner, planID)
	if err != nil {
		return ApprovalSummary{}, normalize(err)
	}
	return EffectiveApproval(p, events, s.clock())
}

func approvalRequestDigest(event ApprovalEvent) (string, error) {
	body, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	return Digest(body), nil
}

func (s *Service) begin(ctx context.Context, actor ActorRef, requestedOwner OwnerScope, action string) (OwnerScope, error) {
	if ctx.Err() != nil {
		return OwnerScope{}, ErrUnavailable
	}
	if actor.Validate() != nil || requestedOwner.Validate() != nil {
		return OwnerScope{}, ErrForbidden
	}
	owner, err := s.access.ResolveOwnerAndAuthorizePlan(ctx, actor, requestedOwner, action)
	if err == nil {
		if owner.Validate() != nil {
			return OwnerScope{}, ErrForbidden
		}
		return owner, nil
	}
	if errors.Is(err, ErrUnavailable) {
		return OwnerScope{}, ErrUnavailable
	}
	return OwnerScope{}, ErrForbidden
}
func (s *Service) appendAuditOutcome(ctx context.Context, orgID, eventID string, result audit.CriticalResult, revision uint64, reason string) error {
	out := audit.CriticalOutcome{EventID: eventID, Result: result, ResourceRevision: revision, ReasonCode: reason, CompletedAt: s.clock().UTC().Round(0)}
	err := s.audit.AppendOutcome(context.WithoutCancel(ctx), out)
	if err == nil {
		return nil
	}
	// Concurrent identical retries may race to close the same intent. The first
	// durable outcome wins; an equivalent recorded result is already success.
	got, getErr := s.audit.GetOutcome(context.WithoutCancel(ctx), orgID, eventID)
	if getErr == nil && got.Result == out.Result && got.ResourceRevision == out.ResourceRevision && got.ReasonCode == out.ReasonCode {
		return nil
	}
	return fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, err)
}

func sameCommitIntent(got, want audit.CriticalIntent) bool {
	return got.EventID == want.EventID && got.MutationID == want.MutationID &&
		got.RequestDigest == want.RequestDigest && got.ActorKind == want.ActorKind &&
		got.ActorID == want.ActorID && got.PrincipalKind == want.PrincipalKind &&
		got.PrincipalID == want.PrincipalID && got.OrgID == want.OrgID &&
		got.TeamID == want.TeamID && got.ClusterID == want.ClusterID &&
		got.Action == want.Action && got.ResourceType == want.ResourceType &&
		got.ResourceID == want.ResourceID && got.ExpectedRevision == want.ExpectedRevision
}

func commitFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrConflict):
		return "commit_conflict"
	case errors.Is(err, ErrInvalid):
		return "commit_invalid"
	case errors.Is(err, ErrForbidden):
		return "commit_forbidden"
	case errors.Is(err, ErrNotFound):
		return "commit_not_found"
	default:
		return "commit_rejected"
	}
}

func commitFailureFromAudit(reason string) error {
	switch reason {
	case "commit_conflict":
		return ErrConflict
	case "commit_invalid":
		return ErrInvalid
	case "commit_forbidden":
		return ErrForbidden
	case "commit_not_found":
		return ErrNotFound
	default:
		return ErrUnavailable
	}
}

func stableCommitID(prefix string, owner OwnerScope, key string) string {
	sum := sha256.Sum256([]byte(string(owner.Kind) + "\x00" + owner.OrganizationID + "\x00" + owner.TeamID + "\x00" + key))
	return prefix + "-" + hex.EncodeToString(sum[:16])
}
func (s *Service) confirmApprovalAudit(ctx context.Context, event ApprovalEvent) error {
	if event.AuditEventID == "" || event.ID == "" {
		return audit.ErrOutcomeUnknown
	}
	got, err := s.audit.GetOutcome(context.WithoutCancel(ctx), event.Owner.OrganizationID, event.AuditEventID)
	if err == nil {
		if got.Result != audit.CriticalSucceeded {
			return audit.ErrOutcomeUnknown
		}
		return nil
	}
	if !errors.Is(err, audit.ErrCriticalNotFound) {
		return audit.ErrOutcomeUnknown
	}
	return s.appendAuditOutcome(ctx, event.Owner.OrganizationID, event.AuditEventID, audit.CriticalSucceeded, 0, "")
}

func (s *Service) confirmAudit(ctx context.Context, eventID string, p Plan) error {
	if eventID == "" || p.AuditEventID != eventID {
		return audit.ErrOutcomeUnknown
	}
	got, err := s.audit.GetOutcome(context.WithoutCancel(ctx), p.Owner.OrganizationID, eventID)
	if err == nil {
		if got.Result != audit.CriticalSucceeded {
			return audit.ErrOutcomeUnknown
		}
		return nil
	}
	if !errors.Is(err, audit.ErrCriticalNotFound) {
		return audit.ErrOutcomeUnknown
	}
	return s.appendAuditOutcome(ctx, p.Owner.OrganizationID, eventID, audit.CriticalSucceeded, 1, "")
}
func newID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "-" + hex.EncodeToString(b[:]), nil
}
func normalize(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, audit.ErrOutcomeUnknown):
		return audit.ErrOutcomeUnknown
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict), errors.Is(err, ErrForbidden), errors.Is(err, ErrUnavailable), errors.Is(err, ErrApproval):
		return err
	default:
		return ErrUnavailable
	}
}
