// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	runworker "github.com/24DSO-lab/kubron/internal/run/worker"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const (
	desktopTriggerProcessorPrincipalEnv = "KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID"
	desktopTriggerPollInterval          = time.Second
	desktopTriggerLease                 = 30 * time.Second
	desktopTriggerStopTimeout           = 5 * time.Second
)

type desktopTriggerRuntime struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// composeDesktopTriggerWorker builds only the receipt → Autonomous Plan → Run handoff.
// It receives the existing File repositories and services; it has no Runner or dispatch capability.
func (a *App) composeDesktopTriggerWorker(graph *phase3file.Store, recorder audit.CriticalRecorder, managers ...planidentity.PlanConnectionManager) (*trigger.Worker, error) {
	if a == nil || graph == nil || graph.Triggers == nil || graph.Plans == nil || graph.Runs == nil ||
		graph.Identity == nil || graph.Authorization == nil || graph.Autonomy == nil || graph.Coord == nil ||
		recorder == nil || a.auth == nil || a.planCatalog == nil || a.planGrantEvaluator == nil {
		return nil, trigger.ErrUnavailable
	}
	processorID, err := a.desktopTriggerProcessorPrincipalID()
	if err != nil {
		return nil, err
	}
	ids, err := a.newDesktopIdentityService(graph, recorder)
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok || outcomes == nil {
		return nil, trigger.ErrUnavailable
	}
	if err := verifyDesktopTriggerProcessorPrincipal(context.Background(), ids, outcomes, processorID); err != nil {
		return nil, err
	}
	if err := verifyDesktopTriggerProcessorProcessingGrant(context.Background(), graph.Authorization, outcomes, processorID, time.Now()); err != nil {
		return nil, err
	}
	principals := map[string]string{target.LocalOrgID: processorID}
	verifier, err := phase6handoff.NewProcessingVerifier(graph.Triggers, graph.Triggers, ids, outcomes, principals)
	if err != nil {
		return nil, err
	}
	targets, err := a.newDesktopAutonomousTargetResolver(graph, recorder, managers...)
	if err != nil {
		return nil, err
	}
	catalogVersion, err := a.planCatalog.Version()
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	fenceValidator := plan.SharedFenceRevisionValidator{
		Coordinator: graph.Coord, CurrentUser: a.auth.Current, RequireLocalUser: false,
		CatalogVersion: func() (string, error) { return catalogVersion, nil }, SkipFenceRevision: true,
	}
	revalidator := NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
		Graph: graph, UserStore: a.auth, CatalogVersion: catalogVersion, FenceValidator: fenceValidator,
		Autonomy: graph.Autonomy, Profiles: graph.Autonomy, Bindings: graph.Autonomy, Outcomes: recorder,
		ProcessingAuthorization: a.planGrantEvaluator,
		TargetOwners:            store.NewTargetOwnership(a.store),
	})
	if err := graph.Runs.SetAutonomousRunValidator(desktopAutonomousRunCommitValidator{
		verifier: verifier, targets: targets, authorization: a.planGrantEvaluator,
		ingress: &trigger.Ingress{Registry: graph.Triggers, Inbox: graph.Triggers}, receipts: graph.Triggers,
		revalidator: revalidator,
	}); err != nil {
		return nil, err
	}
	plans, err := a.newDesktopAutonomousPlanService(graph, recorder, processorID, managers...)
	if err != nil {
		return nil, err
	}
	runs, err := run.NewAutonomousRunService(run.AutonomousRunServiceDeps{
		Plans: graph.Plans, Actions: runActionCatalogValidator{catalog: a.planCatalog}, Runs: graph.Runs,
		Verifier: verifier, ProcessingAuthorization: a.planGrantEvaluator,
		ProcessorPrincipals: principals, Clock: time.Now,
	})
	if err != nil {
		return nil, err
	}
	processor, err := phase6handoff.New(desktopAutonomousPlanCreator{coord: graph.Coord, inner: plans}, runs, verifier)
	if err != nil {
		return nil, err
	}
	workerID, err := runworker.NewWorkerID("desktop-trigger")
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	worker := &trigger.Worker{
		Ingress: &trigger.Ingress{Registry: graph.Triggers, Inbox: graph.Triggers},
		Pending: graph.Triggers, Processor: processor, WorkerID: workerID,
		Lease: desktopTriggerLease, BatchSize: 10,
	}
	if err := worker.Validate(); err != nil {
		return nil, err
	}
	return worker, nil
}

