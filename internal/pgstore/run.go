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
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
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

// runManifestDigest recomputes the canonical Step manifest digest of steps in the Run's
// order. It is shared by validation and by tests that must re-seal a deliberately
// tampered manifest.
func runManifestDigest(run runDomain.Run, steps []runDomain.Step) (runDomain.Digest, error) {
	ids := run.StepIDs()
	if len(ids) == 0 || len(ids) != len(steps) {
		return "", runDomain.ErrPlanMismatch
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
				return "", runDomain.ErrPlanMismatch
			}
			items[i] = legacyItem{string(step.ID()), step.Ordinal(), step.ActionID(), step.ActionVersion(), step.InputDigest(),
				step.TargetBindingRef(), step.TargetBindingDigest(), step.ClusterID(), step.IdentityBindingRef(), step.IdentityBindingDigest()}
		}
		body, err := json.Marshal(items)
		if err != nil {
			return "", runDomain.ErrUnavailable
		}
		sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
		return runDomain.Digest("sha256:" + hex.EncodeToString(sum[:])), nil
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
			return "", runDomain.ErrPlanMismatch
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
		return "", runDomain.ErrUnavailable
	}
	sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), body...))
	return runDomain.Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

func validateRunManifest(run runDomain.Run, steps []runDomain.Step) error {
	computed, err := runManifestDigest(run, steps)
	if err != nil || run.ManifestDigest() != computed {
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

// resolveDurableRolloutBinding reads the immutable Run/Step provenance before taking
// the rollout lock. The caller revalidates the locked snapshots before writing. A nil
// caller argument is deliberately not interpreted as evidence that the Run is ordinary.
func (r *RunRepository) resolveDurableRolloutBinding(ctx context.Context, tx pgx.Tx, owner runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID) (runDomain.Run, runDomain.Step, *autonomy.RolloutBinding, error) {
	k := runOwnerKey(owner)
	var runRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2`, k, string(runID)).Scan(&runRaw); err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, mapRunDBError(err)
	}
	run, err := decodeRun(runRaw)
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, err
	}
	if checkRunScope(run, owner, runID) != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrUnavailable
	}
	// The decision "ordinary Phase 5 or rollout-bound" is made over the COMPLETE Step
	// set (manifest, Plan provenance, every Step and the Run binding), never from the
	// selected Step alone. This read is unlocked and advisory: it only selects the
	// rollout lock scope; the caller re-reads and revalidates the same set under the
	// Run → Steps row locks and requires an identical result.
	steps, err := r.loadRunSteps(ctx, tx, owner, runID)
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, err
	}
	binding, err := validateDurableRolloutBinding(ctx, tx, run, steps, stepID)
	if err != nil {
		return runDomain.Run{}, runDomain.Step{}, nil, err
	}
	for _, step := range steps {
		if step.ID() == stepID {
			return run, step, binding, nil
		}
	}
	return runDomain.Run{}, runDomain.Step{}, nil, runDomain.ErrNotFound
}

// loadRunSteps reads every Step of a Run in ordinal order without row locks.
func (r *RunRepository) loadRunSteps(ctx context.Context, q runReadQuerier, o runDomain.OwnerScope, id runDomain.RunID) ([]runDomain.Step, error) {
	rows, err := q.Query(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 ORDER BY ordinal`, runOwnerKey(o), string(id))
	if err != nil {
		return nil, mapRunDBError(err)
	}
	defer rows.Close()
	var out []runDomain.Step
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, runDomain.ErrUnavailable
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

// GetAttempt never returns an Attempt on its own authority. In one REPEATABLE READ
// read-only snapshot it validates the owning Run (committed Plan, TargetSnapshot,
// Rollout Binding, full Step manifest), requires the Step to belong to that Run, and
// cross-checks the Attempt row columns against its snapshot and the Step's attempt counter.
func (r *RunRepository) GetAttempt(ctx context.Context, o runDomain.OwnerScope, stepID runDomain.StepID, attemptID runDomain.AttemptID) (runDomain.Attempt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || stepID == "" || attemptID == "" {
		return runDomain.Attempt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return runDomain.Attempt{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var runID string
	if err = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, runOwnerKey(o), string(stepID)).Scan(&runID); err != nil {
		return runDomain.Attempt{}, mapRunDBError(err)
	}
	_, steps, err := loadValidatedRun(ctx, tx, o, runDomain.RunID(runID))
	if err != nil {
		return runDomain.Attempt{}, err
	}
	var step runDomain.Step
	found := false
	for _, candidate := range steps {
		if candidate.ID() == stepID {
			step, found = candidate, true
			break
		}
	}
	if !found {
		return runDomain.Attempt{}, runDomain.ErrUnavailable
	}
	var raw []byte
	var number int64
	var fencing int64
	if err = tx.QueryRow(ctx, `SELECT attempt_number,fencing_token,snapshot FROM durable_attempts WHERE step_id=$1 AND attempt_id=$2`, string(stepID), string(attemptID)).Scan(&number, &fencing, &raw); err != nil {
		return runDomain.Attempt{}, mapRunDBError(err)
	}
	var snapshot runDomain.AttemptSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return runDomain.Attempt{}, runDomain.ErrUnavailable
	}
	if snapshot.StepID != stepID || snapshot.ID != attemptID {
		return runDomain.Attempt{}, runDomain.ErrNotFound
	}
	attempt, err := runDomain.RestoreAttempt(snapshot)
	if err != nil {
		return runDomain.Attempt{}, err
	}
	if number < 1 || uint64(number) != uint64(attempt.Number()) || fencing < 1 || uint64(fencing) != attempt.FencingToken() ||
		attempt.Number() > step.Attempt() {
		return runDomain.Attempt{}, runDomain.ErrUnavailable
	}
	return attempt, nil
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
	// Candidate selection, per-Run validation and the returned objects all come from
	// one REPEATABLE READ read-only snapshot. The Run objects handed back are the ones
	// loadValidatedRun validated, never the candidate rows of an earlier read.
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, runDomain.PageCursor{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, q, args...)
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
	// The candidate cursor is closed before the per-Run reads on the same transaction.
	validated := make([]runDomain.Run, 0, len(candidates))
	for _, v := range candidates {
		run, _, validationErr := loadValidatedRun(ctx, tx, o, v.ID())
		if validationErr != nil {
			return nil, runDomain.PageCursor{}, runDomain.ErrUnavailable
		}
		validated = append(validated, run)
	}
	candidates = validated
	var next runDomain.PageCursor
	if hasMore && len(candidates) > 0 {
		last := candidates[len(candidates)-1]
		next = runDomain.PageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID())}
	}
	return candidates, next, nil
}

