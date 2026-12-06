// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type ServiceClock func() time.Time
type IDGenerator func() (string,error)

type CreateRunService struct {
	plans PlanReader
	actions Phase4ActionValidator
	runs RunRepository
	clock ServiceClock
	newID IDGenerator
}

type CreateRunServiceDeps struct {
	Plans PlanReader
	Actions Phase4ActionValidator
	Runs RunRepository
	Clock ServiceClock
	NewID IDGenerator
}

func NewCreateRunService(d CreateRunServiceDeps) (*CreateRunService,error) {
	if d.Plans==nil || d.Actions==nil || d.Runs==nil { return nil,ErrInvalid }
	if d.Clock==nil { d.Clock=time.Now }
	if d.NewID==nil { d.NewID=NewID }
	return &CreateRunService{plans:d.Plans,actions:d.Actions,runs:d.Runs,clock:d.Clock,newID:d.NewID},nil
}

// CreateRun accepts only a committed, digest-valid, tenant-owned immutable Plan.
// The repository is responsible for atomic Run + Step manifest + idempotency persistence.
func (s *CreateRunService) CreateRun(ctx context.Context, command CreateRunCommand) (CreateRunReceipt,error) {
	if err:=command.Validate(); err!=nil { return CreateRunReceipt{},err }
	p,err:=s.plans.GetPlan(ctx,command.Owner,command.PlanID)
	if err!=nil { return CreateRunReceipt{},mapPlanError(err) }
	if !p.Owner.Equal(command.Owner) || p.ID!=command.PlanID || Digest(p.Digest)!=command.PlanDigest {
		return CreateRunReceipt{},ErrPlanMismatch
	}
	if err:=p.Validate(); err!=nil { return CreateRunReceipt{},fmt.Errorf("%w: invalid committed plan",ErrPlanMismatch) }
	now:=utc(s.clock())
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) { return CreateRunReceipt{},ErrPlanMismatch }
	if p.Payload.Provenance.Initiator!=command.RequestedBy && command.RequestedBy.ID=="" {
		return CreateRunReceipt{},ErrForbidden
	}
	approvals,err:=s.plans.ListApprovals(ctx,command.Owner,p.ID)
	if err!=nil { return CreateRunReceipt{},mapPlanError(err) }
	effective,err:=plan.EffectiveApproval(p,approvals,now)
	if err!=nil { return CreateRunReceipt{},ErrPlanMismatch }
	if effective.State!=plan.ApprovalNotRequired && effective.State!=plan.ApprovalApproved {
		return CreateRunReceipt{},ErrPlanMismatch
	}
	for _,action:=range p.Payload.Operation.Actions {
		if err:=s.actions.ValidatePhase4Action(ctx,p.Payload.CatalogVersion,action.Action); err!=nil {
			return CreateRunReceipt{},ErrPlanMismatch
		}
	}
	digest,err:=createRunRequestDigest(command,p)
	if err!=nil { return CreateRunReceipt{},err }
	runID,err:=s.newID(); if err!=nil { return CreateRunReceipt{},ErrUnavailable }
	created:=now
	run:=Run{
		id:RunID(runID),owner:p.Owner,planID:p.ID,planDigest:Digest(p.Digest),
		planSchemaVersion:p.Payload.CanonicalizationVersion,initiator:p.Payload.Provenance.Initiator,
		trigger:p.Payload.Provenance,requestedBy:command.RequestedBy,correlationRef:command.CorrelationRef,
		idempotencyKey:command.IdempotencyKey,requestDigest:digest,state:RunQueued,version:1,
		createdAt:created,updatedAt:created,expiresAt:p.Payload.Expiry.CommitExpiresAt,
	}
	steps:=make([]Step,0,len(p.Payload.Operation.Actions))
	for i,action:=range p.Payload.Operation.Actions {
		id,e:=s.newID(); if e!=nil { return CreateRunReceipt{},ErrUnavailable }
		identity:=p.Payload.Identities[0]
		identityRef:=identity.CredentialBindingRef
		if identity.Kind==plan.IdentityBindingLocalUser { identityRef=identity.LocalUserID }
		identityDigest:=Digest([]byteDigest(identity))
		steps=append(steps,Step{
			id:StepID(id),owner:p.Owner,runID:run.id,ordinal:uint32(i),
			actionID:action.Action.ID,actionVersion:action.Action.Version,inputDigest:Digest(action.InputDigest),
			targetBindingRef:p.Payload.Target.SnapshotRef,targetBindingDigest:Digest(p.Payload.Target.SnapshotDigest),
			identityBindingRef:identityRef,identityBindingDigest:identityDigest,
			state:StepPending,version:1,createdAt:created,updatedAt:created,
		})
		run.stepIDs=append(run.stepIDs,StepID(id))
	}
	manifest,err:=stepManifestDigest(steps); if err!=nil { return CreateRunReceipt{},err }
	run.manifestDigest=manifest
	request:=CreateRunRequest{Plan:p,RequestedBy:command.RequestedBy,IdempotencyKey:command.IdempotencyKey,
		CorrelationRef:command.CorrelationRef,RequestDigest:digest,Run:run,Steps:steps,ManifestDigest:manifest}
	if err:=request.Validate(); err!=nil { return CreateRunReceipt{},err }
	return s.runs.CreateRun(ctx,request)
}

