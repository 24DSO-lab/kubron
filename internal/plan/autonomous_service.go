// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"fmt"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// AutonomousFactsRequest is the only input of the Autonomous facts resolver: the verified,
// immutable processing context of a durable Trigger receipt (Lane A) and the processor principal
// injected by server composition. Nothing in it is a permission, capability or Action input.
type AutonomousFactsRequest struct {
	Owner      OwnerScope
	Processing trigger.ProcessingContext
	Processor  PrincipalProvenance
	Target     trigger.ExactTarget
}

// AutonomousPlanFacts are the server-resolved facts of one Autonomous Plan. The resolver is owned
// by Lane A (Source/mapping/target resolution) and Lane E composition (Policy, Budget and Time
// Window facts). It must derive everything from server-side state; it never reads the trigger
// payload and never returns more than one Action or one exact target.
type AutonomousPlanFacts struct {
	TrustedPlanFacts
	Target    trigger.ExactTarget
	Operation OperationRef
	Inputs    []ActionInput
}

type AutonomousFactsResolver interface {
	ResolveAutonomousPlanFacts(context.Context, AutonomousFactsRequest) (AutonomousPlanFacts, error)
}

// AutonomousCommitRequest is a CommitRequest together with the processing context and trusted
// processor principal whose provenance the repository must bind inside the same transaction as
// the Plan insert. The processor is supplied by server composition, not by the trigger payload.
type AutonomousCommitRequest struct {
	CommitRequest
	Processing trigger.ProcessingContext
	Processor  PrincipalProvenance
}

// AutonomousCommitRepository persists an Autonomous Plan. Implementations must hold the
// Organization fence, validate the processing context (Source, SourceRevision, MappingDigest,
// receipt and fencing epoch), bind the processor principal supplied by server composition, and
// validate the revision vector before writing the Plan and idempotency record in one transaction.
type AutonomousCommitRepository interface {
	CommitAutonomousPlan(context.Context, AutonomousCommitRequest) (CommitReceipt, error)
}

type AutonomousServiceDeps struct {
	Drafts                  DraftRepository
	Commits                 CommitRepository
	AutonomousCommits       AutonomousCommitRepository
	Catalog                 CatalogReader
	Targets                 trigger.TargetResolver
	Facts                   AutonomousFactsResolver
	ProcessingAuthorization authorization.Evaluator
	ProcessorPrincipals     map[string]string
	Audit                   CriticalAudit
	Clock                   ServiceClock
	// FenceDomain selects the backend's authoritative revision fence. Web defaults to
	// "organization"; standalone Desktop must explicitly select "local".
	FenceDomain string
}

// AutonomousService creates Autonomous Plans through the same Draft → Commit pipeline as
// interactive Plans: same Draft repository, catalog normalization, payload validation, digest and
// canonicalization, approval binding, revision vector, expiry, idempotency and Critical Audit.
// It adds only the trusted source of facts and the transaction-bound provenance check.
type AutonomousService struct {
	base                *Service
	auto                AutonomousCommitRepository
	facts               AutonomousFactsResolver
	targets             trigger.TargetResolver
	processingAuthz     authorization.Evaluator
	processorPrincipals map[string]string
	fenceDomain         string
}

