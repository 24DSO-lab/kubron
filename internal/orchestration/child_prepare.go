// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

// ChildPlanPreparation is an authenticated user's explicit assignment for one slot.
// PrincipalRef is a selector; the Plan service resolves its current binding.
type ChildPlanPreparation struct {
	ParentOwner  run.OwnerScope
	ParentID     ParentID
	SlotID       SlotID
	SnapshotRef  string
	PrincipalRef string
	Operation    plan.OperationPayload
}

// ChildPlanPreparer creates an ordinary immutable Plan. Approval is performed
// separately through the Plan service by authorized approvers.
type ChildPlanPreparer struct {
	Parents       Repository
	Authorization ParentAuthorizer
	Plans         *plan.Service
	Catalog       plan.CatalogReader
	Evidence      *CommittedChildPlans
}

func (s *ChildPlanPreparer) Prepare(ctx context.Context, actor plan.ActorRef, in ChildPlanPreparation) (plan.Plan, error) {
	if s == nil || s.Parents == nil || s.Authorization == nil || s.Plans == nil || s.Catalog == nil ||
		s.Evidence == nil || !s.Evidence.ready() || actor.Validate() != nil ||
		in.ParentOwner.Validate() != nil || in.PrincipalRef == "" {
		return plan.Plan{}, ErrInvalid
	}
	if err := s.Authorization.AuthorizeParent(ctx, actor, in.ParentOwner); err != nil {
		return plan.Plan{}, err
	}
	parent, err := s.Parents.Get(ctx, in.ParentOwner, in.ParentID)
	if err != nil {
		return plan.Plan{}, err
	}
	if parent.Validate() != nil || parent.Manifest.Version != 2 || parent.State == CancelRequested || parent.State == Cancelled {
		return plan.Plan{}, ErrFenced
	}
	var slot Slot
	for _, candidate := range parent.Manifest.Slots {
		if candidate.ID == in.SlotID {
			slot = candidate
			break
		}
	}
	if slot.ID == "" {
		return plan.Plan{}, ErrInvalid
	}
	if err := s.Authorization.AuthorizeSlotReference(ctx, actor, slot); err != nil {
		return plan.Plan{}, err
	}
	key, err := ChildIdempotencyKey(in.ParentOwner, in.ParentID, parent.ManifestDigest, slot.ID)
	if err != nil {
		return plan.Plan{}, err
	}
	op, catalogVersion, err := s.Catalog.NormalizeOperation(ctx, in.Operation.Operation, in.Operation.Actions)
	if err != nil {
		return plan.Plan{}, fmt.Errorf("normalize child operation: %w", err)
	}
	req := ChildRunRequest{ParentOwner: in.ParentOwner, ParentID: in.ParentID, ManifestDigest: parent.ManifestDigest, Slot: slot, IdempotencyKey: key}
	draftID := "child-draft-" + string(key)
	matches := func(payload plan.Payload) bool {
		return payload.Provenance.Initiator == actor && payload.Target.SnapshotRef == in.SnapshotRef &&
			payload.CatalogVersion == catalogVersion && reflect.DeepEqual(payload.Operation, op) &&
			len(payload.Identities) == 1 && payload.Identities[0].Kind == plan.IdentityBindingTechnical &&
			payload.Identities[0].ClusterID == slot.ClusterID && payload.Identities[0].PrincipalRef == in.PrincipalRef
	}
	// Read through the authorized Plan service before returning an existing Plan.
	receipt, err := s.Evidence.Commits.GetCommitByIdempotency(ctx, slot.Owner, string(key))
	if err == nil {
		p, readErr := s.Plans.GetPlan(ctx, actor, slot.Owner, receipt.Plan.ID)
		if readErr != nil {
			return plan.Plan{}, readErr
		}
		if !matches(p.Payload) {
			return plan.Plan{}, plan.ErrConflict
		}
		// CommitDraft's replay path verifies the original audit intent and
		// reconciles a missing outcome after a lost commit response.
		draft, err := s.Plans.GetDraft(ctx, actor, slot.Owner, draftID)
		if err != nil {
			return plan.Plan{}, err
		}
		if !matches(draft.Payload) {
			return plan.Plan{}, plan.ErrConflict
		}
		replayed, err := s.Plans.CommitDraft(ctx, actor, slot.Owner, draft.ID, draft.Revision, string(key))
		if err != nil {
			return plan.Plan{}, err
		}
		if replayed.ID != p.ID || replayed.Digest != p.Digest {
			return plan.Plan{}, plan.ErrConflict
		}
		if err := s.Evidence.validatePrepared(ctx, req, p); err != nil {
			return plan.Plan{}, err
		}
		return p, nil
	}
	if !errors.Is(err, plan.ErrNotFound) {
		return plan.Plan{}, err
	}
	draft, err := s.Plans.GetDraft(ctx, actor, slot.Owner, draftID)
	if errors.Is(err, plan.ErrNotFound) {
		draft, err = s.Plans.CreateDraft(ctx, actor, slot.Owner, draftID, plan.Payload{
			Operation: op, Target: plan.TargetBinding{SnapshotRef: in.SnapshotRef},
			Identities: []plan.IdentityBinding{{PrincipalRef: in.PrincipalRef}},
		})
		if errors.Is(err, plan.ErrConflict) {
			draft, err = s.Plans.GetDraft(ctx, actor, slot.Owner, draftID)
		}
	}
	if err != nil {
		return plan.Plan{}, fmt.Errorf("prepare child draft: %w", err)
	}
	if !matches(draft.Payload) {
		return plan.Plan{}, plan.ErrConflict
	}
	if err := s.Evidence.validatePayload(ctx, req, slot.Owner, draft.Payload); err != nil {
		return plan.Plan{}, fmt.Errorf("validate child draft: %w", err)
	}
	p, err := s.Plans.CommitDraft(ctx, actor, slot.Owner, draft.ID, draft.Revision, string(key))
	if err != nil {
		return plan.Plan{}, fmt.Errorf("commit child draft: %w", err)
	}
	if err := s.Evidence.validatePrepared(ctx, req, p); err != nil {
		return plan.Plan{}, fmt.Errorf("validate committed child: %w", err)
	}
	return p, nil
}
