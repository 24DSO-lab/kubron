// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

// CancellationAuthorizer checks the actor's current right to cancel the parent
// and each independently owned child. It grants no execution identity.
type CancellationAuthorizer interface {
	AuthorizeParentCancellation(context.Context, plan.ActorRef, run.OwnerScope, []Slot) error
}

type LifecycleAudit interface {
	audit.CriticalRecorder
	audit.CriticalIntentReader
}

func cancellationDigest(owner run.OwnerScope, id ParentID, commandID string, actor plan.ActorRef, reason string, manifest Digest) (string, error) {
	raw, err := json.Marshal([]any{"kubron.parent.cancel.v1", owner, id, commandID, actor, reason, manifest})
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Cancel records the request before the coordinator propagates cooperative cancellation.
func (s *ParentService) Cancel(ctx context.Context, actor plan.ActorRef, owner run.OwnerScope, id ParentID, commandID, reason string) (ParentSnapshot, error) {
	if s == nil {
		return ParentSnapshot{}, ErrInvalid
	}
	repo, ok := s.Parents.(LifecycleRepository)
	if s == nil || !ok || s.CancelAuthorization == nil || s.Audit == nil || s.Clock == nil ||
		actor.Validate() != nil || owner.Validate() != nil || !opaque(string(id)) || !opaque(commandID) || !opaque(reason) {
		return ParentSnapshot{}, ErrInvalid
	}
	p, err := repo.Get(ctx, owner, id)
	if err != nil {
		return ParentSnapshot{}, err
	}
	if err = s.CancelAuthorization.AuthorizeParentCancellation(ctx, actor, owner, p.Manifest.Slots); err != nil {
		return ParentSnapshot{}, err
	}
	digest, err := cancellationDigest(owner, id, commandID, actor, reason, p.ManifestDigest)
	if err != nil {
		return ParentSnapshot{}, err
	}
	eventID := "parent-cancel-" + digest
	intent := audit.CriticalIntent{EventID: eventID, MutationID: commandID, RequestDigest: digest,
		ActorKind: actor.Kind, ActorID: actor.ID, OrgID: owner.OrganizationID, TeamID: owner.TeamID,
		Action: "parent.cancel", ResourceType: "parent-run", ResourceID: string(id), OccurredAt: s.Clock().UTC()}
	prior, err := s.Audit.GetIntent(ctx, owner.OrganizationID, eventID)
	if err == nil {
		if prior.RequestDigest != digest || prior.ActorKind != actor.Kind || prior.ActorID != actor.ID || prior.ResourceID != string(id) || prior.OrgID != owner.OrganizationID || prior.TeamID != owner.TeamID || prior.Action != intent.Action {
			return ParentSnapshot{}, ErrConflict
		}
		intent = prior
	} else if !errors.Is(err, audit.ErrCriticalNotFound) {
		return ParentSnapshot{}, err
	} else if err = s.Audit.AppendIntent(ctx, intent); err != nil {
		return ParentSnapshot{}, err
	}
	c := Cancellation{Actor: actor, AuditEventID: eventID, Reason: reason, RequestedAt: intent.OccurredAt}
	out, err := repo.RequestCancellation(ctx, owner, id, c, s.Clock().UTC())
	if err != nil {
		return ParentSnapshot{}, err
	}
	return confirmCancellationAudit(context.WithoutCancel(ctx), repo, s.Audit, out, s.Clock)
}

func confirmCancellationAudit(ctx context.Context, repo LifecycleRepository, recorder LifecycleAudit, p ParentSnapshot, clock func() time.Time) (ParentSnapshot, error) {
	if p.Cancellation == nil || p.Cancellation.AuditConfirmed {
		return p, nil
	}
	if recorder == nil || clock == nil {
		return ParentSnapshot{}, run.ErrUnavailable
	}
	c := p.Cancellation
	intent, err := recorder.GetIntent(ctx, p.Owner.OrganizationID, c.AuditEventID)
	if err != nil {
		return ParentSnapshot{}, err
	}
	digest, err := cancellationDigest(p.Owner, p.ID, intent.MutationID, c.Actor, c.Reason, p.ManifestDigest)
	if err != nil || intent.RequestDigest != digest {
		return ParentSnapshot{}, ErrConflict
	}
	if intent.Validate() != nil || intent.EventID != c.AuditEventID || intent.OrgID != p.Owner.OrganizationID ||
		intent.TeamID != p.Owner.TeamID || intent.ActorKind != c.Actor.Kind || intent.ActorID != c.Actor.ID ||
		intent.ResourceType != "parent-run" || intent.ResourceID != string(p.ID) || intent.Action != "parent.cancel" ||
		intent.EventID != "parent-cancel-"+intent.RequestDigest {
		return ParentSnapshot{}, ErrConflict
	}
	outcome := audit.CriticalOutcome{EventID: c.AuditEventID, Result: audit.CriticalSucceeded, CompletedAt: intent.OccurredAt}
	if err = recorder.AppendOutcome(ctx, outcome); err != nil {
		return ParentSnapshot{}, fmt.Errorf("%w: %v", audit.ErrOutcomeUnknown, err)
	}
	return repo.ConfirmCancellationAudit(ctx, p.Owner, p.ID, c.AuditEventID, clock().UTC())
}