func NewAutonomousService(d AutonomousServiceDeps) (*AutonomousService, error) {
	if d.Drafts == nil || d.Commits == nil || d.AutonomousCommits == nil || d.Catalog == nil || d.Targets == nil || d.Facts == nil || d.ProcessingAuthorization == nil || len(d.ProcessorPrincipals) == 0 || d.Audit == nil {
		return nil, invalid("autonomous_service_dependencies")
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.FenceDomain == "" {
		d.FenceDomain = "organization"
	}
	if d.FenceDomain != "organization" && d.FenceDomain != "local" {
		return nil, invalid("autonomous_service_fence_domain")
	}
	// access is intentionally nil: the interactive Authorizer is never consulted. Authority comes
	// from the verified processing context, the configured Organization processor and its explicit
	// Organization Grant/Team Delegation evaluated below.
	principals := make(map[string]string, len(d.ProcessorPrincipals))
	seenProcessorIDs := make(map[string]bool, len(d.ProcessorPrincipals))
	for organizationID, principalID := range d.ProcessorPrincipals {
		if !identity.ValidID(organizationID) || !identity.ValidID(principalID) || seenProcessorIDs[principalID] {
			return nil, invalid("processor_principals")
		}
		seenProcessorIDs[principalID] = true
		principals[organizationID] = principalID
	}
	base := &Service{drafts: d.Drafts, commits: d.Commits, catalog: d.Catalog, audit: d.Audit, clock: d.Clock}
	return &AutonomousService{
		base: base, auto: d.AutonomousCommits, facts: d.Facts, targets: d.Targets,
		processingAuthz: d.ProcessingAuthorization, processorPrincipals: principals, fenceDomain: d.FenceDomain,
	}, nil
}

// AutonomousPlanCommand is an internal server-side command. There is no RPC shape for it.
type AutonomousPlanCommand struct {
	Owner      OwnerScope
	Processing trigger.ProcessingContext
	// Processor is the trusted processor principal from server composition, never from a request.
	Processor PrincipalProvenance
}

func (c AutonomousPlanCommand) validate() error {
	r := c.Processing.Receipt()
	if c.Owner.Validate() != nil || c.Processor.validate() != nil || c.Processor.Kind != string(identity.PrincipalService) || r.ValidateSnapshot() != nil ||
		r.State != trigger.ReceiptProcessing || r.FencingEpoch == 0 || r.FencingEpoch != c.Processing.FencingEpoch() ||
		r.OrganizationID != c.Owner.OrganizationID || r.ID != trigger.ReceiptID(r.OrganizationID, r.SourceID, r.TriggerID) ||
		c.Processing.MappingDigest() != r.MappingDigest {
		return invalid("autonomous_plan_command")
	}
	if binding, err := c.Processing.TargetBinding(); err != nil || binding.SnapshotRef == "" {
		return invalid("autonomous_plan_target_binding")
	}
	return nil
}

func receiptKey(prefix string, owner OwnerScope, receiptID string) string {
	sum := sha256.Sum256([]byte(owner.OrganizationID + "\x00" + owner.TeamID + "\x00" + receiptID))
	return prefix + "-" + hex.EncodeToString(sum[:16])
}

// CreateAutonomousPlan resolves trusted facts, stores (or refreshes) the one Draft of this
// receipt, and commits it. A trigger yields at most one Plan: the Draft ID and the commit
// idempotency key are derived from the tenant-scoped receipt ID, so a redelivery or a crash
// between Commit and receipt completion returns the original Plan.
func (s *AutonomousService) CreateAutonomousPlan(ctx context.Context, c AutonomousPlanCommand) (Plan, error) {
	if err := c.validate(); err != nil {
		return Plan{}, err
	}
	if s == nil || s.processorPrincipals[c.Owner.OrganizationID] == "" ||
		s.processorPrincipals[c.Owner.OrganizationID] != c.Processor.ID {
		return Plan{}, ErrForbidden
	}
	receipt := c.Processing.Receipt()
	owner := c.Owner
	actor := ActorRef{Kind: c.Processor.Kind, ID: c.Processor.ID}
	draftID := receiptKey("adr", owner, receipt.ID)
	commitKey := receiptKey("acm", owner, receipt.ID)

	// A committed Plan of this receipt is returned as is (idempotent replay), but only after it is
	// proved to belong to this trusted context. Facts are not re-resolved: they may legitimately
	// have moved on, and a committed Plan is immutable. Unrelated later changes of the
	// Organization do not matter for a replay; a foreign, stale (reclaimed) or substituted
	// ProcessingContext does.
	if prior, err := s.base.commits.GetCommitByIdempotency(ctx, owner, commitKey); err == nil {
		return s.replay(ctx, prior, commitKey, c)
	} else if !errors.Is(err, ErrNotFound) {
		return Plan{}, ErrUnavailable
	}

	exactTarget, err := s.targets.ResolveFresh(ctx, c.Processing)
	if err != nil {
		return Plan{}, err
	}
	binding, err := c.Processing.TargetBinding()
	if err != nil || exactTarget.Validate() != nil || exactTarget.SnapshotRef != binding.SnapshotRef {
		return Plan{}, fmt.Errorf("%w: fresh target binding mismatch", ErrConflict)
	}
	facts, err := s.facts.ResolveAutonomousPlanFacts(ctx, AutonomousFactsRequest{
		Owner: owner, Processing: c.Processing, Processor: c.Processor, Target: exactTarget,
	})
	if err != nil {
		return Plan{}, normalize(err)
	}
	if err := checkFactsAgainstProcessing(facts, c, exactTarget); err != nil {
		return Plan{}, err
	}
	// Facts resolution captures the Organization fence before authorization. Every Grant,
	// Delegation and technical-identity mutation advances that same fence. The commit compares
	// this snapshot while holding the fence FOR UPDATE, closing revocation races between this
	// fresh Evaluator decision and the durable Plan insert.
	if facts.Revisions.FenceDomain != s.fenceDomain || facts.Revisions.FenceRevision == 0 {
		return Plan{}, ErrUnavailable
	}
	processor := identity.PrincipalRef{
		Kind: identity.PrincipalService, ID: c.Processor.ID, OrgID: owner.OrganizationID,
	}
	target := authorization.TargetRef{
		ClusterID: exactTarget.ClusterID, Group: exactTarget.APIGroup, Version: exactTarget.APIVersion,
		Resource: exactTarget.Resource, Namespace: exactTarget.Namespace, Name: exactTarget.Name, UID: exactTarget.UID,
	}
	processingDecision, err := authorization.EvaluatePhase6ProcessingGrant(ctx, s.processingAuthz, processor, owner.OrganizationID, target)
	if err != nil {
		return Plan{}, err
	}
	if facts.Autonomous == nil || processingDecision.PrincipalRevision != c.Processor.Revision ||
		len(processingDecision.GrantIDs) == 0 || len(processingDecision.GrantIDs) != len(processingDecision.GrantRevisions) {
		return Plan{}, fmt.Errorf("%w: processing authorization provenance mismatch", ErrConflict)
	}
	// Preserve the exact existing Grant/Delegation revisions used by the Evaluator. PostgreSQL
	// rechecks these records, their expiry and Critical Audit inside the Plan commit transaction.
	autonomous := *facts.Autonomous
	processingAuthorization := ProcessingAuthorizationProvenance{
		OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		PrincipalRevision: processingDecision.PrincipalRevision,
	}
	for i, grantID := range processingDecision.GrantIDs {
		processingAuthorization.Grants = append(processingAuthorization.Grants, AuthorizationRevision{
			ID: grantID, Revision: processingDecision.GrantRevisions[i],
		})
	}
	if processingDecision.DelegationID != "" || processingDecision.DelegationRevision != 0 {
		if processingDecision.DelegationID == "" || processingDecision.DelegationRevision == 0 {
			return Plan{}, fmt.Errorf("%w: incomplete processing delegation provenance", ErrConflict)
		}
		processingAuthorization.Delegation = &AuthorizationRevision{
			ID: processingDecision.DelegationID, Revision: processingDecision.DelegationRevision,
		}
	}
	autonomous.ProcessingAuthorization = processingAuthorization.canonical()
	facts.Autonomous = &autonomous
	op, catalogVersion, err := s.base.catalog.NormalizeOperation(ctx, facts.Operation, facts.Inputs)
	if err != nil {
		return Plan{}, normalize(err)
	}
	payload := Payload{Operation: op, CatalogVersion: catalogVersion, CanonicalizationVersion: CanonicalizationVersion}
	facts.apply(&payload)
	if err := payload.Validate(); err != nil {
		return Plan{}, err
	}
	payload = payload.canonical()
	now := s.base.clock().UTC().Truncate(time.Microsecond)

	d, err := s.base.drafts.GetDraft(ctx, owner, draftID)
	switch {
	case errors.Is(err, ErrNotFound):
		d = Draft{ID: draftID, Owner: owner, Revision: 1, Payload: payload, UpdatedAt: now}
		if err := s.base.drafts.CreateDraft(ctx, d); err != nil {
			if !errors.Is(err, ErrConflict) {
				return Plan{}, normalize(err)
			}
			// A concurrent delivery of the same receipt created it first: use that Draft.
			if d, err = s.base.drafts.GetDraft(ctx, owner, draftID); err != nil {
				return Plan{}, normalize(err)
			}
		}
	case err != nil:
		return Plan{}, normalize(err)
	}
	if d.Revision == 0 || !d.Owner.Equal(owner) || d.Payload.Autonomous == nil || d.Payload.Autonomous.Receipt.ID != receipt.ID {
		return Plan{}, ErrConflict
	}
	if same, derr := PayloadDigest(d.Payload); derr != nil {
		return Plan{}, derr
	} else if want, _ := PayloadDigest(payload); same != want {
		// Facts moved since the Draft was written (for example a newer revision vector): refresh
		// it through the Draft repository's CAS rather than committing stale facts.
		next := Draft{ID: d.ID, Owner: owner, Revision: d.Revision + 1, Payload: payload, UpdatedAt: now}
		if d, err = s.base.drafts.UpdateDraft(ctx, owner, d.ID, d.Revision, next); err != nil {
			return Plan{}, normalize(err)
		}
	}
	commit := func(ctx context.Context, req CommitRequest) (CommitReceipt, error) {
		return s.auto.CommitAutonomousPlan(ctx, AutonomousCommitRequest{CommitRequest: req, Processing: c.Processing, Processor: c.Processor})
	}
	p, err := s.base.commitDraft(ctx, actor, owner, d.ID, d.Revision, commitKey, commit)
	if err != nil {
		return Plan{}, err
	}
	// commitDraft answers a concurrent earlier commit of the same key without consulting the
	// repository; whatever it returns must still be bound to this context.
	if !boundToReceipt(p, c) {
		return Plan{}, fmt.Errorf("%w: committed Plan is not bound to the processing receipt", ErrConflict)
	}
	return p, nil
}

// replay re-validates an earlier commit through the repository, which owns the transaction-bound
// proof (receipt not reclaimed, current fencing epoch, tenant, Source and principals) and
// returns the original Plan only if it still holds. The idempotency key and request digest are
// the ones of the original commit, so a changed request can never match.
func (s *AutonomousService) replay(ctx context.Context, prior CommitReceipt, commitKey string, c AutonomousPlanCommand) (Plan, error) {
	if !boundToReceipt(prior.Plan, c) {
		return Plan{}, fmt.Errorf("%w: idempotent Plan replay is not bound to the processing receipt", ErrConflict)
	}
	receipt, err := s.auto.CommitAutonomousPlan(ctx, AutonomousCommitRequest{
		CommitRequest: CommitRequest{Owner: c.Owner, IdempotencyKey: commitKey, RequestDigest: prior.RequestDigest,
			ExpectedRevisions: prior.Plan.Payload.Revisions, Plan: prior.Plan, AuditEventID: prior.AuditEventID},
		Processing: c.Processing, Processor: c.Processor})
	if err != nil {
		return Plan{}, normalize(err)
	}
	if !receipt.Replayed || receipt.Plan.ID != prior.Plan.ID || receipt.Plan.Digest != prior.Plan.Digest || !boundToReceipt(receipt.Plan, c) {
		return Plan{}, fmt.Errorf("%w: autonomous Plan replay receipt mismatch", ErrConflict)
	}
	if err := s.base.confirmAudit(ctx, receipt.AuditEventID, receipt.Plan); err != nil {
		return Plan{}, err
	}
	return receipt.Plan, nil
}

// boundToReceipt is the service-side restatement of the immutable ProcessingContext in a
// committed Plan. It is a cheap pre-check that never replaces the repository's transaction-bound
// proof (pgstore bindPlanToProcessing + ValidateProcessingContextTx). The Plan may have been
// committed under an earlier fencing epoch of the same receipt, never under a later one.
func boundToReceipt(p Plan, c AutonomousPlanCommand) bool {
	a := p.Payload.Autonomous
	r := c.Processing.Receipt()
	binding, err := c.Processing.TargetBinding()
	if err != nil {
		return false
	}
	return a != nil && p.Payload.Target.SnapshotRef == binding.SnapshotRef && p.Owner.Equal(c.Owner) && p.Payload.Provenance.TriggerKind == TriggerKindAutonomous &&
		a.Receipt.ID == r.ID && a.Receipt.State == string(r.State) && a.Receipt.FencingEpoch != 0 && a.Receipt.FencingEpoch <= c.Processing.FencingEpoch() &&
		a.Trigger.ID == r.TriggerID && a.Trigger.EventType == r.EventType && a.Trigger.CorrelationID == r.CorrelationID &&
		a.Trigger.PayloadDigest == r.PayloadDigest && a.Trigger.ObservedAt.Equal(r.ObservedAt) &&
		a.Source.ID == r.SourceID && a.Source.Type == r.SourceType && a.Source.OrganizationID == r.OrganizationID &&
		a.Source.Revision == r.SourceRevision && a.Source.MappingDigest == c.Processing.MappingDigest() &&
		a.SourcePrincipal.ID == r.SourcePrincipal.ID && a.SourcePrincipal.Kind == string(r.SourcePrincipal.Kind) &&
		a.SourcePrincipal.Kind == string(identity.PrincipalService) &&
		a.ProcessorPrincipal == c.Processor &&
		p.Payload.Provenance.Initiator == (ActorRef{Kind: c.Processor.Kind, ID: c.Processor.ID})
}

// checkFactsAgainstProcessing proves that the facts restate the verified processing context: a
// resolver cannot bind the Plan to another Source, SourceRevision, mapping, receipt, fencing
// epoch, tenant, trigger or processor.
func checkFactsAgainstProcessing(f AutonomousPlanFacts, c AutonomousPlanCommand, exactTarget trigger.ExactTarget) error {
	a := f.Autonomous
	r := c.Processing.Receipt()
	if a == nil || !f.Owner.Equal(c.Owner) || f.Provenance.TriggerKind != TriggerKindAutonomous ||
		f.Provenance.Initiator != (ActorRef{Kind: c.Processor.Kind, ID: c.Processor.ID}) {
		return ErrForbidden
	}
	if f.Target != exactTarget || exactTarget.Validate() != nil || f.Target.SnapshotRef != f.TrustedPlanFacts.Target.SnapshotRef ||
		a.Target.ClusterID != exactTarget.ClusterID || a.Target.APIGroup != exactTarget.APIGroup ||
		a.Target.APIVersion != exactTarget.APIVersion || a.Target.Kind != exactTarget.Kind ||
		a.Target.APIResource != exactTarget.Resource || a.Target.Namespace != exactTarget.Namespace ||
		a.Target.Name != exactTarget.Name || a.Target.UID != exactTarget.UID ||
		a.Source.ID != r.SourceID || a.Source.Type != r.SourceType || a.Source.OrganizationID != r.OrganizationID ||
		a.Source.Revision != r.SourceRevision || a.Source.MappingDigest != c.Processing.MappingDigest() ||
		a.Trigger.ID != r.TriggerID || a.Trigger.PayloadDigest != r.PayloadDigest || a.Trigger.CorrelationID != r.CorrelationID ||
		a.Receipt.ID != r.ID || a.Receipt.FencingEpoch != r.FencingEpoch || a.Receipt.State != string(r.State) ||
		a.ProcessorPrincipal != c.Processor || a.SourcePrincipal.ID != r.SourcePrincipal.ID ||
		a.SourcePrincipal.Kind != string(r.SourcePrincipal.Kind) {
		return ErrForbidden
	}
	return nil
}
