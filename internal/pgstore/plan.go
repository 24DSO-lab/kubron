// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
	"github.com/jackc/pgx/v5"
)

// PlanRepository persists immutable Plans and their idempotency receipts in PostgreSQL.
// The organization fence is the cross-process serialization point shared with domain triggers.
type PlanRepository struct {
	s                   *Store
	catalogVersion      string
	actionFactsResolver func(operationID, actionID string) (bool, error)
	actionValidator     PlanActionValidator
	actionPermissions   PlanActionPermissions
}

// ValidateForExecution re-validates, read-only and in one consistent snapshot, every durable
// fact a committed Plan was bound to: the Action Catalog version, target group and snapshot,
// Autonomy policy/profile/binding revisions, technical identity and credential binding
// revisions, and Kubron grant/delegation revisions. It is the execution-time counterpart of the
// check CommitPlan performs, reuses exactly the same rules, writes nothing and never consults a
// browser session. Any stale, missing or unavailable fact fails closed.
func (r *PlanRepository) ValidateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
	if r == nil || r.s == nil || r.s.pool == nil || r.catalogVersion == "" || r.actionFactsResolver == nil ||
		owner.Validate() != nil || !p.Owner.Equal(owner) || p.Validate() != nil {
		return plan.ErrUnavailable
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return plan.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	before, err := readOrganizationFenceRevision(ctx, tx, owner.OrganizationID)
	if err != nil || before != p.Payload.Revisions.FenceRevision {
		return plan.ErrConflict
	}
	if err := validatePlanRevisionVector(ctx, tx, owner, p, r.catalogVersion, r.actionFactsResolver, r.actionValidator, r.validateAutonomousLocalPermissionsTx); err != nil {
		return err
	}
	if err := r.validateInitiatorAccessUnlessAutonomous(ctx, tx, p); err != nil {
		return err
	}
	if err := validatePlanTargetSnapshot(ctx, tx, owner, p); err != nil {
		return err
	}
	after, err := readOrganizationFenceRevision(ctx, tx, owner.OrganizationID)
	if err != nil || after != before {
		return plan.ErrConflict
	}
	return nil
}

