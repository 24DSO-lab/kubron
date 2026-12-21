// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/jackc/pgx/v5"
)

// runReadQuerier is the read surface shared by pgx.Tx and the pool, so one validation
// implementation serves transactional writers and public readers alike.
type runReadQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// integrityErr is ErrUnavailable with the name of the failed integrity check, so a
// refused read is diagnosable without exposing record contents.
func integrityErr(check string) error {
	return fmt.Errorf("%w: run integrity check %s", runDomain.ErrUnavailable, check)
}

// manualRunTriggerKinds are the only committed-Plan trigger kinds from which the
// manual Phase 5 CreateRunService creates a Run (internal/run/service.go refuses every
// other kind). A Run whose committed Plan names any other trigger kind can only be a
// rollout-bound Run, so an unbound one is corruption rather than an "ordinary" Run.
// This is the authoritative, immutable (Plan-digest-covered) discriminator; it never
// depends on what a caller passes or on fields that a writer could remove from a Run.
var manualRunTriggerKinds = map[string]struct{}{"user": {}, "manual": {}, "api": {}}

// runPlanContext is the immutable authority a Run is validated against: its committed
// Plan and, when the Plan carries one, the verified immutable TargetSnapshot.
type runPlanContext struct {
	committed plan.Plan
	snapshot  *target.TargetSnapshot
}

