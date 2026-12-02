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

// Authorizer resolves the owner from trusted server context and authorizes before any read/write/audit.
type Authorizer interface {
	AuthorizePlan(ctx context.Context, actor ActorRef, owner OwnerScope, action string) error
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
type CommitRepository interface {
	CommitPlan(ctx context.Context, request CommitRequest) (CommitReceipt, error)
	GetCommitByIdempotency(ctx context.Context, owner OwnerScope, key string) (CommitReceipt, error)
	GetPlan(ctx context.Context, owner OwnerScope, id string) (Plan, error)
	// AppendApproval appends exactly one event; on error it MUST guarantee no append occurred.\n\tAppendApproval(ctx context.Context, owner OwnerScope, event ApprovalEvent) error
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