func readOrganizationFenceRevision(ctx context.Context, tx pgx.Tx, orgID string) (uint64, error) {
	var revision uint64
	if tx == nil || !identity.ValidID(orgID) || tx.QueryRow(ctx,
		`SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, orgID).Scan(&revision) != nil || revision == 0 {
		return 0, plan.ErrUnavailable
	}
	return revision, nil
}

// validateInitiatorAccessUnlessAutonomous applies the local-user initiator re-check to interactive
// Plans. An Autonomous Plan has no interactive initiator (its Initiator is the trigger processor
// principal) and is never checked by a user lookup; instead its local permissions are bound to
// the exact execution principal and Plan revision vector.
func (r *PlanRepository) validateInitiatorAccessUnlessAutonomous(ctx context.Context, tx pgx.Tx, p plan.Plan) error {
	if p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
		return nil
	}
	return validatePlanInitiatorAccess(ctx, tx, p, r.actionPermissions)
}

// validateAutonomousLocalPermissions is a legacy fail-closed helper retained for negative tests.
// Production execution paths use validateAutonomousLocalPermissionsTx.
func validateAutonomousLocalPermissions(p plan.Plan, perms PlanActionPermissions) error {
	if perms == nil {
		return plan.ErrUnavailable
	}
	for _, action := range p.Payload.Operation.Actions {
		required, err := perms(p.Payload.Operation.Operation.ID, p.Payload.Operation.Operation.Version,
			action.Action.ID, action.Action.Version)
		if err != nil {
			return plan.ErrUnavailable
		}
		if len(required) != 0 {
			return plan.ErrForbidden
		}
	}
	return nil
}

// ValidateForExecutionTx is ValidateForExecution inside a caller-owned transaction. It opens no
// nested transaction and takes no locks of its own: the caller must already hold the
// Organization revision fence FOR SHARE so that every fact it reads stays unchanged until commit.
// The local-user initiator access check applies only to interactive Plans: an Autonomous Plan has
// no interactive initiator, and is denied if any Action requires a local permission.
func (r *PlanRepository) ValidateForExecutionTx(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan) error {
	if r == nil || r.s == nil || tx == nil || r.catalogVersion == "" || r.actionFactsResolver == nil ||
		owner.Validate() != nil || !p.Owner.Equal(owner) || p.Validate() != nil {
		return plan.ErrUnavailable
	}
	fence, err := readOrganizationFenceRevision(ctx, tx, owner.OrganizationID)
	if err != nil || fence != p.Payload.Revisions.FenceRevision {
		return plan.ErrConflict
	}
	if err := validatePlanRevisionVector(ctx, tx, owner, p, r.catalogVersion, r.actionFactsResolver, r.actionValidator, r.validateAutonomousLocalPermissionsTx); err != nil {
		return err
	}
	if err := r.validateInitiatorAccessUnlessAutonomous(ctx, tx, p); err != nil {
		return err
	}
	return validatePlanTargetSnapshot(ctx, tx, owner, p)
}

// RevalidateTimeBoundAuthorizationTx applies one authoritative PostgreSQL instant to every
// time-dependent authorization fact after dispatch has acquired all Run/Step/Attempt locks.
func (r *PlanRepository) RevalidateTimeBoundAuthorizationTx(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan, now time.Time) error {
	if r == nil || tx == nil || owner.Validate() != nil || !p.Owner.Equal(owner) || now.IsZero() {
		return plan.ErrUnavailable
	}
	for _, item := range p.Payload.Revisions.Items {
		var query string
		switch item.Domain {
		case "grant", "authorization-grant":
			query = `SELECT state='active' AND (document->>'ExpiresAt')::timestamptz > $2::timestamptz AND
				(document #>> '{Constraints,NotBefore}' IS NULL OR (document #>> '{Constraints,NotBefore}')::timestamptz <= $2::timestamptz)
				FROM authorization_grants WHERE grant_id=$1 AND org_id=$3`
		case "delegation", "authorization-delegation":
			query = `SELECT state='active' AND (document->>'ExpiresAt')::timestamptz > $2::timestamptz AND
				(document #>> '{Constraints,NotBefore}' IS NULL OR (document #>> '{Constraints,NotBefore}')::timestamptz <= $2::timestamptz)
				FROM authorization_delegations WHERE delegation_id=$1 AND org_id=$3`
		case "local-permission":
			query = `SELECT state='active' AND permission='operate' AND (document->>'ExpiresAt')::timestamptz > $2::timestamptz
				FROM local_permission_grants WHERE grant_id=$1 AND org_id=$3`
		case "credential":
			query = `SELECT expires_at IS NULL OR expires_at > $2::timestamptz
				FROM principal_credentials WHERE binding_id=$1 AND org_id=$3`
		default:
			continue
		}
		var valid bool
		if err := tx.QueryRow(ctx, query, item.Ref, now.UTC().Round(0), owner.OrganizationID).Scan(&valid); errors.Is(err, pgx.ErrNoRows) {
			return plan.ErrConflict
		} else if err != nil {
			return plan.ErrUnavailable
		} else if !valid {
			return plan.ErrConflict
		}
	}
	if !p.Payload.Expiry.ApprovalExpiresAt.IsZero() && !now.Before(p.Payload.Expiry.ApprovalExpiresAt) {
		return plan.ErrConflict
	}
	return nil
}

func (r *PlanRepository) validateAutonomousLocalPermissionsTx(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan) error {
	if r.actionPermissions == nil || tx == nil {
		return plan.ErrUnavailable
	}
	localVector := make(map[string]uint64)
	for _, item := range p.Payload.Revisions.Items {
		if item.Domain != "local-permission" {
			continue
		}
		if _, duplicate := localVector[item.Ref]; duplicate {
			return fmt.Errorf("%w: duplicate LocalPermission revision %q", plan.ErrConflict, item.Ref)
		}
		localVector[item.Ref] = item.Value
	}
	var principalBinding *plan.IdentityBinding
	for i := range p.Payload.Identities {
		binding := &p.Payload.Identities[i]
		if binding.Kind == plan.IdentityBindingTechnical {
			if principalBinding != nil {
				return fmt.Errorf("%w: multiple technical execution identity bindings", plan.ErrConflict)
			}
			principalBinding = binding
		}
	}
	required := make(map[string]bool)
	for _, action := range p.Payload.Operation.Actions {
		permissions, err := r.actionPermissions(p.Payload.Operation.Operation.ID, p.Payload.Operation.Operation.Version,
			action.Action.ID, action.Action.Version)
		if err != nil {
			return plan.ErrUnavailable
		}
		for _, permission := range permissions {
			if permission != string(auth.PermOperate) || principalBinding == nil {
				return plan.ErrForbidden
			}
			required[permission+"/"+principalBinding.ClusterID] = true
		}
	}
	if len(localVector) != len(required) {
		if len(localVector) < len(required) {
			return plan.ErrForbidden
		}
		return fmt.Errorf("%w: LocalPermission revision count %d does not match required permission count %d", plan.ErrConflict, len(localVector), len(required))
	}
	if len(required) == 0 {
		return nil
	}
	if principalBinding == nil || principalBinding.ClusterID == "" {
		return plan.ErrForbidden
	}
	principal, err := resolvePlanPrincipalRef(ctx, tx, principalBinding.PrincipalRef, owner, principalBinding.PrincipalRevision)
	if err != nil || principal.Kind != identity.PrincipalService || principal.TeamID != "" {
		return fmt.Errorf("%w: LocalPermission execution principal binding is not an Organization ServicePrincipal", plan.ErrConflict)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return plan.ErrUnavailable
	}
	for id, revision := range localVector {
		var current uint64
		var state, principalKind, principalID, orgID, principalTeamID, permission, clusterID, teamID, auditEventID string
		var principalRevision uint64
		var expiresAt time.Time
		var principalState string
		var currentPrincipalRevision uint64
		var clusterOrgID, clusterTeamID string
		err := tx.QueryRow(ctx, `SELECT l.revision,l.state,l.principal_kind,l.principal_id,l.org_id,l.principal_team_id,
			l.principal_revision,l.permission,l.cluster_id,l.team_id,(l.document->>'ExpiresAt')::timestamptz,
			l.document->>'LastAuditEventID',ti.state,ti.revision,c.org_id,COALESCE(c.team_id,'')
			FROM local_permission_grants l
			JOIN technical_identities ti ON ti.principal_kind=l.principal_kind AND ti.principal_id=l.principal_id
			JOIN clusters c ON c.id=l.cluster_id
			WHERE l.grant_id=$1 AND l.org_id=$2`, id, owner.OrganizationID).Scan(
			&current, &state, &principalKind, &principalID, &orgID, &principalTeamID, &principalRevision,
			&permission, &clusterID, &teamID, &expiresAt, &auditEventID, &principalState,
			&currentPrincipalRevision, &clusterOrgID, &clusterTeamID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: LocalPermission grant %q is missing", plan.ErrConflict, id)
		}
		if err != nil {
			return plan.ErrUnavailable
		}
		if current != revision || state != string(authorization.LocalPermissionActive) ||
			principalKind != string(principal.Kind) || principalID != principal.ID || orgID != principal.OrgID || principalTeamID != "" ||
			principalRevision != principalBinding.PrincipalRevision || principalState != string(identity.IdentityActive) || currentPrincipalRevision != principalRevision ||
			permission != string(auth.PermOperate) || clusterID != principalBinding.ClusterID || teamID != clusterTeamID || clusterOrgID != owner.OrganizationID ||
			!expiresAt.After(now) || !required[permission+"/"+clusterID] {
			return fmt.Errorf("%w: LocalPermission grant %q no longer matches principal, revision, cluster, permission, scope, or expiry", plan.ErrConflict, id)
		}
		succeeded, auditErr := criticalOutcomeSucceededAtRevision(ctx, tx, owner.OrganizationID, auditEventID, revision)
		if auditErr != nil {
			return plan.ErrUnavailable
		}
		if !succeeded {
			return fmt.Errorf("%w: LocalPermission grant %q Critical Audit outcome is not successful", plan.ErrConflict, id)
		}
	}
	return nil
}

// validatePlanInitiatorAccess re-checks, at execution time and from durable state only, that the
// local user who initiated the Plan still holds every Kubron permission the Catalog requires for
// each Action on the Plan's cluster. It mirrors the access rules of the interactive session
// (auth.Service.accessLocked) without a session: a disabled user, a removed Team member, a role
// downgrade, or a non-admin on an Organization-owned cluster all fail closed.
func validatePlanInitiatorAccess(ctx context.Context, tx pgx.Tx, p plan.Plan, perms PlanActionPermissions) error {
	if perms == nil {
		return plan.ErrUnavailable
	}
	var required []auth.Permission
	for _, action := range p.Payload.Operation.Actions {
		names, err := perms(p.Payload.Operation.Operation.ID, p.Payload.Operation.Operation.Version,
			action.Action.ID, action.Action.Version)
		if err != nil {
			return plan.ErrUnavailable
		}
		for _, name := range names {
			permission := auth.Permission(name)
			if !auth.KnownPermission(permission) || !auth.ClusterScoped(permission) {
				return plan.ErrForbidden
			}
			required = append(required, permission)
		}
	}
	if len(required) == 0 {
		return nil // nothing the Catalog requires of a local user, so nothing to revalidate
	}
	initiator := p.Payload.Provenance.Initiator
	if initiator.Kind != "user" || initiator.ID == "" {
		return plan.ErrForbidden
	}
	var disabled bool
	var orgRole string
	if err := tx.QueryRow(ctx, `SELECT disabled, org_role FROM users WHERE id = $1`, initiator.ID).Scan(&disabled, &orgRole); err != nil || disabled {
		return plan.ErrForbidden
	}
	for _, binding := range p.Payload.Identities {
		var team *string
		if err := tx.QueryRow(ctx, `SELECT team_id FROM clusters WHERE id = $1 AND org_id = $2`,
			binding.ClusterID, p.Owner.OrganizationID).Scan(&team); err != nil {
			return plan.ErrUnavailable
		}
		for _, permission := range required {
			if team == nil || *team == "" {
				if orgRole != "org-admin" {
					return plan.ErrForbidden
				}
				continue
			}
			var role string
			if err := tx.QueryRow(ctx, `SELECT role FROM memberships WHERE user_id = $1 AND team_id = $2`,
				initiator.ID, *team).Scan(&role); err != nil || !auth.Role(role).Has(permission) {
				return plan.ErrForbidden
			}
		}
	}
	return nil
}

// SetCatalogVersion binds this repository view to the server-owned immutable Action Catalog.
func (r *PlanRepository) SetCatalogVersion(version string) error {
	if r == nil || r.s == nil || version == "" {
		return plan.ErrInvalid
	}
	r.catalogVersion = version
	return nil
}

var _ plan.CommitRepository = (*PlanRepository)(nil)

func (s *Store) PlanRepository() (*PlanRepository, error) {
	if s == nil || s.pool == nil || s.ready() != nil {
		return nil, ErrNotInitialized
	}
	return &PlanRepository{s: s, catalogVersion: s.planCatalogVersion, actionFactsResolver: s.planActionFactsResolver,
		actionValidator: s.planActionValidator, actionPermissions: s.planActionPermissions}, nil
}

func ownerArgs(o plan.OwnerScope) (string, string, string) {
	return string(o.Kind), o.OrganizationID, o.TeamID
}

func decodePlan(raw []byte) (plan.Plan, error) {
	var p plan.Plan
	if err := json.Unmarshal(raw, &p); err != nil || p.Validate() != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	return p, nil
}

func decodeApproval(raw []byte) (plan.ApprovalEvent, error) {
	var event plan.ApprovalEvent
	if err := json.Unmarshal(raw, &event); err != nil || event.Validate() != nil {
		return plan.ApprovalEvent{}, plan.ErrUnavailable
	}
	return event, nil
}

func validPlanDigest(value string) bool {
	if len(value) != 71 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

func validPlanIdempotencyKey(value string) bool {
	return value != "" && len(value) <= 128 && !strings.ContainsAny(value, "/\\\x00")
}

func planRevisionScopeKey(owner plan.OwnerScope) string {
	if owner.Kind == plan.OwnerTeam {
		return "t|" + owner.OrganizationID + "|" + owner.TeamID
	}
	return "o|" + owner.OrganizationID + "|"
}

// validatePlanRevisionVector resolves the PostgreSQL-owned revision sources supported
// by this adapter. Unknown domains fail closed until their durable writer participates
// in the same organization fence and exposes an authoritative revision.
func resolvePlanPrincipalRef(ctx context.Context, tx pgx.Tx, encoded string, owner plan.OwnerScope, expectedRevision uint64) (identity.PrincipalRef, error) {
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return identity.PrincipalRef{}, plan.ErrUnavailable
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 2 || parts[1] == "" || owner.Validate() != nil || expectedRevision == 0 {
		return identity.PrincipalRef{}, plan.ErrUnavailable
	}
	kind := identity.PrincipalKind(parts[0])
	if kind != identity.PrincipalTeam && kind != identity.PrincipalService {
		return identity.PrincipalRef{}, plan.ErrUnavailable
	}

	// Resolve actual Principal Owner from the trusted catalog by immutable kind+ID.
	// Plan Owner is only a tenant boundary and is never copied into PrincipalRef.
	var orgID, teamID, ownerKind, ownerTeamID, state string
	var revision int64
	err = tx.QueryRow(ctx, `SELECT org_id,team_id,owner_kind,owner_team_id,state,revision FROM technical_identities
		WHERE principal_kind=$1 AND principal_id=$2`, string(kind), parts[1]).
		Scan(&orgID, &teamID, &ownerKind, &ownerTeamID, &state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.PrincipalRef{}, plan.ErrConflict
	}
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("%w: resolve trusted Principal Owner: %v", plan.ErrUnavailable, err)
	}
	ref := identity.PrincipalRef{Kind: kind, ID: parts[1], OrgID: orgID, TeamID: teamID}
	actualOwner, ownerErr := ref.Owner()
	if ownerErr != nil || ref.Validate() != nil || !ref.IsTechnical() ||
		ownerKind != string(actualOwner.Kind) || ownerTeamID != actualOwner.TeamID ||
		state != string(identity.IdentityActive) || revision <= 0 || uint64(revision) != expectedRevision {
		return identity.PrincipalRef{}, plan.ErrConflict
	}
	if actualOwner.OrgID != owner.OrganizationID {
		return identity.PrincipalRef{}, plan.ErrConflict
	}
	switch kind {
	case identity.PrincipalService:
		if actualOwner.Kind != identity.OwnerOrganization || teamID != "" {
			return identity.PrincipalRef{}, plan.ErrConflict
		}
	case identity.PrincipalTeam:
		if actualOwner.Kind != identity.OwnerTeam || teamID == "" ||
			(owner.Kind == plan.OwnerTeam && teamID != owner.TeamID) {
			return identity.PrincipalRef{}, plan.ErrConflict
		}
	}
	return ref, nil
}

// readPlanAutonomyHead resolves a fact from exactly one permitted owner namespace.
// IDs are not globally owner-qualified, so accepting multiple matches would make a
// revision reference ambiguous and could bind a Plan to the wrong owner's fact.
func readPlanAutonomyHead(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, kind, id string) (uint64, string, string, string, error) {
	rows, err := tx.Query(ctx, `SELECT revision, lifecycle, owner_kind, owner_team_id FROM autonomy_heads
		WHERE kind=$1 AND owner_org_id=$2 AND id=$3 AND (
			(owner_kind='organization' AND owner_team_id='') OR
			($4='team' AND owner_kind='team' AND owner_team_id=$5)
		)
		ORDER BY owner_kind, owner_team_id LIMIT 2`,
		kind, owner.OrganizationID, id, string(owner.Kind), owner.TeamID)
	if err != nil {
		return 0, "", "", "", err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, "", "", "", err
		}
		return 0, "", "", "", pgx.ErrNoRows
	}
	var revision uint64
	var lifecycle, ownerKind, ownerTeamID string
	if err := rows.Scan(&revision, &lifecycle, &ownerKind, &ownerTeamID); err != nil {
		return 0, "", "", "", err
	}
	if rows.Next() {
		return 0, "", "", "", plan.ErrConflict
	}
	if err := rows.Err(); err != nil {
		return 0, "", "", "", err
	}
	return revision, lifecycle, ownerKind, ownerTeamID, nil
}

func validatePlanRevisionVector(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan, catalogVersion string, actionFactsResolver func(string, string) (bool, error), actionValidator PlanActionValidator,
	localPermissionValidator func(context.Context, pgx.Tx, plan.OwnerScope, plan.Plan) error) error {
	targetID := p.Payload.Target.TargetGroupID
	targetRevision := p.Payload.Target.TargetGroupRevision
	if targetID == "" || targetRevision == 0 {
		return fmt.Errorf("%w: missing target group revision", plan.ErrUnavailable)
	}

	if catalogVersion == "" || p.Payload.CatalogVersion != catalogVersion {
		return plan.ErrConflict
	}
	expected := map[string]uint64{
		"target-group/" + targetID:         targetRevision,
		"action-catalog/" + catalogVersion: 1,
	}
	switch p.Payload.Policy.Version {
	case 0:
		expected["autonomy-policy/"+p.Payload.Policy.PolicyRef] = p.Payload.Policy.PolicyRevision
		if p.Payload.Policy.ProfileRef != "" {
			expected["autonomy-profile/"+p.Payload.Policy.ProfileRef] = p.Payload.Policy.ProfileRevision
		}
		if p.Payload.Policy.BindingRef != "" {
			expected["autonomy-binding/"+p.Payload.Policy.BindingRef] = p.Payload.Policy.BindingRevision
		}
	case plan.PolicyDecisionVersion:
		for _, ref := range p.Payload.Policy.Policies {
			expected["autonomy-policy/"+ref.Ref] = ref.Revision
		}
		for _, ref := range p.Payload.Policy.Profiles {
			expected["autonomy-profile/"+ref.Ref] = ref.Revision
		}
		for _, ref := range p.Payload.Policy.Bindings {
			expected["autonomy-binding/"+ref.Ref] = ref.Revision
		}
	default:
		return fmt.Errorf("%w: unsupported Policy decision version", plan.ErrUnavailable)
	}
	if p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
		a := p.Payload.Autonomous
		if a == nil || a.ProcessorPrincipal.Kind != string(identity.PrincipalService) ||
			a.ProcessorPrincipal.ID == "" || a.ProcessorPrincipal.Revision == 0 {
			return fmt.Errorf("%w: missing Autonomous processor principal revision", plan.ErrUnavailable)
		}
		expected["processor-principal/"+a.ProcessorPrincipal.ID] = a.ProcessorPrincipal.Revision
	}
	identityBindings := make(map[string]plan.IdentityBinding, len(p.Payload.Identities))
	principalBindings := make(map[string]identity.PrincipalRef, len(p.Payload.Identities))
	for _, binding := range p.Payload.Identities {
		identityKey := "identity/" + binding.PrincipalRef
		if prior, ok := expected[identityKey]; ok && prior != binding.PrincipalRevision {
			return plan.ErrConflict
		}
		expected[identityKey] = binding.PrincipalRevision
		bindingKey := "credential-binding/" + binding.CredentialBindingRef
		if _, duplicate := identityBindings[binding.CredentialBindingRef]; duplicate {
			// One credential binding is bound to exactly one cluster. Reusing the same
			// durable binding for multiple Plan identity entries is ambiguous.
			return plan.ErrConflict
		}
		if prior, ok := expected[bindingKey]; ok && prior != binding.CredentialBindingRevision {
			return plan.ErrConflict
		}
		expected[bindingKey] = binding.CredentialBindingRevision
		if binding.CredentialVersion > 0 {
			expected["credential/"+binding.CredentialBindingRef] = binding.CredentialVersion
		} else {
			return fmt.Errorf("%w: missing credential version for binding %q", plan.ErrUnavailable, binding.CredentialBindingRef)
		}
		principal, err := resolvePlanPrincipalRef(ctx, tx, binding.PrincipalRef, owner, binding.PrincipalRevision)
		if err != nil || principal.OrgID != owner.OrganizationID {
			return fmt.Errorf("%w: decode Plan principal reference %q", plan.ErrUnavailable, binding.PrincipalRef)
		}
		if principal.Kind == identity.PrincipalTeam {
			if principal.TeamID == "" || (owner.Kind == plan.OwnerTeam && principal.TeamID != owner.TeamID) {
				return plan.ErrConflict
			}
		} else if principal.Kind != identity.PrincipalService || principal.TeamID != "" {
			return plan.ErrConflict
		}
		if _, duplicate := principalBindings[binding.PrincipalRef]; duplicate {
			return plan.ErrConflict
		}
		principalBindings[binding.PrincipalRef] = principal
		identityBindings[binding.CredentialBindingRef] = binding
	}
	for _, item := range p.Payload.Revisions.Items {
		switch item.Domain {
		case "grant", "authorization-grant", "delegation", "authorization-delegation", "local-permission":
			expected[item.Domain+"/"+item.Ref] = item.Value
		}
	}
	seen := make(map[string]bool, len(expected))
	var validGrants []authorization.Grant
	var validDelegations []authorization.Delegation
	localPermissionsValidated := false
	for _, item := range p.Payload.Revisions.Items {
		key := item.Domain + "/" + item.Ref
		want, required := expected[key]
		if !required {
			return fmt.Errorf("%w: unexpected revision vector item %s", plan.ErrUnavailable, key)
		}
		if seen[key] || item.Value != want {
			return plan.ErrConflict
		}
		switch item.Domain {
		case "action-catalog":
			if item.Ref != catalogVersion || item.Value != 1 {
				return plan.ErrConflict
			}
		case "target-group":
			var current uint64
			err := tx.QueryRow(ctx, `SELECT revision FROM target_groups
				WHERE id=$1 AND state='active' AND visible_to @> ARRAY[$2]::text[]`,
				item.Ref, planRevisionScopeKey(owner)).Scan(&current)
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, plan.ErrConflict) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read target-group revision %q: %v", plan.ErrUnavailable, item.Ref, err)
			}
			if current != item.Value {
				return plan.ErrConflict
			}
		case "autonomy-policy", "autonomy-profile", "autonomy-binding":
			kind := strings.TrimPrefix(item.Domain, "autonomy-")
			current, lifecycle, ownerKind, ownerTeamID, err := readPlanAutonomyHead(ctx, tx, owner, kind, item.Ref)
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, plan.ErrConflict) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read Autonomy revision %s/%s: %v", plan.ErrUnavailable, kind, item.Ref, err)
			}
			ownerMatches := ownerKind == "organization" && ownerTeamID == ""
			if owner.Kind == plan.OwnerTeam {
				ownerMatches = ownerMatches || (ownerKind == "team" && ownerTeamID == owner.TeamID)
			}
			if current != item.Value || lifecycle != "active" || !ownerMatches {
				return plan.ErrConflict
			}
		case "identity":
			principal, ok := principalBindings[strings.TrimPrefix(item.Ref, "identity/")]
			if !ok {
				return fmt.Errorf("%w: missing principal binding for identity revision %q", plan.ErrUnavailable, item.Ref)
			}
			principalOwner, ownerErr := principal.Owner()
			if ownerErr != nil {
				return fmt.Errorf("%w: resolve principal owner %q", plan.ErrUnavailable, item.Ref)
			}
			var current uint64
			var state, auditEventID string
			err := tx.QueryRow(ctx, `SELECT revision,state,document->>'LastAuditEventID'
				FROM technical_identities
				WHERE principal_kind=$1 AND principal_id=$2 AND org_id=$3 AND team_id=$4
				  AND owner_kind=$5 AND owner_team_id=$6`,
				string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID,
				string(principalOwner.Kind), principalOwner.TeamID).
				Scan(&current, &state, &auditEventID)
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read technical identity %q: %v", plan.ErrUnavailable, principal.ID, err)
			}
			if current != item.Value || state != string(identity.IdentityActive) {
				return plan.ErrConflict
			}
			succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, auditEventID)
			if auditErr != nil {
				return fmt.Errorf("%w: verify identity audit outcome %q: %v", plan.ErrUnavailable, auditEventID, auditErr)
			}
			if !succeeded {
				return plan.ErrConflict
			}
		case "credential-binding":
			binding, ok := identityBindings[item.Ref]
			principal, principalOK := principalBindings[binding.PrincipalRef]
			if !ok || !principalOK {
				return fmt.Errorf("%w: missing principal or credential binding for revision %q", plan.ErrUnavailable, item.Ref)
			}
			var current uint64
			var state, storedPrincipalKind, storedPrincipalID, storedOrg, storedTeam, clusterID, auditEventID string
			err := tx.QueryRow(ctx, `SELECT revision,state,principal_kind,principal_id,org_id,team_id,cluster_id,document->>'LastAuditEventID'
				FROM identity_credential_bindings WHERE binding_id=$1 AND principal_kind=$2 AND principal_id=$3
				  AND org_id=$4 AND team_id=$5 AND cluster_id=$6`,
				item.Ref, string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID, binding.ClusterID).Scan(
				&current, &state, &storedPrincipalKind, &storedPrincipalID, &storedOrg, &storedTeam, &clusterID, &auditEventID)
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read credential binding %q: %v", plan.ErrUnavailable, item.Ref, err)
			}
			if current != item.Value || state != string(identity.BindingActive) ||
				storedPrincipalKind != string(principal.Kind) || storedPrincipalID != principal.ID ||
				storedOrg != principal.OrgID || storedTeam != principal.TeamID || clusterID != binding.ClusterID {
				return plan.ErrConflict
			}
			succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, auditEventID)
			if auditErr != nil {
				return fmt.Errorf("%w: verify credential-binding audit outcome %q: %v", plan.ErrUnavailable, auditEventID, auditErr)
			}
			if !succeeded {
				return plan.ErrConflict
			}
			var clusterOwned bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(
				SELECT 1 FROM clusters c
				WHERE c.id=$1 AND c.org_id=$2)`,
				clusterID, owner.OrganizationID).Scan(&clusterOwned); err != nil {
				return fmt.Errorf("%w: verify credential cluster ownership %q: %v", plan.ErrUnavailable, clusterID, err)
			}
			if !clusterOwned {
				return plan.ErrConflict
			}
		case "credential":
			binding, ok := identityBindings[strings.TrimPrefix(item.Ref, "credential/")]
			if !ok {
				return fmt.Errorf("%w: missing binding for credential revision %q", plan.ErrUnavailable, item.Ref)
			}
			principal, ok := principalBindings[binding.PrincipalRef]
			if !ok {
				return fmt.Errorf("%w: missing principal for credential revision %q", plan.ErrUnavailable, item.Ref)
			}
			var current uint64
			var auditEventID string
			err := tx.QueryRow(ctx, `SELECT version,last_audit_event_id FROM principal_credentials
				WHERE cluster_id=$1 AND principal_kind=$2 AND principal_id=$3 AND org_id=$4 AND team_id=$5
				  AND binding_id=$6 AND (expires_at IS NULL OR expires_at > clock_timestamp())`,
				binding.ClusterID, string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID,
				binding.CredentialBindingRef).Scan(&current, &auditEventID)
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read credential version %q: %v", plan.ErrUnavailable, item.Ref, err)
			}
			if current != item.Value {
				return plan.ErrConflict
			}
			succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, auditEventID)
			if auditErr != nil {
				return fmt.Errorf("%w: verify credential audit outcome %q: %v", plan.ErrUnavailable, auditEventID, auditErr)
			}
			if !succeeded {
				return plan.ErrConflict
			}
		case "grant", "authorization-grant":
			var current, grantPrincipalRevision, currentPrincipalRevision uint64
			var state, principalKind, principalID, teamID, auditEventID string
			var document []byte
			err := tx.QueryRow(ctx, `SELECT g.revision,g.state,g.principal_kind,g.principal_id,g.team_id,g.principal_revision,i.revision,g.document->>'LastAuditEventID',g.document
				FROM authorization_grants g
				JOIN technical_identities i ON i.principal_kind=g.principal_kind AND i.principal_id=g.principal_id
					AND i.org_id=g.org_id AND i.team_id=g.team_id AND i.state='active'
				WHERE g.grant_id=$1 AND g.org_id=$2 AND
					(g.document->>'ExpiresAt')::timestamptz > clock_timestamp() AND
					(g.document #>> '{Constraints,NotBefore}' IS NULL OR
					 (g.document #>> '{Constraints,NotBefore}')::timestamptz <= clock_timestamp())`,
				item.Ref, owner.OrganizationID).Scan(&current, &state, &principalKind, &principalID, &teamID, &grantPrincipalRevision, &currentPrincipalRevision, &auditEventID, &document)
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read authorization Grant %q: %v", plan.ErrUnavailable, item.Ref, err)
			}
			if current != item.Value || state != "active" || grantPrincipalRevision == 0 ||
				grantPrincipalRevision != currentPrincipalRevision {
				return plan.ErrConflict
			}
			matchedPrincipal := false
			for _, principal := range principalBindings {
				if string(principal.Kind) == principalKind && principal.ID == principalID &&
					principal.OrgID == owner.OrganizationID && principal.TeamID == teamID {
					matchedPrincipal = true
					break
				}
			}
			if !matchedPrincipal {
				return plan.ErrConflict
			}
			switch owner.Kind {
			case plan.OwnerTeam:
				if !((principalKind == string(identity.PrincipalTeam) && teamID == owner.TeamID) ||
					(principalKind == string(identity.PrincipalService) && teamID == "")) {
					return plan.ErrConflict
				}
			case plan.OwnerOrganization:
				// Organization Plans may use a TeamPrincipal only for its own Team target.
				// validatePlanAuthorizationCoverage independently resolves Cluster Owner and
				// requires that exact Team to own the target; Plan Owner never supplies it.
				if !((principalKind == string(identity.PrincipalService) && teamID == "") ||
					(principalKind == string(identity.PrincipalTeam) && teamID != "")) {
					return plan.ErrConflict
				}
			default:
				return plan.ErrConflict
			}
			succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, auditEventID)
			if auditErr != nil {
				return fmt.Errorf("%w: verify Grant audit outcome %q: %v", plan.ErrUnavailable, auditEventID, auditErr)
			}
			if !succeeded {
				return plan.ErrConflict
			}
			var grant authorization.Grant
			if !strictJSON(document, &grant) || grant.Validate() != nil || grant.ID != item.Ref || grant.Revision != item.Value {
				return fmt.Errorf("%w: invalid authorization Grant document %q", plan.ErrUnavailable, item.Ref)
			}
			validGrants = append(validGrants, grant)
		case "delegation", "authorization-delegation":
			var current, delegationPrincipalRevision, currentPrincipalRevision uint64
			var state, ownerTeamID, servicePrincipalID, auditEventID string
			var document []byte
			err := tx.QueryRow(ctx, `SELECT d.revision,d.state,d.owner_team_id,d.service_principal_id,d.principal_revision,i.revision,d.document->>'LastAuditEventID',d.document
				FROM authorization_delegations d
				JOIN teams t ON t.id=d.owner_team_id AND t.org_id=d.org_id
				JOIN technical_identities i ON i.principal_kind='service' AND i.principal_id=d.service_principal_id
					AND i.org_id=d.org_id AND i.state='active'
				WHERE d.delegation_id=$1 AND d.org_id=$2 AND
					(d.document->>'ExpiresAt')::timestamptz > clock_timestamp() AND
					(d.document #>> '{Constraints,NotBefore}' IS NULL OR
					 (d.document #>> '{Constraints,NotBefore}')::timestamptz <= clock_timestamp())`,
				item.Ref, owner.OrganizationID).Scan(&current, &state, &ownerTeamID, &servicePrincipalID, &delegationPrincipalRevision, &currentPrincipalRevision, &auditEventID, &document)
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			if err != nil {
				return fmt.Errorf("%w: read authorization Delegation %q: %v", plan.ErrUnavailable, item.Ref, err)
			}
			// Delegations are granted by, and scoped to, exactly one Team. Their
			// applicability follows the exact Cluster Owner and target scope, not Plan Owner.
			matchedService := false
			for _, principal := range principalBindings {
				if principal.Kind == identity.PrincipalService && principal.ID == servicePrincipalID &&
					principal.OrgID == owner.OrganizationID && principal.TeamID == "" {
					matchedService = true
					break
				}
			}
			if current != item.Value || state != "active" || ownerTeamID == "" || !matchedService ||
				delegationPrincipalRevision == 0 || delegationPrincipalRevision != currentPrincipalRevision {
				return plan.ErrConflict
			}
			succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, auditEventID)
			if auditErr != nil {
				return fmt.Errorf("%w: verify Delegation audit outcome %q: %v", plan.ErrUnavailable, auditEventID, auditErr)
			}
			if !succeeded {
				return plan.ErrConflict
			}
			var delegation authorization.Delegation
			if !strictJSON(document, &delegation) || delegation.Validate() != nil ||
				delegation.ID != item.Ref || delegation.Revision != item.Value {
				return fmt.Errorf("%w: invalid authorization Delegation document %q", plan.ErrUnavailable, item.Ref)
			}
			validDelegations = append(validDelegations, delegation)
		case "processor-principal":
			a := p.Payload.Autonomous
			if p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous || a == nil ||
				item.Ref != a.ProcessorPrincipal.ID || item.Value != a.ProcessorPrincipal.Revision {
				return plan.ErrConflict
			}
			processor := identity.PrincipalRef{Kind: identity.PrincipalService, ID: item.Ref, OrgID: owner.OrganizationID}
			if err := validateAutonomousProcessingAuthorizationTx(ctx, tx, p, processor, a.ProcessingAuthorization); err != nil {
				return fmt.Errorf("validate processor authorization revision %q: %w", item.Ref, err)
			}
		case "local-permission":
			if p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous || localPermissionValidator == nil {
				return plan.ErrConflict
			}
			if !localPermissionsValidated {
				if err := localPermissionValidator(ctx, tx, owner, p); err != nil {
					return fmt.Errorf("validate LocalPermission revision vector: %w", err)
				}
				localPermissionsValidated = true
			}
		default:
			return fmt.Errorf("%w: unsupported Plan revision domain %q", plan.ErrUnavailable, item.Domain)
		}
		seen[key] = true
	}
	// Run the same in-transaction validation when the Plan has no local-permission
	// revision item. This proves that the Catalog requires no missing grant and keeps
	// every Autonomous Plan on the same production validator path.
	if p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous && !localPermissionsValidated {
		if localPermissionValidator == nil {
			return plan.ErrUnavailable

		}
		if err := localPermissionValidator(ctx, tx, owner, p); err != nil {
			return fmt.Errorf("validate LocalPermission revision vector: %w", err)
		}
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%w: revision vector incomplete: seen=%d expected=%d", plan.ErrUnavailable, len(seen), len(expected))
	}
	if err := validatePlanAuthorizationCoverage(ctx, tx, owner, p, principalBindings, validGrants, validDelegations, actionFactsResolver, actionValidator); err != nil {
		return fmt.Errorf("Plan authorization coverage: %w", err)
	}
	if err := validatePlanAutonomyCompleteness(ctx, tx, owner, p); err != nil {
		return fmt.Errorf("Plan Autonomy completeness: %w", err)
	}
	return nil
}

