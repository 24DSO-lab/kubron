// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

type ServiceClock func() time.Time
type IDGenerator func() (string, error)

type CreateRunService struct {
	plans      PlanReader
	authorizer RunAuthorizer
	actions    ActionCatalogValidator
	runs       RunRepository
	clock      ServiceClock
	newID      IDGenerator
}

type CreateRunServiceDeps struct {
	Plans      PlanReader
	Authorizer RunAuthorizer
	Actions    ActionCatalogValidator
	Runs       RunRepository
	Clock      ServiceClock
	NewID      IDGenerator
}

func NewCreateRunService(d CreateRunServiceDeps) (*CreateRunService, error) {
	if d.Plans == nil || d.Authorizer == nil || d.Actions == nil || d.Runs == nil {
		return nil, ErrInvalid
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.NewID == nil {
		d.NewID = NewID
	}
	return &CreateRunService{plans: d.Plans, authorizer: d.Authorizer, actions: d.Actions, runs: d.Runs, clock: d.Clock, newID: d.NewID}, nil
}

// CreateRun accepts a committed, digest-valid, tenant-owned immutable Plan whose Actions
// belong to its committed catalog snapshot. Execution permission is intentionally not required
// here: the worker/SecurityGate makes that separate decision before any dispatch. The repository
// atomically persists the Run, complete Step manifest and idempotency record.
func (s *CreateRunService) CreateRun(ctx context.Context, command CreateRunCommand) (CreateRunReceipt, error) {
	if err := command.Validate(); err != nil {
		return CreateRunReceipt{}, err
	}
	if err := s.authorizer.AuthorizeCreateRun(ctx, command.RequestedBy, command.Owner, command.PlanID); err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, plan.ErrForbidden) {
			return CreateRunReceipt{}, ErrForbidden
		}
		return CreateRunReceipt{}, ErrUnavailable
	}
	digest, err := createRunRequestDigest(command)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	if receipt, lookupErr := s.runs.ResolveCreateRunIdempotency(ctx, command.Owner, command.IdempotencyKey, digest); lookupErr == nil {
		return receipt, nil
	} else if !errors.Is(lookupErr, ErrNotFound) {
		return CreateRunReceipt{}, lookupErr
	}
	p, err := s.plans.GetPlan(ctx, command.Owner, command.PlanID)
	if err != nil {
		return CreateRunReceipt{}, mapPlanError(err)
	}
	p, err = cloneCommittedPlan(p)
	if err != nil {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	if !p.Owner.Equal(command.Owner) || p.ID != command.PlanID || Digest(p.Digest) != command.PlanDigest ||
		p.Payload.Provenance != command.Provenance {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	if err := p.Validate(); err != nil {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	now := utc(s.clock())
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	switch p.Payload.Provenance.TriggerKind {
	case "user", "manual", "api":
		// "user" is what both Plan resolvers (Web and Desktop) record for an interactively created Plan;
		// it is part of the immutable Plan digest. Scheduled, autonomous and any unknown trigger stay refused.
	default:
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	approvals, err := s.plans.ListApprovals(ctx, command.Owner, p.ID)
	if err != nil {
		return CreateRunReceipt{}, mapPlanError(err)
	}
	effective, err := plan.EffectiveApproval(p, approvals, now)
	if err != nil {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	if effective.State != plan.ApprovalNotRequired && effective.State != plan.ApprovalApproved {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	for _, action := range p.Payload.Operation.Actions {
		if err := s.actions.ValidateAction(ctx, p.Payload.CatalogVersion, p.Payload.Operation.Operation, action.Action); err != nil {
			return CreateRunReceipt{}, ErrPlanMismatch
		}
	}
	run, steps, manifest, err := buildRunManifest(p, now, s.newID, command.RequestedBy, command.CorrelationRef, command.IdempotencyKey, digest)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	request := CreateRunRequest{Plan: p, RequestedBy: command.RequestedBy, IdempotencyKey: command.IdempotencyKey,
		CorrelationRef: command.CorrelationRef, RequestDigest: digest, Run: run, Steps: steps, ManifestDigest: manifest}
	if err := request.Validate(); err != nil {
		return CreateRunReceipt{}, err
	}
	return s.runs.CreateRun(ctx, request)
}

// FindCreatedRun resolves the same authorized request used by CreateRun after a lost response.
// A caller must supply the original command, including the immutable Plan and requester.
func (s *CreateRunService) FindCreatedRun(ctx context.Context, command CreateRunCommand) (CreateRunReceipt, error) {
	if s == nil || command.Validate() != nil {
		return CreateRunReceipt{}, ErrInvalid
	}
	if err := s.authorizer.AuthorizeCreateRun(ctx, command.RequestedBy, command.Owner, command.PlanID); err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, plan.ErrForbidden) {
			return CreateRunReceipt{}, ErrForbidden
		}
		return CreateRunReceipt{}, ErrUnavailable
	}
	digest, err := createRunRequestDigest(command)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	return s.runs.ResolveCreateRunIdempotency(ctx, command.Owner, command.IdempotencyKey, digest)
}

// buildRunManifest is the single Run/Step factory shared by the manual and the Autonomous Run
// creation services: Run, complete ordered Step manifest and manifest digest from a committed Plan.
func buildRunManifest(p plan.Plan, now time.Time, newID IDGenerator, requestedBy plan.ActorRef, correlationRef string,
	key IdempotencyKey, digest Digest) (Run, []Step, Digest, error) {
	runID, err := newID()
	if err != nil || !validOpaqueID(runID) {
		return Run{}, nil, "", ErrUnavailable
	}
	created := now
	run := Run{
		id: RunID(runID), owner: p.Owner, planID: p.ID, planDigest: Digest(p.Digest),
		planSchemaVersion: p.Payload.CanonicalizationVersion, initiator: p.Payload.Provenance.Initiator,
		trigger: p.Payload.Provenance, requestedBy: requestedBy, correlationRef: correlationRef,
		idempotencyKey: key, requestDigest: digest,
		requestCanonicalizationVersion: CanonicalizationVersion, requestDigestAlgorithm: DigestAlgorithm,
		state: RunQueued, version: 1,
		createdAt: created, updatedAt: created, expiresAt: utc(p.Payload.Expiry.CommitExpiresAt),
	}
	steps := make([]Step, 0, len(p.Payload.Operation.Actions))
	for i, action := range p.Payload.Operation.Actions {
		id, e := newID()
		if e != nil || !validOpaqueID(id) {
			return Run{}, nil, "", ErrUnavailable
		}
		identity, e := identityForAction(action, p.Payload.Identities)
		if e != nil {
			return Run{}, nil, "", e
		}
		identityRef := identity.CredentialBindingRef
		if identity.Kind == plan.IdentityBindingLocalUser {
			identityRef = identity.LocalUserID
		}
		identityDigest := digestValue(identity)
		steps = append(steps, Step{
			id: StepID(id), owner: p.Owner, runID: run.id, ordinal: uint32(i),
			actionID: action.Action.ID, actionVersion: action.Action.Version, inputDigest: Digest(action.InputDigest),
			targetBindingRef: p.Payload.Target.SnapshotRef, targetBindingDigest: Digest(p.Payload.Target.SnapshotDigest),
			clusterID: identity.ClusterID, identityBindingRef: identityRef, identityBindingDigest: identityDigest,
			state: StepPending, version: 1, createdAt: created, updatedAt: created,
		})
		run.stepIDs = append(run.stepIDs, StepID(id))
	}
	manifest, err := stepManifestDigest(steps)
	if err != nil {
		return Run{}, nil, "", err
	}
	run.manifestDigest = manifest
	return run, steps, manifest, nil
}

type createRunDigestEnvelope struct {
	Domain     string     `json:"domain"`
	Version    uint32     `json:"version"`
	Algorithm  string     `json:"algorithm"`
	Owner      OwnerScope `json:"owner"`
	PlanID     string     `json:"plan_id"`
	PlanDigest string     `json:"plan_digest"`
	Trigger    struct {
		Initiator plan.ActorRef `json:"initiator"`
		Kind      string        `json:"kind"`
		Ref       string        `json:"ref,omitempty"`
	} `json:"trigger"`
	Requester plan.ActorRef `json:"requester"`
}

func createRunRequestDigest(c CreateRunCommand) (Digest, error) {
	envelope := createRunDigestEnvelope{Domain: "kubron.run.create", Version: CanonicalizationVersion,
		Algorithm: DigestAlgorithm, Owner: c.Owner, PlanID: c.PlanID, PlanDigest: string(c.PlanDigest),
		Trigger: struct {
			Initiator plan.ActorRef `json:"initiator"`
			Kind      string        `json:"kind"`
			Ref       string        `json:"ref,omitempty"`
		}{c.Provenance.Initiator, c.Provenance.TriggerKind, c.Provenance.TriggerRef},
		Requester: c.RequestedBy}
	body, err := json.Marshal(envelope)
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(append([]byte("kubron.run.create.v1\x00"), body...))
	return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}
func stepManifestDigest(steps []Step) (Digest, error) {
	hasRolloutBinding := false
	for _, step := range steps {
		if _, ok := step.RolloutBinding(); ok {
			hasRolloutBinding = true
			break
		}
	}
	if !hasRolloutBinding {
		type legacyItem struct {
			ID             string
			Ordinal        uint32
			ActionID       string
			ActionVersion  uint64
			InputDigest    Digest
			TargetRef      string
			TargetDigest   Digest
			ClusterID      string
			IdentityRef    string
			IdentityDigest Digest
		}
		items := make([]legacyItem, len(steps))
		for i, step := range steps {
			items[i] = legacyItem{string(step.id), step.ordinal, step.actionID, step.actionVersion, step.inputDigest,
				step.targetBindingRef, step.targetBindingDigest, step.clusterID, step.identityBindingRef, step.identityBindingDigest}
		}
		body, err := json.Marshal(items)
		if err != nil {
			return "", ErrInvalid
		}
		sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
		return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
	}
	type item struct {
		ID             string
		Ordinal        uint32
		ActionID       string
		ActionVersion  uint64
		InputDigest    Digest
		TargetRef      string
		TargetDigest   Digest
		ClusterID      string
		IdentityRef    string
		IdentityDigest Digest
		RolloutBinding *autonomy.RolloutBinding
	}
	items := make([]item, len(steps))
	for i, s := range steps {
		items[i] = item{string(s.id), s.ordinal, s.actionID, s.actionVersion, s.inputDigest, s.targetBindingRef, s.targetBindingDigest, s.clusterID, s.identityBindingRef, s.identityBindingDigest, func() *autonomy.RolloutBinding {
			b, ok := s.RolloutBinding()
			if !ok {
				return nil
			}
			return &b
		}()}
	}
	body, err := json.Marshal(items)
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
	return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}
func cloneCommittedPlan(in plan.Plan) (plan.Plan, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return plan.Plan{}, err
	}
	var out plan.Plan
	if err := json.Unmarshal(body, &out); err != nil {
		return plan.Plan{}, err
	}
	if err := out.Validate(); err != nil {
		return plan.Plan{}, err
	}
	return out, nil
}

func identityForAction(action plan.ActionInput, identities []plan.IdentityBinding) (plan.IdentityBinding, error) {
	var input map[string]any
	if len(action.CanonicalInputs) > 0 {
		if err := json.Unmarshal(action.CanonicalInputs, &input); err != nil {
			return plan.IdentityBinding{}, ErrPlanMismatch
		}
	}
	clusterID, _ := input["cluster_id"].(string)
	if clusterID == "" {
		clusterID, _ = input["clusterId"].(string)
	}
	if clusterID == "" {
		if target, ok := input["target"].(map[string]any); ok {
			clusterID, _ = target["cluster_id"].(string)
			if clusterID == "" {
				clusterID, _ = target["clusterId"].(string)
			}
		}
	}
	if len(identities) == 1 {
		// A single Plan identity is a valid fallback only when the Action does not name a
		// different cluster. Never bind a request for cluster A to credentials for cluster B.
		if clusterID != "" && identities[0].ClusterID != clusterID {
			return plan.IdentityBinding{}, ErrPlanMismatch
		}
		return identities[0], nil
	}
	if clusterID == "" {
		return plan.IdentityBinding{}, ErrPlanMismatch
	}
	for _, identity := range identities {
		if identity.ClusterID == clusterID {
			return identity, nil
		}
	}
	return plan.IdentityBinding{}, ErrPlanMismatch
}

func digestValue(v any) Digest {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return Digest("sha256:" + hex.EncodeToString(sum[:]))
}
func mapPlanError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, plan.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, plan.ErrForbidden):
		return ErrForbidden
	case errors.Is(err, plan.ErrUnavailable):
		return ErrUnavailable
	default:
		return ErrPlanMismatch
	}
}