// ListSteps validates the Run (committed Plan, TargetSnapshot, Rollout Binding, full
// Step manifest) and serves the page from the very Step rows that were validated, all
// in one REPEATABLE READ read-only snapshot. A missing or foreign-tenant Run is
// ErrNotFound; any inconsistency is an error, never a partial page.
func (r *RunRepository) ListSteps(ctx context.Context, o runDomain.OwnerScope, runID runDomain.RunID, c runDomain.PageCursor, limit int) ([]runDomain.Step, runDomain.PageCursor, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || limit < 1 || limit > 500 {
		return nil, runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, runDomain.PageCursor{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, steps, err := loadValidatedRun(ctx, tx, o, runID)
	if err != nil {
		return nil, runDomain.PageCursor{}, err
	}
	start := 0
	if c.ID != "" {
		// An unknown cursor restarts from the first Step, as the previous SQL cursor did.
		for i, step := range steps {
			if string(step.ID()) == c.ID {
				start = i + 1
				break
			}
		}
	}
	end := start + limit
	if end > len(steps) {
		end = len(steps)
	}
	out := append([]runDomain.Step(nil), steps[start:end]...)
	var next runDomain.PageCursor
	if end < len(steps) && len(out) > 0 {
		next = runDomain.PageCursor{ID: string(out[len(out)-1].ID())}
	}
	return out, next, nil
}

// ResolveCreateRunIdempotency returns the receipt of an existing Run for the owner's
// idempotency key only after the complete Run is validated (Organization/Tenant, committed
// Plan ID/digest/provenance, Run→Plan association, every Step and Action, TargetSnapshot,
// TargetIdentity and Rollout Binding). The lookup, the validation and the Run/Steps
// placed in the receipt are read in one REPEATABLE READ read-only snapshot.
func (r *RunRepository) ResolveCreateRunIdempotency(ctx context.Context, o runDomain.OwnerScope, key runDomain.IdempotencyKey, digest runDomain.Digest) (runDomain.CreateRunReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil {
		return runDomain.CreateRunReceipt{}, runDomain.ErrInvalid
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return runDomain.CreateRunReceipt{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return resolveCreateRunReceipt(ctx, tx, o, key, digest, "", "")
}

// resolveCreateRunReceipt performs the idempotency lookup and full validation through q,
// which must be a single REPEATABLE READ snapshot. When planID is set the existing Run
// must also be the Run of that Plan ID and digest.
func resolveCreateRunReceipt(ctx context.Context, q runReadQuerier, o runDomain.OwnerScope, key runDomain.IdempotencyKey, digest runDomain.Digest, planID string, planDigest runDomain.Digest) (runDomain.CreateRunReceipt, error) {
	var runID string
	if err := q.QueryRow(ctx, `SELECT run_id FROM durable_runs WHERE owner_scope_key=$1 AND idempotency_key=$2`, runOwnerKey(o), string(key)).Scan(&runID); err != nil {
		return runDomain.CreateRunReceipt{}, mapRunDBError(err)
	}
	run, steps, err := loadValidatedRun(ctx, q, o, runDomain.RunID(runID))
	if err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if run.IdempotencyKey() != key || run.RequestDigest() != digest {
		return runDomain.CreateRunReceipt{}, runDomain.ErrIdempotencyConflict
	}
	if planID != "" && (run.PlanID() != planID || run.PlanDigest() != planDigest) {
		return runDomain.CreateRunReceipt{}, runDomain.ErrIdempotencyConflict
	}
	return runDomain.NewCreateRunReceipt(run, steps, true)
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
	if err := lockParentChildCreationFence(ctx, tx, o, req.IdempotencyKey); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if req.Autonomous != nil {
		// Serialize processor authorization with Grant/Delegation revocation and expiry checks.
		// All Organization authorization mutations take this same fence before changing rows.
		if err := lockOrganizationRevisionFence(ctx, tx, o.OrganizationID, "FOR UPDATE"); err != nil {
			return runDomain.CreateRunReceipt{}, runDomain.ErrUnavailable
		}
	}
	var insertedID string
	err = tx.QueryRow(ctx, `INSERT INTO durable_runs(run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,plan_id,idempotency_key,request_digest,state,version,created_at,updated_at,snapshot) VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT (owner_scope_key,idempotency_key) DO NOTHING RETURNING run_id`, string(req.Run.ID()), kind, org, team, key, req.Run.PlanID(), string(req.IdempotencyKey), string(req.RequestDigest), string(req.Run.State()), req.Run.Version(), req.Run.CreatedAt(), req.Run.UpdatedAt(), rb).Scan(&insertedID)
	if errors.Is(err, pgx.ErrNoRows) {
		// A Run already exists for this owner/idempotency key. Nothing was inserted, so end
		// the write transaction and resolve the existing Run in one REPEATABLE READ
		// read-only snapshot that both validates the complete Run (Organization/Tenant,
		// committed Plan, Steps, Actions, TargetSnapshot/TargetIdentity, Rollout Binding)
		// and supplies the Run/Steps placed in the receipt. Replay never re-creates or
		// mutates a Run or Step.
		_ = tx.Rollback(ctx)
		readTx, beginErr := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if beginErr != nil {
			return runDomain.CreateRunReceipt{}, mapRunDBError(beginErr)
		}
		defer func() { _ = readTx.Rollback(ctx) }()
		if req.Autonomous != nil {
			processor := identity.PrincipalRef{Kind: identity.PrincipalService, ID: req.Autonomous.Processor.ID, OrgID: o.OrganizationID}
			if authzErr := validateAutonomousProcessingAuthorizationTx(ctx, readTx, req.Plan, processor, req.Autonomous.ProcessingAuthorization); authzErr != nil {
				if errors.Is(authzErr, plan.ErrUnavailable) {
					return runDomain.CreateRunReceipt{}, runDomain.ErrUnavailable
				}
				return runDomain.CreateRunReceipt{}, runDomain.ErrPlanMismatch
			}
		}
		return resolveCreateRunReceipt(ctx, readTx, o, req.IdempotencyKey, req.RequestDigest, req.Run.PlanID(), req.Run.PlanDigest())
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
	// A new Run is persisted only if the rows just written are consistent with the
	// committed Plan, TargetSnapshot and (if any) Rollout Binding in this same transaction.
	if err := validateRunSnapshots(ctx, tx, req.Run, req.Steps); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	// Revalidate the live Trigger receipt, Source and both technical principals while
	// holding their tenant-fenced rows through the Run/Step/Budget commit.
	if err := validateAutonomousRunReceiptTx(ctx, tx, r.s, req); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if req.Autonomous != nil {
		processor := identity.PrincipalRef{Kind: identity.PrincipalService, ID: req.Autonomous.Processor.ID, OrgID: o.OrganizationID}
		if err := validateAutonomousProcessingAuthorizationTx(ctx, tx, req.Plan, processor, req.Autonomous.ProcessingAuthorization); err != nil {
			if errors.Is(err, plan.ErrUnavailable) {
				return runDomain.CreateRunReceipt{}, runDomain.ErrUnavailable
			}
			return runDomain.CreateRunReceipt{}, runDomain.ErrPlanMismatch
		}
		// The Plan commit may be arbitrarily older than the Run: re-check the execution identity,
		// Action Grant, credential and every other bound fact under the same fence.
		if err := r.s.validateAutonomousExecutionFactsTx(ctx, tx, req.Plan); err != nil {
			return runDomain.CreateRunReceipt{}, err
		}
	}
	// Budget capacity and the Run/Step manifest share one commit boundary.
	if err := reserveAutonomousRunBudgetTx(ctx, tx, req, r.s.BudgetRepositories()); err != nil {
		return runDomain.CreateRunReceipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		// Commit may have reached PostgreSQL even when the response was lost. Resolve only
		// through the original owner-scoped idempotency key; never generate a replacement key.
		if req.Autonomous != nil {
			readTx, beginErr := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if beginErr == nil {
				defer func() { _ = readTx.Rollback(ctx) }()
				processor := identity.PrincipalRef{Kind: identity.PrincipalService, ID: req.Autonomous.Processor.ID, OrgID: o.OrganizationID}
				if authzErr := validateAutonomousProcessingAuthorizationTx(ctx, readTx, req.Plan, processor, req.Autonomous.ProcessingAuthorization); authzErr == nil {
					if receipt, lookupErr := resolveCreateRunReceipt(ctx, readTx, o, req.IdempotencyKey, req.RequestDigest, req.Run.PlanID(), req.Run.PlanDigest()); lookupErr == nil {
						return receipt, nil
					}
				}
			}
		} else if receipt, lookupErr := r.ResolveCreateRunIdempotency(ctx, o, req.IdempotencyKey, req.RequestDigest); lookupErr == nil {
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
		// The stored Step is only an acknowledgement. Revalidate the complete current Run
		// and Step under Run/Step row locks and return the current durable Step, and only
		// if it is still exactly the claimed state. Replay is not a new claim, lease or
		// dispatch authorization.
		stored, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.ClaimStepReceipt{}, restoreErr
		}
		if stored.ID() != c.StepID || stored.RunID() != c.RunID || stored.Lease().Owner() != c.WorkerID {
			return runDomain.ClaimStepReceipt{}, runDomain.ErrUnavailable
		}
		current, verifyErr := r.verifyStepReplayTx(ctx, tx, c.Owner, stored, true)
		if verifyErr != nil {
			return runDomain.ClaimStepReceipt{}, verifyErr
		}
		return runDomain.NewClaimStepReceipt(current, c.CommandID, true)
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
		// The stored Lease is not authoritative: revalidate the Run/Step under row locks
		// and return the current lease only if it is the same worker and fencing token.
		stored, restoreErr := restoreLease(replay.Lease)
		if restoreErr != nil {
			return runDomain.RenewLeaseReceipt{}, restoreErr
		}
		var replayRunID string
		if err = tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE owner_scope_key=$1 AND step_id=$2`, runOwnerKey(c.Owner), string(c.StepID)).Scan(&replayRunID); err != nil {
			return runDomain.RenewLeaseReceipt{}, mapRunDBError(err)
		}
		_, lockedSteps, lockErr := r.lockValidatedRun(ctx, tx, c.Owner, runDomain.RunID(replayRunID))
		if lockErr != nil {
			return runDomain.RenewLeaseReceipt{}, lockErr
		}
		for _, candidate := range lockedSteps {
			if candidate.ID() == c.StepID {
				cur := candidate.Lease()
				if cur.Empty() || cur.Owner() != stored.Owner() || cur.FencingToken() != stored.FencingToken() || cur.Revision() < stored.Revision() {
					return runDomain.RenewLeaseReceipt{}, runDomain.ErrLeaseLost
				}
				return runDomain.NewRenewLeaseReceipt(cur, c.CommandID, true)
			}
		}
		return runDomain.RenewLeaseReceipt{}, runDomain.ErrUnavailable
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
	renewSteps, err := loadRunStepsFrom(ctx, tx, c.Owner, runDomain.RunID(runID))
	if err != nil {
		return runDomain.RenewLeaseReceipt{}, err
	}
	if err = validateRunSnapshots(ctx, tx, parentRun, renewSteps); err != nil {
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
		stored, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.TransitionRunReceipt{}, restoreErr
		}
		if stored.ID() != c.RunID {
			return runDomain.TransitionRunReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyRunReplayTx(ctx, tx, c.Owner, stored)
		if verifyErr != nil {
			return runDomain.TransitionRunReceipt{}, verifyErr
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
	runSteps, e := loadRunStepsFrom(ctx, tx, c.Owner, c.RunID)
	if e != nil {
		return runDomain.TransitionRunReceipt{}, e
	}
	if e = validateRunSnapshots(ctx, tx, v, runSteps); e != nil {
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
		stored, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.CancelRunReceipt{}, restoreErr
		}
		if stored.ID() != c.RunID {
			return runDomain.CancelRunReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyRunReplayTx(ctx, tx, c.Owner, stored)
		if verifyErr != nil {
			return runDomain.CancelRunReceipt{}, verifyErr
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
	runSteps, e := loadRunStepsFrom(ctx, tx, c.Owner, c.RunID)
	if e != nil {
		return runDomain.CancelRunReceipt{}, e
	}
	if e = validateRunSnapshots(ctx, tx, v, runSteps); e != nil {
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
		stored, restoreErr := runDomain.RestoreRun(replay.Run)
		if restoreErr != nil {
			return runDomain.TransitionRunReceipt{}, restoreErr
		}
		if stored.ID() != c.RunID {
			return runDomain.TransitionRunReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyRunReplayTx(ctx, tx, c.Owner, stored)
		if verifyErr != nil {
			return runDomain.TransitionRunReceipt{}, verifyErr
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
	if e = validateRunSnapshots(ctx, tx, v, steps); e != nil {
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
		stored, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.TransitionStepReceipt{}, restoreErr
		}
		if stored.ID() != c.StepID {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyStepReplayTx(ctx, tx, c.Owner, stored, false)
		if verifyErr != nil {
			return runDomain.TransitionStepReceipt{}, verifyErr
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
	// Canonical lock order Run → every Step. The complete locked Step set is revalidated
	// (manifest, Plan provenance, every Step and Run binding) and the selected Step's
	// binding must equal the one that chose the rollout lock above.
	lockedSteps, e := r.loadRunStepsForUpdate(ctx, tx, c.Owner, runDomain.RunID(runID))
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	lockedBinding, bindingErr := validateDurableRolloutBinding(ctx, tx, parentRun, lockedSteps, c.StepID)
	if bindingErr != nil || (binding == nil) != (lockedBinding == nil) || (binding != nil && *binding != *lockedBinding) {
		return runDomain.TransitionStepReceipt{}, runDomain.ErrUnavailable
	}
	var step runDomain.Step
	stepFound := false
	for _, candidate := range lockedSteps {
		if candidate.ID() == c.StepID {
			step, stepFound = candidate, true
			break
		}
	}
	if !stepFound {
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
	next, e := r.applyLockedStepTransitionTx(ctx, tx, lockedStepTransition{
		Owner: c.Owner, Run: parentRun, Step: step, Binding: binding, ExpectedVersion: c.ExpectedVersion,
		WorkerID: c.WorkerID, FencingToken: c.FencingToken, LeaseRevision: c.LeaseRevision, Transition: tr,
	})
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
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
		stored, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.TransitionStepReceipt{}, restoreErr
		}
		if stored.ID() != c.StepID {
			return runDomain.TransitionStepReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyStepReplayTx(ctx, tx, c.Owner, stored, false)
		if verifyErr != nil {
			return runDomain.TransitionStepReceipt{}, verifyErr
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
	intentSteps, e := loadRunStepsFrom(ctx, tx, c.Owner, runDomain.RunID(runID))
	if e != nil {
		return runDomain.TransitionStepReceipt{}, e
	}
	if e = validateRunSnapshots(ctx, tx, parentRun, intentSteps); e != nil {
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
		stored, restoreErr := runDomain.RestoreStep(replay.Step)
		if restoreErr != nil {
			return runDomain.ReconcileReceipt{}, restoreErr
		}
		if stored.ID() != c.StepID || stored.RunID() != c.RunID {
			return runDomain.ReconcileReceipt{}, runDomain.ErrUnavailable
		}
		v, verifyErr := r.verifyStepReplayTx(ctx, tx, c.Owner, stored, false)
		if verifyErr != nil {
			return runDomain.ReconcileReceipt{}, verifyErr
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
	lockedSteps, e := r.loadRunStepsForUpdate(ctx, tx, c.Owner, c.RunID)
	if e != nil {
		return runDomain.ReconcileReceipt{}, e
	}
	lockedBinding, bindingErr := validateDurableRolloutBinding(ctx, tx, run, lockedSteps, c.StepID)
	if bindingErr != nil || (binding == nil) != (lockedBinding == nil) || (binding != nil && *binding != *lockedBinding) {
		return runDomain.ReconcileReceipt{}, runDomain.ErrUnavailable
	}
	var step runDomain.Step
	stepFound := false
	for _, candidate := range lockedSteps {
		if candidate.ID() == c.StepID {
			step, stepFound = candidate, true
			break
		}
	}
	if !stepFound {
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

// lockedStepTransition is the input of the shared tx-local Step CAS helper. Run and Step
// MUST have been read under row locks inside tx by the caller.
type lockedStepTransition struct {
	Owner           runDomain.OwnerScope
	Run             runDomain.Run
	Step            runDomain.Step
	Binding         *autonomy.RolloutBinding
	ExpectedVersion uint64
	WorkerID        runDomain.WorkerID
	FencingToken    uint64
	LeaseRevision   uint64
	Transition      runDomain.StepTransition
	// AllowRolloutDispatch is set only by the atomic dispatch boundary, which has already
	// run GuardDispatchTx in the same transaction.
	AllowRolloutDispatch bool
}

// applyLockedStepTransitionTx is the single Step transition/CAS implementation shared by
// TransitionStep and the atomic dispatch boundary: lease/fencing against the DB clock,
// cancellation, domain CAS, rollout outcome, Step and Attempt persistence.
func (r *RunRepository) applyLockedStepTransitionTx(ctx context.Context, tx pgx.Tx, in lockedStepTransition) (runDomain.Step, error) {
	binding, step, parentRun, tr := in.Binding, in.Step, in.Run, in.Transition
	var e error
	if tr.Target() == runDomain.StepExecuting {
		if err := lockParentChildFence(ctx, tx, parentRun.Owner(), parentRun.IdempotencyKey()); err != nil {
			return runDomain.Step{}, err
		}
	}
	// A rollout-bound Run cannot cross the dispatch boundary through this repository
	// API: this layer has no DispatchFacts/ControlsProof/AuditTrust with which to run
	// GuardDispatchTx. Lane D must provide that same-tx guard boundary; D0 refuses
	// dispatch rather than letting a direct generic or rollout-aware call skip it.
	if in.Binding != nil && tr.Target() == runDomain.StepExecuting && !in.AllowRolloutDispatch {
		return runDomain.Step{}, runDomain.ErrInvalidTransition
	}
	// Recovery states must go through ReconcileInterrupted, which validates the
	// reconciliation fence and durable evidence as one operation. The generic
	// transition path must never be able to bypass that contract.
	if step.State() == runDomain.StepInterrupted || step.State() == runDomain.StepUnknown {
		return runDomain.Step{}, runDomain.ErrInvalidTransition
	}
	lease := step.Lease()
	if !lease.Empty() {
		if in.WorkerID == "" {
			return runDomain.Step{}, runDomain.ErrLeaseLost
		}
		var now time.Time
		if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
			return runDomain.Step{}, mapRunDBError(e)
		}
		if lease.Owner() != in.WorkerID || lease.FencingToken() != in.FencingToken ||
			lease.Revision() != in.LeaseRevision || !now.Before(lease.ExpiresAt()) {
			return runDomain.Step{}, runDomain.ErrLeaseLost
		}
	} else if in.WorkerID != "" || in.FencingToken != 0 || in.LeaseRevision != 0 {
		return runDomain.Step{}, runDomain.ErrLeaseLost
	}
	if step.State() == runDomain.StepCancelRequested && step.DispatchCommitted() && lease.Empty() {
		return runDomain.Step{}, runDomain.ErrInvalidTransition
	}
	next, e := step.Transition(in.ExpectedVersion, tr)
	if e != nil {
		return runDomain.Step{}, e
	}
	if binding != nil {
		outcome := rolloutOutcomeForStep(next.State())
		if _, e = RecordRolloutStepOutcomeTx(ctx, tx, binding.Scope, binding.Revision, next.Version(), string(parentRun.ID()), string(next.ID()), binding.PlanDigest, outcome); e != nil {
			return runDomain.Step{}, e
		}
	}
	if e = saveStep(ctx, tx, in.Owner, next, in.ExpectedVersion); e != nil {
		return runDomain.Step{}, e
	}
	if a, ok := tr.Attempt(); ok {
		ab, _ := json.Marshal(a.Snapshot())
		tag, updateErr := tx.Exec(ctx, `UPDATE durable_attempts SET snapshot=$1 WHERE attempt_id=$2 AND step_id=$3`, ab, string(a.ID()), string(a.StepID()))
		if updateErr != nil {
			return runDomain.Step{}, mapRunDBError(updateErr)
		}
		if tag.RowsAffected() != 1 {
			return runDomain.Step{}, runDomain.ErrOutcomeUnknown
		}
	}
	return next, nil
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
//
// Besides the Runs that still have work, it lists terminal Runs whose Run-level Budget reservation
// (the concurrent-run slot) is not released yet. A Run becomes terminal in one durable change and its
// reservation is released afterwards by AdvanceRun; if that release failed, or the process died in
// between, this is the durable record that makes the supervisor call AdvanceRun again. The listing
// ends by itself once the reservation is released.
func (r *RunRepository) ListWork(ctx context.Context, after runDomain.WorkCursor, limit int) ([]runDomain.WorkRef, runDomain.WorkCursor, error) {
	if r == nil || r.s == nil || r.s.pool == nil || limit < 1 || limit > 500 {
		return nil, runDomain.WorkCursor{}, runDomain.ErrInvalid
	}
	active := []string{string(runDomain.RunQueued), string(runDomain.RunRunning), string(runDomain.RunVerifying), string(runDomain.RunCancelRequested),
		string(runDomain.RunInterrupted), string(runDomain.RunUnknown)}
	terminal := []string{string(runDomain.RunSucceeded), string(runDomain.RunPartiallySucceeded), string(runDomain.RunFailed),
		string(runDomain.RunCancelled), string(runDomain.RunExpired)}
	// The Budget ledger schema is activated separately (Lane E); without it nothing is ever reserved.
	var ledger bool
	if err := r.s.pool.QueryRow(ctx, `SELECT to_regclass('autonomy_budget_reservations') IS NOT NULL`).Scan(&ledger); err != nil {
		return nil, runDomain.WorkCursor{}, runDomain.ErrUnavailable
	}
	query := `SELECT owner_kind, owner_org_id, COALESCE(owner_team_id,''), run_id, updated_at
		FROM durable_runs d
		WHERE (updated_at, run_id) > ($2, $3) AND state = ANY($1)
		ORDER BY updated_at, run_id LIMIT $4`
	args := []any{active, after.UpdatedAt.UTC(), string(after.RunID), limit}
	if ledger {
		query = `SELECT owner_kind, owner_org_id, COALESCE(owner_team_id,''), run_id, updated_at
		FROM durable_runs d
		WHERE (updated_at, run_id) > ($2, $3) AND (state = ANY($1) OR (state = ANY($5) AND EXISTS (
			SELECT 1 FROM autonomy_budget_reservations b
			WHERE b.run_owner_scope_key = d.owner_scope_key AND b.run_id = d.run_id
			  AND b.dimension = 'concurrent_runs' AND b.step_id = '' AND b.attempt_id = '' AND b.state <> 'released')))
		ORDER BY updated_at, run_id LIMIT $4`
		args = append(args, terminal)
	}
	rows, err := r.s.pool.Query(ctx, query, args...)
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
