// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"crypto/rand"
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
)

type ServiceDeps struct {
	Drafts  DraftRepository
	Commits CommitRepository
	Catalog CatalogReader
	Access  Authorizer
	Audit   CriticalAudit
	Clock   ServiceClock
}
type Service struct {
	drafts  DraftRepository
	commits CommitRepository
	catalog CatalogReader
	access  Authorizer
	audit   CriticalAudit
	clock   ServiceClock
}

func NewService(d ServiceDeps) (*Service, error) {
	if d.Drafts == nil || d.Commits == nil || d.Catalog == nil || d.Access == nil || d.Audit == nil {
		return nil, invalid("service_dependencies")
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &Service{drafts: d.Drafts, commits: d.Commits, catalog: d.Catalog, access: d.Access, audit: d.Audit, clock: d.Clock}, nil
}

// CreateDraft validates and normalizes through the trusted catalog before storing a mutable preview.
func (s *Service) CreateDraft(ctx context.Context, actor ActorRef, owner OwnerScope, id string, payload Payload) (Draft, error) {
	if err := s.begin(ctx, actor, owner, ActionDraftCreate); err != nil {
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
	payload.Provenance.Initiator = actor
	payload.Provenance.CreatedAt = s.clock().UTC().Round(0)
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
	if err := s.begin(ctx, actor, owner, ActionDraftUpdate); err != nil {
		return Draft{}, err
	}
	cur, err := s.drafts.GetDraft(ctx, owner, id)
	if err != nil {
		return Draft{}, normalize(err)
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
	payload.Provenance = cur.Payload.Provenance
	if err := payload.Validate(); err != nil {
		return Draft{}, err
	}
	next := Draft{ID: cur.ID, Owner: cur.Owner, Revision: expected + 1, Payload: payload.canonical(), UpdatedAt: s.clock().UTC().Round(0)}
	return s.drafts.UpdateDraft(ctx, owner, id, expected, next)
}

// CommitDraft writes durable audit intent before the atomic repository CommitPlan operation.
// A lost/unknown outcome never returns a success-shaped Plan; replay reconciles the original audit event.
func (s *Service) CommitDraft(ctx context.Context, actor ActorRef, owner OwnerScope, draftID string, expectedRevision uint64, idempotencyKey string) (Plan, error) {
	if err := s.begin(ctx, actor, owner, ActionCommit); err != nil {
		return Plan{}, err
	}
	if !validID(idempotencyKey) {
		return Plan{}, invalid("idempotency_key")
	}
	d, err := s.drafts.GetDraft(ctx, owner, draftID)
	if err != nil {
		return Plan{}, normalize(err)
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
	requestDigest := Digest([]byte(draftID + "\\x00" + fmt.Sprint(expectedRevision) + "\\x00" + digest))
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
	eventID, err := newID("aud")
	if err != nil {
		return Plan{}, ErrUnavailable
	}
	planID, err := newID("pln")
	if err != nil {
		return Plan{}, ErrUnavailable
	}
	now := s.clock().UTC().Round(0)
	p := Plan{ID: planID, Owner: owner, Digest: digest, Payload: d.Payload.canonical(), CommittedAt: now, AuditEventID: eventID}
	intent := audit.CriticalIntent{
		EventID: eventID, MutationID: planID, RequestDigest: requestDigest, ActorKind: actor.Kind, ActorID: actor.ID,
		OrgID: owner.OrganizationID, TeamID: owner.TeamID, Action: ActionCommit, ResourceType: "plan", ResourceID: planID, ExpectedRevision: d.Revision, OccurredAt: now,
	}
	if err := s.audit.AppendIntent(ctx, intent); err != nil {
		return Plan{}, ErrUnavailable
	}
	req := CommitRequest{Owner: owner, IdempotencyKey: idempotencyKey, RequestDigest: requestDigest,
		ExpectedRevisions: d.Payload.Revisions.canonical(), Plan: p, AuditEventID: eventID}
	receipt, err := s.commits.CommitPlan(ctx, req)
	if err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
			if auditErr := s.appendAuditOutcome(ctx, eventID, audit.CriticalFailed, 0, "commit_rejected"); auditErr != nil {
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

// AppendApproval appends a decision after authorization; the repository must never update or delete prior events.
func (s *Service) AppendApproval(ctx context.Context, actor ActorRef, owner OwnerScope, event ApprovalEvent) (ApprovalEvent, error) {
	if err := s.begin(ctx, actor, owner, ActionApprovalAppend); err != nil {
		return ApprovalEvent{}, err
	}
	p, err := s.commits.GetPlan(ctx, owner, event.PlanID)
	if err != nil {
		return ApprovalEvent{}, normalize(err)
	}
	event.ID, err = newID("apv")
	if err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}
	event.AuditEventID, err = newID("aud")
	if err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}
	event.Owner = owner
	event.Approver = actor
	event.OccurredAt = s.clock().UTC().Round(0)
	if err := ValidateApprovalForPlan(p, event); err != nil {
		return ApprovalEvent{}, err
	}
	if err := event.Validate(); err != nil {
		return ApprovalEvent{}, err
	}
	body, err := json.Marshal(event)
	if err != nil {
		return ApprovalEvent{}, ErrInvalid
	}
	digest := Digest(body)
	intent := audit.CriticalIntent{EventID: event.AuditEventID, MutationID: event.ID, RequestDigest: digest, ActorKind: actor.Kind, ActorID: actor.ID,
		OrgID: owner.OrganizationID, TeamID: owner.TeamID, Action: ActionApprovalAppend, ResourceType: "plan-approval", ResourceID: event.ID,
		OccurredAt: event.OccurredAt}
	if err := s.audit.AppendIntent(ctx, intent); err != nil {
		return ApprovalEvent{}, ErrUnavailable
	}
	if err := s.commits.AppendApproval(ctx, owner, event); err != nil {
		if auditErr := s.appendAuditOutcome(ctx, event.AuditEventID, audit.CriticalFailed, 0, "approval_append_failed"); auditErr != nil {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		return ApprovalEvent{}, normalize(err)
	}
	if err := s.appendAuditOutcome(ctx, event.AuditEventID, audit.CriticalSucceeded, 0, ""); err != nil {
		return ApprovalEvent{}, err
	}
	return event, nil
}
func (s *Service) ApprovalState(ctx context.Context, owner OwnerScope, planID string) (ApprovalSummary, error) {
	p, err := s.commits.GetPlan(ctx, owner, planID)
	if err != nil {
		return ApprovalSummary{}, normalize(err)
	}
	events, err := s.commits.ListApprovals(ctx, owner, planID)
	if err != nil {
		return ApprovalSummary{}, normalize(err)
	}
	out, err := EffectiveApproval(p, events, s.clock())
	return out, err
}

func (s *Service) begin(ctx context.Context, actor ActorRef, owner OwnerScope, action string) error {
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	if actor.Validate() != nil || owner.Validate() != nil {
		return ErrForbidden
	}
	err := s.access.AuthorizePlan(ctx, actor, owner, action)
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUnavailable) {
		return ErrUnavailable
	}
	return ErrForbidden
}
func (s *Service) appendAuditOutcome(ctx context.Context, eventID string, result audit.CriticalResult, revision uint64, reason string) error {
	err := s.audit.AppendOutcome(context.WithoutCancel(ctx), audit.CriticalOutcome{EventID: eventID, Result: result, ResourceRevision: revision, ReasonCode: reason, CompletedAt: s.clock().UTC().Round(0)})
	if err != nil {
		return fmt.Errorf("%w: %w", audit.ErrOutcomeUnknown, err)
	}
	return nil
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
	return s.appendAuditOutcome(ctx, eventID, audit.CriticalSucceeded, 1, "")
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