func desktopTriggerProcessorPrincipalID() (string, error) {
	processorID := os.Getenv(desktopTriggerProcessorPrincipalEnv)
	if !identity.ValidID(processorID) {
		return "", trigger.ErrUnauthenticated
	}
	return processorID, nil
}

// desktopAutonomousPlanCommitValidator is invoked under the Plan File Store's shared revision fence.
type desktopAutonomousPlanCommitValidator struct {
	verifier      run.AutonomousProcessingVerifier
	targets       trigger.TargetResolver
	authorization authorization.Evaluator
}

func (v desktopAutonomousPlanCommitValidator) ValidateAutonomousPlan(ctx context.Context, req plan.AutonomousCommitRequest) error {
	if v.verifier == nil || v.targets == nil || v.authorization == nil || ctx == nil || ctx.Err() != nil ||
		req.Processing.Receipt().State != trigger.ReceiptProcessing {
		return plan.ErrUnavailable
	}
	receipt := req.Processing.Receipt()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	facts, err := v.verifier.VerifyProcessing(ctx, owner, receipt.ID)
	if err != nil || facts.ReceiptState != string(trigger.ReceiptProcessing) || facts.FencingEpoch != receipt.FencingEpoch ||
		facts.ReceiptID != receipt.ID || facts.TriggerID != receipt.TriggerID || facts.SourceID != receipt.SourceID || facts.SourceRevision != receipt.SourceRevision ||
		facts.MappingDigest != req.Processing.MappingDigest() || facts.Processor.ID != req.Processor.ID ||
		facts.Processor.Kind != req.Processor.Kind || facts.Processor.Revision != req.Processor.Revision {
		return fmt.Errorf("%w: autonomous processing evidence mismatch", plan.ErrForbidden)
	}
	exact, err := v.targets.ResolveFresh(ctx, req.Processing)
	autonomous := req.Plan.Payload.Autonomous
	if autonomous == nil || autonomous.ProcessorPrincipal != req.Processor || autonomous.Receipt.ID != facts.ReceiptID ||
		autonomous.Receipt.Digest != facts.ReceiptDigest || autonomous.Receipt.FencingEpoch == 0 || autonomous.Receipt.FencingEpoch > facts.FencingEpoch ||
		err != nil || exact.Validate() != nil || exact.SnapshotRef != req.Plan.Payload.Target.SnapshotRef ||
		exact.ClusterID != autonomous.Target.ClusterID || exact.APIGroup != autonomous.Target.APIGroup ||
		exact.APIVersion != autonomous.Target.APIVersion || exact.Kind != autonomous.Target.Kind ||
		exact.Resource != autonomous.Target.APIResource || exact.Namespace != autonomous.Target.Namespace ||
		exact.Name != autonomous.Target.Name || exact.UID != autonomous.Target.UID {
		return fmt.Errorf("%w: committed Plan receipt provenance mismatch", plan.ErrForbidden)
	}
	if err := validateDesktopProcessingAuthorization(ctx, v.authorization, req.Processor, owner.OrganizationID,
		authorization.TargetRef{
			ClusterID: exact.ClusterID, Group: exact.APIGroup, Version: exact.APIVersion,
			Resource: exact.Resource, Namespace: exact.Namespace, Name: exact.Name, UID: exact.UID,
		}, autonomous.ProcessingAuthorization); err != nil {
		return fmt.Errorf("%w: processing Grant revalidation failed: %v", plan.ErrForbidden, err)
	}
	return nil
}

// desktopAutonomousRunCommitValidator is invoked by Run File Store before durable Run/idempotency writes.
type desktopAutonomousRunCommitValidator struct {
	verifier      run.AutonomousProcessingVerifier
	targets       trigger.TargetResolver
	authorization authorization.Evaluator
	ingress       *trigger.Ingress
	receipts      trigger.ReceiptReaderByID
	revalidator   interface {
		ValidateForExecution(context.Context, plan.OwnerScope, plan.Plan) error
	}
}

