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

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// TriggerBackend is the PostgreSQL authority for registered sources and the durable
// trigger inbox. It always uses the Store's existing pool and organization scope.
type TriggerBackend struct{ s *Store }

var _ trigger.Registry = (*TriggerBackend)(nil)
var _ trigger.Inbox = (*TriggerBackend)(nil)

func (s *Store) TriggerBackend() *TriggerBackend {
	if s == nil || s.pool == nil {
		return nil
	}
	return &TriggerBackend{s: s}
}

// GetSourceForManagement returns an audited source record including disabled/revoked entries.
// It is only for the authenticated management API; ingress must use GetSourceByKeyID so
// disabled sources remain unusable at the authentication boundary.
func (b *TriggerBackend) GetSourceForManagement(ctx context.Context, keyID string) (trigger.Source, error) {
	if b == nil || b.s == nil || b.s.pool == nil || !identity.ValidID(keyID) || ctx.Err() != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var raw []byte
	if err := b.s.pool.QueryRow(ctx, `SELECT document FROM trigger_sources WHERE organization_id=$1 AND key_id=$2`, b.s.orgID, keyID).Scan(&raw); errors.Is(err, pgx.ErrNoRows) {
		return trigger.Source{}, trigger.ErrNotFound
	} else if err != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var source trigger.Source
	if json.Unmarshal(raw, &source) != nil || source.Validate() != nil || source.OrganizationID != b.s.orgID || source.KeyID != keyID {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	outcome, err := b.s.CriticalRecorder().GetOutcome(ctx, source.OrganizationID, source.LastAuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	return source, nil
}

// ListSources returns a bounded, audited management view for the current Organization.
func (b *TriggerBackend) ListSources(ctx context.Context, limit int) ([]trigger.Source, error) {
	if b == nil || b.s == nil || b.s.pool == nil || limit < 1 || limit > 100 || ctx.Err() != nil {
		return nil, trigger.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM trigger_sources WHERE organization_id=$1 ORDER BY updated_at DESC, source_id LIMIT $2`, b.s.orgID, limit)
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	defer rows.Close()
	out := make([]trigger.Source, 0, limit)
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			return nil, trigger.ErrUnavailable
		}
		var source trigger.Source
		if json.Unmarshal(raw, &source) != nil || source.Validate() != nil || source.OrganizationID != b.s.orgID {
			return nil, trigger.ErrUnavailable
		}
		outcome, auditErr := b.s.CriticalRecorder().GetOutcome(ctx, source.OrganizationID, source.LastAuditEventID)
		if auditErr != nil || outcome.Result != audit.CriticalSucceeded {
			return nil, trigger.ErrUnavailable
		}
		out = append(out, source)
	}
	if rows.Err() != nil {
		return nil, trigger.ErrUnavailable
	}
	return out, nil
}

func (b *TriggerBackend) GetSourceByKeyID(ctx context.Context, keyID string) (trigger.Source, error) {
	if b == nil || b.s == nil || b.s.pool == nil || !identity.ValidID(keyID) || ctx.Err() != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var raw []byte
	err := b.s.pool.QueryRow(ctx, `
		SELECT document FROM trigger_sources
		WHERE organization_id=$1 AND key_id=$2
	`, b.s.orgID, keyID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return trigger.Source{}, trigger.ErrNotFound
	}
	if err != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var source trigger.Source
	if json.Unmarshal(raw, &source) != nil || source.Validate() != nil || source.OrganizationID != b.s.orgID || source.KeyID != keyID {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	outcome, auditErr := b.s.CriticalRecorder().GetOutcome(ctx, source.OrganizationID, source.LastAuditEventID)
	if auditErr != nil || outcome.Result != audit.CriticalSucceeded {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var principalState, principalAuditID string
	if err := b.s.pool.QueryRow(ctx, `
		SELECT state, document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''
	`, source.Principal.ID, source.OrganizationID).Scan(&principalState, &principalAuditID); err != nil ||
		principalState != string(identity.IdentityActive) || !identity.ValidID(principalAuditID) {
		return trigger.Source{}, trigger.ErrSourceDisabled
	}
	principalOutcome, principalAuditErr := b.s.CriticalRecorder().GetOutcome(ctx, source.OrganizationID, principalAuditID)
	if principalAuditErr != nil || principalOutcome.Result != audit.CriticalSucceeded {
		return trigger.Source{}, trigger.ErrSourceDisabled
	}
	return source, nil
}

// PutSource performs a revision-fenced source mutation. The caller must first authorize
// the human administrator and append a Critical Audit intent; this method verifies that
// exact intent before changing durable trust state. A successful result must be followed
// by the matching Critical Audit outcome before the source is used.
func (b *TriggerBackend) GetPrincipalProvenance(ctx context.Context, ref identity.PrincipalRef) (trigger.PrincipalProvenance, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ref.Validate() != nil || ref.Kind != identity.PrincipalService || ref.OrgID != b.s.orgID {
		return trigger.PrincipalProvenance{}, trigger.ErrInvalid
	}
	var state, auditID, outcome string
	if err := b.s.pool.QueryRow(ctx, `SELECT state,document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''`, ref.ID, ref.OrgID).Scan(&state, &auditID); err != nil {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	if !identity.ValidID(auditID) || b.s.pool.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, ref.OrgID, auditID).Scan(&outcome) != nil || outcome != string(audit.CriticalSucceeded) {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	return trigger.PrincipalProvenance{State: identity.IdentityState(state), AuditEventID: auditID}, nil
}

// ValidateProcessingContextTx is the transaction-bound final provenance check for
// Plan creation. The caller must already hold Lane C advisory locks; this method takes
// the Organization fence FOR SHARE, then Source, principal and inbox row locks. Keep
// tx open through Plan persistence so neither mutation nor claim takeover can race it.
func (b *TriggerBackend) ValidateProcessingContextTx(ctx context.Context, tx pgx.Tx, processing trigger.ProcessingContext) error {
	if b == nil || b.s == nil || b.s.pool == nil || tx == nil {
		return trigger.ErrInvalid
	}
	receipt := processing.Receipt()
	if receipt.ValidateSnapshot() != nil || receipt.State != trigger.ReceiptProcessing || receipt.FencingEpoch != processing.FencingEpoch() ||
		receipt.SourcePrincipalAuditID != processing.PrincipalAuditEventID() || processing.SourcePrincipal() != receipt.SourcePrincipal ||
		processing.MappingDigest() != receipt.MappingDigest || receipt.ID != trigger.ReceiptID(receipt.OrganizationID, receipt.SourceID, receipt.TriggerID) {
		return trigger.ErrInvalid
	}
	if receipt.OrganizationID != b.s.orgID {
		return trigger.ErrSourceDisabled
	}
	if err := lockOrganizationRevisionFence(ctx, tx, receipt.OrganizationID, "FOR SHARE"); err != nil {
		return trigger.ErrUnavailable
	}
	var sourceRaw []byte
	if err := tx.QueryRow(ctx, `SELECT document FROM trigger_sources WHERE organization_id=$1 AND source_id=$2 FOR SHARE`, receipt.OrganizationID, receipt.SourceID).Scan(&sourceRaw); err != nil {
		return trigger.ErrSourceDisabled
	}
	var source trigger.Source
	if json.Unmarshal(sourceRaw, &source) != nil || source.Validate() != nil {
		return trigger.ErrUnavailable
	}
	if source.State != trigger.SourceEnabled || source.ID != receipt.SourceID || source.OrganizationID != receipt.OrganizationID ||
		source.SourceType != receipt.SourceType || source.KeyID != receipt.KeyID || source.Revision != receipt.SourceRevision ||
		source.Principal != receipt.SourcePrincipal || source.MutationID != receipt.SourceMutationID || source.LastAuditEventID != receipt.SourceAuditID {
		return trigger.ErrSourceDisabled
	}
	mappingDigest, err := source.MappingDigest()
	if err != nil || mappingDigest != receipt.MappingDigest {
		return trigger.ErrSourceDisabled
	}
	var principalState, principalAuditID, principalOutcome, sourceOutcome string
	if err := tx.QueryRow(ctx, `SELECT state,document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id='' FOR SHARE`, receipt.SourcePrincipal.ID, receipt.OrganizationID).Scan(&principalState, &principalAuditID); err != nil ||
		principalState != string(identity.IdentityActive) || principalAuditID != receipt.SourcePrincipalAuditID {
		return trigger.ErrSourceDisabled
	}
	if err := tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, receipt.OrganizationID, principalAuditID).Scan(&principalOutcome); err != nil || principalOutcome != string(audit.CriticalSucceeded) {
		return trigger.ErrSourceDisabled
	}
	if err := tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, receipt.OrganizationID, receipt.SourceAuditID).Scan(&sourceOutcome); err != nil || sourceOutcome != string(audit.CriticalSucceeded) {
		return trigger.ErrSourceDisabled
	}
	stored, err := scanTriggerReceipt(tx.QueryRow(ctx, `SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3 FOR SHARE`, receipt.OrganizationID, receipt.SourceID, receipt.TriggerID))
	if err != nil || !stored.SameProcessingSnapshot(receipt) {
		return trigger.ErrConflict
	}
	dbNow, err := ReadDatabaseTimeTx(ctx, tx)
	if err != nil || !receipt.LeaseUntil.After(dbNow) {
		return trigger.ErrConflict
	}
	candidates := source.Mappings[receipt.EventType+"@"+receipt.EventVersion]
	contextCandidates := processing.MappingCandidates()
	if len(candidates) != len(contextCandidates) {
		return trigger.ErrConflict
	}
	for i := range candidates {
		if candidates[i] != contextCandidates[i] {
			return trigger.ErrConflict
		}
	}
	tr := processing.Trigger()
	if tr.SourceID != receipt.SourceID || tr.SourceType != receipt.SourceType || tr.OrganizationID != receipt.OrganizationID ||
		tr.TriggerID != receipt.TriggerID || tr.EventType != receipt.EventType || tr.EventVersion != receipt.EventVersion ||
		tr.SourceRevision != receipt.SourceRevision || tr.KeyID != receipt.KeyID || tr.PayloadDigest != receipt.PayloadDigest ||
		tr.TargetReference != receipt.TargetReference || tr.CorrelationID != receipt.CorrelationID {
		return trigger.ErrConflict
	}
	return nil
}

func (b *TriggerBackend) PutSource(ctx context.Context, source trigger.Source, expectedRevision uint64, actor identity.ActorRef, mutationID, auditEventID string) (trigger.Source, error) {
	if b == nil || b.s == nil || b.s.pool == nil || source.Validate() != nil ||
		actor.Validate() != nil || actor.Kind != identity.ActorUser ||
		!identity.ValidID(mutationID) || !identity.ValidID(auditEventID) ||
		source.OrganizationID != b.s.orgID || source.MutationID != mutationID || source.LastAuditEventID != auditEventID {
		return trigger.Source{}, trigger.ErrInvalid
	}
	raw, err := json.Marshal(source)
	if err != nil {
		return trigger.Source{}, trigger.ErrInvalid
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, source.OrganizationID).Scan(&revision); err != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var current int64
	err = tx.QueryRow(ctx, `
		SELECT revision FROM trigger_sources WHERE organization_id=$1 AND source_id=$2 FOR UPDATE
	`, source.OrganizationID, source.ID).Scan(&current)
	if expectedRevision == 0 {
		if err == nil || !errors.Is(err, pgx.ErrNoRows) || source.Revision != 1 {
			return trigger.Source{}, trigger.ErrConflict
		}
	} else if err != nil || current <= 0 || uint64(current) != expectedRevision || source.Revision != expectedRevision+1 {
		return trigger.Source{}, trigger.ErrConflict
	}
	var principalState, principalAuditID string
	if err := tx.QueryRow(ctx, `
		SELECT state, document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''
		FOR SHARE
	`, source.Principal.ID, source.OrganizationID).Scan(&principalState, &principalAuditID); err != nil {
		return trigger.Source{}, trigger.ErrInvalid
	}
	if source.State == trigger.SourceEnabled {
		var principalOutcome string
		if principalState != string(identity.IdentityActive) || !identity.ValidID(principalAuditID) ||
			tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, source.OrganizationID, principalAuditID).Scan(&principalOutcome) != nil ||
			principalOutcome != string(audit.CriticalSucceeded) {
			return trigger.Source{}, trigger.ErrInvalid
		}
	}
	requestHash := sha256.Sum256(raw)
	requestDigest := "sha256:" + hex.EncodeToString(requestHash[:])
	var intentCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM critical_intents
		WHERE event_id=$1 AND org_id=$2 AND actor_kind='user' AND actor_id=$3
		  AND action='trigger.source.put' AND resource_type='trigger_source' AND resource_id=$4
		  AND mutation_id=$5 AND expected_revision=$6::numeric AND request_digest=$7
	`, auditEventID, source.OrganizationID, actor.ID, source.ID, mutationID, expectedRevision, requestDigest).Scan(&intentCount); err != nil || intentCount != 1 {
		return trigger.Source{}, trigger.ErrInvalid
	}
	if expectedRevision == 0 {
		_, err = tx.Exec(ctx, `
			INSERT INTO trigger_sources (organization_id, source_id, key_id, principal_id, state, revision, rate_limit_per_minute, mutation_id, last_audit_event_id, document, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11)
		`, source.OrganizationID, source.ID, source.KeyID, source.Principal.ID, string(source.State), source.Revision, source.RateLimitPerMinute, mutationID, auditEventID, raw, time.Now().UTC())
	} else {
		_, err = tx.Exec(ctx, `
			UPDATE trigger_sources SET key_id=$3, principal_id=$4, state=$5, revision=$6, rate_limit_per_minute=$7, mutation_id=$8, last_audit_event_id=$9, document=$10::jsonb, updated_at=$11
			WHERE organization_id=$1 AND source_id=$2
		`, source.OrganizationID, source.ID, source.KeyID, source.Principal.ID, string(source.State), source.Revision, source.RateLimitPerMinute, mutationID, auditEventID, raw, time.Now().UTC())
	}
	if err != nil {
		switch pgCode(err) {
		case "23505", "23514":
			return trigger.Source{}, trigger.ErrConflict
		case "23503":
			return trigger.Source{}, trigger.ErrInvalid
		default:
			return trigger.Source{}, trigger.ErrUnavailable
		}
	}
	if err := tx.Commit(ctx); err != nil {
		// Commit acknowledgement may be lost. Read the same source key and accept only
		// the exact mutation revision and key binding; never create a replacement ID.
		var storedRaw []byte
		readErr := b.s.pool.QueryRow(context.WithoutCancel(ctx), `
			SELECT document FROM trigger_sources WHERE organization_id=$1 AND source_id=$2
		`, source.OrganizationID, source.ID).Scan(&storedRaw)
		var got trigger.Source
		if readErr == nil && json.Unmarshal(storedRaw, &got) == nil && got.Validate() == nil &&
			got.Revision == source.Revision && got.KeyID == source.KeyID &&
			got.MutationID == mutationID && got.LastAuditEventID == auditEventID {
			return got, nil
		}
		return trigger.Source{}, trigger.ErrUnavailable
	}
	return source, nil
}

func (b *TriggerBackend) GetSourceByID(ctx context.Context, orgID, sourceID string) (trigger.Source, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID ||
		!identity.ValidID(orgID) || !identity.ValidID(sourceID) {
		return trigger.Source{}, trigger.ErrNotFound
	}
	var raw []byte
	if err := b.s.pool.QueryRow(ctx, `
		SELECT document FROM trigger_sources WHERE organization_id=$1 AND source_id=$2
	`, orgID, sourceID).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return trigger.Source{}, trigger.ErrNotFound
		}
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var source trigger.Source
	if json.Unmarshal(raw, &source) != nil || source.Validate() != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	outcome, auditErr := b.s.CriticalRecorder().GetOutcome(ctx, source.OrganizationID, source.LastAuditEventID)
	if auditErr != nil || outcome.Result != audit.CriticalSucceeded {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	return source, nil
}

func (b *TriggerBackend) Accept(ctx context.Context, event trigger.Trigger) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || event.Validate() != nil ||
		event.OrganizationID != b.s.orgID {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	receipt := trigger.Receipt{
		ID:             trigger.ReceiptID(event.OrganizationID, event.SourceID, event.TriggerID),
		OrganizationID: event.OrganizationID, SourceID: event.SourceID, TriggerID: event.TriggerID,
		PayloadDigest: event.PayloadDigest, State: trigger.ReceiptAccepted,
		CreatedAt: event.AuthenticatedAt.UTC(), UpdatedAt: event.AuthenticatedAt.UTC(),
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// The durable receipt is an idempotency acknowledgement, not authority to create
	// a Plan. Resolve it before consulting mutable Source/principal state so an
	// identical retry remains stable after disable, revoke, mapping or key rotation.
	if _, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(31) || $2 || chr(31) || $3, 0))
	`, event.OrganizationID, event.SourceID, event.TriggerID); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	existing, existingErr := scanTriggerReceipt(tx.QueryRow(ctx, `
		SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3 FOR SHARE
	`, event.OrganizationID, event.SourceID, event.TriggerID))
	if existingErr == nil {
		if existing.PayloadDigest != event.PayloadDigest {
			return trigger.Receipt{}, trigger.ErrConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return trigger.Receipt{}, trigger.ErrUnavailable
		}
		existing.Replay = true
		return existing, nil
	}
	if !errors.Is(existingErr, trigger.ErrNotFound) {
		return trigger.Receipt{}, existingErr
	}
	// New receipts still require current authoritative Source/principal validation.
	var currentState, currentKey, principalID, sourceAuditID, sourceType string
	var currentRevision int64
	var sourceRateLimit int
	var sourceRaw []byte
	if err := tx.QueryRow(ctx, `
		SELECT state,key_id,revision,principal_id,rate_limit_per_minute,document->>'lastAuditEventId',document->>'sourceType',document FROM trigger_sources
		WHERE organization_id=$1 AND source_id=$2 FOR SHARE
	`, event.OrganizationID, event.SourceID).Scan(&currentState, &currentKey, &currentRevision, &principalID, &sourceRateLimit, &sourceAuditID, &sourceType, &sourceRaw); err != nil {
		return trigger.Receipt{}, trigger.ErrUnauthenticated
	}
	var principalState, principalAuditID string
	if err := tx.QueryRow(ctx, `
		SELECT state,document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''
		FOR SHARE
	`, principalID, event.OrganizationID).Scan(&principalState, &principalAuditID); err != nil {
		return trigger.Receipt{}, trigger.ErrUnauthenticated
	}
	var principalOutcome string
	if !identity.ValidID(principalAuditID) ||
		tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, event.OrganizationID, principalAuditID).Scan(&principalOutcome) != nil ||
		principalOutcome != string(audit.CriticalSucceeded) {
		return trigger.Receipt{}, trigger.ErrSourceDisabled
	}
	var sourceOutcome string
	if !identity.ValidID(sourceAuditID) ||
		tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, event.OrganizationID, sourceAuditID).Scan(&sourceOutcome) != nil ||
		sourceOutcome != string(audit.CriticalSucceeded) {
		return trigger.Receipt{}, trigger.ErrSourceDisabled
	}
	var currentSource trigger.Source
	if json.Unmarshal(sourceRaw, &currentSource) != nil || currentSource.Validate() != nil ||
		currentSource.Principal.ID != principalID || currentSource.OrganizationID != event.OrganizationID {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	mappingDigest, digestErr := currentSource.MappingDigest()
	if digestErr != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if currentState != string(trigger.SourceEnabled) || principalState != string(identity.IdentityActive) ||
		currentKey != event.KeyID || sourceType != event.SourceType || currentRevision <= 0 || uint64(currentRevision) != event.SourceRevision ||
		currentSource.MutationID == "" || currentSource.LastAuditEventID != sourceAuditID {
		return trigger.Receipt{}, trigger.ErrUnauthenticated
	}
	receipt.SourceType, receipt.KeyID = currentSource.SourceType, currentSource.KeyID
	receipt.SourceRevision, receipt.MappingDigest = currentSource.Revision, mappingDigest
	receipt.SourcePrincipal, receipt.SourceMutationID, receipt.SourceAuditID = currentSource.Principal, currentSource.MutationID, currentSource.LastAuditEventID
	receipt.SourcePrincipalAuditID = principalAuditID
	receipt.EventType, receipt.EventVersion, receipt.ObservedAt = event.EventType, event.EventVersion, event.ObservedAt.UTC()
	receipt.TargetReference, receipt.CorrelationID = event.TargetReference, event.CorrelationID
	doc, err := json.Marshal(struct {
		Trigger trigger.Trigger `json:"trigger"`
		Receipt trigger.Receipt `json:"receipt"`
	}{Trigger: event, Receipt: receipt})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	var requestCount int
	if err := tx.QueryRow(ctx, `
		WITH current_window AS (
			SELECT date_trunc('minute',clock_timestamp() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS start_at
		)
		INSERT INTO trigger_source_rate_limits (organization_id,source_id,window_start,request_count)
		SELECT $1,$2,current_window.start_at,1 FROM current_window
		ON CONFLICT (organization_id,source_id) DO UPDATE SET
			window_start=CASE
				WHEN trigger_source_rate_limits.window_start < EXCLUDED.window_start
				THEN EXCLUDED.window_start
				ELSE trigger_source_rate_limits.window_start END,
			request_count=CASE
				WHEN trigger_source_rate_limits.window_start < EXCLUDED.window_start
				THEN 1
				ELSE LEAST(trigger_source_rate_limits.request_count+1,$3::integer+1) END
		RETURNING request_count
	`, event.OrganizationID, event.SourceID, sourceRateLimit).Scan(&requestCount); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if requestCount > sourceRateLimit {
		if err := tx.Commit(ctx); err != nil {
			return trigger.Receipt{}, trigger.ErrUnavailable
		}
		return trigger.Receipt{}, trigger.ErrRateLimited
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO trigger_inbox
			(organization_id, source_id, trigger_id, payload_digest, receipt_id, state, document, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,'accepted',$6::jsonb,$7,$7)
		ON CONFLICT (organization_id, source_id, trigger_id) DO NOTHING
	`, event.OrganizationID, event.SourceID, event.TriggerID, event.PayloadDigest, receipt.ID, doc, receipt.CreatedAt)
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if tag.RowsAffected() == 0 {
		existing, readErr := scanTriggerReceipt(tx.QueryRow(ctx, `
			SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3 FOR SHARE
		`, event.OrganizationID, event.SourceID, event.TriggerID))
		if readErr != nil {
			return trigger.Receipt{}, readErr
		}
		if existing.PayloadDigest != event.PayloadDigest {
			return trigger.Receipt{}, trigger.ErrConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return trigger.Receipt{}, trigger.ErrUnavailable
		}
		existing.Replay = true
		return existing, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

func (b *TriggerBackend) Get(ctx context.Context, orgID, sourceID, triggerID string) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID ||
		!identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) {
		return trigger.Receipt{}, trigger.ErrNotFound
	}
	return scanTriggerReceipt(b.s.pool.QueryRow(ctx, `
		SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3
	`, orgID, sourceID, triggerID))
}

// Lookup returns an existing idempotency receipt only while the same source key,
// source revision, ServicePrincipal and audit outcomes remain current. The source and
// principal locks make the replay decision linearizable with disable/revoke operations.
// GetReceiptByID returns a receipt status only within this Store's Organization.
// Receipt IDs are globally unique in the schema, but the explicit tenant predicate
// keeps this management read tenant-scoped and avoids cross-Organization existence leaks.
func (b *TriggerBackend) GetReceiptByID(ctx context.Context, orgID, receiptID string) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil ||
		!identity.ValidID(orgID) || !identity.ValidID(receiptID) || orgID != b.s.orgID {
		return trigger.Receipt{}, trigger.ErrNotFound
	}
	receipt, err := scanTriggerReceipt(b.s.pool.QueryRow(ctx, `
		SELECT document FROM trigger_inbox WHERE organization_id=$1 AND receipt_id=$2
	`, orgID, receiptID))
	if err != nil {
		return trigger.Receipt{}, err
	}
	if receipt.ID != receiptID || receipt.OrganizationID != orgID || receipt.ValidateSnapshot() != nil ||
		receipt.CreatedAt.IsZero() || receipt.UpdatedAt.IsZero() || receipt.UpdatedAt.Before(receipt.CreatedAt) {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	switch receipt.State {
	case trigger.ReceiptAccepted, trigger.ReceiptProcessing, trigger.ReceiptCompleted, trigger.ReceiptRejected:
	default:
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

func (b *TriggerBackend) Lookup(ctx context.Context, event trigger.Trigger) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || event.Validate() != nil ||
		event.OrganizationID != b.s.orgID {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var state, keyID, principalID, sourceAuditID, sourceType string
	var revision int64
	var sourceRaw []byte
	if err := tx.QueryRow(ctx, `
		SELECT state,key_id,principal_id,document->>'lastAuditEventId',revision,document->>'sourceType',document
		FROM trigger_sources WHERE organization_id=$1 AND source_id=$2 FOR SHARE
	`, event.OrganizationID, event.SourceID).Scan(&state, &keyID, &principalID, &sourceAuditID, &revision, &sourceType, &sourceRaw); err != nil {
		return trigger.Receipt{}, trigger.ErrUnauthenticated
	}
	if state != string(trigger.SourceEnabled) || keyID != event.KeyID || sourceType != event.SourceType ||
		revision <= 0 || uint64(revision) != event.SourceRevision {
		return trigger.Receipt{}, trigger.ErrSourceDisabled
	}
	var principalState, principalAuditID string
	if err := tx.QueryRow(ctx, `
		SELECT state,document->>'LastAuditEventID' FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id=''
		FOR SHARE
	`, principalID, event.OrganizationID).Scan(&principalState, &principalAuditID); err != nil ||
		principalState != string(identity.IdentityActive) {
		return trigger.Receipt{}, trigger.ErrSourceDisabled
	}
	for _, auditID := range []string{sourceAuditID, principalAuditID} {
		var result string
		if !identity.ValidID(auditID) ||
			tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, event.OrganizationID, auditID).Scan(&result) != nil ||
			result != string(audit.CriticalSucceeded) {
			return trigger.Receipt{}, trigger.ErrSourceDisabled
		}
	}
	receipt, err := scanTriggerReceipt(tx.QueryRow(ctx, `
		SELECT document FROM trigger_inbox
		WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3 FOR SHARE
	`, event.OrganizationID, event.SourceID, event.TriggerID))
	if err != nil {
		return trigger.Receipt{}, err
	}
	if receipt.PayloadDigest != event.PayloadDigest {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	var source trigger.Source
	if json.Unmarshal(sourceRaw, &source) != nil || source.Validate() != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	mappingDigest, digestErr := source.MappingDigest()
	if digestErr != nil || receipt.ValidateSnapshot() != nil || receipt.SourceRevision != source.Revision ||
		receipt.MappingDigest != mappingDigest || receipt.SourcePrincipal != source.Principal || receipt.SourceMutationID != source.MutationID ||
		receipt.SourceAuditID != source.LastAuditEventID || receipt.SourcePrincipalAuditID != principalAuditID {
		return trigger.Receipt{}, trigger.ErrSourceDisabled
	}
	receipt.Replay = true
	if err := tx.Commit(ctx); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

// lockAndValidateReceiptSource acquires source/principal locks before the inbox row
// lock, matching Accept's source -> inbox order and preventing claim/source-mutation
// deadlocks. It rejects processing if provenance changed after event acceptance.
func lockAndValidateReceiptSource(ctx context.Context, tx pgx.Tx, receipt trigger.Receipt) error {
	if receipt.ValidateSnapshot() != nil {
		return trigger.ErrUnavailable
	}
	var state, keyID, principalID, auditID string
	var revision int64
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT state,key_id,principal_id,document->>'lastAuditEventId',revision,document FROM trigger_sources WHERE organization_id=$1 AND source_id=$2 FOR SHARE`,
		receipt.OrganizationID, receipt.SourceID).Scan(&state, &keyID, &principalID, &auditID, &revision, &raw)
	if err != nil {
		return trigger.ErrSourceDisabled
	}
	var source trigger.Source
	if json.Unmarshal(raw, &source) != nil || source.Validate() != nil {
		return trigger.ErrUnavailable
	}
	digest, err := source.MappingDigest()
	if err != nil {
		return trigger.ErrUnavailable
	}
	if state != string(trigger.SourceEnabled) || keyID != receipt.KeyID || principalID != receipt.SourcePrincipal.ID ||
		auditID != receipt.SourceAuditID || revision <= 0 || uint64(revision) != receipt.SourceRevision ||
		source.SourceType != receipt.SourceType || source.Principal != receipt.SourcePrincipal ||
		source.MutationID != receipt.SourceMutationID || digest != receipt.MappingDigest {
		return trigger.ErrSourceDisabled
	}
	var principalState, principalAuditID, principalOutcome string
	if err := tx.QueryRow(ctx, `SELECT state,document->>'LastAuditEventID' FROM technical_identities WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id='' FOR SHARE`,
		principalID, receipt.OrganizationID).Scan(&principalState, &principalAuditID); err != nil || principalState != string(identity.IdentityActive) || !identity.ValidID(principalAuditID) || principalAuditID != receipt.SourcePrincipalAuditID {
		return trigger.ErrSourceDisabled
	}
	if tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, source.OrganizationID, principalAuditID).Scan(&principalOutcome) != nil || principalOutcome != string(audit.CriticalSucceeded) {
		return trigger.ErrSourceDisabled
	}
	var sourceOutcome string
	if tx.QueryRow(ctx, `SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2`, receipt.OrganizationID, auditID).Scan(&sourceOutcome) != nil || sourceOutcome != string(audit.CriticalSucceeded) {
		return trigger.ErrSourceDisabled
	}
	return nil
}

func scanTriggerReceipt(row interface{ Scan(...any) error }) (trigger.Receipt, error) {
	var raw []byte
	if err := row.Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return trigger.Receipt{}, trigger.ErrNotFound
		}
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	var stored struct {
		Receipt trigger.Receipt `json:"receipt"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.Receipt.ID == "" ||
		stored.Receipt.OrganizationID == "" || stored.Receipt.SourceID == "" ||
		stored.Receipt.TriggerID == "" || stored.Receipt.PayloadDigest == "" {
		return trigger.Receipt{}, fmt.Errorf("%w: malformed receipt", trigger.ErrUnavailable)
	}
	return stored.Receipt, nil
}

// ListPending returns a bounded advisory snapshot of accepted receipts and expired
// processing leases. Claim remains the authoritative per-receipt fencing operation.
func (b *TriggerBackend) ListPending(ctx context.Context, limit int) ([]trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || limit < 1 || limit > 100 {
		return nil, trigger.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `
		SELECT document FROM trigger_inbox
		WHERE organization_id=$1 AND (
			state='accepted' OR
			(state='processing' AND NULLIF(document #>> '{receipt,LeaseUntil}', '')::timestamptz <= clock_timestamp())
		)
		ORDER BY created_at, source_id, trigger_id
		LIMIT $2
	`, b.s.orgID, limit)
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	defer rows.Close()
	out := make([]trigger.Receipt, 0, limit)
	for rows.Next() {
		receipt, scanErr := scanTriggerReceipt(rows)
		if scanErr != nil {
			return nil, trigger.ErrUnavailable
		}
		out = append(out, receipt)
	}
	if rows.Err() != nil {
		return nil, trigger.ErrUnavailable
	}
	return out, nil
}

// Claim atomically leases an accepted receipt or reclaims an expired processing
// lease. Every reclaim advances the fencing epoch.
func (b *TriggerBackend) Claim(ctx context.Context, orgID, sourceID, triggerID, worker string, lease time.Duration) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID ||
		!identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) ||
		!identity.ValidID(worker) || lease <= 0 || lease > 5*time.Minute {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, snapshot, err := loadTriggerInbox(ctx, tx, orgID, sourceID, triggerID, false)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if err := lockAndValidateReceiptSource(ctx, tx, snapshot); err != nil {
		return trigger.Receipt{}, err
	}
	event, receipt, err := loadTriggerInbox(ctx, tx, orgID, sourceID, triggerID, true)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if !receipt.SameAcceptedSnapshot(snapshot) || receipt.FencingEpoch != snapshot.FencingEpoch {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if receipt.State != trigger.ReceiptAccepted &&
		!(receipt.State == trigger.ReceiptProcessing && !receipt.LeaseUntil.After(now)) {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	receipt.State = trigger.ReceiptProcessing
	receipt.LeaseOwner = worker
	receipt.LeaseUntil = now.Add(lease)
	receipt.FencingEpoch++
	receipt.UpdatedAt = now
	if err := writeTriggerReceipt(ctx, tx, event, receipt); err != nil {
		return trigger.Receipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		got, readErr := b.Get(context.WithoutCancel(ctx), orgID, sourceID, triggerID)
		if readErr == nil && got.State == trigger.ReceiptProcessing &&
			got.LeaseOwner == worker && got.FencingEpoch == receipt.FencingEpoch {
			return got, nil
		}
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

// Renew extends the current processing lease without changing its fencing epoch. Only the
// exact owner/epoch may renew, and an expired lease must be reclaimed through Claim instead.
func (b *TriggerBackend) Renew(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, lease time.Duration) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID ||
		!identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) ||
		!identity.ValidID(worker) || epoch == 0 || lease <= 0 || lease > 5*time.Minute || ctx.Err() != nil {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, snapshot, err := loadTriggerInbox(ctx, tx, orgID, sourceID, triggerID, false)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if err := lockAndValidateReceiptSource(ctx, tx, snapshot); err != nil {
		return trigger.Receipt{}, err
	}
	event, receipt, err := loadTriggerInbox(ctx, tx, orgID, sourceID, triggerID, true)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if !receipt.SameAcceptedSnapshot(snapshot) || receipt.State != trigger.ReceiptProcessing ||
		receipt.LeaseOwner != worker || receipt.FencingEpoch != epoch {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	var dbNow time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if !receipt.LeaseUntil.After(dbNow) {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	receipt.LeaseUntil = dbNow.Add(lease)
	receipt.UpdatedAt = dbNow.UTC()
	if err := writeTriggerReceipt(ctx, tx, event, receipt); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		readback, readErr := b.Get(context.WithoutCancel(ctx), orgID, sourceID, triggerID)
		if readErr == nil && readback.State == trigger.ReceiptProcessing && readback.LeaseOwner == worker &&
			readback.FencingEpoch == epoch && readback.LeaseUntil.After(time.Now().UTC()) {
			return readback, nil
		}
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

// Complete is an idempotent terminal transition fenced by the current lease epoch.
func (b *TriggerBackend) Complete(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, planID, planDigest, runID string) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID ||
		!identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) ||
		!identity.ValidID(worker) || epoch == 0 || !identity.ValidID(planID) ||
		!trigger.ValidDigest(planDigest) || !identity.ValidID(runID) {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	return b.finish(ctx, orgID, sourceID, triggerID, worker, epoch, trigger.ReceiptCompleted, "", planID, planDigest, runID)
}

// Reject is a terminal fail-closed transition fenced by the current lease epoch.
func (b *TriggerBackend) Reject(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, reason string) (trigger.Receipt, error) {
	if !identity.ValidID(reason) {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	return b.finish(ctx, orgID, sourceID, triggerID, worker, epoch, trigger.ReceiptRejected, reason, "", "", "")
}

func (b *TriggerBackend) finish(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, state trigger.ReceiptState, reason, planID, planDigest, runID string) (trigger.Receipt, error) {
	if b == nil || b.s == nil || b.s.pool == nil || orgID != b.s.orgID {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	event, receipt, err := loadTriggerInbox(ctx, tx, orgID, sourceID, triggerID, true)
	if err != nil {
		return trigger.Receipt{}, err
	}
	if receipt.State == state {
		if state == trigger.ReceiptCompleted && receipt.PlanID == planID &&
			receipt.PlanDigest == planDigest && receipt.RunID == runID {
			return receipt, nil
		}
		if state == trigger.ReceiptRejected && receipt.ReasonCode == reason {
			return receipt, nil
		}
		return trigger.Receipt{}, trigger.ErrConflict
	}
	if receipt.State != trigger.ReceiptProcessing || receipt.LeaseOwner != worker ||
		receipt.FencingEpoch != epoch {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	var dbNow time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	if !receipt.LeaseUntil.After(dbNow) {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	receipt.State = state
	receipt.ReasonCode = reason
	receipt.PlanID = planID
	receipt.PlanDigest = planDigest
	receipt.RunID = runID
	receipt.LeaseOwner = ""
	receipt.LeaseUntil = time.Time{}
	receipt.UpdatedAt = time.Now().UTC()
	if err := writeTriggerReceipt(ctx, tx, event, receipt); err != nil {
		return trigger.Receipt{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		got, readErr := b.Get(context.WithoutCancel(ctx), orgID, sourceID, triggerID)
		if readErr == nil && got.State == state && got.PlanID == planID &&
			got.PlanDigest == planDigest && got.RunID == runID && got.ReasonCode == reason {
			return got, nil
		}
		return trigger.Receipt{}, trigger.ErrUnavailable
	}
	return receipt, nil
}

func loadTriggerInbox(ctx context.Context, tx pgx.Tx, orgID, sourceID, triggerID string, lock bool) (trigger.Trigger, trigger.Receipt, error) {
	query := `SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3`
	if lock {
		query += " FOR UPDATE"
	}
	var raw []byte
	if err := tx.QueryRow(ctx, query, orgID, sourceID, triggerID).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return trigger.Trigger{}, trigger.Receipt{}, trigger.ErrNotFound
		}
		return trigger.Trigger{}, trigger.Receipt{}, trigger.ErrUnavailable
	}
	var stored struct {
		Trigger trigger.Trigger `json:"trigger"`
		Receipt trigger.Receipt `json:"receipt"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.Receipt.ID == "" ||
		stored.Receipt.OrganizationID != orgID || stored.Receipt.SourceID != sourceID ||
		stored.Receipt.TriggerID != triggerID || stored.Trigger.Validate() != nil {
		return trigger.Trigger{}, trigger.Receipt{}, trigger.ErrUnavailable
	}
	return stored.Trigger, stored.Receipt, nil
}

func writeTriggerReceipt(ctx context.Context, tx pgx.Tx, event trigger.Trigger, receipt trigger.Receipt) error {
	doc, err := json.Marshal(struct {
		Trigger trigger.Trigger `json:"trigger"`
		Receipt trigger.Receipt `json:"receipt"`
	}{Trigger: event, Receipt: receipt})
	if err != nil {
		return trigger.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `
		UPDATE trigger_inbox SET state=$4, document=$5::jsonb, updated_at=$6
		WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3
	`, receipt.OrganizationID, receipt.SourceID, receipt.TriggerID, string(receipt.State), doc, receipt.UpdatedAt)
	if err != nil || tag.RowsAffected() != 1 {
		return trigger.ErrUnavailable
	}
	return nil
}
