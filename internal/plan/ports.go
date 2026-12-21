// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

// CatalogReader is the deliberately narrow, read-only dependency on Lane A.
// Implementations resolve historical immutable definitions and return normalized,
// default-expanded canonical inputs. No catalog mutation or execution API is exposed.
type CatalogReader interface {
	NormalizeOperation(ctx context.Context, operation OperationRef, inputs []ActionInput) (OperationPayload, string, error)
}

// Authorizer resolves tenant ownership from trusted server context before repository access.
type Authorizer interface {
	ResolveOwnerAndAuthorizePlan(ctx context.Context, actor ActorRef, requested OwnerScope, action string) (OwnerScope, error)
}

// TargetSelection contains only untrusted selectors supplied by the caller. PrincipalRef is
// a lookup hint, never a trusted identity assertion; the facts resolver must resolve the principal,
// binding, ownership, revisions, credential version and grants from trusted sources.
type TargetSelection struct {
	SnapshotRef  string
	PrincipalRef string
}

func (s TargetSelection) Validate() error {
	if !validID(s.SnapshotRef) || (s.PrincipalRef != "" && !validID(s.PrincipalRef)) {
		return invalid("target_selection")
	}
	return nil
}

// TrustedPlanFactsResolver derives security-relevant Plan fields from server-owned domain state.
type TrustedPlanFactsResolver interface {
	ResolvePlanFacts(ctx context.Context, owner OwnerScope, actor ActorRef, target TargetSelection, operation OperationPayload) (TrustedPlanFacts, error)
}
type TrustedPlanFacts struct {
	Owner      OwnerScope
	Target     TargetBinding
	Identities []IdentityBinding
	Provenance Provenance
	Revisions  RevisionVector
	Policy     PolicyDecision
	Approvals  ApprovalRequirements
	Expiry     ExpiryConstraints
	// Autonomous is set only by the Autonomous facts resolver (never by a client or a trigger
	// payload) and only for TriggerKind "autonomous".
	Autonomous *AutonomousProvenance
}

func (f TrustedPlanFacts) apply(p *Payload) {
	p.Target = f.Target
	p.Identities = append([]IdentityBinding(nil), f.Identities...)
	p.Provenance = f.Provenance
	p.Revisions = f.Revisions
	p.Policy = f.Policy
	p.Approvals = f.Approvals
	p.Expiry = f.Expiry
	p.Autonomous = canonicalAutonomous(f.Autonomous)
}

// DraftRepository is a storage-neutral CAS contract for mutable previews.
type DraftRepository interface {
	CreateDraft(ctx context.Context, draft Draft) error
	GetDraft(ctx context.Context, owner OwnerScope, id string) (Draft, error)
	UpdateDraft(ctx context.Context, owner OwnerScope, id string, expectedRevision uint64, next Draft) (Draft, error)
}

// CommitRequest is the single semantic CommitPlan operation. The repository must atomically
// validate every revision source under the shared Revision Fence, write Plan and idempotency record,
// and return the original receipt on an identical replay.
type CommitRequest struct {
	Owner             OwnerScope
	IdempotencyKey    string
	RequestDigest     string
	ExpectedRevisions RevisionVector
	Plan              Plan
	AuditEventID      string
}
type CommitReceipt struct {
	Plan          Plan
	AuditEventID  string
	RequestDigest string
	Replayed      bool
}
type ApprovalReceipt struct {
	Event         ApprovalEvent
	RequestDigest string
}

// ListApprovals MUST return events in durable append order, oldest first. The returned stream is a snapshot only; callers MUST NOT use it as the concurrency guard for AppendApproval.
// CommitRepository owns the durable append order for Plan approval events.
// AppendApproval MUST atomically enforce idempotency and, for DecisionRevoke, verify that
// RevokesEventID identifies an earlier event in the same owner/Plan/digest stream, that the
// referenced event is DecisionApprove, and that it has not already been revoked or expired.
// This validation and the append MUST share one serialization boundary (transaction or equivalent);
// a prior ListApprovals read is not sufficient. Invalid transitions return ErrApproval and append
// nothing. Approval events are append-only: implementations MUST never rewrite or delete history.
type CommitRepository interface {
	CommitPlan(ctx context.Context, request CommitRequest) (CommitReceipt, error)
	GetCommitByIdempotency(ctx context.Context, owner OwnerScope, key string) (CommitReceipt, error)
	GetPlan(ctx context.Context, owner OwnerScope, id string) (Plan, error)
	GetApprovalByIdempotency(ctx context.Context, owner OwnerScope, key string) (ApprovalReceipt, error)
	AppendApproval(ctx context.Context, owner OwnerScope, key, requestDigest string, event ApprovalEvent) (ApprovalReceipt, error)
	ListApprovals(ctx context.Context, owner OwnerScope, planID string) ([]ApprovalEvent, error)
}

// RevisionValidator documents the mandatory source-side validation hook for domains
// participating in a CommitPlan consistency boundary. Missing sources fail closed.
type RevisionValidator interface {
	ValidateRevisionVector(ctx context.Context, owner OwnerScope, expected RevisionVector) error
}

// ServiceClock is injectable for deterministic lifecycle tests.
type ServiceClock func() time.Time

// CriticalAudit is intentionally the repository's durable critical-audit contract.
type CriticalAudit = audit.CriticalRecorder