func validatePlanAutonomyCompleteness(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan) error {
	if p.Payload.Policy.Version != plan.PolicyDecisionVersion {
		// Historical v0 Plans retain their historical digest and read semantics. New Web Plans are v1.
		return nil
	}
	var snapshotDoc []byte
	if err := tx.QueryRow(ctx, `SELECT doc FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef).Scan(&snapshotDoc); err != nil {
		return fmt.Errorf("%w: read TargetSnapshot %q: %v", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, err)
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotDoc, &snapshot) {
		return fmt.Errorf("%w: invalid TargetSnapshot document %q", plan.ErrUnavailable, p.Payload.Target.SnapshotRef)
	}
	if err := snapshot.Validate(); err != nil {
		return fmt.Errorf("%w: invalid TargetSnapshot %q: %v", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, err)
	}
	if len(snapshot.Targets) != 1 {
		return fmt.Errorf("%w: TargetSnapshot %q has %d targets", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, len(snapshot.Targets))
	}
	resolved := snapshot.Targets[0]
	var policies []autonomy.Policy
	var profiles []autonomy.Profile
	var bindings []autonomy.Binding
	policyIDs := make(map[string]bool)
	profileIDs := make(map[string]bool)
	bindingIDs := make(map[string]bool)
	rows, err := tx.Query(ctx, `SELECT h.kind,h.id,h.revision,h.lifecycle,r.doc,h.owner_kind,h.owner_team_id
		FROM autonomy_heads h LEFT JOIN autonomy_revisions r
		  ON r.kind=h.kind AND r.owner_org_id=h.owner_org_id AND r.owner_team_id=h.owner_team_id
		 AND r.id=h.id AND r.revision=h.revision
		WHERE h.owner_org_id=$1 AND (
			(h.owner_kind='organization' AND h.owner_team_id='') OR
			($2='team' AND h.owner_kind='team' AND h.owner_team_id=$3)
		)
		ORDER BY h.kind,h.id`, owner.OrganizationID, string(owner.Kind), owner.TeamID)
	if err != nil {
		return fmt.Errorf("%w: query Autonomy heads: %v", plan.ErrUnavailable, err)
	}
	for rows.Next() {
		var kind, id, lifecycle, ownerKind, ownerTeamID string
		var revision int64
		var doc []byte
		if err := rows.Scan(&kind, &id, &revision, &lifecycle, &doc, &ownerKind, &ownerTeamID); err != nil {
			rows.Close()
			return fmt.Errorf("%w: scan Autonomy head: %v", plan.ErrUnavailable, err)
		}
		if doc == nil {
			rows.Close()
			return plan.ErrConflict
		}
		recordOwner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(ownerKind), OrganizationID: owner.OrganizationID, TeamID: ownerTeamID}
		if !(recordOwner.Kind == autonomy.OwnerOrganization && recordOwner.TeamID == "") &&
			!(owner.Kind == plan.OwnerTeam && recordOwner.Kind == autonomy.OwnerTeam && recordOwner.TeamID == owner.TeamID) {
			rows.Close()
			return fmt.Errorf("%w: Autonomy head owner mismatch kind=%q team=%q plan_owner=%q/%q", plan.ErrUnavailable, ownerKind, ownerTeamID, owner.Kind, owner.TeamID)
		}
		switch kind {
		case "policy":
			var v autonomy.Policy
			if !strictJSON(doc, &v) || v.Validate() != nil || v.ID != id ||
				v.Owner != recordOwner || v.Revision != uint64(revision) || string(v.Lifecycle) != lifecycle {
				rows.Close()
				return fmt.Errorf("%w: invalid Autonomy Policy document id=%q", plan.ErrUnavailable, id)
			}
			if policyIDs[v.ID] {
				rows.Close()
				return fmt.Errorf("%w: duplicate Autonomy Policy id=%q", plan.ErrUnavailable, v.ID)
			}
			policyIDs[v.ID] = true
			policies = append(policies, v)
		case "profile":
			var v autonomy.Profile
			if !strictJSON(doc, &v) || v.Validate() != nil || v.ID != id ||
				v.Owner != recordOwner || v.Revision != uint64(revision) || string(v.Lifecycle) != lifecycle {
				rows.Close()
				return fmt.Errorf("%w: invalid Autonomy Profile document id=%q", plan.ErrUnavailable, id)
			}
			if profileIDs[v.ID] {
				rows.Close()
				return fmt.Errorf("%w: duplicate Autonomy Profile id=%q", plan.ErrUnavailable, v.ID)
			}
			profileIDs[v.ID] = true
			profiles = append(profiles, v)
		case "binding":
			var v autonomy.Binding
			if !strictJSON(doc, &v) || v.Validate() != nil || v.ID != id ||
				v.Owner != recordOwner || v.Revision != uint64(revision) || string(v.Lifecycle) != lifecycle {
				rows.Close()
				return fmt.Errorf("%w: invalid Autonomy Binding document id=%q", plan.ErrUnavailable, id)
			}
			if bindingIDs[v.ID] {
				rows.Close()
				return fmt.Errorf("%w: duplicate Autonomy Binding id=%q", plan.ErrUnavailable, v.ID)
			}
			bindingIDs[v.ID] = true
			bindings = append(bindings, v)
		default:
			rows.Close()
			return fmt.Errorf("%w: unsupported Autonomy fact kind=%q", plan.ErrUnavailable, kind)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: iterate Autonomy heads: %v", plan.ErrUnavailable, err)
	}

	expectedPolicies := make(map[string]uint64)
	expectedProfiles := make(map[string]uint64)
	expectedBindings := make(map[string]uint64)
	for _, action := range p.Payload.Operation.Actions {
		scope := autonomy.ScopeRef{
			Kind: autonomy.ScopeAction, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID,
			ClusterID: resolved.Identity.ClusterID, Namespace: resolved.Identity.Namespace,
			ObjectUID: resolved.Identity.UID, ActionID: action.Action.ID, ActionVersion: action.Action.Version,
			TargetGroupID: snapshot.GroupID,
		}
		actionPolicies := make(map[string]uint64)
		actionProfiles := make(map[string]uint64)
		actionBindings := make(map[string]uint64)
		for _, policy := range policies {
			if policy.Lifecycle != autonomy.Active {
				continue
			}
			applies, err := plan.AutonomyScopeApplies(policy.Scope, scope, snapshot.GroupID, resolved)
			if err != nil {
				return plan.ErrConflict
			}
			if applies {
				expectedPolicies[policy.ID] = policy.Revision
				actionPolicies[policy.ID] = policy.Revision
			}
		}
		profileIDs := make(map[string]bool)
		for _, binding := range bindings {
			if binding.Lifecycle != autonomy.Active {
				continue
			}
			applies, err := plan.AutonomyScopeApplies(binding.Scope, scope, snapshot.GroupID, resolved)
			if err != nil {
				return plan.ErrConflict
			}
			if applies {
				expectedBindings[binding.ID] = binding.Revision
				actionBindings[binding.ID] = binding.Revision
				profileIDs[binding.ProfileID] = true
			}
		}
		for id := range profileIDs {
			found := false
			for _, profile := range profiles {
				if profile.ID == id && profile.Lifecycle == autonomy.Active {
					expectedProfiles[id] = profile.Revision
					actionProfiles[id] = profile.Revision
					found = true
					break
				}
			}
			if !found {
				return plan.ErrConflict
			}
		}
		actionDecisionFound := false
		for _, actionDecision := range p.Payload.Policy.ActionDecisions {
			if actionDecision.Action == action.Action {
				if p.Payload.Policy.NoApplicablePolicy {
					if len(actionDecision.Policies) != 0 || len(actionDecision.Profiles) != 0 || len(actionDecision.Bindings) != 0 {
						return plan.ErrConflict
					}
				} else if !planFactRefsEqual(actionDecision.Policies, actionPolicies) ||
					!planFactRefsEqual(actionDecision.Profiles, actionProfiles) ||
					!planFactRefsEqual(actionDecision.Bindings, actionBindings) {
					return plan.ErrConflict
				}
				actionDecisionFound = true
				break
			}
		}
		if !actionDecisionFound {
			return plan.ErrConflict
		}
	}
	decision := p.Payload.Policy
	if decision.NoApplicablePolicy {
		if len(expectedPolicies) != 0 || len(decision.Policies) != 0 ||
			len(decision.Profiles) != 0 || len(decision.Bindings) != 0 ||
			decision.Decision != string(autonomy.Observe) || decision.Allowed ||
			decision.MutatingAllowed || decision.Risk != 0 || !planHasReason(decision.ReasonCodes, "no_applicable_policy") {
			return plan.ErrConflict
		}
		return nil
	}
	if len(expectedPolicies) == 0 ||
		!planFactRefsEqual(decision.Policies, expectedPolicies) ||
		!planFactRefsEqual(decision.Profiles, expectedProfiles) ||
		!planFactRefsEqual(decision.Bindings, expectedBindings) {
		return plan.ErrConflict
	}
	return nil
}

func planHasReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func planFactRefsEqual(actual []plan.PolicyFactRef, expected map[string]uint64) bool {
	if len(actual) != len(expected) {
		return false
	}
	for _, ref := range actual {
		revision, ok := expected[ref.Ref]
		if !ok || revision != ref.Revision {
			return false
		}
	}
	return true
}

func snapshotClusterOwner(snapshot target.TargetSnapshot, clusterID string) (target.OwnerScope, error) {
	var found target.OwnerScope
	matches := 0
	for _, observation := range snapshot.Owners {
		if observation.ClusterID != clusterID {
			continue
		}
		matches++
		found = observation.Owner
	}
	if matches != 1 || found.Validate() != nil {
		return target.OwnerScope{}, plan.ErrConflict
	}
	return found, nil
}

func validatePlanAuthorizationCoverage(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan,
	principals map[string]identity.PrincipalRef, grants []authorization.Grant,
	delegations []authorization.Delegation, actionFactsResolver func(string, string) (bool, error), actionValidator PlanActionValidator) error {
	if actionFactsResolver == nil || actionValidator == nil || len(principals) != 1 || len(p.Payload.Operation.Actions) == 0 {
		return fmt.Errorf("%w: authorization coverage inputs resolver=%t principals=%d actions=%d", plan.ErrUnavailable, actionFactsResolver != nil, len(principals), len(p.Payload.Operation.Actions))
	}
	var principal identity.PrincipalRef
	for _, ref := range principals {
		principal = ref
	}
	// A stored Grant/Delegation with PrincipalRevision=0 (or an older revision) is
	// inspectable/revocable legacy state, not an applicable authorization rule. Resolve
	// the exact Plan-bound revision once and exclude stale records from coverage below.
	var principalRevision uint64
	for _, binding := range p.Payload.Identities {
		ref, err := resolvePlanPrincipalRef(ctx, tx, binding.PrincipalRef, owner, binding.PrincipalRevision)
		if err != nil || ref != principal {
			return fmt.Errorf("%w: Plan principal binding does not match authorization principal", plan.ErrConflict)
		}
		if principalRevision != 0 && principalRevision != binding.PrincipalRevision {
			return fmt.Errorf("%w: Plan identity bindings have different principal revisions", plan.ErrConflict)
		}
		principalRevision = binding.PrincipalRevision
	}
	if principalRevision == 0 {
		return fmt.Errorf("%w: Plan has no technical principal revision for authorization coverage", plan.ErrConflict)
	}
	var snapshotDoc []byte
	if err := tx.QueryRow(ctx, `SELECT doc FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef).Scan(&snapshotDoc); err != nil {
		return fmt.Errorf("%w: authorization coverage read TargetSnapshot %q: %v", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, err)
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotDoc, &snapshot) {
		return fmt.Errorf("%w: authorization coverage invalid TargetSnapshot document %q", plan.ErrUnavailable, p.Payload.Target.SnapshotRef)
	}
	if err := snapshot.Validate(); err != nil {
		return fmt.Errorf("%w: authorization coverage invalid TargetSnapshot %q: %v", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, err)
	}
	if len(snapshot.Targets) != 1 {
		return fmt.Errorf("%w: authorization coverage TargetSnapshot %q has %d targets", plan.ErrUnavailable, p.Payload.Target.SnapshotRef, len(snapshot.Targets))
	}
	resolved := snapshot.Targets[0]
	t := resolved.Identity
	expectedClusterOwner, err := snapshotClusterOwner(snapshot, t.ClusterID)
	if err != nil {
		return plan.ErrConflict
	}
	var clusterOrgID string
	var teamOwner sql.NullString
	var environment string
	if err := tx.QueryRow(ctx, `SELECT c.org_id,c.team_id,c.environment FROM clusters c
		LEFT JOIN teams tm ON tm.id=c.team_id AND tm.org_id=c.org_id
		WHERE c.id=$1 AND c.org_id=$2 AND (c.team_id IS NULL OR tm.id IS NOT NULL)`,
		t.ClusterID, owner.OrganizationID).Scan(&clusterOrgID, &teamOwner, &environment); err != nil {
		return plan.ErrConflict
	}
	teamID := teamOwner.String
	currentClusterOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: clusterOrgID}
	if teamID != "" {
		currentClusterOwner.Kind = target.OwnerTeam
		currentClusterOwner.TeamID = teamID
	}
	if currentClusterOwner.Validate() != nil || currentClusterOwner != expectedClusterOwner {
		return fmt.Errorf("%w: authorization coverage target cluster owner changed", plan.ErrConflict)
	}
	if principal.Kind == identity.PrincipalTeam && (teamID == "" || principal.TeamID != teamID) {
		return fmt.Errorf("%w: Team principal does not own the target cluster", plan.ErrConflict)
	}
	if principal.Kind != identity.PrincipalTeam && principal.Kind != identity.PrincipalService {
		return fmt.Errorf("%w: unsupported principal kind for authorization coverage", plan.ErrConflict)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return fmt.Errorf("%w: authorization coverage clock: %v", plan.ErrUnavailable, err)
	}

	recordedGrants := make(map[string]uint64, len(grants))
	for _, grant := range grants {
		if grant.Principal != principal || recordedGrants[grant.ID] != 0 {
			return fmt.Errorf("%w: authorization coverage duplicate or foreign Grant %q", plan.ErrUnavailable, grant.ID)
		}
		recordedGrants[grant.ID] = grant.Revision
	}
	recordedDelegations := make(map[string]uint64, len(delegations))
	for _, delegation := range delegations {
		if delegation.ServicePrincipal != principal || recordedDelegations[delegation.ID] != 0 {
			return fmt.Errorf("%w: authorization coverage duplicate or foreign Delegation %q", plan.ErrUnavailable, delegation.ID)
		}
		recordedDelegations[delegation.ID] = delegation.Revision
	}

	allGrants := make([]authorization.Grant, 0)
	rows, err := tx.Query(ctx, `SELECT grant_id,revision,state,document FROM authorization_grants
		WHERE org_id=$1 AND principal_kind=$2 AND principal_id=$3 AND team_id=$4 AND state='active'
		ORDER BY grant_id`, principal.OrgID, string(principal.Kind), principal.ID, principal.TeamID)
	if err != nil {
		return fmt.Errorf("%w: authorization coverage query Grants: %v", plan.ErrUnavailable, err)
	}
	for rows.Next() {
		var id, state string
		var revision int64
		var document []byte
		if err := rows.Scan(&id, &revision, &state, &document); err != nil {
			rows.Close()
			return fmt.Errorf("%w: authorization coverage scan Grant: %v", plan.ErrUnavailable, err)
		}
		var grant authorization.Grant
		if !strictJSON(document, &grant) || grant.Validate() != nil || grant.ID != id ||
			grant.Revision != uint64(revision) || string(grant.State) != state || grant.Principal != principal {
			rows.Close()
			return fmt.Errorf("%w: authorization coverage invalid Grant document %q", plan.ErrUnavailable, id)
		}
		allGrants = append(allGrants, grant)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%w: authorization coverage iterate Grants: %v", plan.ErrUnavailable, err)
	}

	allDelegations := make([]authorization.Delegation, 0)
	if principal.Kind == identity.PrincipalService {
		rows, err = tx.Query(ctx, `SELECT delegation_id,revision,state,owner_team_id,document FROM authorization_delegations
			WHERE org_id=$1 AND service_principal_id=$2 AND owner_team_id=$3 AND state='active' ORDER BY delegation_id`,
			principal.OrgID, principal.ID, teamID)
		if err != nil {
			return fmt.Errorf("%w: authorization coverage query Delegations: %v", plan.ErrUnavailable, err)
		}
		for rows.Next() {
			var id, state, ownerTeamID string
			var revision int64
			var document []byte
			if err := rows.Scan(&id, &revision, &state, &ownerTeamID, &document); err != nil {
				rows.Close()
				return fmt.Errorf("%w: authorization coverage scan Delegation: %v", plan.ErrUnavailable, err)
			}
			var delegation authorization.Delegation
			if !strictJSON(document, &delegation) || delegation.Validate() != nil ||
				delegation.ID != id || delegation.Revision != uint64(revision) ||
				string(delegation.State) != state || delegation.OwnerTeamID != ownerTeamID ||
				delegation.ServicePrincipal != principal {
				rows.Close()
				return fmt.Errorf("%w: authorization coverage invalid Delegation document %q", plan.ErrUnavailable, id)
			}
			allDelegations = append(allDelegations, delegation)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("%w: authorization coverage iterate Delegations: %v", plan.ErrUnavailable, err)
		}
	}

	expectedGrants := make(map[string]uint64)
	expectedDelegations := make(map[string]uint64)
	targetRef := authorization.TargetRef{
		ClusterID: t.ClusterID, Group: t.Group, Version: t.Version, Resource: t.Resource,
		Namespace: t.Namespace, Name: t.Name, UID: t.UID,
	}
	for _, actionInput := range p.Payload.Operation.Actions {
		destructive, err := actionFactsResolver(p.Payload.Operation.Operation.ID, actionInput.Action.ID)
		if err != nil {
			return fmt.Errorf("authorization action facts: %w", err)
		}
		if destructive {
			return plan.ErrForbidden
		}
		// Target Identity is the committed Snapshot's resolved target (UID-bound), never the Action
		// Inputs. The validator re-checks Phase 5 eligibility, strict Catalog inputs (incl. cross-field
		// rules and digest), target constraints and the Approval floor; it never calls an Adapter.
		if err := actionValidator(p.Payload.Operation, actionInput, resolved, p.Payload.Approvals,
			p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous); err != nil {
			return fmt.Errorf("authorization coverage Action validation: %w", err)
		}
		if principal.Kind == identity.PrincipalService && teamID != "" {
			var matching []authorization.Delegation
			for _, delegation := range allDelegations {
				if delegation.PrincipalRevision != principalRevision ||
					delegation.OrgID != owner.OrganizationID || delegation.OwnerTeamID != teamID ||
					!delegation.ExpiresAt.After(now) ||
					!containsAuthorizationAction(delegation.Actions, p.Payload.Operation.Operation.ID, actionInput.Action.ID) ||
					!planTargetScopeCovers(delegation.Targets, owner.OrganizationID, teamID, targetRef) ||
					!planAuthorizationConstraintsAllow(delegation.Constraints, environment, destructive, now) {
					continue
				}
				succeeded, err := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, delegation.LastAuditEventID)
				if err != nil || !succeeded {
					return fmt.Errorf("%w: authorization coverage Delegation audit outcome %q: succeeded=%t err=%v", plan.ErrUnavailable, delegation.LastAuditEventID, succeeded, err)
				}
				matching = append(matching, delegation)
			}
			if len(matching) != 1 {
				return fmt.Errorf("%w: expected exactly one applicable Delegation for action %s/%s, found %d", plan.ErrConflict, p.Payload.Operation.Operation.ID, actionInput.Action.ID, len(matching))
			}
			expectedDelegations[matching[0].ID] = matching[0].Revision
		}
		matched := 0
		for _, grant := range allGrants {
			if grant.PrincipalRevision != principalRevision || !grant.ExpiresAt.After(now) ||
				!containsAuthorizationAction(grant.Actions, p.Payload.Operation.Operation.ID, actionInput.Action.ID) ||
				!planTargetScopeCovers(grant.Targets, owner.OrganizationID, teamID, targetRef) ||
				!planAuthorizationConstraintsAllow(grant.Constraints, environment, destructive, now) {
				continue
			}
			succeeded, err := criticalOutcomeSucceeded(ctx, tx, owner.OrganizationID, grant.LastAuditEventID)
			if err != nil || !succeeded {
				return fmt.Errorf("%w: authorization coverage Grant audit outcome %q: succeeded=%t err=%v", plan.ErrUnavailable, grant.LastAuditEventID, succeeded, err)
			}
			expectedGrants[grant.ID] = grant.Revision
			matched++
		}
		if matched == 0 {
			return fmt.Errorf("%w: no current audited Grant covers action %s/%s for the exact target and principal revision %d", plan.ErrConflict, p.Payload.Operation.Operation.ID, actionInput.Action.ID, principalRevision)
		}
	}
	if !planRevisionRefsEqual(recordedGrants, expectedGrants) ||
		!planRevisionRefsEqual(recordedDelegations, expectedDelegations) {
		return fmt.Errorf("%w: Plan Grant/Delegation revision vector does not equal current applicable coverage (grants recorded=%d expected=%d, delegations recorded=%d expected=%d)", plan.ErrConflict, len(recordedGrants), len(expectedGrants), len(recordedDelegations), len(expectedDelegations))
	}
	return nil
}

