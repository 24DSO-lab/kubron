// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/jackc/pgx/v5"
)

// RunRepository is the PostgreSQL implementation of the durable Run/Step ports.
// It shares Store.pool and uses PostgreSQL time and row locks for every lease decision.
const maxRunLeaseDuration = runDomain.MaxLeaseDuration

type RunRepository struct{ s *Store }

var _ runDomain.RunRepository = (*RunRepository)(nil)
var _ runDomain.StepRepository = (*RunRepository)(nil)
var _ runDomain.RecoveryRepository = (*RunRepository)(nil)

func (s *Store) RunRepository() (*RunRepository, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNotInitialized
	}
	return &RunRepository{s: s}, nil
}

func runOwnerKey(o runDomain.OwnerScope) string {
	if o.Kind == "team" {
		return "team|" + o.OrganizationID + "|" + o.TeamID
	}
	return "organization|" + o.OrganizationID
}
func runOwnerArgs(o runDomain.OwnerScope) (string, string, string, string) {
	team := o.TeamID
	return string(o.Kind), o.OrganizationID, team, runOwnerKey(o)
}
func encodeRun(r runDomain.Run) ([]byte, error)   { return json.Marshal(r.Snapshot()) }
func encodeStep(s runDomain.Step) ([]byte, error) { return json.Marshal(s.Snapshot()) }
func decodeRun(b []byte) (runDomain.Run, error) {
	var snap runDomain.RunSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return runDomain.Run{}, runDomain.ErrUnavailable
	}
	r, err := runDomain.RestoreRun(snap)
	if err != nil {
		return runDomain.Run{}, runDomain.ErrUnavailable
	}
	return r, nil
}
func decodeStep(b []byte) (runDomain.Step, error) {
	var snap runDomain.StepSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return runDomain.Step{}, runDomain.ErrUnavailable
	}
	s, err := runDomain.RestoreStep(snap)
	if err != nil {
		return runDomain.Step{}, runDomain.ErrUnavailable
	}
	return s, nil
}
func validateRunManifest(run runDomain.Run, steps []runDomain.Step) error {
	ids := run.StepIDs()
	if len(ids) == 0 || len(ids) != len(steps) {
		return runDomain.ErrPlanMismatch
	}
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
			InputDigest    runDomain.Digest
			TargetRef      string
			TargetDigest   runDomain.Digest
			ClusterID      string
			IdentityRef    string
			IdentityDigest runDomain.Digest
		}
		items := make([]legacyItem, len(steps))
		for i, step := range steps {
			if step.ID() != ids[i] || step.RunID() != run.ID() || !step.Owner().Equal(run.Owner()) || step.Ordinal() != uint32(i) {
				return runDomain.ErrPlanMismatch
			}
			items[i] = legacyItem{string(step.ID()), step.Ordinal(), step.ActionID(), step.ActionVersion(), step.InputDigest(),
				step.TargetBindingRef(), step.TargetBindingDigest(), step.ClusterID(), step.IdentityBindingRef(), step.IdentityBindingDigest()}
		}
		body, err := json.Marshal(items)
		if err != nil {
			return runDomain.ErrUnavailable
		}
		sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
		if run.ManifestDigest() != runDomain.Digest("sha256:"+hex.EncodeToString(sum[:])) {
			return runDomain.ErrPlanMismatch
		}
		return nil
	}
	type item struct {
		ID             string
		Ordinal        uint32
		ActionID       string
		ActionVersion  uint64
		InputDigest    runDomain.Digest
		TargetRef      string
		TargetDigest   runDomain.Digest
		ClusterID      string
		IdentityRef    string
		IdentityDigest runDomain.Digest
		RolloutBinding *autonomy.RolloutBinding
	}
	items := make([]item, len(steps))
	for i, step := range steps {
		if step.ID() != ids[i] || step.RunID() != run.ID() || !step.Owner().Equal(run.Owner()) || step.Ordinal() != uint32(i) {
			return runDomain.ErrPlanMismatch
		}
		rolloutBinding, _ := step.RolloutBinding()
		var rolloutBindingPtr *autonomy.RolloutBinding
		if rolloutBinding.StepID != "" {
			rolloutBindingPtr = &rolloutBinding
		}
		items[i] = item{string(step.ID()), step.Ordinal(), step.ActionID(), step.ActionVersion(), step.InputDigest(), step.TargetBindingRef(), step.TargetBindingDigest(), step.ClusterID(), step.IdentityBindingRef(), step.IdentityBindingDigest(), rolloutBindingPtr}
	}
	body, err := json.Marshal(items)
	if err != nil {
		return runDomain.ErrUnavailable
	}
	sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
	if run.ManifestDigest() != runDomain.Digest("sha256:"+hex.EncodeToString(sum[:])) {
		return runDomain.ErrPlanMismatch
	}
	return nil
}

func checkRunScope(v runDomain.Run, owner runDomain.OwnerScope, id runDomain.RunID) error {
	if !v.Owner().Equal(owner) || v.ID() != id {
		return runDomain.ErrUnavailable
	}
	return nil
}
func checkStepScope(v runDomain.Step, owner runDomain.OwnerScope, id runDomain.StepID, runID runDomain.RunID) error {
	if !v.Owner().Equal(owner) || v.ID() != id || (runID != "" && v.RunID() != runID) {
		return runDomain.ErrUnavailable
	}
	return nil
}

func actionTargetFieldsMatch(action plan.ActionInput, clusterID, apiGroup, apiVersion, kind, resource, namespace, name, uid string) bool {
	var inputs map[string]any
	if len(action.CanonicalInputs) == 0 || json.Unmarshal(action.CanonicalInputs, &inputs) != nil {
		return false
	}
	fields := inputs
	if nested, ok := inputs["target"].(map[string]any); ok {
		merged := make(map[string]any, len(inputs)+len(nested))
		for k, v := range inputs {
			merged[k] = v
		}
		for k, v := range nested {
			merged[k] = v
		}
		fields = merged
	}
	read := func(keys ...string) (string, bool) {
		for _, key := range keys {
			if value, exists := fields[key]; exists {
				text, ok := value.(string)
				if !ok {
					return "", false
				}
				if text != "" {
					return text, true
				}
			}
		}
		return "", true
	}
	checks := []struct {
		expected string
		keys     []string
	}{
		{clusterID, []string{"cluster_id", "clusterId"}},
		{apiGroup, []string{"api_group", "apiGroup", "group"}},
		{apiVersion, []string{"api_version", "apiVersion", "version"}},
		{kind, []string{"kind"}},
		{resource, []string{"api_resource", "apiResource", "resource"}},
		{namespace, []string{"namespace"}},
		{name, []string{"name"}},
		{uid, []string{"uid"}},
	}
	for _, check := range checks {
		actual, valid := read(check.keys...)
		if !valid || (actual != "" && actual != check.expected) {
			return false
		}
	}
	return true
}

func validateCommittedStepIdentity(p plan.Plan, action plan.ActionInput, step runDomain.Step) error {
	var input map[string]any
	if len(action.CanonicalInputs) > 0 {
		if err := json.Unmarshal(action.CanonicalInputs, &input); err != nil {
			return runDomain.ErrUnavailable
		}
	}
	clusterID, _ := input["cluster_id"].(string)
	if clusterID == "" {
		clusterID, _ = input["clusterId"].(string)
	}
	if clusterID == "" {
		if targetInput, ok := input["target"].(map[string]any); ok {
			clusterID, _ = targetInput["cluster_id"].(string)
			if clusterID == "" {
				clusterID, _ = targetInput["clusterId"].(string)
			}
		}
	}
	var identity plan.IdentityBinding
	found := false
	if len(p.Payload.Identities) == 1 {
		identity = p.Payload.Identities[0]
		if clusterID != "" && identity.ClusterID != clusterID {
			return runDomain.ErrUnavailable
		}
		found = true
	} else if clusterID != "" {
		for _, candidate := range p.Payload.Identities {
			if candidate.ClusterID == clusterID {
				identity, found = candidate, true
				break
			}
		}
	}
	if !found {
		return runDomain.ErrUnavailable
	}
	identityRef := identity.CredentialBindingRef
	if identity.Kind == plan.IdentityBindingLocalUser {
		identityRef = identity.LocalUserID
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return runDomain.ErrUnavailable
	}
	sum := sha256.Sum256(raw)
	identityDigest := runDomain.Digest("sha256:" + hex.EncodeToString(sum[:]))
	if step.IdentityBindingRef() != identityRef || step.IdentityBindingDigest() != identityDigest {
		return runDomain.ErrUnavailable
	}
	return nil
}

// runReadQuerier is the read surface shared by pgx.Tx and the pool, so one validation
// implementation serves transactional writers and public readers alike.
type runReadQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// validateRunSnapshots is the single cross-snapshot consistency check for a Run and
// its complete Step set. Every loader that hands a Run or Step to a caller must pass
// through it: the Step manifest digest, then, per Step, the Rollout Binding against
// the Run scope/revision, the committed Plan (digest, Action, input digest, Target
// snapshot reference and digest) and the immutable TargetSnapshot. Ordinary Phase 5
// Runs (no Run binding and no Step binding) pass after the manifest check only.
// A partial or contradictory binding always yields an error, never an object.
func validateRunSnapshots(ctx context.Context, q runReadQuerier, run runDomain.Run, steps []runDomain.Step) error {
	if err := validateRunManifest(run, steps); err != nil {
		return err
	}
	for _, step := range steps {
		if _, err := validateDurableRolloutBinding(ctx, q, run, step); err != nil {
			return err
		}
	}
	return nil
}

