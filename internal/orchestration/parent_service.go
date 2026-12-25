// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

// ParentAuthorizer verifies the authenticated actor's parent creation permission and
// independent visibility of each referenced cluster. It grants no child execution rights.
type ParentAuthorizer interface {
	AuthorizeParent(context.Context, plan.ActorRef, run.OwnerScope) error
	AuthorizeSlotReference(context.Context, plan.ActorRef, Slot) error
}

type ParentService struct {
	Parents             Repository
	Authorization       ParentAuthorizer
	CancelAuthorization CancellationAuthorizer
	Audit               LifecycleAudit
	Clock               func() time.Time
	NewID               run.IDGenerator
}

// Create accepts an owner resolved by the application boundary and authorizes every
// reference before persisting the immutable manifest.
func (s *ParentService) Create(ctx context.Context, actor plan.ActorRef, owner run.OwnerScope, key IdempotencyKey, manifest Manifest) (ParentSnapshot, bool, error) {
	if s == nil || s.Parents == nil || s.Authorization == nil || s.Clock == nil || s.NewID == nil || actor.Validate() != nil || manifest.Version != 2 || manifest.Validate(owner) != nil {
		return ParentSnapshot{}, false, ErrInvalid
	}
	if err := s.Authorization.AuthorizeParent(ctx, actor, owner); err != nil {
		return ParentSnapshot{}, false, err
	}
	for _, slot := range manifest.Slots {
		if err := s.Authorization.AuthorizeSlotReference(ctx, actor, slot); err != nil {
			return ParentSnapshot{}, false, err
		}
	}
	id, err := s.NewID()
	if err != nil {
		return ParentSnapshot{}, false, run.ErrUnavailable
	}
	p, err := NewParent(ParentID(id), owner, key, manifest, s.Clock())
	if err != nil {
		return ParentSnapshot{}, false, err
	}
	return s.Parents.Create(ctx, CreateCommand{Parent: p})
}