type createRunDigestEnvelope struct {
	Domain string `json:"domain"`
	Version uint32 `json:"version"`
	Algorithm string `json:"algorithm"`
	Owner OwnerScope `json:"owner"`
	PlanID string `json:"plan_id"`
	PlanDigest string `json:"plan_digest"`
	Requester plan.ActorRef `json:"requester"`
	TriggerKind string `json:"trigger_kind"`
	TriggerRef string `json:"trigger_ref,omitempty"`
	CorrelationRef string `json:"correlation_ref,omitempty"`
}
func createRunRequestDigest(c CreateRunCommand,p plan.Plan) (Digest,error) {
	envelope:=createRunDigestEnvelope{Domain:"kubron.run.create",Version:CanonicalizationVersion,
		Algorithm:DigestAlgorithm,Owner:c.Owner,PlanID:p.ID,PlanDigest:p.Digest,Requester:c.RequestedBy,
		TriggerKind:p.Payload.Provenance.TriggerKind,TriggerRef:p.Payload.Provenance.TriggerRef,
		CorrelationRef:c.CorrelationRef}
	body,err:=json.Marshal(envelope); if err!=nil { return "",fmt.Errorf("%w: create digest",ErrInvalid) }
	sum:=sha256.Sum256(append([]byte("kubron.run.create.v1\x00"),body...))
	return Digest("sha256:"+hex.EncodeToString(sum[:])),nil
}
func stepManifestDigest(steps []Step) (Digest,error) {
	type item struct { ID string; Ordinal uint32; ActionID string; ActionVersion uint64; InputDigest Digest; TargetRef string; TargetDigest Digest; IdentityRef string; IdentityDigest Digest }
	items:=make([]item,len(steps))
	for i,s:=range steps { items[i]=item{string(s.id),s.ordinal,s.actionID,s.actionVersion,s.inputDigest,s.targetBindingRef,s.targetBindingDigest,s.identityBindingRef,s.identityBindingDigest} }
	body,err:=json.Marshal(items); if err!=nil { return "",ErrInvalid }
	sum:=sha256.Sum256(append([]byte("kubron.run.step-manifest.v1\x00"),body...))
	return Digest("sha256:"+hex.EncodeToString(sum[:])),nil
}
func byteDigest(v any) []byte {
	b,_:=json.Marshal(v)
	sum:=sha256.Sum256(b)
	return []byte("sha256:"+hex.EncodeToString(sum[:]))
}
func mapPlanError(err error) error {
	switch {
	case err==nil: return nil
	case err==plan.ErrNotFound: return ErrNotFound
	case err==plan.ErrForbidden: return ErrForbidden
	case err==plan.ErrUnavailable: return ErrUnavailable
	default: return fmt.Errorf("%w: plan source",ErrPlanMismatch)
	}
}