func validateDurableRolloutBinding(ctx context.Context, tx runReadQuerier, run runDomain.Run, step runDomain.Step) (*autonomy.RolloutBinding, error) {
	scope, revision, runBound := run.RolloutBinding()
	binding, stepBound := step.RolloutBinding()
	if !runBound && !stepBound {
		return nil, nil
	}
	if !runBound || !stepBound || scope.Validate() != nil || revision == 0 ||
		binding.Validate() != nil || binding.Scope != scope || binding.Revision != revision ||
		binding.PlanDigest != string(run.PlanDigest()) || binding.StepID != string(step.ID()) ||
		binding.Action.ID != step.ActionID() || binding.Action.Version != step.ActionVersion() ||
		binding.Target.ClusterID != scope.ClusterID ||
		binding.TargetBindingRef != step.TargetBindingRef() ||
		binding.TargetBindingDigest != string(step.TargetBindingDigest()) ||
		binding.IdentityBindingRef != step.IdentityBindingRef() ||
		binding.IdentityBindingDigest != string(step.IdentityBindingDigest()) {
		return nil, runDomain.ErrUnavailable
	}
	var planRaw []byte
	if err := tx.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`,
		run.Owner().OrganizationID, string(run.Owner().Kind), run.Owner().TeamID, run.PlanID()).Scan(&planRaw); err != nil {
		return nil, runDomain.ErrUnavailable
	}
	committed, err := decodePlan(planRaw)
	if err != nil || !committed.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerKind(run.Owner().Kind), OrganizationID: run.Owner().OrganizationID, TeamID: run.Owner().TeamID}) ||
		committed.ID != run.PlanID() || committed.Digest != string(run.PlanDigest()) ||
		step.Ordinal() >= uint32(len(committed.Payload.Operation.Actions)) {
		return nil, runDomain.ErrUnavailable
	}
	action := committed.Payload.Operation.Actions[step.Ordinal()]
	if action.Action.ID != binding.Action.ID || action.Action.Version != binding.Action.Version ||
		runDomain.Digest(action.InputDigest) != step.InputDigest() ||
		committed.Payload.Target.SnapshotRef != binding.TargetBindingRef ||
		committed.Payload.Target.SnapshotDigest != binding.TargetBindingDigest {
		return nil, runDomain.ErrUnavailable
	}
	if !actionTargetFieldsMatch(action, binding.Target.ClusterID, binding.Target.APIGroup, binding.Target.APIVersion,
		binding.Target.Kind, binding.Target.APIResource, binding.Target.Namespace, binding.Target.Name, binding.Target.UID) {
		return nil, runDomain.ErrUnavailable
	}
	if validateCommittedStepIdentity(committed, action, step) != nil {
		return nil, runDomain.ErrUnavailable
	}
	var snapshotRaw []byte
	var snapshotGroupID, snapshotOwnerKind, snapshotOwnerOrg, snapshotOwnerTeam string
	var snapshotGroupRevision int64
	if err := tx.QueryRow(ctx, `SELECT group_id,group_revision,owner_kind,owner_org_id,owner_team_id,doc FROM target_snapshots WHERE id=$1`, committed.Payload.Target.SnapshotRef).Scan(&snapshotGroupID, &snapshotGroupRevision, &snapshotOwnerKind, &snapshotOwnerOrg, &snapshotOwnerTeam, &snapshotRaw); err != nil {
		return nil, runDomain.ErrUnavailable
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotRaw, &snapshot) || snapshot.Validate() != nil || snapshot.ID != committed.Payload.Target.SnapshotRef ||
		snapshot.GroupID != snapshotGroupID || int64(snapshot.GroupRevision) != snapshotGroupRevision ||
		snapshot.GroupID != committed.Payload.Target.TargetGroupID || snapshot.GroupRevision != committed.Payload.Target.TargetGroupRevision ||
		!ownerMatches(snapshot.Owner, snapshotOwnerKind, snapshotOwnerOrg, snapshotOwnerTeam) {
		return nil, runDomain.ErrUnavailable
	}
	canonical, err := json.Marshal(snapshot.Canonical())
	if err != nil || plan.Digest(canonical) != committed.Payload.Target.SnapshotDigest ||
		snapshot.Owner.OrgID != run.Owner().OrganizationID || string(snapshot.Owner.Kind) != string(run.Owner().Kind) || snapshot.Owner.TeamID != run.Owner().TeamID {
		return nil, runDomain.ErrUnavailable
	}
	matches, selectedMatches := 0, 0
	for _, resolved := range snapshot.Targets {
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
		return nil, runDomain.ErrUnavailable
	}
	return &binding, nil
}

// resolveDurableRolloutBinding reads the immutable Run/Step provenance before taking
// the rollout lock. The caller revalidates the locked snapshots before writing. A nil
// caller argument is deliberately not interpreted as evidence that the Run is ordinary.
func (r *RunRepository) resolveDurableRolloutBinding(ctx context.Context, tx pgx.Tx, owner runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID) (runDomain.Run, runDomain.Step, *autonomy.RolloutBinding, error) {
	k := runOwnerKey(owner)
	var runRaw, stepRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2`, k, string(runID)).Scan(&runRaw); err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, mapRunDBError(err)
	}
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND step_id=$3`, k, string(runID), string(stepID)).Scan(&stepRaw); err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, mapRunDBError(err)
	}
	run, err := decodeRun(runRaw)
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, err
	}
	step, err := decodeStep(stepRaw)
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, err
	}
	if checkRunScope(run, owner, runID) != nil || checkStepScope(step, owner, stepID, runID) != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
	}
	// Verify the immutable Step manifest before deciding that a nil binding means
	// ordinary Phase 5. Removing both Run and Step rollout fields without updating
	// the original manifest digest is therefore corruption, not an ordinary Run.
	rows, err := tx.Query(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 ORDER BY ordinal`, k, string(runID))
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
	}
	var manifestSteps []runDomain.Step
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			rows.Close()
			return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
		}
		decoded, decodeErr := decodeStep(raw)
		if decodeErr != nil {
			rows.Close()
			return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
		}
		manifestSteps = append(manifestSteps, decoded)
	}
	rows.Close()
	if rows.Err() != nil || validateRunManifest(run, manifestSteps) != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
	}
	binding, err := validateDurableRolloutBinding(ctx, tx, run, step)
	return run, step, binding, err
}

func mapRunDBError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return runDomain.ErrNotFound
	}
	if isUnique(err) {
		return runDomain.ErrIdempotencyConflict
	}
	return fmt.Errorf("%w: %v", runDomain.ErrUnavailable, err)
}
func (r *RunRepository) GetRun(ctx context.Context, o runDomain.OwnerScope, id runDomain.RunID) (runDomain.Run, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil {
		return runDomain.Run{}, runDomain.ErrInvalid
	}
	run, _, err := r.readValidatedRun(ctx, o, id)
	if err != nil {
		return runDomain.Run{}, err
	}
	return run, nil
}