// loadRunPlanContext loads and verifies the committed Plan of run (owner, ID, digest,
// provenance, schema version) and, if the Plan references a TargetSnapshot, the
// snapshot (owner, group identity, canonical digest). Both rows are immutable.
func loadRunPlanContext(ctx context.Context, q runReadQuerier, run runDomain.Run) (runPlanContext, error) {
	var planRaw []byte
	if err := q.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`,
		run.Owner().OrganizationID, string(run.Owner().Kind), run.Owner().TeamID, run.PlanID()).Scan(&planRaw); err != nil {
		return runPlanContext{}, integrityErr("v1")
	}
	committed, err := decodePlan(planRaw)
	if err != nil || !committed.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerKind(run.Owner().Kind), OrganizationID: run.Owner().OrganizationID, TeamID: run.Owner().TeamID}) ||
		committed.ID != run.PlanID() || committed.Digest != string(run.PlanDigest()) {
		return runPlanContext{}, integrityErr("v2")
	}
	provenance, runProvenance := committed.Payload.Provenance, run.Trigger()
	if run.PlanSchemaVersion() != committed.Payload.CanonicalizationVersion ||
		runProvenance.Initiator != provenance.Initiator || runProvenance.TriggerKind != provenance.TriggerKind ||
		runProvenance.TriggerRef != provenance.TriggerRef || !runProvenance.CreatedAt.Equal(provenance.CreatedAt) ||
		run.Initiator() != provenance.Initiator {
		return runPlanContext{}, integrityErr("v3")
	}
	pc := runPlanContext{committed: committed}
	if committed.Payload.Target.SnapshotRef == "" {
		return pc, nil
	}
	var snapshotRaw []byte
	var groupID, ownerKind, ownerOrg, ownerTeam string
	var groupRevision int64
	if err := q.QueryRow(ctx, `SELECT group_id,group_revision,owner_kind,owner_org_id,owner_team_id,doc FROM target_snapshots WHERE id=$1`,
		committed.Payload.Target.SnapshotRef).Scan(&groupID, &groupRevision, &ownerKind, &ownerOrg, &ownerTeam, &snapshotRaw); err != nil {
		return runPlanContext{}, integrityErr("v4")
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotRaw, &snapshot) || snapshot.Validate() != nil || snapshot.ID != committed.Payload.Target.SnapshotRef ||
		snapshot.GroupID != groupID || int64(snapshot.GroupRevision) != groupRevision ||
		snapshot.GroupID != committed.Payload.Target.TargetGroupID || snapshot.GroupRevision != committed.Payload.Target.TargetGroupRevision ||
		!ownerMatches(snapshot.Owner, ownerKind, ownerOrg, ownerTeam) {
		return runPlanContext{}, integrityErr("v5")
	}
	canonical, err := json.Marshal(snapshot.Canonical())
	if err != nil || plan.Digest(canonical) != committed.Payload.Target.SnapshotDigest ||
		snapshot.Owner.OrgID != run.Owner().OrganizationID || string(snapshot.Owner.Kind) != string(run.Owner().Kind) || snapshot.Owner.TeamID != run.Owner().TeamID {
		return runPlanContext{}, integrityErr("v6")
	}
	pc.snapshot = &snapshot
	return pc, nil
}

// validateStepAgainstPlan checks, for every Run (ordinary or rollout-bound), that a Step
// is exactly the committed Plan's Action at its ordinal: Action ID/version, input
// digest, TargetSnapshot reference/digest and the credential identity binding.
func validateStepAgainstPlan(pc runPlanContext, run runDomain.Run, step runDomain.Step) (plan.ActionInput, error) {
	actions := pc.committed.Payload.Operation.Actions
	if step.Ordinal() >= uint32(len(actions)) || step.RunID() != run.ID() || !step.Owner().Equal(run.Owner()) {
		return plan.ActionInput{}, integrityErr("v7")
	}
	action := actions[step.Ordinal()]
	if step.ActionID() != action.Action.ID || step.ActionVersion() != action.Action.Version ||
		step.InputDigest() != runDomain.Digest(action.InputDigest) ||
		step.TargetBindingRef() != pc.committed.Payload.Target.SnapshotRef ||
		string(step.TargetBindingDigest()) != pc.committed.Payload.Target.SnapshotDigest ||
		validateCommittedStepIdentity(pc.committed, action, step) != nil {
		return plan.ActionInput{}, integrityErr("v8")
	}
	return action, nil
}

// validateStepRolloutBinding validates the durable Rollout Binding of one Step against
// the Run scope/revision, the committed Plan Action and the immutable TargetSnapshot
// (all eight TargetIdentity fields, exactly one snapshot match).
func validateStepRolloutBinding(pc runPlanContext, run runDomain.Run, step runDomain.Step, action plan.ActionInput) (*autonomy.RolloutBinding, error) {
	scope, revision, runBound := run.RolloutBinding()
	binding, stepBound := step.RolloutBinding()
	if !runBound || !stepBound || scope.Validate() != nil || revision == 0 ||
		binding.Validate() != nil || binding.Scope != scope || binding.Revision != revision ||
		binding.PlanDigest != string(run.PlanDigest()) || binding.StepID != string(step.ID()) ||
		binding.Action.ID != step.ActionID() || binding.Action.Version != step.ActionVersion() ||
		binding.Target.ClusterID != scope.ClusterID || scope.OrganizationID != run.Owner().OrganizationID ||
		binding.TargetBindingRef != step.TargetBindingRef() ||
		binding.TargetBindingDigest != string(step.TargetBindingDigest()) ||
		binding.IdentityBindingRef != step.IdentityBindingRef() ||
		binding.IdentityBindingDigest != string(step.IdentityBindingDigest()) {
		return nil, integrityErr("v9")
	}
	if action.Action.ID != binding.Action.ID || action.Action.Version != binding.Action.Version ||
		pc.committed.Payload.Target.SnapshotRef != binding.TargetBindingRef ||
		pc.committed.Payload.Target.SnapshotDigest != binding.TargetBindingDigest ||
		pc.snapshot == nil {
		return nil, integrityErr("v10")
	}
	if !actionTargetFieldsMatch(action, binding.Target.ClusterID, binding.Target.APIGroup, binding.Target.APIVersion,
		binding.Target.Kind, binding.Target.APIResource, binding.Target.Namespace, binding.Target.Name, binding.Target.UID) {
		return nil, integrityErr("v11")
	}
	matches, selectedMatches := 0, 0
	for _, resolved := range pc.snapshot.Targets {
		identity := resolved.Identity
		if identity.ClusterID == step.ClusterID() && actionTargetFieldsMatch(action, identity.ClusterID, identity.Group, identity.Version,
			identity.Kind, identity.Resource, identity.Namespace, identity.Name, identity.UID) {
			selectedMatches++
			if identity.ClusterID == binding.Target.ClusterID && identity.Group == binding.Target.APIGroup &&
				identity.Version == binding.Target.APIVersion && identity.Kind == binding.Target.Kind &&
				identity.Resource == binding.Target.APIResource && identity.Namespace == binding.Target.Namespace &&
				identity.Name == binding.Target.Name && identity.UID == binding.Target.UID {
				matches++
			}
		}
	}
	if matches != 1 || selectedMatches != 1 {
		return nil, integrityErr("v12")
	}
	return &binding, nil
}

// rolloutBindingRequired reports whether the Run is rollout-bound by authoritative
// evidence: a Run binding, any Step binding, or a committed Plan whose trigger kind can
// not originate from the manual Phase 5 flow. A nil caller-supplied binding is never an
// input to this decision.
func rolloutBindingRequired(pc runPlanContext, run runDomain.Run, steps []runDomain.Step) bool {
	if _, _, bound := run.RolloutBinding(); bound {
		return true
	}
	for _, step := range steps {
		if _, bound := step.RolloutBinding(); bound {
			return true
		}
	}
	// Autonomous Plans may intentionally omit rollout provenance: the
	// AutonomousRunService binds rollout evidence only when the immutable Plan
	// carries an explicit Rollout revision. Treating every non-manual trigger as
	// rollout-bound made valid non-rollout Autonomous Runs fail v9 before their
	// atomic Run/Budget creation could commit. The Plan is the authority here;
	// any partial Run/Step binding above still forces full validation.
	if pc.committed.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous &&
		pc.committed.Payload.Autonomous != nil && pc.committed.Payload.Autonomous.Rollout == nil {
		return false
	}
	_, manual := manualRunTriggerKinds[pc.committed.Payload.Provenance.TriggerKind]
	return !manual
}

// validateRunSnapshots is the single cross-record consistency check for a Run and its
// complete Step set. Every loader that hands a Run, Step, receipt or restored state to
// a caller must pass through it, inside the same transaction that reads the returned
// rows. It verifies, in order: the Step manifest digest; the committed Plan (owner, ID,
// digest, provenance, schema version) and the immutable TargetSnapshot; the Step set
// itself (dense ordinals, unique IDs, one Step per Plan Action); for every Step its exact
// correspondence with the Plan Action (ID/version/input digest/target ref and
// digest/credential identity); and, when the Run is rollout-bound by authoritative
// evidence, a complete valid Rollout Binding on the Run and on every Step including all
// eight TargetIdentity fields. Ordinary Phase 5 Runs (manual trigger kind, no binding
// fields anywhere) pass the same Plan checks and are never required to carry a binding.
// Any partial or contradictory state yields an error, never an object.
func validateRunSnapshots(ctx context.Context, q runReadQuerier, run runDomain.Run, steps []runDomain.Step) error {
	_, _, err := verifyRunSnapshots(ctx, q, run, steps)
	return err
}

// verifyRunSnapshots is validateRunSnapshots that also returns the verified Plan
// context and the authoritative rollout-bound decision it was made with, so callers that
// need one Step's binding derive it from the same verified, complete Step set instead of
// re-deciding "ordinary Phase 5" from a single Step.
func verifyRunSnapshots(ctx context.Context, q runReadQuerier, run runDomain.Run, steps []runDomain.Step) (runPlanContext, bool, error) {
	if err := validateRunManifest(run, steps); err != nil {
		return runPlanContext{}, false, err
	}
	pc, err := loadRunPlanContext(ctx, q, run)
	if err != nil {
		return runPlanContext{}, false, err
	}
	if len(steps) != len(pc.committed.Payload.Operation.Actions) {
		return runPlanContext{}, false, integrityErr("v13")
	}
	seen := make(map[runDomain.StepID]struct{}, len(steps))
	for i, step := range steps {
		if _, dup := seen[step.ID()]; dup || step.Ordinal() != uint32(i) {
			return runPlanContext{}, false, integrityErr("v14")
		}
		seen[step.ID()] = struct{}{}
	}
	required := rolloutBindingRequired(pc, run, steps)
	for _, step := range steps {
		action, err := validateStepAgainstPlan(pc, run, step)
		if err != nil {
			return runPlanContext{}, false, err
		}
		if required {
			if _, err := validateStepRolloutBinding(pc, run, step, action); err != nil {
				return runPlanContext{}, false, err
			}
		}
	}
	return pc, required, nil
}

// validateDurableRolloutBinding returns the validated Rollout Binding of one Step of a
// Run, or nil only when the authoritative evidence over the COMPLETE Step set says the
// Run is an ordinary Phase 5 Run. steps must be the Run's full Step set, read in the
// same transaction (and, for writers, under the Run → Steps row locks): a binding on any
// sibling Step, on the Run, or a non-manual committed Plan trigger kind makes the Run
// rollout-bound, and then every Step and the Run must carry a complete, mutually
// consistent binding. Deciding from the selected Step alone would let a Run with one
// binding stripped (and its manifest recomputed) pass as ordinary.
func validateDurableRolloutBinding(ctx context.Context, q runReadQuerier, run runDomain.Run, steps []runDomain.Step, stepID runDomain.StepID) (*autonomy.RolloutBinding, error) {
	pc, required, err := verifyRunSnapshots(ctx, q, run, steps)
	if err != nil {
		return nil, err
	}
	for _, step := range steps {
		if step.ID() != stepID {
			continue
		}
		if !required {
			return nil, nil
		}
		binding, bindErr := validateStepRolloutBinding(pc, run, step, pc.committed.Payload.Operation.Actions[step.Ordinal()])
		if bindErr != nil {
			return nil, bindErr
		}
		return binding, nil
	}
	return nil, integrityErr("v15")
}

// sameStepIdentity compares every immutable field of two Step snapshots, including the
// durable Rollout Binding.
func sameStepIdentity(a, b runDomain.Step) bool {
	ab, aBound := a.RolloutBinding()
	bb, bBound := b.RolloutBinding()
	return a.ID() == b.ID() && a.RunID() == b.RunID() && a.Owner().Equal(b.Owner()) && a.Ordinal() == b.Ordinal() &&
		a.ActionID() == b.ActionID() && a.ActionVersion() == b.ActionVersion() && a.InputDigest() == b.InputDigest() &&
		a.TargetBindingRef() == b.TargetBindingRef() && a.TargetBindingDigest() == b.TargetBindingDigest() &&
		a.ClusterID() == b.ClusterID() && a.IdentityBindingRef() == b.IdentityBindingRef() &&
		a.IdentityBindingDigest() == b.IdentityBindingDigest() && aBound == bBound && ab == bb
}

// sameRunIdentity compares every immutable field of two Run snapshots.
func sameRunIdentity(a, b runDomain.Run) bool {
	as, ar, aBound := a.RolloutBinding()
	bs, br, bBound := b.RolloutBinding()
	return a.ID() == b.ID() && a.Owner().Equal(b.Owner()) && a.PlanID() == b.PlanID() && a.PlanDigest() == b.PlanDigest() &&
		a.ManifestDigest() == b.ManifestDigest() && a.IdempotencyKey() == b.IdempotencyKey() &&
		a.RequestDigest() == b.RequestDigest() && aBound == bBound && as == bs && ar == br
}

// verifyStepReplayTx is the only way a command receipt that carries a Step may be
// returned. The stored receipt is a historical acknowledgement, never evidence of the
// current state or of any authorization. Under Run and Step row locks taken in the
// canonical order (Run → Steps) in tx, it revalidates the complete current Run (Plan,
// TargetSnapshot, Action, TargetIdentity, Rollout Binding), checks that the receipt's
// Step is the same durable Step, and returns the Step read under those locks.
//
// exact requires the current Step to still be at the receipt's version, state and
// attempt (always used for ClaimStep and for every rollout-bound Step); a receipt for a
// Step that has moved on is then ErrVersionConflict, never a stale Step. When exact is
// false, only a Step that moved forward monotonically is accepted.
func (r *RunRepository) verifyStepReplayTx(ctx context.Context, tx pgx.Tx, owner runDomain.OwnerScope, stored runDomain.Step, exact bool) (runDomain.Step, error) {
	if !stored.Owner().Equal(owner) {
		return runDomain.Step{}, runDomain.ErrUnavailable
	}
	run, steps, err := r.lockValidatedRun(ctx, tx, owner, stored.RunID())
	if err != nil {
		return runDomain.Step{}, err
	}
	var current runDomain.Step
	found := false
	for _, candidate := range steps {
		if candidate.ID() == stored.ID() {
			current, found = candidate, true
			break
		}
	}
	if !found || !sameStepIdentity(current, stored) {
		return runDomain.Step{}, runDomain.ErrUnavailable
	}
	_, boundStep := current.RolloutBinding()
	_, _, boundRun := run.RolloutBinding()
	if exact || boundStep || boundRun {
		if current.Version() != stored.Version() || current.State() != stored.State() || current.Attempt() != stored.Attempt() ||
			current.Lease().Owner() != stored.Lease().Owner() || current.Lease().FencingToken() != stored.Lease().FencingToken() ||
			current.DispatchCommitted() != stored.DispatchCommitted() {
			return runDomain.Step{}, runDomain.ErrVersionConflict
		}
		return current, nil
	}
	if current.Version() < stored.Version() || current.Attempt() < stored.Attempt() {
		return runDomain.Step{}, runDomain.ErrUnavailable
	}
	return stored, nil
}

// verifyRunReplayTx is the Run-receipt counterpart of verifyStepReplayTx.
func (r *RunRepository) verifyRunReplayTx(ctx context.Context, tx pgx.Tx, owner runDomain.OwnerScope, stored runDomain.Run) (runDomain.Run, error) {
	if !stored.Owner().Equal(owner) {
		return runDomain.Run{}, runDomain.ErrUnavailable
	}
	current, _, err := r.lockValidatedRun(ctx, tx, owner, stored.ID())
	if err != nil {
		return runDomain.Run{}, err
	}
	if !sameRunIdentity(current, stored) {
		return runDomain.Run{}, runDomain.ErrUnavailable
	}
	_, _, bound := current.RolloutBinding()
	if bound {
		if current.Version() != stored.Version() || current.State() != stored.State() {
			return runDomain.Run{}, runDomain.ErrVersionConflict
		}
		return current, nil
	}
	if current.Version() < stored.Version() {
		return runDomain.Run{}, runDomain.ErrUnavailable
	}
	return stored, nil
}

// lockValidatedRun takes the Run row and then every Step row FOR UPDATE (canonical
// Run → Step order) in tx and validates the complete state. The locks pin every read
// returned to the caller until tx ends, so validation and the returned data are one
// consistent state even inside a caller-owned READ COMMITTED transaction. The Plan and
// TargetSnapshot rows read by the validation are immutable.
func (r *RunRepository) lockValidatedRun(ctx context.Context, tx pgx.Tx, owner runDomain.OwnerScope, runID runDomain.RunID) (runDomain.Run, []runDomain.Step, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, runOwnerKey(owner), string(runID)).Scan(&raw); err != nil {
		return runDomain.Run{}, nil, mapRunDBError(err)
	}
	run, err := decodeRun(raw)
	if err != nil {
		return runDomain.Run{}, nil, err
	}
	if err = checkRunScope(run, owner, runID); err != nil {
		return runDomain.Run{}, nil, err
	}
	steps, err := r.loadRunStepsForUpdate(ctx, tx, owner, runID)
	if err != nil {
		return runDomain.Run{}, nil, err
	}
	if err = validateRunSnapshots(ctx, tx, run, steps); err != nil {
		return runDomain.Run{}, nil, err
	}
	return run, steps, nil
}
