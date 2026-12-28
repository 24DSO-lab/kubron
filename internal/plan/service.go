// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

const (
	ActionDraftCreate    = "plan-draft-create"
	ActionDraftUpdate    = "plan-draft-update"
	ActionDraftRead      = "plan-draft-read"
	ActionCommit         = "plan-commit"
	ActionApprovalAppend = "plan-approval-append"
	ActionApprovalRead   = "plan-approval-read"
	ActionPlanRead       = "plan-read"
)

const desktopScaleActionID = "kubernetes.deployment.scale"

// untrustedPrincipalSelector extracts only the requested principal ID for the Scale Action.
// Every other identity field supplied by the UI is ignored; the trusted facts resolver must
// independently resolve all technical identity facts. Diagnostics do not consume this selector.
func untrustedPrincipalSelector(operation OperationPayload, identities []IdentityBinding) (string, error) {
	scale := false
	for _, input := range operation.Actions {
		if input.Action.ID == desktopScaleActionID {
			if input.Action.Version != 1 || scale || len(operation.Actions) != 1 {
				return "", ErrInvalid
			}
			scale = true
		}
	}
	if !scale {
		return "", nil
	}
	if len(identities) != 1 {
		return "", ErrInvalid
	}
	selector := identities[0]
	if selector.Kind == IdentityBindingLocalUser || selector.LocalUserID != "" || !validTechnicalPrincipalSelector(selector.PrincipalRef) {
		return "", ErrInvalid
	}
	return selector.PrincipalRef, nil
}

func validTechnicalPrincipalSelector(selector string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(selector)
	if err != nil {
		return false
	}
	parts := strings.Split(string(raw), "\x00")
	return len(parts) == 2 && (parts[0] == "team" || parts[0] == "service") && validID(parts[1])
}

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
	principalSelector, err := untrustedPrincipalSelector(op, payload.Identities)
	if err != nil {
		return Draft{}, err
	}
	selection := TargetSelection{SnapshotRef: payload.Target.SnapshotRef, PrincipalRef: principalSelector}
	if err := selection.Validate(); err != nil {
		return Draft{}, err
	}
	payload.Operation = op
	payload.CatalogVersion = catalogVersion
	payload.CanonicalizationVersion = CanonicalizationVersion
	facts, err := s.facts.ResolvePlanFacts(ctx, owner, actor, selection, op)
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
	d := Draft{ID: id, Owner: owner, Revision: 1, Payload: payload.canonical(), UpdatedAt: s.clock().UTC().Truncate(time.Microsecond)}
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
	principalSelector, err := untrustedPrincipalSelector(op, payload.Identities)
	if err != nil {
		return Draft{}, err
	}
	selection := TargetSelection{SnapshotRef: payload.Target.SnapshotRef, PrincipalRef: principalSelector}
	if err := selection.Validate(); err != nil {
		return Draft{}, err
	}
	payload.Operation = op
	payload.CatalogVersion = catalogVersion
	payload.CanonicalizationVersion = CanonicalizationVersion
	facts, err := s.facts.ResolvePlanFacts(ctx, owner, actor, selection, op)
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
	next := Draft{ID: cur.ID, Owner: cur.Owner, Revision: expected + 1, Payload: payload.canonical(), UpdatedAt: s.clock().UTC().Truncate(time.Microsecond)}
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
	return s.commitDraft(ctx, actor, owner, draftID, expectedRevision, idempotencyKey, s.commits.CommitPlan)
}

