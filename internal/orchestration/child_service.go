// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/run"
)

// ChildPlanResolver supplies the durable, independently approved Plan command for a slot.
// Resolution must retain the same command across retries and authorize access to the slot.
// It returns ErrChildPlanNotPrepared only when no command has ever been committed for the slot.
// The per-cluster Plan and identity pipeline implements this port.
type ChildPlanResolver interface {
	ResolveChildPlan(context.Context, ChildRunRequest) (run.CreateRunCommand, error)
	ValidateChildPlan(context.Context, ChildRunRequest, run.CreateRunCommand) error
}

// ChildService delegates execution creation and replay to the existing Run service.
type ChildService struct {
	Plans     ChildPlanResolver
	Reader    run.PlanReader
	Runs      *run.CreateRunService
	Parents   Repository
	RunReader run.RunReader
	Gates     GateVerifier
	Clock     func() time.Time
}

var _ ChildRunCreator = (*ChildService)(nil)

func (s *ChildService) command(ctx context.Context, req ChildRunRequest) (run.CreateRunCommand, error) {
	if s == nil || s.Plans == nil || s.Reader == nil || s.Runs == nil {
		return run.CreateRunCommand{}, ErrInvalid
	}
	key, err := ChildIdempotencyKey(req.ParentOwner, req.ParentID, req.ManifestDigest, req.Slot.ID)
	if err != nil || key != req.IdempotencyKey || req.Slot.Owner.Validate() != nil || req.Slot.Owner.OrganizationID != req.ParentOwner.OrganizationID {
		return run.CreateRunCommand{}, ErrInvalid
	}
	cmd, err := s.Plans.ResolveChildPlan(ctx, req)
	if err != nil {
		return run.CreateRunCommand{}, err
	}
	if cmd.Validate() != nil || !cmd.Owner.Equal(req.Slot.Owner) || cmd.IdempotencyKey != run.IdempotencyKey(key) {
		return run.CreateRunCommand{}, run.ErrPlanMismatch
	}
	p, err := s.Reader.GetPlan(ctx, cmd.Owner, cmd.PlanID)
	if err != nil {
		return run.CreateRunCommand{}, err
	}
	if p.Validate() != nil || !p.Owner.Equal(cmd.Owner) || p.ID != cmd.PlanID || run.Digest(p.Digest) != cmd.PlanDigest || p.Payload.Provenance != cmd.Provenance || len(p.Payload.Identities) != 1 || p.Payload.Identities[0].ClusterID != req.Slot.ClusterID {
		return run.CreateRunCommand{}, run.ErrPlanMismatch
	}
	return cmd, nil
}

func (s *ChildService) CreateChildRun(ctx context.Context, req ChildRunRequest) (run.RunID, error) {
	cmd, err := s.command(ctx, req)
	if err != nil {
		return "", err
	}
	if s.Parents == nil || s.Clock == nil {
		return "", ErrInvalid
	}
	p, err := s.Parents.Get(ctx, req.ParentOwner, req.ParentID)
	if err != nil {
		return "", err
	}
	if p.Manifest.Version != 2 || p.ManifestDigest != req.ManifestDigest || !LeaseValid(p.Lease, req.Lease, s.Clock()) || p.State == CancelRequested || p.State == Cancelled {
		return "", ErrFenced
	}
	reserved, matches := false, false
	for _, intent := range p.Intents {
		if intent.SlotID == req.Slot.ID && intent.Key == req.IdempotencyKey {
			reserved = true
		}
	}
	for _, slot := range p.Manifest.Slots {
		if reflect.DeepEqual(slot, req.Slot) {
			matches = true
		}
	}
	if !reserved || !matches {
		return "", ErrFenced
	}
	allowed, err := checkGate(ctx, s.Gates, s.RunReader, p, req.Slot)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", ErrFenced
	}
	if err := s.Plans.ValidateChildPlan(ctx, req, cmd); err != nil {
		return "", err
	}
	current, err := s.Parents.Get(ctx, req.ParentOwner, req.ParentID)
	if err != nil {
		return "", err
	}
	if current.ManifestDigest != req.ManifestDigest || !LeaseValid(current.Lease, req.Lease, s.Clock()) ||
		current.State == CancelRequested || current.State == Cancelled || !eligible(current, req.Slot) {
		return "", ErrFenced
	}
	allowed, err = checkGate(ctx, s.Gates, s.RunReader, current, req.Slot)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", ErrFenced
	}
	fenced := parentfence.WithLease(ctx, parentfence.Lease{Owner: req.Lease.Owner, ExpiresAt: req.Lease.ExpiresAt, Fencing: req.Lease.Fencing, Revision: req.Lease.Revision})
	receipt, err := s.Runs.CreateRun(fenced, cmd)
	if err != nil {
		return "", err
	}
	return receipt.Run().ID(), nil
}

func (s *ChildService) FindChildRun(ctx context.Context, req ChildRunRequest) (run.RunID, bool, error) {
	cmd, err := s.command(ctx, req)
	if errors.Is(err, ErrChildPlanNotPrepared) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	receipt, err := s.Runs.FindCreatedRun(ctx, cmd)
	if errors.Is(err, run.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return receipt.Run().ID(), true, nil
}
