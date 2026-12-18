// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planseed is TEST SUPPORT ONLY. It must never be imported by production code.
//
// Run reads validate every Run against its committed Plan and immutable TargetSnapshot. Tests
// that build a synthetic in-memory Plan and create Runs from it through the production
// CreateRunService must therefore persist that Plan the way a commit would: the Plan row, the
// TargetSnapshot it references and the audit intent it points at. Seed does exactly that with
// direct inserts, so the synthetic Plan is no longer a shape that cannot exist in production.
package planseed

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/jackc/pgx/v5"
)

// Target builds a valid immutable TargetSnapshot for owner and the matching Plan target
// binding (snapshot reference, canonical digest, target group and revision).
func Target(owner plan.OwnerScope, clusterID string) (target.TargetSnapshot, plan.TargetBinding, error) {
	targetOwner := target.OwnerScope{Kind: target.OwnerKind(owner.Kind), OrgID: owner.OrganizationID, TeamID: owner.TeamID}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", GroupID: "tg-1", GroupRevision: 1, Owner: targetOwner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "initiator"}, ResolvedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Owners:   []target.OwnerObservation{{ClusterID: clusterID, Owner: targetOwner}},
		Coverage: []target.ClusterCoverage{{ClusterID: clusterID, Outcome: target.OutcomeComplete, Targets: 1}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{ClusterID: clusterID, Group: "apps", Version: "v1", Kind: "Deployment",
				Resource: "deployments", Namespace: "default", Name: "workload", UID: "uid-plan-1"},
			ResourceVersion: "1", OwnerChain: []target.TargetIdentity{},
		}},
	}
	doc, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return target.TargetSnapshot{}, plan.TargetBinding{}, err
	}
	return snapshot, plan.TargetBinding{SnapshotRef: snapshot.ID, SnapshotDigest: plan.Digest(doc), TargetGroupID: snapshot.GroupID, TargetGroupRevision: snapshot.GroupRevision}, nil
}

// Seed persists p and its TargetSnapshot. It is idempotent for identical content.
func Seed(ctx context.Context, dsn string, store *pgstore.Store, p plan.Plan, snapshot target.TargetSnapshot) error {
	if err := store.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: p.AuditEventID, MutationID: p.ID, RequestDigest: p.Digest, ActorKind: "user", ActorID: "initiator",
		OrgID: p.Owner.OrganizationID, TeamID: p.Owner.TeamID, Action: "plan-commit", ResourceType: "plan", ResourceID: p.ID, OccurredAt: p.CommittedAt,
	}); err != nil {
		return fmt.Errorf("seed audit intent: %w", err)
	}
	// A real commit records the outcome too; a dangling intent would look like an unfinished
	// critical mutation to every audit reconciliation check.
	if err := store.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: p.AuditEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: p.CommittedAt,
	}); err != nil {
		return fmt.Errorf("seed audit outcome: %w", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	owner := snapshot.Owner
	scope := "o|" + owner.OrgID + "|"
	if owner.TeamID != "" {
		scope = "t|" + owner.OrgID + "|" + owner.TeamID
	}
	if _, err = conn.Exec(ctx, `INSERT INTO target_groups (id, owner_kind, owner_org_id, owner_team_id, state, revision, visible_to, doc)
		VALUES ($1,$2,$3,$4,'active',$5,$6,'{}'::jsonb) ON CONFLICT (id) DO NOTHING`,
		snapshot.GroupID, string(owner.Kind), owner.OrgID, owner.TeamID, snapshot.GroupRevision, []string{scope}); err != nil {
		return fmt.Errorf("seed target group: %w", err)
	}
	doc, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return err
	}
	if _, err = conn.Exec(ctx, `INSERT INTO target_snapshots (id, group_id, group_revision, owner_kind, owner_org_id, owner_team_id, doc)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb) ON CONFLICT (id) DO NOTHING`,
		snapshot.ID, snapshot.GroupID, snapshot.GroupRevision, string(owner.Kind), owner.OrgID, owner.TeamID, string(doc)); err != nil {
		return fmt.Errorf("seed target snapshot: %w", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = conn.Exec(ctx, `INSERT INTO committed_plans (plan_id, organization_id, owner_kind, team_id, digest, audit_event_id, document)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
		p.ID, p.Owner.OrganizationID, string(p.Owner.Kind), p.Owner.TeamID, p.Digest, p.AuditEventID, raw); err != nil {
		return fmt.Errorf("seed committed plan: %w", err)
	}
	var stored string
	if err = conn.QueryRow(ctx, `SELECT digest FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`,
		p.Owner.OrganizationID, string(p.Owner.Kind), p.Owner.TeamID, p.ID).Scan(&stored); err != nil || stored != p.Digest {
		return fmt.Errorf("a different Plan %q is already committed in this database (digest %q, err %v)", p.ID, stored, err)
	}
	return nil
}