// GetStep never returns a Step on its own authority: the parent Run, the complete
// Step manifest and any Rollout Binding are validated first.
func (r *RunRepository) GetStep(ctx context.Context, o runDomain.OwnerScope, id runDomain.StepID) (runDomain.Step, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil {
		return runDomain.Step{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return runDomain.Step{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var runID string
	if err = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, runOwnerKey(o), string(id)).Scan(&runID); err != nil {
		return runDomain.Step{}, mapRunDBError(err)
	}
	_, steps, err := loadValidatedRun(ctx, tx, o, runDomain.RunID(runID))
	if err != nil {
		return runDomain.Step{}, err
	}
	for _, v := range steps {
		if v.ID() == id {
			if err = checkStepScope(v, o, id, runDomain.RunID(runID)); err != nil {
				return runDomain.Step{}, err
			}
			return v, nil
		}
	}
	return runDomain.Step{}, runDomain.ErrUnavailable
}

// GetAttempt scopes the immutable attempt through its tenant-owned Step.
func (r *RunRepository) GetAttempt(ctx context.Context, o runDomain.OwnerScope, stepID runDomain.StepID, attemptID runDomain.AttemptID) (runDomain.Attempt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || stepID == "" || attemptID == "" {
		return runDomain.Attempt{}, runDomain.ErrInvalid
	}
	var raw []byte
	err := r.s.pool.QueryRow(ctx, `SELECT a.snapshot FROM durable_attempts a JOIN durable_steps s ON s.step_id=a.step_id WHERE s.owner_scope_key=$1 AND s.step_id=$2 AND a.attempt_id=$3`, runOwnerKey(o), string(stepID), string(attemptID)).Scan(&raw)
	if err != nil {
		return runDomain.Attempt{}, mapRunDBError(err)
	}
	var snapshot runDomain.AttemptSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return runDomain.Attempt{}, runDomain.ErrUnavailable
	}
	if snapshot.StepID != stepID || snapshot.ID != attemptID {
		return runDomain.Attempt{}, runDomain.ErrNotFound
	}
	return runDomain.RestoreAttempt(snapshot)
}
func (r *RunRepository) ListRuns(ctx context.Context, o runDomain.OwnerScope, f runDomain.RunFilter, c runDomain.PageCursor, limit int) ([]runDomain.Run, runDomain.PageCursor, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || limit < 1 || limit > 200 {
		return nil, runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	args := []any{runOwnerKey(o)}
	q := `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1`
	n := 2
	if f.PlanID != "" {
		q += fmt.Sprintf(` AND plan_id=$%d`, n)
		args = append(args, f.PlanID)
		n++
	}
	if len(f.States) > 0 {
		q += fmt.Sprintf(` AND state=ANY($%d)`, n)
		states := make([]string, len(f.States))
		for i, v := range f.States {
			states[i] = string(v)
		}
		args = append(args, states)
		n++
	}
	if !f.CreatedAfter.IsZero() {
		q += fmt.Sprintf(` AND created_at >= $%d`, n)
		args = append(args, f.CreatedAfter)
		n++
	}
	if !f.CreatedBefore.IsZero() {
		q += fmt.Sprintf(` AND created_at < $%d`, n)
		args = append(args, f.CreatedBefore)
		n++
	}
	if !c.CreatedAt.IsZero() {
		q += fmt.Sprintf(` AND (created_at,run_id)<($%d,$%d)`, n, n+1)
		args = append(args, c.CreatedAt, string(c.ID))
		n += 2
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC,run_id DESC LIMIT $%d`, n)
	args = append(args, limit+1)
	rows, err := r.s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, runDomain.PageCursor{}, mapRunDBError(err)
	}
	candidates := make([]runDomain.Run, 0, limit+1)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, runDomain.PageCursor{}, mapRunDBError(err)
		}
		v, decodeErr := decodeRun(raw)
		if decodeErr != nil {
			rows.Close()
			return nil, runDomain.PageCursor{}, decodeErr
		}
		if err = checkRunScope(v, o, v.ID()); err != nil {
			rows.Close()
			return nil, runDomain.PageCursor{}, err
		}
		candidates = append(candidates, v)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, runDomain.PageCursor{}, mapRunDBError(rowsErr)
	}
	hasMore := len(candidates) > limit
	if hasMore {
		candidates = candidates[:limit]
	}
	// Release the Run query connection before loading Step manifests. This keeps
	// ListRuns safe with pools configured to a single connection.
	for _, v := range candidates {
		if _, _, validationErr := r.readValidatedRun(ctx, o, v.ID()); validationErr != nil {
			return nil, runDomain.PageCursor{}, runDomain.ErrUnavailable
		}
	}
	var next runDomain.PageCursor
	if hasMore && len(candidates) > 0 {
		last := candidates[len(candidates)-1]
		next = runDomain.PageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID())}
	}
	return candidates, next, nil
}
func (r *RunRepository) ListSteps(ctx context.Context, o runDomain.OwnerScope, runID runDomain.RunID, c runDomain.PageCursor, limit int) ([]runDomain.Step, runDomain.PageCursor, error) {
	if o.Validate() != nil || limit < 1 || limit > 500 {
		return nil, runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	// A page of Steps is only served from a Run whose full Step set is consistent.
	if _, _, err := r.readValidatedRun(ctx, o, runID); err != nil && !errors.Is(err, runDomain.ErrNotFound) {
		return nil, runDomain.PageCursor{}, err
	}
	q := `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND ($3='' OR ordinal > COALESCE((SELECT ordinal FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND step_id=$3),-1)) ORDER BY ordinal LIMIT $4`
	rows, err := r.s.pool.Query(ctx, q, runOwnerKey(o), string(runID), c.ID, limit+1)
	if err != nil {
		return nil, runDomain.PageCursor{}, mapRunDBError(err)
	}
	defer rows.Close()
	out := make([]runDomain.Step, 0, limit)
	var next runDomain.PageCursor
	hasMore := false
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, next, mapRunDBError(err)
		}
		v, e := decodeStep(raw)
		if e != nil {
			return nil, next, e
		}
		if e = checkStepScope(v, o, v.ID(), runID); e != nil {
			return nil, next, e
		}
		if len(out) == limit {
			hasMore = true
			break
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, next, mapRunDBError(err)
	}
	if hasMore && len(out) > 0 {
		last := out[len(out)-1]
		next = runDomain.PageCursor{ID: string(last.ID())}
	}
	return out, next, nil
}
func (r *RunRepository) ResolveCreateRunIdempotency(ctx context.Context, o runDomain.OwnerScope, key runDomain.IdempotencyKey, digest runDomain.Digest) (runDomain.CreateRunReceipt, error) {
	var raw []byte
	err := r.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND idempotency_key=$2`, runOwnerKey(o), string(key)).Scan(&raw)
	if err != nil {
		return runDomain.CreateRunReceipt{}, mapRunDBError(err)
	}
	v, err := decodeRun(raw)
	if err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if err = checkRunScope(v, o, v.ID()); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if v.RequestDigest() != digest {
		return runDomain.CreateRunReceipt{}, runDomain.ErrIdempotencyConflict
	}
	v, steps, err := r.readValidatedRun(ctx, o, v.ID())
	if err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	return runDomain.NewCreateRunReceipt(v, steps, true)
}
func (r *RunRepository) loadRunSteps(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, id runDomain.RunID) ([]runDomain.Step, error) {
	if tx == nil {
		return loadRunStepsFrom(ctx, r.s.pool, o, id)
	}
	return loadRunStepsFrom(ctx, tx, o, id)
}

func loadRunStepsFrom(ctx context.Context, q runReadQuerier, o runDomain.OwnerScope, id runDomain.RunID) ([]runDomain.Step, error) {
	rows, err := q.Query(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 ORDER BY ordinal`, runOwnerKey(o), string(id))
	if err != nil {
		return nil, mapRunDBError(err)
	}
	defer rows.Close()
	var out []runDomain.Step
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, mapRunDBError(err)
		}
		v, e := decodeStep(raw)
		if e != nil {
			return nil, e
		}
		if e = checkStepScope(v, o, v.ID(), id); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, mapRunDBError(err)
	}
	return out, nil
}

// loadValidatedRun reads a Run and its Steps through q and validates them together.
func loadValidatedRun(ctx context.Context, q runReadQuerier, o runDomain.OwnerScope, id runDomain.RunID) (runDomain.Run, []runDomain.Step, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2`, runOwnerKey(o), string(id)).Scan(&raw); err != nil {
		return runDomain.Run{}, nil, mapRunDBError(err)
	}
	run, err := decodeRun(raw)
	if err != nil {
		return runDomain.Run{}, nil, err
	}
	if err = checkRunScope(run, o, id); err != nil {
		return runDomain.Run{}, nil, err
	}
	steps, err := loadRunStepsFrom(ctx, q, o, id)
	if err != nil {
		return runDomain.Run{}, nil, err
	}
	if err = validateRunSnapshots(ctx, q, run, steps); err != nil {
		return runDomain.Run{}, nil, err
	}
	return run, steps, nil
}

// readValidatedRun is the public read path: one REPEATABLE READ read-only snapshot so
// the Run, Steps, committed Plan and TargetSnapshot are validated as a single state.
func (r *RunRepository) readValidatedRun(ctx context.Context, o runDomain.OwnerScope, id runDomain.RunID) (runDomain.Run, []runDomain.Step, error) {
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return runDomain.Run{}, nil, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return loadValidatedRun(ctx, tx, o, id)
}

func (r *RunRepository) loadRunStepsForUpdate(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, id runDomain.RunID) ([]runDomain.Step, error) {
	rows, err := tx.Query(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 ORDER BY ordinal FOR UPDATE`, runOwnerKey(o), string(id))
	if err != nil {
		return nil, mapRunDBError(err)
	}
	defer rows.Close()
	var out []runDomain.Step
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, mapRunDBError(err)
		}
		v, e := decodeStep(raw)
		if e != nil {
			return nil, e
		}
		if e = checkStepScope(v, o, v.ID(), id); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, mapRunDBError(err)
	}
	return out, nil
}

func (r *RunRepository) CreateRun(ctx context.Context, req runDomain.CreateRunRequest) (runDomain.CreateRunReceipt, error) {
	if err := req.Validate(); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	o := req.Run.Owner()
	kind, org, team, key := runOwnerArgs(o)
	rb, err := encodeRun(req.Run)
	if err != nil {
		return runDomain.CreateRunReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.CreateRunReceipt{}, mapRunDBError(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var insertedID string
	err = tx.QueryRow(ctx, `INSERT INTO durable_runs(run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,plan_id,idempotency_key,request_digest,state,version,created_at,updated_at,snapshot) VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT (owner_scope_key,idempotency_key) DO NOTHING RETURNING run_id`, string(req.Run.ID()), kind, org, team, key, req.Run.PlanID(), string(req.IdempotencyKey), string(req.RequestDigest), string(req.Run.State()), req.Run.Version(), req.Run.CreatedAt(), req.Run.UpdatedAt(), rb).Scan(&insertedID)
	if errors.Is(err, pgx.ErrNoRows) {
		var raw []byte
		if lookupErr := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND idempotency_key=$2`, key, string(req.IdempotencyKey)).Scan(&raw); lookupErr != nil {
			return runDomain.CreateRunReceipt{}, mapRunDBError(lookupErr)
		}
		existing, decodeErr := decodeRun(raw)
		if decodeErr != nil {
			return runDomain.CreateRunReceipt{}, decodeErr
		}
		if decodeErr = checkRunScope(existing, o, existing.ID()); decodeErr != nil {
			return runDomain.CreateRunReceipt{}, decodeErr
		}
		if existing.RequestDigest() != req.RequestDigest {
			return runDomain.CreateRunReceipt{}, runDomain.ErrIdempotencyConflict
		}
		steps, loadErr := r.loadRunSteps(ctx, tx, o, existing.ID())
		if loadErr != nil {
			return runDomain.CreateRunReceipt{}, loadErr
		}
		if loadErr = validateRunManifest(existing, steps); loadErr != nil {
			return runDomain.CreateRunReceipt{}, loadErr
		}
		_ = tx.Rollback(ctx)
		return runDomain.NewCreateRunReceipt(existing, steps, true)
	}
	if err != nil {
		return runDomain.CreateRunReceipt{}, mapRunDBError(err)
	}
	for _, step := range req.Steps {
		b, e := encodeStep(step)
		if e != nil {
			return runDomain.CreateRunReceipt{}, runDomain.ErrInvalid
		}
		ss := step.Snapshot()
		_, e = tx.Exec(ctx, `INSERT INTO durable_steps(step_id,run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,ordinal,state,version,attempt,updated_at,snapshot) VALUES($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9,$10,$11,$12)`, string(step.ID()), string(step.RunID()), kind, org, team, key, ss.Ordinal, string(step.State()), step.Version(), step.Attempt(), step.UpdatedAt(), b)
		if e != nil {
			return runDomain.CreateRunReceipt{}, mapRunDBError(e)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		// Commit may have reached PostgreSQL even when the response was lost. Resolve only
		// through the original owner-scoped idempotency key; never generate a replacement key.
		if receipt, lookupErr := r.ResolveCreateRunIdempotency(ctx, o, req.IdempotencyKey, req.RequestDigest); lookupErr == nil {
			return receipt, nil
		}
		return runDomain.CreateRunReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewCreateRunReceipt(req.Run, req.Steps, false)
}

// ClaimStep serializes on Run then Step and uses clock_timestamp() as the sole lease clock.
func (r *RunRepository) ClaimStep(ctx context.Context, c runDomain.ClaimStepCommand) (runDomain.ClaimStepReceipt, error) {
	if err := c.Validate(); err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	if c.LeaseDuration > maxRunLeaseDuration {
		return runDomain.ClaimStepReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay stepCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "claim_step", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.ClaimStepReceipt{}, replayErr
	} else if ok {
		_ = tx.Rollback(ctx)
		step, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.ClaimStepReceipt{}, restoreErr
		}
		return runDomain.NewClaimStepReceipt(step, c.CommandID, true)
	}
	k := runOwnerKey(c.Owner)
	var runRaw []byte
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, k, string(c.RunID)).Scan(&runRaw)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	var stepRaw []byte
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND step_id=$3 FOR UPDATE`, k, string(c.RunID), string(c.StepID)).Scan(&stepRaw)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	run, err := decodeRun(runRaw)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	step, err := decodeStep(stepRaw)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	if err = checkRunScope(run, c.Owner, c.RunID); err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	if err = checkStepScope(step, c.Owner, c.StepID, c.RunID); err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	claimSteps, err := loadRunStepsFrom(ctx, tx, c.Owner, c.RunID)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	if err = validateRunSnapshots(ctx, tx, run, claimSteps); err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	if run.State() == runDomain.RunQueued {
		started, transitionErr := runDomain.NewRunTransition(runDomain.RunRunning, "", now)
		if transitionErr != nil {
			return runDomain.ClaimStepReceipt{}, transitionErr
		}
		run, transitionErr = run.Transition(run.Version(), started)
		if transitionErr != nil {
			return runDomain.ClaimStepReceipt{}, transitionErr
		}
		runBytes, encodeErr := encodeRun(run)
		if encodeErr != nil {
			return runDomain.ClaimStepReceipt{}, runDomain.ErrInvalid
		}
		runTag, updateErr := tx.Exec(ctx, `UPDATE durable_runs SET state=$1,version=$2,updated_at=$3,snapshot=$4 WHERE owner_scope_key=$5 AND run_id=$6 AND version=$7`, string(run.State()), run.Version(), run.UpdatedAt(), runBytes, k, string(c.RunID), run.Version()-1)
		if updateErr != nil {
			return runDomain.ClaimStepReceipt{}, mapRunDBError(updateErr)
		}
		if runTag.RowsAffected() != 1 {
			return runDomain.ClaimStepReceipt{}, runDomain.ErrVersionConflict
		}
	}
	claimed, err := step.Claim(c.ExpectedVersion, c.WorkerID, now.Add(c.LeaseDuration), now, run.State(), c.Purpose)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	b, err := encodeStep(claimed)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, runDomain.ErrInvalid
	}
	ss := claimed.Snapshot()
	tag, err := tx.Exec(ctx, `UPDATE durable_steps SET state=$1,version=$2,attempt=$3,lease_owner=$4,lease_expires_at=$5,fencing_token=$6,lease_revision=$7,next_attempt_at=NULL,updated_at=$8,snapshot=$9 WHERE owner_scope_key=$10 AND step_id=$11 AND version=$12`, string(claimed.State()), claimed.Version(), claimed.Attempt(), string(ss.Lease.Owner), ss.Lease.ExpiresAt, ss.Lease.FencingToken, ss.Lease.Revision, claimed.UpdatedAt(), b, k, string(c.StepID), c.ExpectedVersion)
	if err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	if tag.RowsAffected() != 1 {
		return runDomain.ClaimStepReceipt{}, runDomain.ErrVersionConflict
	}
	if _, err = tx.Exec(ctx, `INSERT INTO durable_attempt_reservations(step_id,attempt_number,worker_id,fencing_token,lease_revision,reserved_at) VALUES($1,$2,$3,$4,$5,$6)`, string(claimed.ID()), claimed.Attempt(), string(claimed.Lease().Owner()), claimed.Lease().FencingToken(), claimed.Lease().Revision(), now); err != nil {
		return runDomain.ClaimStepReceipt{}, mapRunDBError(err)
	}
	if err = saveCommand(ctx, tx, c.Owner, c.CommandID, "claim_step", c.CommandDigest, stepCommandReceipt{Step: claimed.Snapshot()}); err != nil {
		return runDomain.ClaimStepReceipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return runDomain.ClaimStepReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewClaimStepReceipt(claimed, c.CommandID, false)
}

func (r *RunRepository) RenewLease(ctx context.Context, c runDomain.RenewLeaseCommand) (runDomain.RenewLeaseReceipt, error) {
	if err := c.Validate(); err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	if c.LeaseDuration > maxRunLeaseDuration {
		return runDomain.RenewLeaseReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay leaseCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "renew_lease", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.RenewLeaseReceipt{}, replayErr
	} else if ok {
		_ = tx.Rollback(ctx)
		lease, restoreErr := restoreLease(replay.Lease)
		if restoreErr != nil {
			return runDomain.RenewLeaseReceipt{}, restoreErr
		}
		return runDomain.NewRenewLeaseReceipt(lease, c.CommandID, true)
	}
	k := runOwnerKey(c.Owner)
	var runID string
	err = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, k, string(c.StepID)).Scan(&runID)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	var runRaw []byte
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, k, runID).Scan(&runRaw)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2 FOR UPDATE`, k, string(c.StepID)).Scan(&raw)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	parentRun, err := decodeRun(runRaw)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	step, err := decodeStep(raw)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	if err = checkRunScope(parentRun, c.Owner, runDomain.RunID(runID)); err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	if err = checkStepScope(step, c.Owner, c.StepID, runDomain.RunID(runID)); err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	next, err := step.RenewLease(c.WorkerID, c.FencingToken, c.ExpectedLeaseRevision, now.Add(c.LeaseDuration), now)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	b, _ := encodeStep(next)
	ss := next.Snapshot()
	tag, err := tx.Exec(ctx, `UPDATE durable_steps SET lease_expires_at=$1,lease_revision=$2,snapshot=$3 WHERE owner_scope_key=$4 AND step_id=$5 AND fencing_token=$6 AND lease_revision=$7 AND lease_expires_at>$8`, ss.Lease.ExpiresAt, ss.Lease.Revision, b, k, string(c.StepID), c.FencingToken, c.ExpectedLeaseRevision, now)
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
	}
	if tag.RowsAffected() != 1 {
		return runDomain.RenewLeaseReceipt{}, runDomain.ErrLeaseLost
	}
	leaseSnapshot := runDomain.LeaseSnapshot{Owner: next.Lease().Owner(), ExpiresAt: next.Lease().ExpiresAt(), FencingToken: next.Lease().FencingToken(), Revision: next.Lease().Revision(), Purpose: next.Lease().Purpose()}
	if err = saveCommand(ctx, tx, c.Owner, c.CommandID, "renew_lease", c.CommandDigest, leaseCommandReceipt{Lease: leaseSnapshot}); err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return runDomain.RenewLeaseReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewRenewLeaseReceipt(next.Lease(), c.CommandID, false)
}