// commitDraft is the single Draft → Commit implementation shared by the interactive service and
// the Autonomous service. The caller has already resolved and authorized owner; commit is the
// repository operation that crosses the linearization point.
func (s *Service) commitDraft(ctx context.Context, actor ActorRef, owner OwnerScope, draftID string, expectedRevision uint64, idempotencyKey string,
	commit func(context.Context, CommitRequest) (CommitReceipt, error)) (Plan, error) {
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
		return Plan{}, fmt.Errorf("%w: Plan commit idempotency lookup failed", audit.ErrOutcomeUnknown)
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
		return Plan{}, fmt.Errorf("%w: Critical Audit intent reader unavailable", audit.ErrOutcomeUnknown)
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
			return Plan{}, fmt.Errorf("%w: prior Critical Audit intent has no confirmed outcome", audit.ErrOutcomeUnknown)
		}
		// The original attempt has no confirmed terminal audit outcome. Do not
		// execute CommitPlan again; reconciliation must resolve this exact intent first.
		return Plan{}, fmt.Errorf("%w: prior Critical Audit intent has no confirmed outcome", audit.ErrOutcomeUnknown)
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
		return Plan{}, fmt.Errorf("%w: Critical Audit intent lookup failed", audit.ErrOutcomeUnknown)
	}
	req := CommitRequest{Owner: owner, IdempotencyKey: idempotencyKey, RequestDigest: requestDigest,
		ExpectedRevisions: d.Payload.Revisions.canonical(), Plan: p, AuditEventID: eventID}
	receipt, err := commit(ctx, req)
	if err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
			if auditErr := s.appendAuditOutcome(ctx, owner.OrganizationID, eventID, audit.CriticalFailed, 0, commitFailureReason(err)); auditErr != nil {
				return Plan{}, fmt.Errorf("%w: Plan commit outcome could not be reconciled", audit.ErrOutcomeUnknown)
			}
			return Plan{}, normalize(err)
		}
		// Commit may have crossed its linearization point. Reconcile by tenant + key;
		// never retry CommitPlan blindly and never return a success-shaped Plan.
		committed, reconcileErr := s.commits.GetCommitByIdempotency(context.WithoutCancel(ctx), owner, idempotencyKey)
		if errors.Is(reconcileErr, ErrNotFound) {
			// A successful read-back that proves no idempotency receipt exists means
			// the failed commit did not cross its durable linearization point.
			return Plan{}, normalize(err)
		}
		if reconcileErr != nil {
			return Plan{}, fmt.Errorf("%w: Plan commit receipt reconciliation failed", audit.ErrOutcomeUnknown)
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

// GetDraft returns a validated mutable Draft after explicit owner-scoped read authorization.
// Authorization is completed before the repository is consulted.
func (s *Service) GetDraft(ctx context.Context, actor ActorRef, requestedOwner OwnerScope, draftID string) (Draft, error) {
	owner, err := s.begin(ctx, actor, requestedOwner, ActionDraftRead)
	if err != nil {
		return Draft{}, err
	}
	d, err := s.drafts.GetDraft(ctx, owner, draftID)
	if err != nil {
		return Draft{}, normalize(err)
	}
	if !d.Owner.Equal(owner) {
		return Draft{}, ErrForbidden
	}
	if err := d.Validate(); err != nil {
		return Draft{}, normalize(err)
	}
	return d, nil
}

// GetPlan returns the complete immutable committed Plan after an explicit read authorization.
// Authorization is deliberately completed before the repository is consulted.
func (s *Service) GetPlan(ctx context.Context, actor ActorRef, requestedOwner OwnerScope, planID string) (Plan, error) {
	owner, err := s.begin(ctx, actor, requestedOwner, ActionPlanRead)
	if err != nil {
		return Plan{}, err
	}
	p, err := s.commits.GetPlan(ctx, owner, planID)
	if err != nil {
		return Plan{}, normalize(err)
	}
	if !p.Owner.Equal(owner) {
		return Plan{}, ErrForbidden
	}
	if err := p.Validate(); err != nil {
		return Plan{}, normalize(err)
	}
	return p, nil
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

	// The durable receipt is authoritative. When it exists, verify that its original
	// Critical Audit Intent is still present before completing a missing outcome.
	prior, lookupErr := s.commits.GetApprovalByIdempotency(ctx, owner, idempotencyKey)
	if lookupErr == nil {
		if prior.RequestDigest != requestDigest {
			return ApprovalEvent{}, ErrConflict
		}
		if err := s.verifyApprovalIntent(ctx, prior.Event, prior.RequestDigest); err != nil {
			return ApprovalEvent{}, err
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
	// IDs are stable for the logical owner-scoped request. Length-prefix encoding
	// prevents ambiguous tuples such as ("ab", "c") and ("a", "bc").
	event.ID = stableApprovalID("apv", owner, idempotencyKey)
	event.AuditEventID = stableApprovalID("aud", owner, idempotencyKey)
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

	intent := approvalCriticalIntent(event, requestDigest)
	reader, ok := s.audit.(audit.CriticalIntentReader)
	if !ok {
		// Without lookup the service cannot distinguish a fresh request from a
		// pre-existing intent after restart. Never proceed on an unprovable state.
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	priorIntent, intentErr := reader.GetIntent(ctx, owner.OrganizationID, event.AuditEventID)
	if intentErr == nil {
		if !sameApprovalIntent(priorIntent, intent) {
			return ApprovalEvent{}, ErrConflict
		}
		if outcome, outcomeErr := s.audit.GetOutcome(ctx, owner.OrganizationID, event.AuditEventID); outcomeErr == nil {
			if outcome.Result == audit.CriticalFailed {
				return ApprovalEvent{}, approvalFailureFromReason(outcome.ReasonCode)
			}
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		} else if !errors.Is(outcomeErr, audit.ErrCriticalNotFound) {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		// An intent without a receipt does not prove whether the append happened.
		// Preserve the original IDs for reconciliation; never append another event.
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	if !errors.Is(intentErr, audit.ErrCriticalNotFound) {
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}

	// Detect an intent written by the pre-deterministic implementation. Its random
	// ID cannot be mapped safely to this idempotency key, so matching pending evidence
	// blocks a new intent rather than risking a duplicate logical operation.
	pending, pendingErr := s.audit.ListPending(ctx, owner.OrganizationID, audit.CriticalMaxPending)
	if pendingErr != nil || len(pending) >= audit.CriticalMaxPending {
		// A full page may be truncated; do not create an intent if legacy evidence
		// cannot be exhaustively ruled out.
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	for _, candidate := range pending {
		if candidate.EventID != event.AuditEventID &&
			candidate.OrgID == owner.OrganizationID && candidate.TeamID == owner.TeamID &&
			candidate.ActorKind == actor.Kind && candidate.ActorID == actor.ID &&
			candidate.Action == ActionApprovalAppend && candidate.ResourceType == "plan-approval" &&
			candidate.RequestDigest == requestDigest {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
	}

	if err := s.audit.AppendIntent(ctx, intent); err != nil {
		stored, readErr := reader.GetIntent(context.WithoutCancel(ctx), owner.OrganizationID, event.AuditEventID)
		if readErr != nil || !sameApprovalIntent(stored, intent) {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		// AppendIntent may have failed after its durable boundary. Even if the
		// deterministic intent is visible, this invocation cannot prove it created it.
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}

	receipt, appendErr := s.commits.AppendApproval(ctx, owner, idempotencyKey, requestDigest, event)
	if appendErr != nil {
		reconciled, reconcileErr := s.commits.GetApprovalByIdempotency(context.WithoutCancel(ctx), owner, idempotencyKey)
		if reconcileErr == nil {
			if reconciled.RequestDigest != requestDigest {
				return ApprovalEvent{}, ErrConflict
			}
			if reconciled.Event.ID != event.ID || reconciled.Event.AuditEventID != event.AuditEventID {
				return ApprovalEvent{}, audit.ErrOutcomeUnknown
			}
			if err := s.verifyApprovalIntent(ctx, reconciled.Event, reconciled.RequestDigest); err != nil {
				return ApprovalEvent{}, err
			}
			if err := s.confirmApprovalAudit(ctx, reconciled.Event); err != nil {
				return ApprovalEvent{}, err
			}
			return reconciled.Event, nil
		}
		if !errors.Is(reconcileErr, ErrNotFound) {
			return ApprovalEvent{}, audit.ErrOutcomeUnknown
		}
		if errors.Is(appendErr, ErrConflict) || errors.Is(appendErr, ErrInvalid) ||
			errors.Is(appendErr, ErrForbidden) || errors.Is(appendErr, ErrNotFound) ||
			errors.Is(appendErr, ErrApproval) {
			if err := s.appendAuditOutcome(ctx, owner.OrganizationID, event.AuditEventID, audit.CriticalFailed, 0, approvalFailureReason(appendErr)); err != nil {
				return ApprovalEvent{}, audit.ErrOutcomeUnknown
			}
			return ApprovalEvent{}, normalize(appendErr)
		}
		// A transient or ambiguous repository error is not proof of failure.
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	if receipt.RequestDigest != requestDigest || receipt.Event.ID != event.ID ||
		receipt.Event.AuditEventID != event.AuditEventID {
		return ApprovalEvent{}, audit.ErrOutcomeUnknown
	}
	if err := s.verifyApprovalIntent(ctx, receipt.Event, receipt.RequestDigest); err != nil {
		return ApprovalEvent{}, err
	}
	if err := s.confirmApprovalAudit(ctx, receipt.Event); err != nil {
		return ApprovalEvent{}, err
	}
	return receipt.Event, nil
}

func stableApprovalID(prefix string, owner OwnerScope, key string) string {
	h := sha256.New()
	for _, part := range []string{string(owner.Kind), owner.OrganizationID, owner.TeamID, key} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		_, _ = h.Write(size[:])
		_, _ = h.Write([]byte(part))
	}
	return prefix + "-" + hex.EncodeToString(h.Sum(nil))
}

func approvalCriticalIntent(event ApprovalEvent, requestDigest string) audit.CriticalIntent {
	return audit.CriticalIntent{
		EventID: event.AuditEventID, MutationID: event.ID, RequestDigest: requestDigest,
		ActorKind: event.Approver.Kind, ActorID: event.Approver.ID,
		OrgID: event.Owner.OrganizationID, TeamID: event.Owner.TeamID,
		Action: ActionApprovalAppend, ResourceType: "plan-approval", ResourceID: event.ID,
		OccurredAt: event.OccurredAt,
	}
}

func sameApprovalIntent(got, want audit.CriticalIntent) bool {
	return got.EventID == want.EventID && got.MutationID == want.MutationID &&
		got.RequestDigest == want.RequestDigest && got.ActorKind == want.ActorKind &&
		got.ActorID == want.ActorID && got.OrgID == want.OrgID && got.TeamID == want.TeamID &&
		got.Action == want.Action && got.ResourceType == want.ResourceType &&
		got.ResourceID == want.ResourceID && got.ExpectedRevision == want.ExpectedRevision &&
		got.PrincipalKind == want.PrincipalKind && got.PrincipalID == want.PrincipalID &&
		got.ClusterID == want.ClusterID
}

func (s *Service) verifyApprovalIntent(ctx context.Context, event ApprovalEvent, requestDigest string) error {
	reader, ok := s.audit.(audit.CriticalIntentReader)
	if !ok {
		return audit.ErrOutcomeUnknown
	}
	intent, err := reader.GetIntent(ctx, event.Owner.OrganizationID, event.AuditEventID)
	if err != nil {
		return audit.ErrOutcomeUnknown
	}
	want := approvalCriticalIntent(event, requestDigest)
	if !sameApprovalIntent(intent, want) || !intent.OccurredAt.Equal(want.OccurredAt) {
		return ErrConflict
	}
	return nil
}

func approvalFailureReason(err error) string {
	switch {
	case errors.Is(err, ErrConflict):
		return "approval_append_conflict"
	case errors.Is(err, ErrInvalid):
		return "approval_append_invalid"
	case errors.Is(err, ErrForbidden):
		return "approval_append_forbidden"
	case errors.Is(err, ErrNotFound):
		return "approval_append_not_found"
	case errors.Is(err, ErrApproval):
		return "approval_append_rejected"
	default:
		return "approval_append_failed"
	}
}

func approvalFailureFromReason(reason string) error {
	switch reason {
	case "approval_append_conflict":
		return ErrConflict
	case "approval_append_invalid":
		return ErrInvalid
	case "approval_append_forbidden":
		return ErrForbidden
	case "approval_append_not_found":
		return ErrNotFound
	case "approval_append_rejected":
		return ErrApproval
	case "approval_append_failed":
		return ErrUnavailable
	default:
		return audit.ErrOutcomeUnknown
	}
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
	return fmt.Errorf("%w: Critical Audit outcome append failed: %v", audit.ErrOutcomeUnknown, err)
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
		return fmt.Errorf("%w: committed Plan audit confirmation failed", audit.ErrOutcomeUnknown)
	}
	got, err := s.audit.GetOutcome(context.WithoutCancel(ctx), p.Owner.OrganizationID, eventID)
	if err == nil {
		if got.Result != audit.CriticalSucceeded {
			return fmt.Errorf("%w: committed Plan audit confirmation failed", audit.ErrOutcomeUnknown)
		}
		return nil
	}
	if !errors.Is(err, audit.ErrCriticalNotFound) {
		return fmt.Errorf("%w: committed Plan audit confirmation failed", audit.ErrOutcomeUnknown)
	}
	return s.appendAuditOutcome(ctx, p.Owner.OrganizationID, eventID, audit.CriticalSucceeded, 1, "")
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
