// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// MutationDigest binds the complete source configuration to its Critical Audit intent.
func MutationDigest(source Source) (string, error) {
	raw, err := json.Marshal(source)
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type SourceMutationAuthorizer interface {
	AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error
}

type SourceMutationRepository interface {
	PutSource(context.Context, Source, uint64, identity.ActorRef, string, string) (Source, error)
}

type RegistryManager struct {
	Authorizer SourceMutationAuthorizer
	Repository SourceMutationRepository
	Audit      audit.CriticalRecorder
	Now        func() time.Time
}

// Put is the only supported source lifecycle mutation path. Authorization, intent,
// revision-fenced persistence and durable outcome are ordered explicitly. A source
// whose outcome is missing/unknown remains unusable at the authentication boundary.
func (m *RegistryManager) Put(ctx context.Context, source Source, expectedRevision uint64,
	actor identity.ActorRef, mutationID, auditEventID string) (Source, error) {
	if m == nil || m.Authorizer == nil || m.Repository == nil || m.Audit == nil ||
		source.Validate() != nil || actor.Validate() != nil || actor.Kind != identity.ActorUser ||
		!identity.ValidID(mutationID) || !identity.ValidID(auditEventID) ||
		source.MutationID != mutationID || source.LastAuditEventID != auditEventID ||
		(expectedRevision == 0 && source.Revision != 1) ||
		(expectedRevision > 0 && source.Revision != expectedRevision+1) {
		return Source{}, ErrInvalid
	}
	if err := m.Authorizer.AuthorizeTriggerSourceMutation(ctx, actor, source.OrganizationID, source.ID); err != nil {
		return Source{}, ErrUnauthenticated
	}
	digest, err := MutationDigest(source)
	if err != nil {
		return Source{}, err
	}
	now := time.Now().UTC()
	if m.Now != nil {
		now = m.Now().UTC()
	}
	intent := audit.CriticalIntent{
		EventID: auditEventID, MutationID: mutationID, RequestDigest: digest,
		ActorKind: string(actor.Kind), ActorID: actor.ID,
		OrgID: source.OrganizationID, Action: "trigger.source.put",
		ResourceType: "trigger_source", ResourceID: source.ID,
		ExpectedRevision: expectedRevision, OccurredAt: now,
	}
	if err := intent.Validate(); err != nil {
		return Source{}, ErrInvalid
	}
	if err := m.Audit.AppendIntent(ctx, intent); err != nil {
		return Source{}, fmt.Errorf("%w: critical audit intent", ErrUnavailable)
	}
	stored, writeErr := m.Repository.PutSource(ctx, source, expectedRevision, actor, mutationID, auditEventID)
	if writeErr != nil {
		result, reason := audit.CriticalFailed, "source_mutation_failed"
		if errors.Is(writeErr, ErrUnavailable) {
			result, reason = audit.CriticalUnknown, "source_mutation_unknown"
		}
		outcome := audit.CriticalOutcome{EventID: auditEventID, Result: result, ReasonCode: reason, CompletedAt: now}
		if err := m.Audit.AppendOutcome(context.WithoutCancel(ctx), outcome); err != nil {
			return Source{}, fmt.Errorf("%w: critical audit outcome", ErrUnavailable)
		}
		return Source{}, writeErr
	}
	outcome := audit.CriticalOutcome{EventID: auditEventID, Result: audit.CriticalSucceeded,
		ResourceRevision: stored.Revision, CompletedAt: time.Now().UTC()}
	if err := m.Audit.AppendOutcome(context.WithoutCancel(ctx), outcome); err != nil {
		return Source{}, fmt.Errorf("%w: critical audit outcome", ErrUnavailable)
	}
	return stored, nil
}