func planRevisionRefsEqual(actual, expected map[string]uint64) bool {
	if len(actual) != len(expected) {
		return false
	}
	for id, revision := range actual {
		if expected[id] != revision {
			return false
		}
	}
	return true
}

func containsAuthorizationAction(actions []authorization.OperationAction, operationID, actionID string) bool {
	for _, action := range actions {
		if action.OperationID == operationID && action.ActionID == actionID {
			return true
		}
	}
	return false
}

func planTargetScopeCovers(scope authorization.TargetScope, orgID, teamID string, target authorization.TargetRef) bool {
	if scope.OrgID != orgID {
		return false
	}
	for _, id := range scope.TeamIDs {
		if id == teamID && teamID != "" {
			return true
		}
	}
	for _, id := range scope.ClusterIDs {
		if id == target.ClusterID {
			return true
		}
	}
	for _, ns := range scope.Namespaces {
		if ns.ClusterID == target.ClusterID && ns.Namespace == target.Namespace {
			return true
		}
	}
	for _, object := range scope.Objects {
		if object.ClusterID == target.ClusterID && object.Group == target.Group && object.Version == target.Version &&
			object.Resource == target.Resource && object.Namespace == target.Namespace && object.Name == target.Name && object.UID == target.UID {
			return true
		}
	}
	return false
}