func saveRun(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, v runDomain.Run) error {
	b, e := encodeRun(v)
	if e != nil {
		return runDomain.ErrInvalid
	}
	tag, e := tx.Exec(ctx, `UPDATE durable_runs SET state=$1,version=$2,updated_at=$3,snapshot=$4 WHERE owner_scope_key=$5 AND run_id=$6 AND version=$7`, string(v.State()), v.Version(), v.UpdatedAt(), b, runOwnerKey(o), string(v.ID()), v.Version()-1)
	if e != nil {
		return mapRunDBError(e)
	}
	if tag.RowsAffected() != 1 {
		return runDomain.ErrVersionConflict
	}
	return nil
}
func saveStep(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, v runDomain.Step, expected uint64) error {
	b, e := encodeStep(v)
	if e != nil {
		return runDomain.ErrInvalid
	}
	ss := v.Snapshot()
	var leaseOwner any
	var leaseExpiry any
	if ss.Lease.Owner != "" {
		leaseOwner = string(ss.Lease.Owner)
		leaseExpiry = ss.Lease.ExpiresAt
	}
	tag, e := tx.Exec(ctx, `UPDATE durable_steps SET state=$1,version=$2,attempt=$3,lease_owner=$4,lease_expires_at=$5,fencing_token=$6,lease_revision=$7,next_attempt_at=$8,updated_at=$9,snapshot=$10 WHERE owner_scope_key=$11 AND step_id=$12 AND version=$13`, string(v.State()), v.Version(), v.Attempt(), leaseOwner, leaseExpiry, ss.LastFencingToken, ss.LastLeaseRevision, nullableTime(ss.NextAttemptAt), v.UpdatedAt(), b, runOwnerKey(o), string(v.ID()), expected)
	if e != nil {
		return mapRunDBError(e)
	}
	if tag.RowsAffected() != 1 {
		return runDomain.ErrVersionConflict
	}
	return nil
}
func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
func transitionRunFromJSON(t runDomain.RunTransition) (runDomain.RunTransition, error) {
	b, e := json.Marshal(t)
	if e != nil {
		return runDomain.RunTransition{}, runDomain.ErrInvalid
	}
	var x struct {
		Target   runDomain.RunState      `json:"target"`
		Reason   string                  `json:"reason"`
		At       time.Time               `json:"at"`
		Evidence string                  `json:"recovery_evidence_ref"`
		Audit    string                  `json:"recovery_audit_event_id"`
		Outcomes []runDomain.StepOutcome `json:"recovery_step_outcomes"`
	}
	if json.Unmarshal(b, &x) != nil {
		return runDomain.RunTransition{}, runDomain.ErrInvalid
	}
	v, e := runDomain.NewRunTransition(x.Target, x.Reason, x.At)
	if e != nil {
		return v, e
	}
	if x.Evidence != "" || x.Audit != "" {
		v = v.WithRecoveryEvidence(x.Evidence, x.Audit, x.Outcomes)
	}
	return v, nil
}
func transitionStepFromJSON(t runDomain.StepTransition) (runDomain.StepTransition, error) {
	b, e := json.Marshal(t)
	if e != nil {
		return runDomain.StepTransition{}, runDomain.ErrInvalid
	}
	var x struct {
		Target       runDomain.StepState        `json:"target"`
		Reason       string                     `json:"reason"`
		At           time.Time                  `json:"at"`
		Next         time.Time                  `json:"next_attempt_at"`
		Verification string                     `json:"verification_ref"`
		Audit        string                     `json:"outcome_audit_event_id"`
		Dispatch     bool                       `json:"dispatch_committed"`
		Attempt      *runDomain.AttemptSnapshot `json:"attempt"`
		Recovery     *runDomain.LeaseSnapshot   `json:"recovery_lease"`
	}
	if json.Unmarshal(b, &x) != nil {
		return runDomain.StepTransition{}, runDomain.ErrInvalid
	}
	v, e := runDomain.NewStepTransition(x.Target, x.Reason, x.At)
	if e != nil {
		return v, e
	}
	if !x.Next.IsZero() {
		v = v.WithRetryAt(x.Next)
	}
	if x.Verification != "" || x.Audit != "" {
		v = v.WithVerification(x.Verification, x.Audit)
	}
	if x.Attempt != nil {
		// The serialized Attempt is the *result* of the transition. The domain With* helpers
		// derive that result from the Attempt as it was before the transition and reject (and
		// silently drop) an Attempt that already carries the new fields. Strip exactly the
		// fields each helper adds, re-apply it, and require the identical result back.
		want := *x.Attempt
		before := want
		switch {
		case x.Target == runDomain.StepExecuting && x.Dispatch:
			before.DispatchCommittedAt = time.Time{}
		case x.Verification != "":
			before.VerificationRef = ""
		case want.OutcomeRef != "":
			before.OutcomeRef, before.VerificationRef, before.ResultCode = "", "", ""
		}
		a, e := runDomain.RestoreAttempt(before)
		if e != nil {
			return v, e
		}
		switch {
		case x.Target == runDomain.StepExecuting && x.Dispatch:
			v = v.WithDispatchBoundary(a)
		case x.Verification != "":
			v = v.WithAttemptOutcome(a, want.OutcomeRef, x.Verification, want.ResultCode)
		case want.OutcomeRef != "":
			v = v.WithAttemptProviderOutcome(a, want.OutcomeRef, want.ResultCode)
		}
		if got, ok := v.Attempt(); !ok || got.Snapshot() != want {
			return v, runDomain.ErrInvalid
		}
	}
	if x.Recovery != nil {
		l, e := runDomain.NewLease(x.Recovery.Owner, x.Recovery.ExpiresAt, x.Recovery.FencingToken, x.Recovery.Revision, x.Recovery.Purpose)
		if e != nil {
			return v, e
		}
		v = v.WithRecoveryLease(l)
	}
	return v, nil
}