func (v desktopAutonomousRunCommitValidator) ValidateAutonomousRun(ctx context.Context, req run.CreateRunRequest) error {
	if v.verifier == nil || v.targets == nil || v.authorization == nil || v.ingress == nil || v.receipts == nil || v.revalidator == nil || ctx == nil || ctx.Err() != nil ||
		req.Autonomous == nil || req.Plan.Payload.Autonomous == nil {
		return desktopAutonomousRunDenied("validator_dependencies_invalid")
	}
	autonomous := req.Plan.Payload.Autonomous
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: req.Plan.Owner.OrganizationID}
	facts, err := v.verifier.VerifyProcessing(ctx, owner, autonomous.Receipt.ID)
	if err != nil || facts.ReceiptState != string(trigger.ReceiptProcessing) ||
		facts.ReceiptID != autonomous.Receipt.ID || facts.ReceiptDigest != autonomous.Receipt.Digest ||
		facts.FencingEpoch < autonomous.Receipt.FencingEpoch || facts.SourceID != autonomous.Source.ID ||
		facts.SourceRevision != autonomous.Source.Revision || facts.MappingDigest != autonomous.Source.MappingDigest ||
		facts.Processor.Kind != autonomous.ProcessorPrincipal.Kind || facts.Processor.ID != autonomous.ProcessorPrincipal.ID ||
		facts.Processor.Revision != autonomous.ProcessorPrincipal.Revision {
		return desktopAutonomousRunDenied("processing_facts_mismatch")
	}
	receipt, err := v.receipts.GetReceiptByID(ctx, owner.OrganizationID, autonomous.Receipt.ID)
	if err != nil || receipt.State != trigger.ReceiptProcessing || receipt.FencingEpoch != facts.FencingEpoch {
		return desktopAutonomousRunDenied("receipt_state_mismatch")
	}
	// Re-resolve the committed Plan's entire revision vector inside the same File fence.
	// This includes processing and LocalPermissionGrant state, and deliberately omits
	// only the local interactive creator identity for autonomous technical Plans.
	if err := v.revalidator.ValidateForExecution(ctx, req.Plan.Owner, req.Plan); err != nil {
		// Keep the public denial reason stable, but retain the concrete trusted-source
		// failure in the Desktop diagnostic log. Without this, every revision-vector
		// failure collapses to the same opaque "denied" reason during E2E diagnosis.
		slog.Warn("Autonomous Plan revision revalidation denied", "error", err)
		return desktopAutonomousRunDenied("plan_revision_revalidation_denied")
	}
	processing, err := v.ingress.ProcessingContext(ctx, receipt)
	if err != nil || processing.MappingDigest() != autonomous.Source.MappingDigest {
		return desktopAutonomousRunDenied("processing_context_denied")
	}
	exact, err := v.targets.ResolveFresh(ctx, processing)
	if err != nil || exact.Validate() != nil || exact.SnapshotRef != req.Plan.Payload.Target.SnapshotRef ||
		exact.ClusterID != autonomous.Target.ClusterID || exact.APIGroup != autonomous.Target.APIGroup ||
		exact.APIVersion != autonomous.Target.APIVersion || exact.Kind != autonomous.Target.Kind ||
		exact.Resource != autonomous.Target.APIResource || exact.Namespace != autonomous.Target.Namespace ||
		exact.Name != autonomous.Target.Name || exact.UID != autonomous.Target.UID {
		return desktopAutonomousRunDenied("target_revalidation_denied")
	}
	if err := validateDesktopProcessingAuthorization(ctx, v.authorization, autonomous.ProcessorPrincipal, owner.OrganizationID,
		authorization.TargetRef{
			ClusterID: exact.ClusterID, Group: exact.APIGroup, Version: exact.APIVersion,
			Resource: exact.Resource, Namespace: exact.Namespace, Name: exact.Name, UID: exact.UID,
		}, autonomous.ProcessingAuthorization); err != nil {
		return desktopAutonomousRunDenied("processing_authorization_revalidation_denied")
	}
	return nil
}

type desktopAutonomousRunAuthorizationError struct{ reasonCode string }

func (e desktopAutonomousRunAuthorizationError) Error() string {
	return "app: autonomous Run commit denied"
}
func (e desktopAutonomousRunAuthorizationError) Unwrap() error          { return run.ErrForbidden }
func (e desktopAutonomousRunAuthorizationError) SafeReasonCode() string { return e.reasonCode }

func desktopAutonomousRunDenied(reasonCode string) error {
	return desktopAutonomousRunAuthorizationError{reasonCode: reasonCode}
}