func planAuthorizationConstraintsAllow(constraints authorization.ConstraintSet, environment string, destructive bool, now time.Time) bool {
	if constraints.DenyDestructive && destructive {
		return false
	}
	if constraints.NotBefore != nil && now.Before(*constraints.NotBefore) {
		return false
	}
	if len(constraints.AllowedEnvironments) > 0 {
		allowed := false
		for _, candidate := range constraints.AllowedEnvironments {
			if candidate == environment {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	return true
}

func criticalOutcomeSucceeded(ctx context.Context, tx pgx.Tx, orgID, eventID string) (bool, error) {
	if eventID == "" {
		return false, nil
	}
	var succeeded bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id
		WHERE o.event_id=$1 AND i.org_id=$2 AND o.result='succeeded')`, eventID, orgID).Scan(&succeeded); err != nil {
		return false, err
	}
	return succeeded, nil
}

func criticalOutcomeSucceededAtRevision(ctx context.Context, tx pgx.Tx, orgID, eventID string, revision uint64) (bool, error) {
	if eventID == "" || revision == 0 {
		return false, nil
	}
	var succeeded bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id
		WHERE o.event_id=$1 AND i.org_id=$2 AND o.result='succeeded' AND o.resource_revision=$3)`, eventID, orgID, revision).Scan(&succeeded); err != nil {
		return false, err
	}
	return succeeded, nil
}

// validatePlanTargetSnapshot resolves the immutable snapshot row and verifies its canonical content digest.
// A caller-supplied snapshot reference is never accepted as proof that the referenced bytes exist or match.
func validatePlanTargetSnapshot(ctx context.Context, tx pgx.Tx, owner plan.OwnerScope, p plan.Plan) error {
	var (
		groupID, ownerKind, ownerOrg, ownerTeam string
		groupRevision                           int64
		doc                                     []byte
	)
	err := tx.QueryRow(ctx, `SELECT group_id, group_revision, owner_kind, owner_org_id, owner_team_id, doc
		FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef).Scan(
		&groupID, &groupRevision, &ownerKind, &ownerOrg, &ownerTeam, &doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.ErrConflict
	}
	if err != nil {
		return plan.ErrUnavailable
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(doc, &snapshot) || snapshot.Validate() != nil || snapshot.ID != p.Payload.Target.SnapshotRef ||
		snapshot.GroupID != groupID || snapshot.GroupRevision != uint64(groupRevision) ||
		!ownerMatches(snapshot.Owner, ownerKind, ownerOrg, ownerTeam) {
		return plan.ErrUnavailable
	}
	if snapshot.GroupID != p.Payload.Target.TargetGroupID || snapshot.GroupRevision != p.Payload.Target.TargetGroupRevision ||
		ownerOrg != owner.OrganizationID || ownerTeam != owner.TeamID || string(owner.Kind) != ownerKind {
		return plan.ErrConflict
	}
	canonical, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return plan.ErrUnavailable
	}
	if plan.Digest(canonical) != p.Payload.Target.SnapshotDigest {
		return plan.ErrConflict
	}
	return nil
}

func (r *PlanRepository) CommitPlan(ctx context.Context, req plan.CommitRequest) (plan.CommitReceipt, error) {
	// An Autonomous Plan is created only through CommitAutonomousPlan, which re-validates the
	// trigger processing context in the same transaction. A generic commit can never persist one.
	if req.Plan.Payload.Autonomous != nil || req.Plan.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	return r.commitPlan(ctx, req, nil, nil)
}

// CommitAutonomousPlan commits an Autonomous Plan. Inside the one transaction that holds the
// Organization fence and writes the Plan it re-validates the processing context (Source state and
// SourceRevision, MappingDigest, receipt and fencing epoch) via
// TriggerBackend.ValidateProcessingContextTx, binds the server-composed processor principal, and
// proves the Plan provenance restates both.
func (r *PlanRepository) CommitAutonomousPlan(ctx context.Context, req plan.AutonomousCommitRequest) (plan.CommitReceipt, error) {
	a := req.Plan.Payload.Autonomous
	if r == nil || r.s == nil || a == nil || req.Plan.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	return r.commitPlan(ctx, req.CommitRequest, &req.Processing, &req.Processor)
}

// bindPlanToProcessing proves that the committed provenance restates the verified processing
// context and the processor principal supplied by trusted server composition. ProcessingContext
// carries the Source principal, not the Plan processor.
//
// Every immutable, security-relevant field of the context is compared: tenant, Source (ID, type,
// organization, revision, mapping digest), Trigger (ID, event type and version, correlation ID,
// payload digest, observation time), Source principal (kind, ID), the Receipt (ID, state, fencing
// epoch) and the whole processor principal. The Source principal revision is not part of the
// context; it is compared against the authoritative identity row in validateAutonomousProvenanceTx.
//
// Fields that are deliberately not compared, with the reason:
//   - Receipt.Digest: the receipt has no digest of its own; it is a facts-resolver value that is
//     covered by the Plan digest and has no authoritative counterpart to compare with.
//   - Target, Action, Budgets, TimeWindow, Rollout, DeploymentID: Plan facts resolved by the server
//     from live state, validated by validatePlanRevisionVector/validatePlanTargetSnapshot, not part
//     of the trigger's ProcessingContext.
//   - Receipt lease owner/expiry/update time: mutable. Freshness is proved by ValidateProcessingContextTx.
//
// With replay set the Plan may have been committed under an earlier fencing epoch of the same
// receipt (the worker that committed it died before completing the receipt and the receipt was
// reclaimed): its epoch must not exceed the epoch of the current context, which in turn must still
// be the live one (ValidateProcessingContextTx). A newer epoch in the Plan than in the context
// means the caller holds a superseded context and is refused.
func bindPlanToProcessing(p plan.Plan, processing trigger.ProcessingContext, processor plan.PrincipalProvenance, replay bool) error {
	a, r := p.Payload.Autonomous, processing.Receipt()
	if a == nil || a.Source.ID != r.SourceID || a.Source.Type != r.SourceType || a.Source.OrganizationID != r.OrganizationID ||
		a.Source.Revision != r.SourceRevision || a.Source.MappingDigest != processing.MappingDigest() ||
		a.Trigger.ID != r.TriggerID || a.Trigger.PayloadDigest != r.PayloadDigest || a.Receipt.ID != r.ID ||
		a.SourcePrincipal.ID != r.SourcePrincipal.ID ||
		p.Owner.OrganizationID != r.OrganizationID ||
		// Source principal must match the verified receipt; processor comes from server composition.
		a.SourcePrincipal.Kind != string(r.SourcePrincipal.Kind) ||
		a.ProcessorPrincipal != processor ||
		// Trigger immutable metadata must match the verified context.
		a.Trigger.EventType != r.EventType ||
		a.Trigger.CorrelationID != r.CorrelationID ||
		!a.Trigger.ObservedAt.Equal(r.ObservedAt) ||
		// Receipt state must match the verified receipt.
		a.Receipt.State != string(r.State) {
		return plan.ErrConflict
	}
	epoch := processing.FencingEpoch()
	if epoch == 0 || a.Receipt.FencingEpoch == 0 || (!replay && a.Receipt.FencingEpoch != epoch) || (replay && a.Receipt.FencingEpoch > epoch) {
		return plan.ErrConflict
	}
	// Trigger EventVersion is uint32 in provenance, string in receipt: parse and compare.
	evVersion, err := strconv.ParseUint(r.EventVersion, 10, 32)
	if err != nil || uint32(evVersion) != a.Trigger.EventVersion {
		return plan.ErrConflict
	}
	return nil
}

// validateAutonomousProvenanceTx is the repository's own, caller-independent proof that p is
// bound to the immutable ProcessingContext: the pure field comparison, the transaction-bound
// freshness and ownership check of the live receipt/Source/principal rows (so a reclaimed receipt,
// an older fencing epoch, another tenant or a changed Source are refused), and the Source
// principal revision against the authoritative identity row locked by that check.
func (r *PlanRepository) validateAutonomousProvenanceTx(ctx context.Context, tx pgx.Tx, p plan.Plan, processing trigger.ProcessingContext, processor plan.PrincipalProvenance, replay bool) error {
	if err := bindPlanToProcessing(p, processing, processor, replay); err != nil {
		return fmt.Errorf("bind committed Plan to Trigger processing context: %w", err)
	}
	if err := r.s.TriggerBackend().ValidateProcessingContextTx(ctx, tx, processing); err != nil {
		return fmt.Errorf("validate live Trigger processing context: %w", processingError(err))
	}
	receipt := processing.Receipt()
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''`,
		receipt.SourcePrincipal.ID, receipt.OrganizationID).Scan(&revision); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return plan.ErrForbidden
		}
		return plan.ErrUnavailable
	}
	if revision <= 0 || uint64(revision) != p.Payload.Autonomous.SourcePrincipal.Revision {
		return fmt.Errorf("%w: Source principal revision changed (stored=%d plan=%d)", plan.ErrConflict, revision, p.Payload.Autonomous.SourcePrincipal.Revision)
	}

	// Processor identity and its exact Grant/Delegation proof are revalidated together by the
	// shared transaction-bound authorization check below.
	if processor.Kind != string(identity.PrincipalService) || processor.ID == "" || processor.Revision == 0 {
		return plan.ErrForbidden
	}
	processorRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: processor.ID, OrgID: receipt.OrganizationID}
	if err := validateAutonomousProcessingAuthorizationTx(ctx, tx, p, processorRef, p.Payload.Autonomous.ProcessingAuthorization); err != nil {
		return fmt.Errorf("validate Autonomous processor provenance: %w", err)
	}
	return nil
}