func (r *RunRepository) TransitionRun(ctx context.Context, c runDomain.TransitionRunCommand) (runDomain.TransitionRunReceipt, error) {
	if e := c.Validate(); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	tx, e := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return runDomain.TransitionRunReceipt{}, mapRunDBError(e)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay runCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "transition_run", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.TransitionRunReceipt{}, replayErr
	} else if ok {
		_ = tx.Rollback(ctx)
		v, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.TransitionRunReceipt{}, restoreErr
		}
		return runDomain.NewTransitionRunReceipt(v, c.CommandID, true)
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, runOwnerKey(c.Owner), string(c.RunID)).Scan(&raw)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, mapRunDBError(e)
	}
	v, e := decodeRun(raw)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = checkRunScope(v, c.Owner, c.RunID); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	tr, e := transitionRunFromJSON(c.Transition)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	next, e := v.Transition(c.ExpectedVersion, tr)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = saveRun(ctx, tx, c.Owner, next); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "transition_run", c.CommandDigest, runCommandReceipt{Run: next.Snapshot()}); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return runDomain.TransitionRunReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewTransitionRunReceipt(next, c.CommandID, false)
}
func (r *RunRepository) RequestCancel(ctx context.Context, c runDomain.CancelRunCommand) (runDomain.CancelRunReceipt, error) {
	if e := c.Validate(); e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	tx, e := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return runDomain.CancelRunReceipt{}, mapRunDBError(e)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay runCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "request_cancel", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.CancelRunReceipt{}, replayErr
	} else if ok {
		_ = tx.Rollback(ctx)
		v, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.CancelRunReceipt{}, restoreErr
		}
		return runDomain.NewCancelRunReceipt(v, c.CommandID, true)
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, runOwnerKey(c.Owner), string(c.RunID)).Scan(&raw)
	if e != nil {
		return runDomain.CancelRunReceipt{}, mapRunDBError(e)
	}
	v, e := decodeRun(raw)
	if e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	if e = checkRunScope(v, c.Owner, c.RunID); e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	next, e := v.RequestCancel(c.ExpectedVersion, c.ReasonCode, c.RequestedAt)
	if e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	if e = saveRun(ctx, tx, c.Owner, next); e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "request_cancel", c.CommandDigest, runCommandReceipt{Run: next.Snapshot()}); e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return runDomain.CancelRunReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewCancelRunReceipt(next, c.CommandID, false)
}
func (r *RunRepository) UpdateOutcomeSummary(ctx context.Context, c runDomain.UpdateOutcomeSummaryCommand) (runDomain.TransitionRunReceipt, error) {
	if e := c.Validate(); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	tx, e := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return runDomain.TransitionRunReceipt{}, mapRunDBError(e)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay runCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "update_outcome_summary", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.TransitionRunReceipt{}, replayErr
	} else if ok {
		_ = tx.Rollback(ctx)
		v, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.TransitionRunReceipt{}, restoreErr
		}
		return runDomain.NewTransitionRunReceipt(v, c.CommandID, true)
	}

	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, runOwnerKey(c.Owner), string(c.RunID)).Scan(&raw)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, mapRunDBError(e)
	}
	v, e := decodeRun(raw)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = checkRunScope(v, c.Owner, c.RunID); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	// The complete manifest and each expected Step version/state are checked in this transaction.
	steps, e := r.loadRunStepsForUpdate(ctx, tx, c.Owner, c.RunID)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = validateRunManifest(v, steps); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if len(steps) != len(c.StepOutcomes) {
		return runDomain.TransitionRunReceipt{}, runDomain.ErrVersionConflict
	}
	byID := make(map[runDomain.StepID]runDomain.Step, len(steps))
	for _, s := range steps {
		byID[s.ID()] = s
	}
	manifestIDs := v.StepIDs()
	if len(manifestIDs) != len(steps) {
		return runDomain.TransitionRunReceipt{}, runDomain.ErrPlanMismatch
	}
	for _, id := range manifestIDs {
		if _, ok := byID[id]; !ok {
			return runDomain.TransitionRunReceipt{}, runDomain.ErrPlanMismatch
		}
	}
	for _, out := range c.StepOutcomes {
		s, ok := byID[out.StepID]
		if !ok || s.Version() != out.ExpectedVersion || s.State() != out.State {
			return runDomain.TransitionRunReceipt{}, runDomain.ErrVersionConflict
		}
	}
	summary, e := v.UpdateOutcomeSummary(c.ExpectedVersion, c.Summary, c.UpdatedAt)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = saveRun(ctx, tx, c.Owner, summary); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "update_outcome_summary", c.CommandDigest, runCommandReceipt{Run: summary.Snapshot()}); e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return runDomain.TransitionRunReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewTransitionRunReceipt(summary, c.CommandID, false)
}
func (r *RunRepository) TransitionStep(ctx context.Context, c runDomain.TransitionStepCommand) (runDomain.TransitionStepReceipt, error) {
	return r.transitionStep(ctx, c, nil)
}