func validateDesktopProcessingAuthorization(ctx context.Context, evaluator authorization.Evaluator,
	processor plan.PrincipalProvenance, organizationID string, targetRef authorization.TargetRef,
	expected plan.ProcessingAuthorizationProvenance) error {
	if processor.Kind != string(identity.PrincipalService) || !identity.ValidID(processor.ID) || processor.Revision == 0 ||
		expected.Validate(processor) != nil {
		return fmt.Errorf("%w: malformed processing authorization provenance", authorization.ErrForbidden)
	}
	decision, err := authorization.EvaluatePhase6ProcessingGrant(ctx, evaluator,
		identity.PrincipalRef{Kind: identity.PrincipalService, ID: processor.ID, OrgID: organizationID}, organizationID, targetRef)
	if err != nil {
		return fmt.Errorf("%w: Processing Grant evaluator denied (%s)", authorization.ErrForbidden, decision.ReasonCode)
	}
	if !desktopProcessingAuthorizationMatches(decision, expected) {
		return fmt.Errorf("%w: Processing Grant decision differs from committed provenance (grants=%v revisions=%v expected=%v)",
			authorization.ErrForbidden, decision.GrantIDs, decision.GrantRevisions, expected.Grants)
	}
	return nil
}

func verifyDesktopTriggerProcessorPrincipal(ctx context.Context, identities interface {
	Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
}, outcomes authorization.OutcomeReader, principalID string) error {
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if ctx == nil || ctx.Err() != nil || identities == nil || outcomes == nil || ref.Validate() != nil {
		return desktopTriggerReasonError{reason: "processor_dependencies_unavailable", cause: trigger.ErrUnavailable}
	}
	principal, err := identities.Resolve(ctx, ref)
	if err != nil || principal.Validate() != nil || principal.Ref != ref || principal.State != identity.IdentityActive ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.Revision == 0 || !identity.ValidID(principal.LastAuditEventID) {
		return desktopTriggerReasonError{reason: "processor_identity_invalid", cause: trigger.ErrUnauthenticated}
	}
	outcome, err := outcomes.GetOutcome(ctx, target.LocalOrgID, principal.LastAuditEventID)
	if err != nil || outcome.Validate() != nil || outcome.EventID != principal.LastAuditEventID ||
		outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != principal.Revision {
		return desktopTriggerReasonError{reason: "processor_identity_audit_unconfirmed", cause: trigger.ErrUnauthenticated}
	}
	return nil
}

type desktopTriggerReasonError struct {
	reason string
	cause  error
}

func (e desktopTriggerReasonError) Error() string          { return "Desktop Trigger trust validation failed" }
func (e desktopTriggerReasonError) Unwrap() error          { return e.cause }
func (e desktopTriggerReasonError) SafeReasonCode() string { return e.reason }

func (a *App) startDesktopTriggerRuntime(graph *phase3file.Store, recorder audit.CriticalRecorder, managers ...planidentity.PlanConnectionManager) {
	if a == nil {
		return
	}
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	a.startDesktopTriggerRuntimeLocked(graph, recorder, managers...)
}

// startDesktopTriggerRuntimeLocked must be called with triggerLifecycleMu held.
func (a *App) startDesktopTriggerRuntimeLocked(graph *phase3file.Store, recorder audit.CriticalRecorder, managers ...planidentity.PlanConnectionManager) {
	a.startDesktopTriggerRuntimeLockedWithProcessorWrapper(graph, recorder, nil, managers...)
}

func (a *App) startDesktopTriggerRuntimeLockedWithProcessorWrapper(graph *phase3file.Store, recorder audit.CriticalRecorder,
	wrap func(trigger.ReceiptProcessor) trigger.ReceiptProcessor, managers ...planidentity.PlanConnectionManager) {
	if a.triggerStopping || a.triggerRuntime != nil || a.webPlan {
		return
	}
	if a.runRuntime == nil {
		a.triggerProcessorReason = "run_engine_unavailable"
		return
	}
	worker, err := a.composeDesktopTriggerWorker(graph, recorder, managers...)
	if err != nil {
		a.triggerProcessorReason = desktopTriggerWorkerReason(err)
		slog.Warn("Desktop Trigger processing is disabled; trusted processor composition is unavailable", "reason", a.triggerProcessorReason, "error", err)
		return
	}
	if wrap != nil {
		worker.Processor = wrap(worker.Processor)
		if err := worker.Validate(); err != nil {
			a.triggerProcessorReason = "worker_composition_invalid"
			slog.Warn("Desktop Trigger processor wrapper is invalid; Autonomous processing remains disabled", "error", err)
			return
		}
	}
	a.startDesktopTriggerWorkerLocked(worker.Tick, worker.WorkerID)
	if a.triggerRuntime != nil {
		a.triggerProcessorReason = ""
	}
}

func (a *App) startDesktopTriggerTick(tick func(context.Context) (int, error), workerID string) {
	if a == nil {
		return
	}
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	a.startDesktopTriggerWorkerLocked(tick, workerID)
}