// validateAutonomousProcessingAuthorizationTx verifies the exact processing Grant and optional
// Team Delegation captured by the Evaluator. CommitAutonomousPlan holds the Organization fence
// exclusively; ValidateForExecution calls this in a read-only snapshot and checks the fence before
// and after the complete revision vector. Every identity/Grant/Delegation mutation advances that
// fence, so this function needs no row-locking clause and can be shared by both paths.
func validateAutonomousProcessingAuthorizationTx(ctx context.Context, tx pgx.Tx, p plan.Plan, processor identity.PrincipalRef, proof plan.ProcessingAuthorizationProvenance) error {
	a := p.Payload.Autonomous
	if a == nil || processor.Validate() != nil || processor.Kind != identity.PrincipalService ||
		processor.OrgID != p.Owner.OrganizationID || processor.TeamID != "" {
		return plan.ErrForbidden
	}
	if proof.Validate(a.ProcessorPrincipal) != nil || proof.PrincipalRevision != a.ProcessorPrincipal.Revision {
		return plan.ErrForbidden
	}
	var processorRevision int64
	var processorState, processorOwnerKind, processorOwnerTeam, processorAuditID string
	processorErr := tx.QueryRow(ctx, `SELECT revision,state,owner_kind,owner_team_id,document->>'LastAuditEventID'
		FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''`, processor.ID, processor.OrgID).Scan(
		&processorRevision, &processorState, &processorOwnerKind, &processorOwnerTeam, &processorAuditID)
	if errors.Is(processorErr, pgx.ErrNoRows) {
		return plan.ErrForbidden
	}
	if processorErr != nil {
		return plan.ErrUnavailable
	}
	if processorRevision <= 0 || uint64(processorRevision) != proof.PrincipalRevision ||
		processorState != string(identity.IdentityActive) || processorOwnerKind != string(identity.OwnerOrganization) ||
		processorOwnerTeam != "" || !identity.ValidID(processorAuditID) {
		return fmt.Errorf("%w: processor identity revision, state, owner, or audit binding changed", plan.ErrConflict)
	}
	processorAuditOK, processorAuditErr := criticalOutcomeSucceeded(ctx, tx, processor.OrgID, processorAuditID)
	if processorAuditErr != nil {
		return plan.ErrUnavailable
	}
	if !processorAuditOK {
		return fmt.Errorf("%w: processor identity Critical Audit outcome is not successful", plan.ErrConflict)
	}

	var snapshotDoc []byte
	if err := tx.QueryRow(ctx, `SELECT doc FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef).Scan(&snapshotDoc); err != nil {
		return plan.ErrUnavailable
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotDoc, &snapshot) || snapshot.Validate() != nil || len(snapshot.Targets) != 1 {
		return fmt.Errorf("%w: committed TargetSnapshot is invalid or ambiguous", plan.ErrConflict)
	}
	resolved := snapshot.Targets[0].Identity
	wantTarget := authorization.TargetRef{
		ClusterID: a.Target.ClusterID, Group: a.Target.APIGroup, Version: a.Target.APIVersion,
		Resource: a.Target.APIResource, Namespace: a.Target.Namespace, Name: a.Target.Name, UID: a.Target.UID,
	}
	if resolved.ClusterID != wantTarget.ClusterID || resolved.Group != wantTarget.Group ||
		resolved.Version != wantTarget.Version || resolved.Resource != wantTarget.Resource ||
		resolved.Namespace != wantTarget.Namespace || resolved.Name != wantTarget.Name || resolved.UID != wantTarget.UID {
		return fmt.Errorf("%w: processor authorization TargetSnapshot identity differs from committed Target", plan.ErrConflict)
	}
	expectedOwner, err := snapshotClusterOwner(snapshot, wantTarget.ClusterID)
	if err != nil {
		return fmt.Errorf("%w: processor authorization TargetSnapshot has no unique cluster owner", plan.ErrConflict)
	}
	var clusterOrg string
	var teamOwner sql.NullString
	var environment string
	if err := tx.QueryRow(ctx, `SELECT c.org_id,c.team_id,c.environment FROM clusters c
		LEFT JOIN teams tm ON tm.id=c.team_id AND tm.org_id=c.org_id
		WHERE c.id=$1 AND c.org_id=$2 AND (c.team_id IS NULL OR tm.id IS NOT NULL)`,
		wantTarget.ClusterID, p.Owner.OrganizationID).Scan(&clusterOrg, &teamOwner, &environment); err != nil {
		return plan.ErrConflict
	}
	teamID := teamOwner.String
	currentOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: clusterOrg}
	if teamID != "" {
		currentOwner.Kind, currentOwner.TeamID = target.OwnerTeam, teamID
	}
	if currentOwner.Validate() != nil || currentOwner != expectedOwner || clusterOrg != p.Owner.OrganizationID {
		return fmt.Errorf("%w: processor authorization Cluster owner differs from TargetSnapshot", plan.ErrConflict)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return plan.ErrUnavailable
	}
	for _, ref := range proof.Grants {
		var grant authorization.Grant
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT document FROM authorization_grants
			WHERE grant_id=$1 AND org_id=$2 AND principal_kind='service' AND principal_id=$3 AND team_id=''
			  AND state='active' AND revision=$4`, ref.ID, processor.OrgID, processor.ID, ref.Revision).Scan(&raw); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return plan.ErrConflict
			}
			return plan.ErrUnavailable
		}
		if !strictJSON(raw, &grant) || grant.Validate() != nil || grant.ID != ref.ID ||
			grant.Revision != ref.Revision || grant.Principal != processor ||
			grant.PrincipalRevision != proof.PrincipalRevision || grant.State != authorization.GrantActive ||
			!grant.ExpiresAt.After(now) ||
			!containsAuthorizationAction(grant.Actions, proof.OperationID, proof.ActionID) ||
			!planTargetScopeCovers(grant.Targets, processor.OrgID, teamID, wantTarget) ||
			!planAuthorizationConstraintsAllow(grant.Constraints, environment, false, now) {
			return fmt.Errorf("%w: processor authorization Grant %q no longer covers the exact Action and Target", plan.ErrConflict, ref.ID)
		}
		succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, processor.OrgID, grant.LastAuditEventID)
		if auditErr != nil {
			return plan.ErrUnavailable
		}
		if !succeeded {
			return fmt.Errorf("%w: processor authorization Grant Critical Audit outcome is not successful", plan.ErrConflict)
		}
	}
	if teamID == "" {
		if proof.Delegation != nil {
			return fmt.Errorf("%w: Organization-owned Cluster unexpectedly has Team Delegation provenance", plan.ErrConflict)
		}
		return nil
	}
	if proof.Delegation == nil {
		return plan.ErrForbidden
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT document FROM authorization_delegations
		WHERE delegation_id=$1 AND org_id=$2 AND owner_team_id=$3 AND service_principal_id=$4 AND state='active' AND revision=$5`,
		proof.Delegation.ID, processor.OrgID, teamID, processor.ID, proof.Delegation.Revision).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return plan.ErrConflict
		}
		return plan.ErrUnavailable
	}
	var delegation authorization.Delegation
	if !strictJSON(raw, &delegation) || delegation.Validate() != nil ||
		delegation.ID != proof.Delegation.ID || delegation.Revision != proof.Delegation.Revision ||
		delegation.ServicePrincipal != processor || delegation.OrgID != processor.OrgID ||
		delegation.OwnerTeamID != teamID || delegation.PrincipalRevision != proof.PrincipalRevision ||
		delegation.State != authorization.DelegationActive || !delegation.ExpiresAt.After(now) ||
		!containsAuthorizationAction(delegation.Actions, proof.OperationID, proof.ActionID) ||
		!planTargetScopeCovers(delegation.Targets, processor.OrgID, teamID, wantTarget) ||
		!planAuthorizationConstraintsAllow(delegation.Constraints, environment, false, now) {
		return fmt.Errorf("%w: processor authorization Delegation no longer covers the exact Action and Target", plan.ErrConflict)
	}
	succeeded, auditErr := criticalOutcomeSucceeded(ctx, tx, processor.OrgID, delegation.LastAuditEventID)
	if auditErr != nil {
		return plan.ErrUnavailable
	}
	if !succeeded {
		return fmt.Errorf("%w: processor authorization Delegation Critical Audit outcome is not successful", plan.ErrConflict)
	}
	return nil
}

func processingError(err error) error {
	switch {
	case errors.Is(err, trigger.ErrSourceDisabled):
		return plan.ErrForbidden
	case errors.Is(err, trigger.ErrConflict):
		return plan.ErrConflict
	case errors.Is(err, trigger.ErrInvalid):
		return plan.ErrInvalid
	}
	return plan.ErrUnavailable
}

func (r *PlanRepository) commitPlan(ctx context.Context, req plan.CommitRequest, processing *trigger.ProcessingContext, processor *plan.PrincipalProvenance) (plan.CommitReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || req.Owner.Validate() != nil ||
		req.Plan.Validate() != nil || !req.Plan.Owner.Equal(req.Owner) ||
		!validPlanIdempotencyKey(req.IdempotencyKey) || !validPlanDigest(req.RequestDigest) || req.AuditEventID == "" ||
		req.AuditEventID != req.Plan.AuditEventID || req.Plan.Payload.Revisions.FenceDomain != "organization" ||
		req.ExpectedRevisions.FenceDomain != "organization" {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	if req.Owner.OrganizationID != r.s.orgID {
		return plan.CommitReceipt{}, plan.ErrNotFound
	}
	expected, _ := json.Marshal(req.ExpectedRevisions)
	actual, _ := json.Marshal(req.Plan.Payload.Revisions)
	if string(expected) != string(actual) {
		return plan.CommitReceipt{}, fmt.Errorf("%w: request revision vector mismatch", plan.ErrConflict)
	}

	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var fence uint64
	if err = tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, req.Owner.OrganizationID).Scan(&fence); err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	// The fence row alone is not proof that the requested owner scope still exists.
	// Resolve it inside the same transaction after taking the fence lock: ownership
	// transfers advance this fence in their own transaction, so this check is ordered
	// before or after a transfer rather than racing through it.
	var ownerExists bool
	switch req.Owner.Kind {
	case plan.OwnerOrganization:
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM organizations WHERE id=$1)`, req.Owner.OrganizationID).Scan(&ownerExists)
	case plan.OwnerTeam:
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM teams WHERE id=$1 AND org_id=$2)`, req.Owner.TeamID, req.Owner.OrganizationID).Scan(&ownerExists)
	default:
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	if !ownerExists {
		return plan.CommitReceipt{}, plan.ErrNotFound
	}
	kind, org, team := ownerArgs(req.Owner)
	var priorRaw []byte
	var priorDigest, priorAudit string
	err = tx.QueryRow(ctx, `SELECT p.document, i.request_digest, i.audit_event_id
		FROM plan_idempotency i JOIN committed_plans p
		  ON p.organization_id=i.organization_id AND p.owner_kind=i.owner_kind AND p.team_id=i.team_id AND p.plan_id=i.plan_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`,
		org, kind, team, req.IdempotencyKey).Scan(&priorRaw, &priorDigest, &priorAudit)
	if err == nil {
		if priorDigest != req.RequestDigest {
			return plan.CommitReceipt{}, fmt.Errorf("%w: idempotency request digest mismatch", plan.ErrConflict)
		}
		p, decodeErr := decodePlan(priorRaw)
		if decodeErr != nil || !p.Owner.Equal(req.Owner) || p.AuditEventID != priorAudit {
			return plan.CommitReceipt{}, plan.ErrUnavailable
		}
		// An earlier Autonomous Plan is handed out only to the trusted context that is entitled to
		// it. The unrelated Organization revision fence is deliberately not compared here: an
		// idempotent replay must survive later unrelated writes, but never a foreign, stale or
		// reclaimed ProcessingContext.
		if processing == nil && p.Payload.Autonomous != nil {
			return plan.CommitReceipt{}, plan.ErrConflict
		}
		if processing != nil {
			if processor == nil {
				return plan.CommitReceipt{}, plan.ErrInvalid
			}
			if err = r.validateAutonomousProvenanceTx(ctx, tx, p, *processing, *processor, true); err != nil {
				return plan.CommitReceipt{}, fmt.Errorf("autonomous provenance replay validation: %w", err)
			}
		}
		if err = tx.Commit(ctx); err != nil {
			return plan.CommitReceipt{}, plan.ErrUnavailable
		}
		return plan.CommitReceipt{Plan: p, AuditEventID: priorAudit, RequestDigest: priorDigest, Replayed: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	// A replay is resolved before checking the current fence: unrelated later writes
	// must not invalidate an already committed idempotency receipt.
	if fence != req.ExpectedRevisions.FenceRevision {
		return plan.CommitReceipt{}, fmt.Errorf("%w: organization revision fence changed", plan.ErrConflict)
	}
	if processing != nil {
		if processor == nil {
			return plan.CommitReceipt{}, plan.ErrInvalid
		}
		if err = r.validateAutonomousProvenanceTx(ctx, tx, req.Plan, *processing, *processor, false); err != nil {
			return plan.CommitReceipt{}, fmt.Errorf("autonomous provenance validation: %w", err)
		}
	}
	if err = validatePlanRevisionVector(ctx, tx, req.Owner, req.Plan, r.catalogVersion, r.actionFactsResolver, r.actionValidator, r.validateAutonomousLocalPermissionsTx); err != nil {
		return plan.CommitReceipt{}, fmt.Errorf("Plan revision vector validation: %w", err)
	}
	if err = validatePlanTargetSnapshot(ctx, tx, req.Owner, req.Plan); err != nil {
		return plan.CommitReceipt{}, fmt.Errorf("Plan target snapshot validation: %w", err)
	}

	// The durable intent must precede the protected commit and must describe this exact request.
	var intentDigest, mutationID, actorKind, actorID, action, resourceType, resourceID string
	if err = tx.QueryRow(ctx, `SELECT request_digest,mutation_id,actor_kind,actor_id,action,resource_type,resource_id
		FROM critical_intents WHERE event_id=$1 AND org_id=$2 AND team_id=$3 FOR UPDATE`,
		req.AuditEventID, org, team).Scan(&intentDigest, &mutationID, &actorKind, &actorID, &action, &resourceType, &resourceID); err != nil ||
		intentDigest != req.RequestDigest || mutationID != req.Plan.ID ||
		actorKind != req.Plan.Payload.Provenance.Initiator.Kind || actorID != req.Plan.Payload.Provenance.Initiator.ID ||
		action != plan.ActionCommit || resourceType != "plan" || resourceID != req.Plan.ID {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	// AppendOutcome takes FOR SHARE on this intent row. Holding FOR UPDATE until the
	// Plan transaction commits makes the audit outcome strictly follow the protected write.
	var outcomeExists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM critical_outcomes WHERE event_id=$1)`,
		req.AuditEventID).Scan(&outcomeExists); err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	if outcomeExists {
		return plan.CommitReceipt{}, fmt.Errorf("%w: Critical Audit outcome already exists before Plan commit", plan.ErrConflict)
	}
	raw, err := json.Marshal(req.Plan)
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	_, err = tx.Exec(ctx, `INSERT INTO committed_plans (plan_id,organization_id,owner_kind,team_id,digest,audit_event_id,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, req.Plan.ID, org, kind, team, req.Plan.Digest, req.AuditEventID, raw)
	if err != nil {
		if isUnique(err) {
			return plan.CommitReceipt{}, fmt.Errorf("%w: committed Plan uniqueness conflict", plan.ErrConflict)
		}
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO plan_idempotency (organization_id,owner_kind,team_id,idempotency_key,request_digest,plan_id,audit_event_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, org, kind, team, req.IdempotencyKey, req.RequestDigest, req.Plan.ID, req.AuditEventID)
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		// PostgreSQL may have committed even when the client lost the COMMIT response.
		// The caller must reconcile through the durable idempotency receipt, never retry
		// the mutation as a fresh operation.
		return plan.CommitReceipt{}, audit.ErrOutcomeUnknown
	}
	return plan.CommitReceipt{Plan: req.Plan, AuditEventID: req.AuditEventID, RequestDigest: req.RequestDigest}, nil
}

func (r *PlanRepository) GetCommitByIdempotency(ctx context.Context, o plan.OwnerScope, key string) (plan.CommitReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || !validPlanIdempotencyKey(key) {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	kind, org, team := ownerArgs(o)
	var raw []byte
	var digest, auditID string
	err := r.s.pool.QueryRow(ctx, `SELECT p.document,i.request_digest,i.audit_event_id FROM plan_idempotency i
		JOIN committed_plans p ON p.organization_id=i.organization_id AND p.owner_kind=i.owner_kind AND p.team_id=i.team_id AND p.plan_id=i.plan_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`, org, kind, team, key).Scan(&raw, &digest, &auditID)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.CommitReceipt{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	p, err := decodePlan(raw)
	if err != nil || !p.Owner.Equal(o) || p.AuditEventID != auditID {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	return plan.CommitReceipt{Plan: p, AuditEventID: auditID, RequestDigest: digest, Replayed: true}, nil
}

// GetPlanByID resolves one committed Plan inside this repository's organization tenant.
// The owner scope is read from the durable row, never supplied by the caller. Ambiguous IDs
// across owner scopes fail closed rather than selecting an arbitrary Plan.
func (r *PlanRepository) GetPlanByID(ctx context.Context, id string) (plan.Plan, error) {
	if r == nil || r.s == nil || r.s.pool == nil || r.s.orgID == "" || id == "" {
		return plan.Plan{}, plan.ErrInvalid
	}
	rows, err := r.s.pool.Query(ctx, `SELECT owner_kind, team_id, document FROM committed_plans
		WHERE organization_id=$1 AND plan_id=$2 ORDER BY owner_kind, team_id LIMIT 2`, r.s.orgID, id)
	if err != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	defer rows.Close()

	var found plan.Plan
	count := 0
	for rows.Next() {
		var ownerKind, teamID string
		var raw []byte
		if err := rows.Scan(&ownerKind, &teamID, &raw); err != nil {
			return plan.Plan{}, plan.ErrUnavailable
		}
		candidate, err := decodePlan(raw)
		if err != nil || candidate.ID != id || candidate.Owner.OrganizationID != r.s.orgID ||
			string(candidate.Owner.Kind) != ownerKind || candidate.Owner.TeamID != teamID {
			return plan.Plan{}, plan.ErrUnavailable
		}
		count++
		if count > 1 {
			return plan.Plan{}, plan.ErrConflict
		}
		found = candidate
	}
	if rows.Err() != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	if count == 0 {
		return plan.Plan{}, plan.ErrNotFound
	}
	return found, nil
}

func (r *PlanRepository) GetPlan(ctx context.Context, o plan.OwnerScope, id string) (plan.Plan, error) {
	if r == nil || r.s == nil || r.s.pool == nil || o.Validate() != nil || id == "" {
		return plan.Plan{}, plan.ErrInvalid
	}
	if o.OrganizationID != r.s.orgID {
		return plan.Plan{}, plan.ErrNotFound
	}
	kind, org, team := ownerArgs(o)
	var raw []byte
	err := r.s.pool.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`, org, kind, team, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.Plan{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	p, err := decodePlan(raw)
	if err != nil || !p.Owner.Equal(o) || p.ID != id {
		return plan.Plan{}, plan.ErrUnavailable
	}
	return p, nil
}

// GetApprovalByIdempotency returns the original immutable event for an identical retry.
// The tenant predicates intentionally make foreign-tenant keys indistinguishable from missing keys.
func (r *PlanRepository) GetApprovalByIdempotency(ctx context.Context, owner plan.OwnerScope, key string) (plan.ApprovalReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || owner.Validate() != nil || !validPlanIdempotencyKey(key) {
		return plan.ApprovalReceipt{}, plan.ErrInvalid
	}
	if owner.OrganizationID != r.s.orgID {
		return plan.ApprovalReceipt{}, plan.ErrNotFound
	}
	kind, org, team := ownerArgs(owner)
	var raw []byte
	var digest string
	err := r.s.pool.QueryRow(ctx, `SELECT e.document, i.request_digest
		FROM plan_approval_idempotency i
		JOIN plan_approval_events e ON e.organization_id=i.organization_id
		 AND e.owner_kind=i.owner_kind AND e.team_id=i.team_id
		 AND e.plan_id=i.plan_id AND e.event_id=i.event_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`,
		org, kind, team, key).Scan(&raw, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.ApprovalReceipt{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	event, err := decodeApproval(raw)
	if err != nil || !event.Owner.Equal(owner) {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	return plan.ApprovalReceipt{Event: event, RequestDigest: digest}, nil
}

// AppendApproval serializes all appends for one Plan by locking its committed row. A
// transaction-scoped advisory lock additionally serializes reuse of an idempotency key,
// including concurrent retries that target different Plans in the same tenant.
func (r *PlanRepository) AppendApproval(ctx context.Context, owner plan.OwnerScope, key, digest string, event plan.ApprovalEvent) (plan.ApprovalReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || owner.Validate() != nil ||
		!validPlanIdempotencyKey(key) || !validPlanDigest(digest) || !event.Owner.Equal(owner) ||
		event.Validate() != nil {
		return plan.ApprovalReceipt{}, plan.ErrInvalid
	}
	if owner.OrganizationID != r.s.orgID {
		return plan.ApprovalReceipt{}, plan.ErrNotFound
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	kind, org, team := ownerArgs(owner)
	lockKey := fmt.Sprintf("%d:%s%d:%s%d:%s%d:%s", len(org), org, len(kind), kind, len(team), team, len(key), key)
	var lockAcquired int
	if err = tx.QueryRow(ctx, `SELECT 1 FROM (SELECT pg_advisory_xact_lock(hashtextextended($1, 0))) AS held`, lockKey).Scan(&lockAcquired); err != nil {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}

	var priorRaw []byte
	var priorDigest string
	err = tx.QueryRow(ctx, `SELECT e.document, i.request_digest
		FROM plan_approval_idempotency i
		JOIN plan_approval_events e ON e.organization_id=i.organization_id
		 AND e.owner_kind=i.owner_kind AND e.team_id=i.team_id
		 AND e.plan_id=i.plan_id AND e.event_id=i.event_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`,
		org, kind, team, key).Scan(&priorRaw, &priorDigest)
	if err == nil {
		if priorDigest != digest {
			return plan.ApprovalReceipt{}, plan.ErrConflict
		}
		prior, decodeErr := decodeApproval(priorRaw)
		if decodeErr != nil || !prior.Owner.Equal(owner) {
			return plan.ApprovalReceipt{}, plan.ErrUnavailable
		}
		if err = tx.Commit(ctx); err != nil {
			return plan.ApprovalReceipt{}, plan.ErrUnavailable
		}
		return plan.ApprovalReceipt{Event: prior, RequestDigest: priorDigest}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}

	// Locking the Plan row is the append-order serialization boundary. It also prevents
	// concurrent revoke requests from both observing the same unrevoked approval.
	var planRaw []byte
	if err = tx.QueryRow(ctx, `SELECT document FROM committed_plans
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4 FOR UPDATE`,
		org, kind, team, event.PlanID).Scan(&planRaw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return plan.ApprovalReceipt{}, plan.ErrApproval
		}
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	committed, err := decodePlan(planRaw)
	if err != nil || !committed.Owner.Equal(owner) || committed.ID != event.PlanID {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	if err = plan.ValidateApprovalForPlan(committed, event); err != nil {
		return plan.ApprovalReceipt{}, plan.ErrApproval
	}

	// Every approval has its own durable Critical Audit intent. Its digest must be the
	// exact append request digest; a missing/foreign intent fails closed.
	var intentDigest, mutationID, actorKind, actorID, action, resourceType, resourceID string
	if err = tx.QueryRow(ctx, `SELECT request_digest,mutation_id,actor_kind,actor_id,action,resource_type,resource_id
		FROM critical_intents WHERE event_id=$1 AND org_id=$2 AND team_id=$3 FOR UPDATE`,
		event.AuditEventID, org, team).Scan(&intentDigest, &mutationID, &actorKind, &actorID, &action, &resourceType, &resourceID); err != nil ||
		intentDigest != digest || mutationID != event.ID ||
		actorKind != event.Approver.Kind || actorID != event.Approver.ID ||
		action != plan.ActionApprovalAppend || resourceType != "plan-approval" || resourceID != event.ID {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	// Serialize the audit outcome after the append, just as CommitPlan does.
	var outcomeExists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM critical_outcomes WHERE event_id=$1)`,
		event.AuditEventID).Scan(&outcomeExists); err != nil {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	if outcomeExists {
		return plan.ApprovalReceipt{}, plan.ErrConflict
	}

	rows, err := tx.Query(ctx, `SELECT document FROM plan_approval_events
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4
		ORDER BY sequence_no ASC`, org, kind, team, event.PlanID)
	if err != nil {
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	events := make([]plan.ApprovalEvent, 0, 8)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return plan.ApprovalReceipt{}, plan.ErrUnavailable
		}
		existing, err := decodeApproval(raw)
		if err != nil {
			rows.Close()
			return plan.ApprovalReceipt{}, plan.ErrUnavailable
		}
		events = append(events, existing)
	}
	if rows.Err() != nil {
		rows.Close()
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	rows.Close()

	now := time.Now().UTC()
	if !now.Before(committed.Payload.Expiry.CommitExpiresAt) ||
		(!committed.Payload.Expiry.ApprovalExpiresAt.IsZero() && !now.Before(committed.Payload.Expiry.ApprovalExpiresAt)) ||
		(!event.ExpiresAt.IsZero() && !now.Before(event.ExpiresAt)) {
		return plan.ApprovalReceipt{}, plan.ErrApproval
	}
	if event.Decision == plan.DecisionRevoke {
		var target *plan.ApprovalEvent
		transitioned := make(map[string]bool, len(events))
		for i := range events {
			existing := events[i]
			if existing.ID == event.RevokesEventID {
				copy := existing
				target = &copy
			}
			if existing.Decision == plan.DecisionRevoke || existing.Decision == plan.DecisionExpire {
				transitioned[existing.RevokesEventID] = true
			}
		}
		if target == nil || target.Decision != plan.DecisionApprove ||
			target.PlanID != event.PlanID || target.PlanDigest != event.PlanDigest ||
			!target.Owner.Equal(event.Owner) || transitioned[target.ID] ||
			(!target.ExpiresAt.IsZero() && !now.Before(target.ExpiresAt)) {
			return plan.ApprovalReceipt{}, plan.ErrApproval
		}
	}
	events = append(events, event)
	// Re-validate the complete append-only sequence, including the requirement that a
	// revoke/expire references one earlier approval and that an event is transitioned once.
	if _, err := plan.EffectiveApproval(committed, events, committed.CommittedAt); err != nil {
		return plan.ApprovalReceipt{}, plan.ErrApproval
	}

	raw, err := json.Marshal(event)
	if err != nil {
		return plan.ApprovalReceipt{}, plan.ErrInvalid
	}
	_, err = tx.Exec(ctx, `INSERT INTO plan_approval_events
		(organization_id,owner_kind,team_id,plan_id,event_id,decision,revokes_event_id,audit_event_id,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb)`,
		org, kind, team, event.PlanID, event.ID, string(event.Decision), event.RevokesEventID, event.AuditEventID, string(raw))
	if err != nil {
		if isUnique(err) {
			return plan.ApprovalReceipt{}, plan.ErrConflict
		}
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO plan_approval_idempotency
		(organization_id,owner_kind,team_id,idempotency_key,request_digest,plan_id,event_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, org, kind, team, key, digest, event.PlanID, event.ID)
	if err != nil {
		if isUnique(err) {
			return plan.ApprovalReceipt{}, plan.ErrConflict
		}
		return plan.ApprovalReceipt{}, plan.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		// The append may already be durable. Reconcile by the tenant-scoped
		// idempotency key before attempting any new append.
		return plan.ApprovalReceipt{}, audit.ErrOutcomeUnknown
	}
	return plan.ApprovalReceipt{Event: event, RequestDigest: digest}, nil
}

// ListApprovalsPage returns a bounded page in durable append order. The cursor
// is an event ID within the exact owner and Plan scope.
func (r *PlanRepository) ListApprovalsPage(ctx context.Context, owner plan.OwnerScope, planID, after string, limit int) ([]plan.ApprovalEvent, string, error) {
	if r == nil || r.s == nil || r.s.pool == nil || owner.Validate() != nil || owner.OrganizationID != r.s.orgID ||
		planID == "" || limit < 1 || limit > 100 {
		return nil, "", plan.ErrInvalid
	}
	kind, org, team := ownerArgs(owner)
	rows, err := r.s.pool.Query(ctx, `SELECT sequence_no, document FROM plan_approval_events
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4
		AND ($5='' OR sequence_no > (SELECT sequence_no FROM plan_approval_events
		  WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4 AND event_id=$5))
		ORDER BY sequence_no ASC LIMIT $6`, org, kind, team, planID, after, limit+1)
	if err != nil {
		return nil, "", plan.ErrUnavailable
	}
	defer rows.Close()
	out := make([]plan.ApprovalEvent, 0, limit)
	var last int64
	var lastID string
	var more bool
	for rows.Next() {
		var sequence int64
		var raw []byte
		if rows.Scan(&sequence, &raw) != nil {
			return nil, "", plan.ErrUnavailable
		}
		if len(out) == limit {
			more = true
			break
		}
		event, err := decodeApproval(raw)
		if err != nil || event.Owner != owner || event.PlanID != planID || sequence <= last {
			return nil, "", plan.ErrUnavailable
		}
		out = append(out, event)
		last = sequence
		lastID = event.ID
	}
	if rows.Err() != nil {
		return nil, "", plan.ErrUnavailable
	}
	if more {
		return out, lastID, nil
	}
	return out, "", nil
}

// ListApprovals returns a validated snapshot in durable append order (oldest first).
func (r *PlanRepository) ListApprovals(ctx context.Context, owner plan.OwnerScope, planID string) ([]plan.ApprovalEvent, error) {
	if r == nil || r.s == nil || r.s.pool == nil || owner.Validate() != nil || planID == "" {
		return nil, plan.ErrInvalid
	}
	if owner.OrganizationID != r.s.orgID {
		return nil, plan.ErrNotFound
	}
	kind, org, team := ownerArgs(owner)
	rows, err := r.s.pool.Query(ctx, `SELECT document FROM plan_approval_events
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4
		ORDER BY sequence_no ASC`, org, kind, team, planID)
	if err != nil {
		return nil, plan.ErrUnavailable
	}
	defer rows.Close()
	out := make([]plan.ApprovalEvent, 0, 8)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, plan.ErrUnavailable
		}
		event, err := decodeApproval(raw)
		if err != nil || !event.Owner.Equal(owner) || event.PlanID != planID {
			return nil, plan.ErrUnavailable
		}
		out = append(out, event)
	}
	if rows.Err() != nil {
		return nil, plan.ErrUnavailable
	}
	return out, nil
}

// String makes accidental logging of the repository harmless.
func (r *PlanRepository) String() string {
	return fmt.Sprintf("PostgreSQL PlanRepository(%p)", r.s)
}

var _ plan.AutonomousCommitRepository = (*PlanRepository)(nil)