// TransitionStepTx applies a non-rollout Step transition in a caller-owned tx.
func (r *RunRepository) TransitionStepTx(ctx context.Context, tx pgx.Tx, c runDomain.TransitionStepCommand) (runDomain.TransitionStepReceipt, error) {
	return r.transitionStepTx(ctx, tx, c, nil)
}

// TransitionStepWithRollout is a convenience wrapper that owns and commits a tx.
func (r *RunRepository) TransitionStepWithRollout(ctx context.Context, c runDomain.TransitionStepCommand, binding autonomy.RolloutBinding) (runDomain.TransitionStepReceipt, error) {
	if binding.Validate() != nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	return r.transitionStep(ctx, c, &binding)
}

// TransitionStepWithRolloutTx is the dispatch-boundary API. It acquires the rollout
// lock before Run/Step locks, writes the outcome version and Step CAS in tx, and never
// commits or rolls back the caller-owned transaction.
func (r *RunRepository) TransitionStepWithRolloutTx(ctx context.Context, tx pgx.Tx, c runDomain.TransitionStepCommand, binding autonomy.RolloutBinding) (runDomain.TransitionStepReceipt, error) {
	if binding.Validate() != nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	return r.transitionStepTx(ctx, tx, c, &binding)
}

func (r *RunRepository) transitionStep(ctx context.Context, c runDomain.TransitionStepCommand, binding *autonomy.RolloutBinding) (runDomain.TransitionStepReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	receipt, err := r.transitionStepTx(ctx, tx, c, binding)
	if err != nil {
		return runDomain.TransitionStepReceipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return receipt, nil
}

func (r *RunRepository) transitionStepTx(ctx context.Context, tx pgx.Tx, c runDomain.TransitionStepCommand, binding *autonomy.RolloutBinding) (runDomain.TransitionStepReceipt, error) {
	if r == nil || r.s == nil || tx == nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	if e := c.Validate(); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	var e error
	var initialRunID string
	if e = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, runOwnerKey(c.Owner), string(c.StepID)).Scan(&initialRunID); e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	_, _, durableBinding, resolveErr := r.resolveDurableRolloutBinding(ctx, tx, c.Owner, runDomain.RunID(initialRunID), c.StepID)
	if resolveErr != nil {
		return runDomain.TransitionStepReceipt{}, resolveErr
	}
	if binding != nil && (durableBinding == nil || *binding != *durableBinding) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrIdempotencyConflict
	}
	binding = durableBinding
	commandDigest := c.CommandDigest
	if binding != nil {
		if binding.Scope.OrganizationID != c.Owner.OrganizationID {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
		}
		if err := LockRolloutOutcomeTx(ctx, tx, binding.Scope); err != nil {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrUnavailable
		}
		commandDigest = runDomain.Digest(rolloutBoundCommandDigest(string(commandDigest), *binding))
	}
	var replay stepCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "transition_step", commandDigest, &replay); replayErr != nil {
		return runDomain.TransitionStepReceipt{}, replayErr
	} else if ok {
		v, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.TransitionStepReceipt{}, restoreErr
		}
		return runDomain.NewTransitionStepReceipt(v, c.CommandID, true)
	}

	k := runOwnerKey(c.Owner)
	var runID string
	e = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, k, string(c.StepID)).Scan(&runID)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	var runRaw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, k, runID).Scan(&runRaw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	parentRun, e := decodeRun(runRaw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = checkRunScope(parentRun, c.Owner, runDomain.RunID(runID)); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if binding != nil && (string(parentRun.PlanDigest()) != binding.PlanDigest || parentRun.Owner().OrganizationID != binding.Scope.OrganizationID) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	if c.Transition.Target() == runDomain.StepExecuting && parentRun.State() != runDomain.RunQueued && parentRun.State() != runDomain.RunRunning {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrRunNotDispatchable
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2 FOR UPDATE`, k, string(c.StepID)).Scan(&raw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	step, e := decodeStep(raw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = checkStepScope(step, c.Owner, c.StepID, runDomain.RunID(runID)); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	lockedBinding, bindingErr := validateDurableRolloutBinding(ctx, tx, parentRun, step)
	if bindingErr != nil || (binding == nil) != (lockedBinding == nil) || (binding != nil && *binding != *lockedBinding) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrUnavailable
	}
	if binding != nil && (binding.StepID != string(step.ID()) || step.ClusterID() != binding.Scope.ClusterID ||
		step.ActionID() != binding.Action.ID || step.ActionVersion() != binding.Action.Version ||
		step.TargetBindingRef() != binding.TargetBindingRef || string(step.TargetBindingDigest()) != binding.TargetBindingDigest ||
		step.IdentityBindingRef() != binding.IdentityBindingRef || string(step.IdentityBindingDigest()) != binding.IdentityBindingDigest) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalid
	}
	tr, e := transitionStepFromJSON(c.Transition)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	// A rollout-bound Run cannot cross the dispatch boundary through this repository
	// API: this layer has no DispatchFacts/ControlsProof/AuditTrust with which to run
	// GuardDispatchTx. Lane D must provide that same-tx guard boundary; D0 refuses
	// dispatch rather than letting a direct generic or rollout-aware call skip it.
	if binding != nil && tr.Target() == runDomain.StepExecuting {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalidTransition
	}
	// Recovery states must go through ReconcileInterrupted, which validates the
	// reconciliation fence and durable evidence as one operation. The generic
	// transition path must never be able to bypass that contract.
	if step.State() == runDomain.StepInterrupted || step.State() == runDomain.StepUnknown {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalidTransition
	}
	lease := step.Lease()
	if !lease.Empty() {
		if c.WorkerID == "" {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
		}
		var now time.Time
		if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
			return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
		}
		if lease.Owner() != c.WorkerID || lease.FencingToken() != c.FencingToken ||
			lease.Revision() != c.LeaseRevision || !now.Before(lease.ExpiresAt()) {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
		}
	} else if c.WorkerID != "" || c.FencingToken != 0 || c.LeaseRevision != 0 {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
	}
	if step.State() == runDomain.StepCancelRequested && step.DispatchCommitted() && lease.Empty() {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrInvalidTransition
	}
	next, e := step.Transition(c.ExpectedVersion, tr)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if binding != nil {
		outcome := rolloutOutcomeForStep(next.State())
		if _, e = RecordRolloutStepOutcomeTx(ctx, tx, binding.Scope, binding.Revision, next.Version(), string(parentRun.ID()), string(next.ID()), binding.PlanDigest, outcome); e != nil {
			return runDomain.TransitionStepReceipt{}, e
		}
	}
	if e = saveStep(ctx, tx, c.Owner, next, c.ExpectedVersion); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if a, ok := tr.Attempt(); ok {
		ab, _ := json.Marshal(a.Snapshot())
		tag, updateErr := tx.Exec(ctx, `UPDATE durable_attempts SET snapshot=$1 WHERE attempt_id=$2 AND step_id=$3`, ab, string(a.ID()), string(a.StepID()))
		if updateErr != nil {
			return runDomain.TransitionStepReceipt{}, mapRunDBError(updateErr)
		}
		if tag.RowsAffected() != 1 {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrOutcomeUnknown
		}
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "transition_step", commandDigest, stepCommandReceipt{Step: next.Snapshot()}); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	return runDomain.NewTransitionStepReceipt(next, c.CommandID, false)
}
func (r *RunRepository) RecordStepIntent(ctx context.Context, c runDomain.RecordStepIntentCommand) (runDomain.TransitionStepReceipt, error) {
	if e := c.Validate(); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	tx, e := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	var replay stepCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "record_step_intent", c.CommandDigest, &replay); replayErr != nil {
		return runDomain.TransitionStepReceipt{}, replayErr
	} else if ok {
		v, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.TransitionStepReceipt{}, restoreErr
		}
		return runDomain.NewTransitionStepReceipt(v, c.CommandID, true)
	}

	k := runOwnerKey(c.Owner)
	var runID string
	e = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, k, string(c.StepID)).Scan(&runID)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	var runRaw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, k, runID).Scan(&runRaw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	parentRun, decodeErr := decodeRun(runRaw)
	if decodeErr != nil {
		return runDomain.TransitionStepReceipt{}, decodeErr
	}
	if decodeErr = checkRunScope(parentRun, c.Owner, runDomain.RunID(runID)); decodeErr != nil {
		return runDomain.TransitionStepReceipt{}, decodeErr
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2 FOR UPDATE`, k, string(c.StepID)).Scan(&raw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	step, e := decodeStep(raw)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = checkStepScope(step, c.Owner, c.StepID, runDomain.RunID(runID)); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	var now time.Time
	e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	if step.Lease().Owner() != c.WorkerID || step.Lease().FencingToken() != c.FencingToken || step.Lease().Revision() != c.LeaseRevision || !now.Before(step.Lease().ExpiresAt()) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
	}
	// The reservation is bound to the claim: worker and fencing token never change
	// while the lease is renewed. LeaseRevision does change on every renewal
	// (ADR-0046), so it is validated against the live, row-locked Step lease above and
	// deliberately not against the revision captured when the reservation was made.
	var reservedWorker, reservationStatus string
	var reservedFence uint64
	e = tx.QueryRow(ctx, `SELECT worker_id,fencing_token,status FROM durable_attempt_reservations WHERE step_id=$1 AND attempt_number=$2 FOR UPDATE`, string(c.StepID), c.Attempt.Number()).Scan(&reservedWorker, &reservedFence, &reservationStatus)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	if reservationStatus != "reserved" || reservedWorker != string(c.WorkerID) || reservedFence != c.FencingToken {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
	}
	next, e := step.RecordIntent(c.ExpectedVersion, c.Attempt, c.AuditEventID, now)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	b, _ := json.Marshal(c.Attempt.Snapshot())
	_, e = tx.Exec(ctx, `INSERT INTO durable_attempts(attempt_id,step_id,attempt_number,fencing_token,intent_at,snapshot) VALUES($1,$2,$3,$4,$5,$6)`, string(c.Attempt.ID()), string(c.StepID), c.Attempt.Number(), c.Attempt.FencingToken(), c.Attempt.IntentAt(), b)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	tag, e := tx.Exec(ctx, `UPDATE durable_attempt_reservations SET status='recorded',attempt_id=$1 WHERE step_id=$2 AND attempt_number=$3 AND status='reserved' AND worker_id=$4 AND fencing_token=$5`, string(c.Attempt.ID()), string(c.StepID), c.Attempt.Number(), string(c.WorkerID), c.FencingToken)
	if e != nil {
		return runDomain.TransitionStepReceipt{}, mapRunDBError(e)
	}
	if tag.RowsAffected() != 1 {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrLeaseLost
	}
	if e = saveStep(ctx, tx, c.Owner, next, c.ExpectedVersion); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "record_step_intent", c.CommandDigest, stepCommandReceipt{Step: next.Snapshot()}); e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = tx.Commit(ctx); e != nil {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.NewTransitionStepReceipt(next, c.CommandID, false)
}
func (r *RunRepository) ReconcileInterrupted(ctx context.Context, c runDomain.ReconcileCommand) (runDomain.ReconcileReceipt, error) {
	return r.reconcileInterrupted(ctx, c, nil)
}

// ReconcileInterruptedTx applies a non-rollout reconciliation in a caller-owned tx.
func (r *RunRepository) ReconcileInterruptedTx(ctx context.Context, tx pgx.Tx, c runDomain.ReconcileCommand) (runDomain.ReconcileReceipt, error) {
	return r.reconcileInterruptedTx(ctx, tx, c, nil)
}

// ReconcileInterruptedWithRollout is a convenience wrapper that owns and commits a tx.
func (r *RunRepository) ReconcileInterruptedWithRollout(ctx context.Context, c runDomain.ReconcileCommand, binding autonomy.RolloutBinding) (runDomain.ReconcileReceipt, error) {
	if binding.Validate() != nil {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	return r.reconcileInterrupted(ctx, c, &binding)
}

// ReconcileInterruptedWithRolloutTx persists reconciliation outcome and rollout
// StopCriteria in the caller's dispatch/reconciliation transaction without commit.
func (r *RunRepository) ReconcileInterruptedWithRolloutTx(ctx context.Context, tx pgx.Tx, c runDomain.ReconcileCommand, binding autonomy.RolloutBinding) (runDomain.ReconcileReceipt, error) {
	if binding.Validate() != nil {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	return r.reconcileInterruptedTx(ctx, tx, c, &binding)
}

func (r *RunRepository) reconcileInterrupted(ctx context.Context, c runDomain.ReconcileCommand, binding *autonomy.RolloutBinding) (runDomain.ReconcileReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.ReconcileReceipt{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	receipt, err := r.reconcileInterruptedTx(ctx, tx, c, binding)
	if err != nil {
		return runDomain.ReconcileReceipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return runDomain.ReconcileReceipt{}, runDomain.ErrOutcomeUnknown
	}
	return receipt, nil
}

func (r *RunRepository) reconcileInterruptedTx(ctx context.Context, tx pgx.Tx, c runDomain.ReconcileCommand, binding *autonomy.RolloutBinding) (runDomain.ReconcileReceipt, error) {
	if r == nil || r.s == nil || tx == nil {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	if e := c.Validate(); e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	var e error
	_, _, durableBinding, resolveErr := r.resolveDurableRolloutBinding(ctx, tx, c.Owner, c.RunID, c.StepID)
	if resolveErr != nil {
		return runDomain.ReconcileReceipt{}, resolveErr
	}
	if binding != nil && (durableBinding == nil || *binding != *durableBinding) {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	binding = durableBinding
	commandDigest := c.CommandDigest
	if binding != nil {
		if binding.Scope.OrganizationID != c.Owner.OrganizationID {
			return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
		}
		if err := LockRolloutOutcomeTx(ctx, tx, binding.Scope); err != nil {
			return runDomain.ReconcileReceipt{}, runDomain.ErrUnavailable
		}
		commandDigest = runDomain.Digest(rolloutBoundCommandDigest(string(commandDigest), *binding))
	}
	var replay stepCommandReceipt
	if ok, replayErr := commandReplay(ctx, tx, c.Owner, c.CommandID, "reconcile_interrupted", commandDigest, &replay); replayErr != nil {
		return runDomain.ReconcileReceipt{}, replayErr
	} else if ok {
		v, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.ReconcileReceipt{}, restoreErr
		}
		return runDomain.NewReconcileReceipt(v, c.CommandID, true)
	}
	k := runOwnerKey(c.Owner)
	var runRaw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, k, string(c.RunID)).Scan(&runRaw)
	if e != nil {
		return runDomain.ReconcileReceipt{}, mapRunDBError(e)
	}
	run, e := decodeRun(runRaw)
	if e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	if e = checkRunScope(run, c.Owner, c.RunID); e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	if binding != nil && (string(run.PlanDigest()) != binding.PlanDigest || run.Owner().OrganizationID != binding.Scope.OrganizationID) {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND step_id=$3 FOR UPDATE`, k, string(c.RunID), string(c.StepID)).Scan(&raw)
	if e != nil {
		return runDomain.ReconcileReceipt{}, mapRunDBError(e)
	}
	step, e := decodeStep(raw)
	if e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	if e = checkStepScope(step, c.Owner, c.StepID, c.RunID); e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	lockedBinding, bindingErr := validateDurableRolloutBinding(ctx, tx, run, step)
	if bindingErr != nil || (binding == nil) != (lockedBinding == nil) || (binding != nil && *binding != *lockedBinding) {
		return runDomain.ReconcileReceipt{}, runDomain.ErrUnavailable
	}
	if binding != nil && (binding.StepID != string(step.ID()) || step.ClusterID() != binding.Scope.ClusterID ||
		step.ActionID() != binding.Action.ID || step.ActionVersion() != binding.Action.Version ||
		step.TargetBindingRef() != binding.TargetBindingRef || string(step.TargetBindingDigest()) != binding.TargetBindingDigest ||
		step.IdentityBindingRef() != binding.IdentityBindingRef || string(step.IdentityBindingDigest()) != binding.IdentityBindingDigest) {
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalid
	}
	if run.Version() != c.ExpectedRunVersion || step.Version() != c.ExpectedStepVersion {
		return runDomain.ReconcileReceipt{}, runDomain.ErrVersionConflict
	}
	var now time.Time
	e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	if e != nil {
		return runDomain.ReconcileReceipt{}, mapRunDBError(e)
	}
	leaseUntil := c.LeaseUntil
	if leaseUntil.IsZero() {
		leaseUntil = now.Add(30 * time.Second)
	}
	var attempt runDomain.Attempt
	hasAttempt := false
	if c.Outcome == runDomain.StepSucceeded || c.Outcome == runDomain.StepFailed {
		var ar []byte
		e = tx.QueryRow(ctx, `SELECT snapshot FROM durable_attempts WHERE step_id=$1 ORDER BY attempt_number DESC LIMIT 1 FOR UPDATE`, string(c.StepID)).Scan(&ar)
		if e != nil {
			return runDomain.ReconcileReceipt{}, mapRunDBError(e)
		}
		var as runDomain.AttemptSnapshot
		if json.Unmarshal(ar, &as) != nil {
			return runDomain.ReconcileReceipt{}, runDomain.ErrUnavailable
		}
		attempt, e = runDomain.RestoreAttempt(as)
		if e != nil {
			return runDomain.ReconcileReceipt{}, e
		}
		hasAttempt = true
		if attempt.OutcomeRef() == "" {
			code := c.ReasonCode
			if code == "" {
				code = "verified"
			}
			attempt, e = attempt.WithOutcome(c.EvidenceRef, "", code)
			if e != nil {
				return runDomain.ReconcileReceipt{}, e
			}
		}
		// The verification reference is attached by WithAttemptOutcome together with the
		// outcome. Applying it here first would make that helper reject (and silently drop)
		// the Attempt, so reconciliation to succeeded/failed could never commit.
	}

	var next runDomain.Step
	switch step.State() {
	case runDomain.StepClaimed, runDomain.StepPreconditionCheck, runDomain.StepExecuting, runDomain.StepVerificationPending:
		// Persist the interrupted classification as its own durable state. A later
		// reconciliation command must settle it to pending or unknown under this fence.
		if c.Outcome != runDomain.StepInterrupted {
			return runDomain.ReconcileReceipt{}, runDomain.ErrInvalidTransition
		}
		if step.Lease().Empty() || step.Lease().Purpose() != runDomain.LeaseExecution || now.Before(step.Lease().ExpiresAt()) {
			return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
		}
		lease, leaseErr := runDomain.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, runDomain.LeaseReconciliation)
		if leaseErr != nil || c.FencingToken <= step.LastFencingToken() || c.LeaseRevision <= step.LeaseRevision() {
			return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
		}
		classificationReason := c.ReasonCode
		if classificationReason == "" {
			classificationReason = "worker_lease_expired"
		}
		interruptedTransition, transitionErr := runDomain.NewStepTransition(runDomain.StepInterrupted, classificationReason, now)
		if transitionErr != nil {
			return runDomain.ReconcileReceipt{}, transitionErr
		}
		interruptedTransition = interruptedTransition.WithRecoveryLease(lease).WithVerification(c.EvidenceRef, c.AuditEventID)
		next, e = step.Transition(c.ExpectedStepVersion, interruptedTransition)
		if e != nil {
			return runDomain.ReconcileReceipt{}, e
		}
	case runDomain.StepInterrupted:
		lease := step.Lease()
		if lease.Empty() || lease.Purpose() != runDomain.LeaseReconciliation {
			return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
		}
		takeover := !now.Before(lease.ExpiresAt())
		if !takeover {
			if lease.Owner() != c.WorkerID || lease.FencingToken() != c.FencingToken || lease.Revision() != c.LeaseRevision {
				return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
			}
		} else if c.FencingToken <= step.LastFencingToken() || c.LeaseRevision <= step.LeaseRevision() {
			return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
		}
		if (step.DispatchCommitted() && c.Outcome != runDomain.StepUnknown) ||
			(!step.DispatchCommitted() && c.Outcome != runDomain.StepPending) {
			return runDomain.ReconcileReceipt{}, runDomain.ErrInvalidTransition
		}
		settle, settleErr := runDomain.NewStepTransition(c.Outcome, c.ReasonCode, now)
		if settleErr != nil {
			return runDomain.ReconcileReceipt{}, settleErr
		}
		settle = settle.WithVerification(c.EvidenceRef, c.AuditEventID)
		if takeover {
			recoveryLease, leaseErr := runDomain.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, runDomain.LeaseReconciliation)
			if leaseErr != nil {
				return runDomain.ReconcileReceipt{}, leaseErr
			}
			settle = settle.WithRecoveryLease(recoveryLease)
		}
		next, e = step.Transition(c.ExpectedStepVersion, settle)
		if e != nil {
			return runDomain.ReconcileReceipt{}, e
		}
	case runDomain.StepUnknown:
		if !step.Lease().Empty() {
			return runDomain.ReconcileReceipt{}, runDomain.ErrLeaseLost
		}
		lease, leaseErr := runDomain.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, runDomain.LeaseReconciliation)
		if leaseErr != nil {
			return runDomain.ReconcileReceipt{}, leaseErr
		}
		tr, transitionErr := runDomain.NewStepTransition(c.Outcome, c.ReasonCode, now)
		if transitionErr != nil {
			return runDomain.ReconcileReceipt{}, transitionErr
		}
		tr = tr.WithRecoveryLease(lease)
		// Every settled outcome carries its evidence and the Critical Audit event; the domain
		// requires both for succeeded/failed too (the File backend always attached them).
		tr = tr.WithVerification(c.EvidenceRef, c.AuditEventID)
		if hasAttempt {
			tr = tr.WithAttemptOutcome(attempt, attempt.OutcomeRef(), c.EvidenceRef, attempt.ResultCode())
		}
		next, e = step.Transition(c.ExpectedStepVersion, tr)
		if e != nil {
			return runDomain.ReconcileReceipt{}, e
		}
	default:
		return runDomain.ReconcileReceipt{}, runDomain.ErrInvalidTransition
	}
	if binding != nil {
		outcome := rolloutOutcomeForStep(next.State())
		if _, e = RecordRolloutStepOutcomeTx(ctx, tx, binding.Scope, binding.Revision, next.Version(), string(run.ID()), string(next.ID()), binding.PlanDigest, outcome); e != nil {
			return runDomain.ReconcileReceipt{}, e
		}
	}
	if e = saveStep(ctx, tx, c.Owner, next, c.ExpectedStepVersion); e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	if hasAttempt {
		ab, _ := json.Marshal(attempt.Snapshot())
		tag, updateErr := tx.Exec(ctx, `UPDATE durable_attempts SET snapshot=$1 WHERE attempt_id=$2 AND step_id=$3`, ab, string(attempt.ID()), string(attempt.StepID()))
		if updateErr != nil {
			return runDomain.ReconcileReceipt{}, mapRunDBError(updateErr)
		}
		if tag.RowsAffected() != 1 {
			return runDomain.ReconcileReceipt{}, runDomain.ErrOutcomeUnknown
		}
	}
	if e = saveCommand(ctx, tx, c.Owner, c.CommandID, "reconcile_interrupted", commandDigest, stepCommandReceipt{Step: next.Snapshot()}); e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	return runDomain.NewReconcileReceipt(next, c.CommandID, false)
}

func rolloutBoundCommandDigest(commandDigest string, binding autonomy.RolloutBinding) string {
	body, _ := json.Marshal(binding)
	payload := append([]byte("kubron.run.rollout-binding.v1\x00"+commandDigest+"\x00"), body...)
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func rolloutOutcomeForStep(state runDomain.StepState) autonomy.RolloutTerminalOutcome {
	switch state {
	case runDomain.StepFailed:
		return autonomy.RolloutStepFailed
	case runDomain.StepUnknown:
		return autonomy.RolloutStepUnknown
	default:
		// Success, Blocked, RetryWait, Interrupted and lease/recovery states replace
		// any older Unknown/Failed classification but never increment StopCriteria.
		return autonomy.RolloutStepResolved
	}
}

// commandReplay checks a tenant-scoped command key before any version/fence checks.
// This preserves the original receipt when a caller retries after an ambiguous response.
func commandReplay(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, id runDomain.CommandID, kind string, digest runDomain.Digest, dst any) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, runOwnerKey(o)+"|"+string(id)); err != nil {
		return false, mapRunDBError(err)
	}
	var storedKind, storedDigest string
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT command_kind,command_digest,receipt FROM durable_run_commands WHERE owner_scope_key=$1 AND command_id=$2 FOR UPDATE`, runOwnerKey(o), string(id)).Scan(&storedKind, &storedDigest, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, mapRunDBError(err)
	}
	if storedKind != kind || storedDigest != string(digest) {
		return false, runDomain.ErrIdempotencyConflict
	}
	if err = json.Unmarshal(raw, dst); err != nil {
		return false, runDomain.ErrUnavailable
	}
	return true, nil
}
func saveCommand(ctx context.Context, tx pgx.Tx, o runDomain.OwnerScope, id runDomain.CommandID, kind string, digest runDomain.Digest, receipt any) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return runDomain.ErrInvalid
	}
	k, org, team, key := runOwnerArgs(o)
	_, err = tx.Exec(ctx, `INSERT INTO durable_run_commands(owner_kind,owner_org_id,owner_team_id,owner_scope_key,command_id,command_kind,command_digest,receipt) VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8)`, k, org, team, key, string(id), kind, string(digest), raw)
	if err != nil {
		return mapRunDBError(err)
	}
	return nil
}

type runCommandReceipt struct {
	Run runDomain.RunSnapshot `json:"run"`
}
type stepCommandReceipt struct {
	Step runDomain.StepSnapshot `json:"step"`
}
type leaseCommandReceipt struct {
	Lease runDomain.LeaseSnapshot `json:"lease"`
}

func restoreLease(s runDomain.LeaseSnapshot) (runDomain.Lease, error) {
	return runDomain.NewLease(s.Owner, s.ExpiresAt, s.FencingToken, s.Revision, s.Purpose)
}

// ListWork implements runDomain.WorkSource for the worker runtime. It is the only cross-tenant
// read of Run data and returns identifiers only; every later read and write is tenant-scoped.
func (r *RunRepository) ListWork(ctx context.Context, after runDomain.WorkCursor, limit int) ([]runDomain.WorkRef, runDomain.WorkCursor, error) {
	if r == nil || r.s == nil || r.s.pool == nil || limit < 1 || limit > 500 {
		return nil, runDomain.WorkCursor{}, runDomain.ErrInvalid
	}
	rows, err := r.s.pool.Query(ctx, `SELECT owner_kind, owner_org_id, COALESCE(owner_team_id,''), run_id, updated_at
		FROM durable_runs
		WHERE state = ANY($1) AND (updated_at, run_id) > ($2, $3)
		ORDER BY updated_at, run_id LIMIT $4`,
		[]string{string(runDomain.RunQueued), string(runDomain.RunRunning), string(runDomain.RunCancelRequested),
			string(runDomain.RunInterrupted), string(runDomain.RunUnknown)},
		after.UpdatedAt.UTC(), string(after.RunID), limit)
	if err != nil {
		return nil, runDomain.WorkCursor{}, runDomain.ErrUnavailable
	}
	defer rows.Close()
	out := make([]runDomain.WorkRef, 0, limit)
	next := after
	for rows.Next() {
		var kind, org, team, id string
		var updated time.Time
		if err := rows.Scan(&kind, &org, &team, &id, &updated); err != nil {
			return nil, runDomain.WorkCursor{}, runDomain.ErrUnavailable
		}
		owner := plan.OwnerScope{Kind: plan.OwnerKind(kind), OrganizationID: org, TeamID: team}
		if owner.Validate() != nil {
			return nil, runDomain.WorkCursor{}, runDomain.ErrUnavailable
		}
		out = append(out, runDomain.WorkRef{Owner: owner, RunID: runDomain.RunID(id)})
		next = runDomain.WorkCursor{UpdatedAt: updated.UTC(), RunID: runDomain.RunID(id)}
	}
	if err := rows.Err(); err != nil {
		return nil, runDomain.WorkCursor{}, runDomain.ErrUnavailable
	}
	return out, next, nil
}

var _ runDomain.WorkSource = (*RunRepository)(nil)