// startDesktopTriggerWorkerLocked must be called with triggerLifecycleMu held.
func (a *App) startDesktopTriggerWorkerLocked(tick func(context.Context) (int, error), workerID string) {
	if a.triggerStopping || a.triggerRuntime != nil || a.runRuntime == nil || a.webPlan || tick == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	runtime := &desktopTriggerRuntime{cancel: cancel, done: make(chan struct{})}
	a.triggerRuntime = runtime
	a.triggerProcessorReason = ""
	go func() {
		defer close(runtime.done)
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("Desktop Trigger receipt processor stopped after panic", "worker", workerID, "panic", recovered)
			}
		}()
		ticker := time.NewTicker(desktopTriggerPollInterval)
		defer ticker.Stop()
		for {
			if _, tickErr := tick(ctx); tickErr != nil && ctx.Err() == nil {
				slog.Warn("Desktop Trigger receipt processing tick failed", "error", tickErr)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	slog.Info("Desktop Trigger receipt processor started", "worker", workerID)
}

func (a *App) stopDesktopTriggerRuntime() {
	if a == nil {
		return
	}
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	a.triggerStopping = true
	runtime := a.triggerRuntime
	lifecycleMu.Unlock()
	if runtime == nil {
		return
	}
	runtime.cancel()
	timer := time.NewTimer(desktopTriggerStopTimeout)
	defer timer.Stop()
	select {
	case <-runtime.done:
	case <-timer.C:
		slog.Warn("Desktop Trigger receipt processor exceeded shutdown deadline; waiting for the in-flight operation before closing dependencies")
		<-runtime.done
	}
	lifecycleMu.Lock()
	if a.triggerRuntime == runtime {
		a.triggerRuntime = nil
	}
	lifecycleMu.Unlock()
}

func desktopTriggerWorkerReason(err error) string {
	var reason interface{ SafeReasonCode() string }
	if errors.As(err, &reason) {
		return reason.SafeReasonCode()
	}
	switch {
	case errors.Is(err, trigger.ErrUnauthenticated):
		return "processor_identity_invalid"
	case errors.Is(err, trigger.ErrUnavailable):
		return "processor_dependencies_unavailable"
	default:
		return "worker_composition_invalid"
	}
}

func verifyDesktopTriggerProcessorProcessingGrant(ctx context.Context, grants interface {
	ListGrants(context.Context, identity.PrincipalRef) ([]authorization.Grant, error)
}, outcomes authorization.OutcomeReader, principalID string, now time.Time) error {
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if ctx == nil || ctx.Err() != nil || grants == nil || outcomes == nil || ref.Validate() != nil {
		return desktopTriggerReasonError{reason: "processor_dependencies_unavailable", cause: trigger.ErrUnavailable}
	}
	items, err := grants.ListGrants(ctx, ref)
	if err != nil {
		return desktopTriggerReasonError{reason: "processor_grant_store_unavailable", cause: trigger.ErrUnavailable}
	}
	auditableGrantFound := false
	for _, item := range items {
		if item.Validate() != nil || item.Principal != ref || item.State != authorization.GrantActive ||
			!item.ExpiresAt.After(now) || item.Targets.OrgID != target.LocalOrgID ||
			len(item.Targets.TeamIDs) != 0 || len(item.Targets.ClusterIDs) != 1 ||
			!identity.ValidID(item.Targets.ClusterIDs[0]) || len(item.Targets.Namespaces) != 0 ||
			len(item.Targets.Objects) != 0 || len(item.Actions) != 1 ||
			item.Actions[0].OperationID != authorization.ProcessingOperationID ||
			item.Actions[0].ActionID != authorization.ProcessingActionID ||
			!identity.ValidID(item.LastAuditEventID) {
			continue
		}
		auditableGrantFound = true
		outcome, err := outcomes.GetOutcome(ctx, target.LocalOrgID, item.LastAuditEventID)
		if err == nil && outcome.Validate() == nil && outcome.EventID == item.LastAuditEventID &&
			outcome.Result == audit.CriticalSucceeded && outcome.ResourceRevision == item.Revision {
			return nil
		}
	}
	if auditableGrantFound {
		return desktopTriggerReasonError{reason: "processing_grant_audit_unconfirmed", cause: trigger.ErrUnauthenticated}
	}
	return desktopTriggerReasonError{reason: "processing_grant_unavailable", cause: trigger.ErrUnauthenticated}
}
