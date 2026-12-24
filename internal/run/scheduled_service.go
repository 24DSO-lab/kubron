// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// ScheduledRunAuthorizer resolves a durable Schedule and verifies its owner, Plan binding,
// enabled state and explicit Execution Identity assignment. Implementations must not use a
// user session or the Schedule creator as authority.
type ScheduledRunAuthorizer interface {
	AuthorizeScheduledRun(ctx context.Context, scheduleID string, owner OwnerScope, planID string, planDigest Digest, requireEnabled bool) error
}

// ScheduledRunService is the only service that creates Runs for Desktop schedules. It delegates
// all Plan, approval, catalog and atomic Run/Step persistence checks to CreateRunService.
type ScheduledRunService struct {
	create      *CreateRunService
	authorizer  ScheduledRunAuthorizer
	schedulerID string
}

type ScheduledRunServiceDeps struct {
	Plans       PlanReader
	Actions     ActionCatalogValidator
	Runs        RunRepository
	Authorizer  ScheduledRunAuthorizer
	SchedulerID string
	Clock       ServiceClock
	NewID       IDGenerator
}

func NewScheduledRunService(d ScheduledRunServiceDeps) (*ScheduledRunService, error) {
	if d.Authorizer == nil || !validOpaqueID(d.SchedulerID) {
		return nil, ErrInvalid
	}
	create, err := NewCreateRunService(CreateRunServiceDeps{
		Plans: d.Plans, Actions: d.Actions, Runs: d.Runs,
		Authorizer: scheduledRunAuthorizer{authorizer: d.Authorizer, schedulerID: d.SchedulerID}, Clock: d.Clock, NewID: d.NewID,
	})
	if err != nil {
		return nil, err
	}
	return &ScheduledRunService{create: create, authorizer: d.Authorizer, schedulerID: d.SchedulerID}, nil
}

type scheduledRunAuthorizer struct {
	authorizer  ScheduledRunAuthorizer
	schedulerID string
}

type scheduledRunAuthorizationContextKey struct{}

type scheduledRunAuthorizationBinding struct {
	scheduleID string
	planID     string
	planDigest Digest
}

func (a scheduledRunAuthorizer) AuthorizeCreateRun(ctx context.Context, requester plan.ActorRef, owner OwnerScope, planID string) error {
	if requester.Kind != "scheduler" || requester.ID != a.schedulerID || requester.Validate() != nil {
		return ErrForbidden
	}
	binding, ok := ctx.Value(scheduledRunAuthorizationContextKey{}).(scheduledRunAuthorizationBinding)
	if !ok || binding.planID != planID || a.authorizer == nil {
		return ErrForbidden
	}
	if err := a.authorizer.AuthorizeScheduledRun(ctx, binding.scheduleID, owner, planID, binding.planDigest, true); err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, plan.ErrForbidden) {
			return ErrForbidden
		}
		return ErrUnavailable
	}
	return nil
}

// CreateScheduledRun uses occurrenceKey as the Run repository's idempotency key. A repeat tick
// therefore resolves to the same Run, including after a lost response or process restart.
func (s *ScheduledRunService) CreateScheduledRun(ctx context.Context, scheduleID string, owner OwnerScope,
	planID string, planDigest Digest, occurrenceKey IdempotencyKey) (CreateRunReceipt, error) {
	if s == nil || s.create == nil || s.authorizer == nil || !validOpaqueID(scheduleID) ||
		owner.Validate() != nil || !validOpaqueID(planID) || !validDigest(planDigest) || !validKey(occurrenceKey) {
		return CreateRunReceipt{}, ErrInvalid
	}
	ctx = scheduledRunContext(ctx, scheduleID, planID, planDigest)
	p, err := s.create.plans.GetPlan(ctx, owner, planID)
	if err != nil {
		return CreateRunReceipt{}, mapPlanError(err)
	}
	if p.ID != planID || !p.Owner.Equal(owner) || Digest(p.Digest) != planDigest || p.Validate() != nil {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	// Existing immutable Plans retain their user provenance. The Run requester and correlation
	// identify the scheduler and Schedule; trigger authorization is independent from Plan creator.
	requester := plan.ActorRef{Kind: "scheduler", ID: s.schedulerID}
	return s.create.CreateRun(ctx, CreateRunCommand{
		Owner: owner, PlanID: planID, PlanDigest: planDigest, Provenance: p.Payload.Provenance,
		RequestedBy: requester, IdempotencyKey: occurrenceKey, CorrelationRef: scheduleID,
	})
}

// ResolveScheduledRun reads the idempotency record for one occurrence. A nil error with found
// false is the only result that proves dispatch did not commit.
func (s *ScheduledRunService) ResolveScheduledRun(ctx context.Context, scheduleID string, owner OwnerScope,
	planID string, planDigest Digest, occurrenceKey IdempotencyKey) (CreateRunReceipt, bool, error) {
	if s == nil || s.create == nil || !validOpaqueID(scheduleID) || owner.Validate() != nil ||
		!validOpaqueID(planID) || !validDigest(planDigest) || !validKey(occurrenceKey) {
		return CreateRunReceipt{}, false, ErrInvalid
	}
	ctx = scheduledRunContext(ctx, scheduleID, planID, planDigest)
	if s.authorizer == nil {
		return CreateRunReceipt{}, false, ErrForbidden
	}
	if err := s.authorizer.AuthorizeScheduledRun(ctx, scheduleID, owner, planID, planDigest, false); err != nil {
		return CreateRunReceipt{}, false, err
	}
	p, err := s.create.plans.GetPlan(ctx, owner, planID)
	if err != nil {
		return CreateRunReceipt{}, false, mapPlanError(err)
	}
	if p.ID != planID || !p.Owner.Equal(owner) || Digest(p.Digest) != planDigest || p.Validate() != nil {
		return CreateRunReceipt{}, false, ErrPlanMismatch
	}
	requester := plan.ActorRef{Kind: "scheduler", ID: s.schedulerID}
	command := CreateRunCommand{Owner: owner, PlanID: planID, PlanDigest: planDigest,
		Provenance: p.Payload.Provenance, RequestedBy: requester, IdempotencyKey: occurrenceKey, CorrelationRef: scheduleID}
	digest, err := createRunRequestDigest(command)
	if err != nil {
		return CreateRunReceipt{}, false, err
	}
	receipt, err := s.create.runs.ResolveCreateRunIdempotency(ctx, owner, occurrenceKey, digest)
	if errors.Is(err, ErrNotFound) {
		return CreateRunReceipt{}, false, nil
	}
	if err != nil {
		return CreateRunReceipt{}, false, err
	}
	return receipt, true, nil
}

func scheduledRunContext(ctx context.Context, scheduleID, planID string, planDigest Digest) context.Context {
	return context.WithValue(ctx, scheduledRunAuthorizationContextKey{}, scheduledRunAuthorizationBinding{
		scheduleID: scheduleID, planID: planID, planDigest: planDigest,
	})
}

// ScheduledOccurrenceKey converts the logical UTC firing time into a stable, opaque key accepted
// by the Run idempotency contract.
func ScheduledOccurrenceKey(scheduleID string, scheduled time.Time) (IdempotencyKey, error) {
	if !validOpaqueID(scheduleID) || scheduled.IsZero() {
		return "", ErrInvalid
	}
	stamp := scheduled.UTC().Format(time.RFC3339Nano)
	sum := sha256.Sum256([]byte("kubron.desktop.schedule.occurrence.v1\x00" + scheduleID + "\x00" + stamp))
	return IdempotencyKey("sha256:" + hex.EncodeToString(sum[:])), nil
}
