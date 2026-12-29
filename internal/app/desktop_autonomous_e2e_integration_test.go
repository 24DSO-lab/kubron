// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const (
	d3AutonomousSourceID = "d3-autonomous-source"
	d3AutonomousKeyID    = "d3-autonomous-key"
	d3AutonomousEventID  = "d3-autonomous-event"
)

func d3EnableAutonomousScalePolicy(t *testing.T, f *d3Fixture) {
	t.Helper()
	ctx := context.Background()
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	policies, err := graph.Autonomy.ListPolicies(ctx, owner, true)
	if err != nil {
		t.Fatalf("list Desktop autonomy policies: %v", err)
	}
	profiles, err := graph.Autonomy.ListProfiles(ctx, owner, true)
	if err != nil {
		t.Fatalf("list Desktop autonomy profiles: %v", err)
	}
	bindings, err := graph.Autonomy.ListBindings(ctx, owner, true)
	if err != nil {
		t.Fatalf("list Desktop autonomy bindings: %v", err)
	}
	var policy *autonomy.Policy
	for i := range policies {
		if policies[i].Scope.ActionID == "kubernetes.deployment.scale" {
			policy = &policies[i]
			break
		}
	}
	if policy == nil {
		t.Fatal("D3 fixture did not persist its exact Scale Action Policy")
	}
	var binding *autonomy.Binding
	for i := range bindings {
		if bindings[i].Scope.ActionID == "kubernetes.deployment.scale" {
			binding = &bindings[i]
			break
		}
	}
	if binding == nil {
		t.Fatal("D3 fixture did not persist its exact Scale Action Profile binding")
	}
	var profile *autonomy.Profile
	for i := range profiles {
		if profiles[i].ID == binding.ProfileID {
			profile = &profiles[i]
			break
		}
	}
	if profile == nil {
		t.Fatal("D3 fixture's bound Profile is missing")
	}
	actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: f.user.ID}
	policyConstraints := autonomy.Constraints{
		ModeCeiling: autonomy.Autonomous, MaxRisk: 100,
		RequireVerification: true, RequireRecovery: true, RequireAudit: true,
		BudgetRules: []autonomy.BudgetRule{{
			SchemaVersion: 1, ID: "d3-policy-attempt-budget", Owner: owner, Scope: policy.Scope,
			Dimension: autonomy.BudgetActionAttempts, Limit: 5,
			Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
			Revision: 1, PolicyRef: policy.ID, PolicyRevision: policy.Revision + 1,
			Lifecycle: autonomy.Active, Provenance: policy.Provenance,
		}},
	}
	if _, err := f.app.autonomy.UpdatePolicy(ctx, actor, owner, policy.ID, policy.Revision,
		autonomy.PolicyInput{Scope: policy.Scope, Constraints: policyConstraints}); err != nil {
		t.Fatalf("raise exact Scale Policy to Autonomous with a versioned attempt Budget: %v", err)
	}
	profileConstraints := autonomy.Constraints{
		ModeCeiling: autonomy.Autonomous, MaxRisk: 100,
		RequireVerification: true, RequireRecovery: true, RequireAudit: true,
		BudgetRules: []autonomy.BudgetRule{{
			SchemaVersion: 1, ID: "d3-profile-attempt-budget", Owner: owner, Scope: binding.Scope,
			Dimension: autonomy.BudgetActionAttempts, Limit: 5,
			Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
			Revision: 1, ProfileRef: profile.ID, ProfileRevision: profile.Revision + 1,
			Lifecycle: autonomy.Active, Provenance: profile.Provenance,
		}},
	}
	if _, err := f.app.autonomy.UpdateProfile(ctx, actor, owner, profile.ID, profile.Revision,
		autonomy.ProfileInput{Constraints: profileConstraints}); err != nil {
		t.Fatalf("raise bound Scale Profile to Autonomous with a versioned attempt Budget: %v", err)
	}
	if f.app.criticalAudit == nil {
		t.Fatal("Critical Audit recorder is required for audited Rollout setup")
	}
	if err := graph.Controls.SetAuditReader(f.app.criticalAudit, target.LocalOrgID); err != nil {
		t.Fatalf("bind Critical Audit reader to Desktop rollout controls: %v", err)
	}
	controls, err := graph.Controls.Service(desktopControlsAccess{app: f.app}, f.app.criticalAudit,
		desktopDeploymentID, target.LocalOrgID)
	if err != nil {
		t.Fatalf("compose production Desktop rollout controls service: %v", err)
	}
	rolloutScope := autonomy.RolloutScope{
		DeploymentID: desktopDeploymentID, OrganizationID: target.LocalOrgID, ClusterID: d3ClusterID,
	}
	rolloutConfig := autonomy.RolloutConfig{
		Scope: rolloutScope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: "kubernetes.deployment.scale", Version: 1}},
		Targets: []autonomy.TargetRef{{
			ClusterID: d3ClusterID, APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "production", Name: "api", UID: "deployment-uid-d3",
		}},
		Stop: autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 60},
	}
	if _, err := controls.SetRollout(ctx, actor, rolloutConfig, 0, "desktop-autonomous-e2e"); err != nil {
		t.Fatalf("create audited exact-target Canary Rollout: %v", err)
	}
}

func d3PrepareAutonomousTrigger(t *testing.T, f *d3Fixture, apiServer string) (
	ed25519.PrivateKey, *trigger.Ingress, trigger.Source, identity.Identity, authorization.Grant, authorization.LocalPermissionGrant,
) {
	t.Helper()
	ctx := context.Background()
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	if graph.Triggers == nil {
		if err := graph.OpenTriggers(f.app.criticalAudit); err != nil {
			t.Fatalf("open production Desktop Trigger store: %v", err)
		}
	}
	processor, err := f.identities.Create(ctx, identity.CreateRequest{
		Actor: f.actor, Kind: identity.PrincipalService, OrgID: target.LocalOrgID,
		DisplayName: "desktop-d3-autonomous-processor", MutationID: "d3-autonomous-processor-create",
	})
	if err != nil {
		t.Fatalf("create audited Organization processor principal: %v", err)
	}
	outcomes, ok := f.app.criticalAudit.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("Critical Audit recorder does not expose authoritative outcomes")
	}
	if err := verifyDesktopTriggerProcessorPrincipal(ctx, f.identities, outcomes, processor.Ref.ID); err != nil {
		t.Fatalf("verify processor principal: %v", err)
	}
	t.Setenv(desktopTriggerProcessorPrincipalEnv, processor.Ref.ID)

	authorizationService, actor, err := f.app.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		t.Fatalf("compose production Desktop processor authorization service: %v", err)
	}
	expires := time.Now().UTC().Add(time.Hour)
	processingGrant, err := authorizationService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: processor.Ref,
		Actions: []authorization.OperationAction{{
			OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		}},
		Targets:   authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		ExpiresAt: expires, MutationID: "d3-autonomous-processing-grant",
	})
	if err != nil {
		t.Fatalf("grant exact Trigger processing authority to the processor principal: %v", err)
	}
	localPermission, err := authorizationService.CreateLocalPermissionGrant(ctx, authorization.CreateLocalPermissionGrantRequest{
		Actor: actor, Principal: f.principal.Ref, ClusterID: d3ClusterID,
		ExpiresAt: expires, MutationID: "d3-autonomous-source-operate",
	})
	if err != nil {
		t.Fatalf("grant exact Source principal the required local operate permission: %v", err)
	}

	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate Trigger signing key: %v", err)
	}
	now := time.Now().UTC()
	source := trigger.Source{
		ID: d3AutonomousSourceID, OrganizationID: target.LocalOrgID, SourceType: "kubernetes",
		Principal: f.principal.Ref, KeyID: d3AutonomousKeyID, PublicKey: publicKey,
		AllowedEvents: []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings: map[string][]trigger.ActionCandidate{
			"deployment.changed@1": {{
				CatalogID: "kubernetes.deployment.scale", Version: 1,
				OperationID: "kubernetes.deployment.scale", OperationVersion: 1,
				InputTemplate: json.RawMessage(`{"expectedReplicas":2,"replicas":3}`),
			}},
		},
		TargetBindings: map[string]trigger.TargetBinding{"target-ref": {SnapshotRef: d3SnapshotID}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 10, State: trigger.SourceEnabled, Revision: 1,
		CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
		MutationID: "d3-autonomous-source-mutation", LastAuditEventID: "d3-autonomous-source-audit",
	}
	manager := trigger.RegistryManager{
		Authorizer: desktopTriggerSourceAccess{app: f.app}, Repository: graph.Triggers, Audit: f.app.criticalAudit,
	}
	if _, err := manager.Put(ctx, source, 0, f.actor, source.MutationID, source.LastAuditEventID); err != nil {
		t.Fatalf("create audited production Trigger Source: %v", err)
	}
	kubeconfig := []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: %s
  name: d3-cluster
contexts:
- context:
    cluster: d3-cluster
    user: d3-user
  name: d3-context
current-context: d3-context
users:
- name: d3-user
  user:
    token: test-only`, apiServer))
	if err := f.app.store.Clusters().Save(&k8s.ClusterMeta{ID: d3ClusterID, Environment: "test"}, kubeconfig); err != nil {
		t.Fatalf("point production Desktop Target reader at the test Kubernetes API: %v", err)
	}
	return privateKey, &trigger.Ingress{Registry: graph.Triggers, Inbox: graph.Triggers}, source, processor, processingGrant, localPermission
}

func d3SignedTriggerEnvelope(t *testing.T, source trigger.Source, privateKey ed25519.PrivateKey) []byte {
	return d3SignedTriggerEnvelopeForID(t, source, privateKey, d3AutonomousEventID)
}

func d3SignedTriggerEnvelopeForID(t *testing.T, source trigger.Source, privateKey ed25519.PrivateKey, triggerID string) []byte {
	t.Helper()
	envelope := trigger.Envelope{
		ProtocolVersion: trigger.ProtocolVersion, KeyID: source.KeyID, SourceID: source.ID,
		OrganizationID: source.OrganizationID, TriggerID: triggerID,
		EventType: "deployment.changed", EventVersion: "1", ObservedAt: time.Now().UTC(),
		TargetReference: trigger.TargetReference{Reference: "target-ref"},
		CorrelationID:   "d3-autonomous-correlation-" + triggerID,
	}
	fields := [][]byte{
		[]byte(envelope.ProtocolVersion), []byte(envelope.KeyID), []byte(envelope.SourceID),
		[]byte(envelope.OrganizationID), []byte(envelope.TriggerID), []byte(envelope.EventType),
		[]byte(envelope.EventVersion), []byte(envelope.ObservedAt.UTC().Format(time.RFC3339Nano)),
		[]byte(envelope.TargetReference.Reference), []byte(envelope.CorrelationID),
	}
	appendFields := func(dst *bytes.Buffer, values [][]byte) {
		for _, field := range values {
			var size [4]byte
			binary.BigEndian.PutUint32(size[:], uint32(len(field)))
			dst.Write(size[:])
			dst.Write(field)
		}
	}
	var digestInput bytes.Buffer
	digestInput.WriteString("kubron/trigger/payload/v1\x00")
	appendFields(&digestInput, fields)
	sum := sha256.Sum256(digestInput.Bytes())
	envelope.PayloadDigest = "sha256:" + hex.EncodeToString(sum[:])
	var signatureInput bytes.Buffer
	signatureInput.WriteString("kubron/trigger/signature/v1\x00")
	appendFields(&signatureInput, fields)
	appendFields(&signatureInput, [][]byte{[]byte(envelope.PayloadDigest)})
	envelope.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, signatureInput.Bytes()))
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal signed Trigger envelope: %v", err)
	}
	return raw
}

func d3AwaitAutonomousRun(t *testing.T, f *d3Fixture, receiptID string) (trigger.Receipt, plan.Plan, run.Run) {
	t.Helper()
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	var receipt trigger.Receipt
	var committed plan.Plan
	var current run.Run
	rrEventually(t, "production Autonomous Trigger handoff and Desktop Scale Run to finish", func() bool {
		var err error
		receipt, err = graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
		if err != nil || receipt.State != trigger.ReceiptCompleted || receipt.PlanID == "" || receipt.RunID == "" {
			return false
		}
		committed, err = graph.Plans.GetPlan(context.Background(),
			plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}, receipt.PlanID)
		if err != nil {
			return false
		}
		current, err = graph.Runs.GetRun(context.Background(),
			run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}, run.RunID(receipt.RunID))
		return err == nil && current.State() == run.RunSucceeded
	})
	return receipt, committed, current
}

func TestDesktopAutonomousProcessorFailureCauseDiagnostic(t *testing.T) {
	f := newD3Fixture(t)
	d3EnableAutonomousScalePolicy(t, f)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, _, manager, _, _ := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
	defer server.Close()
	privateKey, ingress, source, _, _, _ := d3PrepareAutonomousTrigger(t, f, server.URL)
	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
		t.Fatalf("accept signed Trigger: %v", err)
	}

	worker := d3RunWorkerForTrigger(t, f, recorder, manager)
	if _, err := worker.ClaimPending(context.Background()); err != nil {
		t.Fatalf("claim signed Trigger receipt: %v", err)
	}
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
	receipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
	if err != nil {
		t.Fatalf("read claimed Trigger receipt: %v", err)
	}
	processing, err := worker.Ingress.ProcessingContext(context.Background(), receipt)
	if err != nil {
		t.Fatalf("rebuild verified ProcessingContext: %v", err)
	}
	handoff, err := worker.Processor.ProcessReceipt(context.Background(), processing)
	if err != nil {
		var failure *trigger.ProcessorFailure
		if errors.As(err, &failure) && failure != nil {
			t.Fatalf("Autonomous processor failed: stage=%s reason=%s cause_code=%s cause_type=%s", failure.Stage, failure.Reason, failure.ReasonCode, failure.CauseType)
		}
		t.Fatalf("Autonomous processor failed: %v", err)
	}
	if err := handoff.Validate(); err != nil {
		t.Fatalf("Autonomous processor returned invalid handoff: %+v err=%v", handoff, err)
	}
}

func TestDesktopAutonomousTriggerPlanRunScaleProductionE2E(t *testing.T) {
	f := newD3Fixture(t)
	d3EnableAutonomousScalePolicy(t, f)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, state, manager, registry, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
	defer server.Close()
	privateKey, ingress, source, processor, _, _ := d3PrepareAutonomousTrigger(t, f, server.URL)
	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
		t.Fatalf("authenticate and durably accept production signed Trigger: %v", err)
	}
	reviewer := f.start(t, state, manager, registry, recorder)

	receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
	receipt, committed, current := d3AwaitAutonomousRun(t, f, receiptID)
	if committed.Payload.Autonomous == nil || committed.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous ||
		committed.Payload.Autonomous.Source.ID != source.ID ||
		committed.Payload.Autonomous.SourcePrincipal.ID != f.principal.Ref.ID ||
		committed.Payload.Autonomous.ProcessorPrincipal.ID != processor.Ref.ID ||
		committed.Payload.Autonomous.ProcessorPrincipal.ID == f.principal.Ref.ID ||
		committed.Payload.Autonomous.Rollout == nil || committed.Payload.Autonomous.Rollout.Revision == 0 ||
		committed.Payload.Autonomous.Rollout.Stage != string(autonomy.RolloutCanary) ||
		committed.Payload.Autonomous.Rollout.Target.UID != "deployment-uid-d3" ||
		committed.Payload.Approvals.Quorum != 1 ||
		len(committed.Payload.Autonomous.Budgets) != 2 || len(committed.Payload.Identities) != 1 {
		t.Fatalf("durable Plan does not preserve independent identity, Budget and Rollout provenance: %+v", committed.Payload)
	}
	executionPrincipal, err := base64.RawURLEncoding.DecodeString(committed.Payload.Identities[0].PrincipalRef)
	if err != nil || !bytes.Equal(executionPrincipal, []byte(string(f.principal.Ref.Kind)+"\x00"+f.principal.Ref.ID)) {
		t.Fatalf("Run execution identity is not the committed Source principal: principal=%q err=%v",
			committed.Payload.Identities[0].PrincipalRef, err)
	}
	if receipt.PlanID != committed.ID || receipt.PlanDigest != committed.Digest || receipt.RunID != string(current.ID()) {
		t.Fatalf("completed receipt handoff differs from committed Plan/Run: receipt=%+v plan=%s/%s run=%s",
			receipt, committed.ID, committed.Digest, current.ID())
	}
	if got := adapter.preflights.Load(); got != 1 {
		t.Fatalf("typed Scale ActionPreflight calls = %d, want 1", got)
	}
	if got := adapter.dispatches.Load(); got != 1 {
		t.Fatalf("typed Scale Adapter Dispatch calls = %d, want 1", got)
	}
	if got := state.updates.Load(); got != 1 || state.replicas.Load() != 3 {
		t.Fatalf("Kubernetes Scale mutation count/value = %d/%d, want 1/3", got, state.replicas.Load())
	}
	if got := adapter.orderViolations.Load(); got != 0 || state.unconfirmedDispatch.Load() != 0 {
		t.Fatalf("dispatch ordering/audit proof failed: adapter=%d kube=%d", got, state.unconfirmedDispatch.Load())
	}
	reviews := reviewer.snapshot()
	if len(reviews) < 2 {
		t.Fatalf("production Autonomous SecurityGate did not revalidate Kubernetes RBAC twice: %d", len(reviews))
	}
	for _, review := range reviews {
		if !review.AllAllowed {
			t.Fatalf("production Autonomous SecurityGate did not obtain independent Kubernetes Authorization evidence: %+v", review)
		}
	}
}

type d3CrashAfterHandoffProcessor struct {
	inner   trigger.ReceiptProcessor
	calls   atomic.Int32
	handoff trigger.Handoff
}

func (p *d3CrashAfterHandoffProcessor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	handoff, err := p.inner.ProcessReceipt(ctx, processing)
	if err != nil {
		return handoff, err
	}
	p.handoff = handoff
	if p.calls.Add(1) == 1 {
		// Simulate process loss after both durable writes but before Worker.Complete.
		return trigger.Handoff{}, trigger.ErrUnavailable
	}
	return handoff, nil
}

func d3StartRunOnly(t *testing.T, f *d3Fixture, state *d3KubeAPI, manager *d3PlanManager,
	registry *production.Registry, recorder *d3RecordingAudit) *d3RecordingReviewer {
	t.Helper()
	reviewer := &d3RecordingReviewer{auditConfirmed: recorder.actionConfirmed.Load}
	f.app.criticalAudit = recorder
	f.app.startRunRuntime(desktopRunRuntimeTestOptions{
		registry: registry, manager: manager,
		tuning: RunRuntimeTuning{PollInterval: 20 * time.Millisecond},
		wrapReviewer: func(inner engineReviewer) engineReviewer {
			reviewer.inner = inner
			return reviewer
		},
		disableTriggerRuntime: true,
	})
	if f.app.runRuntime == nil {
		t.Fatal("App.startRunRuntime did not start the production-composed Desktop Run Engine")
	}
	return reviewer
}

func TestDesktopAutonomousCrashAfterDurableRunCreationReopensReceiptStoreWithoutDuplicateRunner(t *testing.T) {
	f := newD3Fixture(t)
	d3EnableAutonomousScalePolicy(t, f)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, client, dynamicClient, state := newD3KubeAPI(t, recorder.actionConfirmed.Load)
	manager, _, adapter := d3ManagerAndRegistryForClient(t, f, client, dynamicClient, recorder.actionConfirmed.Load)
	defer server.Close()
	privateKey, ingress, source, _, _, _ := d3PrepareAutonomousTrigger(t, f, server.URL)
	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
		t.Fatalf("accept signed Trigger before simulated crash: %v", err)
	}

	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	f.app.criticalAudit = recorder
	worker, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager)
	if err != nil {
		t.Fatalf("compose production Trigger worker before crash: %v", err)
	}
	worker.Lease = 5 * time.Second
	worker.Processor = &d3ApprovalProcessor{inner: worker.Processor, app: f.app, commits: graph.Plans}
	crashing := &d3CrashAfterHandoffProcessor{inner: worker.Processor}
	worker.Processor = crashing
	if processed, err := d3TickWithCause(worker); err == nil || processed != 0 {
		t.Fatalf("crash injection did not interrupt after durable handoff: processed=%d err=%v", processed, err)
	}
	if crashing.handoff.Validate() != nil {
		t.Fatalf("Plan/Run were not durably created before simulated crash: %+v", crashing.handoff)
	}
	// The injected failure occurs before Run Engine dispatch starts. This test proves
	// durable handoff replay and one subsequent Runner invocation; it does not simulate
	// an OS process kill or a crash after an external Kubernetes request.
	if got := adapter.dispatches.Load(); got != 0 {
		t.Fatalf("Runner was invoked before the simulated receipt-worker crash: %d", got)
	}
	if got := state.updates.Load(); got != 0 {
		t.Fatalf("Kubernetes was mutated before the simulated receipt-worker crash: %d", got)
	}
	receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
	receipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
	if err != nil || receipt.State != trigger.ReceiptProcessing || receipt.PlanID != "" || receipt.RunID != "" {
		t.Fatalf("crash point must leave only the processing receipt incomplete: receipt=%+v err=%v", receipt, err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	if _, err := graph.Plans.GetPlan(context.Background(), owner, crashing.handoff.PlanID); err != nil {
		t.Fatalf("durable Autonomous Plan missing after receipt-worker crash: %v", err)
	}
	durableRun, err := graph.Runs.GetRun(context.Background(), run.OwnerScope(owner), run.RunID(crashing.handoff.RunID))
	if err != nil {
		t.Fatalf("durable Run missing after receipt-worker crash: %v", err)
	}
	durableStepIDs := durableRun.StepIDs()
	if len(durableStepIDs) != 1 {
		t.Fatalf("expected exactly one durable Step before crash, got %v", durableStepIDs)
	}

	// Simulate process loss: close every File-backed repository, then reopen the complete
	// Desktop application, including Plan, Run, Trigger, Budget, controls and Critical Audit.
	graph = d3ReopenApplication(t, f, recorder)
	rrEventually(t, "the persisted five-second receipt lease to expire after reopen", func() bool {
		current, readErr := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
		return readErr == nil && current.State == trigger.ReceiptProcessing &&
			current.FencingEpoch == receipt.FencingEpoch && current.LeaseUntil.Equal(receipt.LeaseUntil) &&
			!time.Now().UTC().Before(current.LeaseUntil)
	})
	// Rebuild the Plan-bound Kubernetes Client Provider and typed adapter from the reopened app.
	client, dynamicClient = d3KubeClientsForServer(t, server.URL)
	manager, registry, adapter := d3ManagerAndRegistryForClient(t, f, client, dynamicClient, recorder.actionConfirmed.Load)
	recoveredWorker, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager)
	if err != nil {
		t.Fatalf("compose replacement production Trigger worker: %v", err)
	}
	recovered := 0
	rrEventually(t, "replacement Trigger worker to replay the same durable Plan/Run and complete receipt", func() bool {
		processed, tickErr := recoveredWorker.Tick(context.Background())
		if tickErr != nil {
			return false
		}
		recovered += processed
		return recovered == 1
	})
	receipt, err = graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
	if err != nil || receipt.State != trigger.ReceiptCompleted ||
		receipt.PlanID != crashing.handoff.PlanID || receipt.PlanDigest != crashing.handoff.PlanDigest ||
		receipt.RunID != crashing.handoff.RunID {
		t.Fatalf("recovery did not complete the exact original handoff: receipt=%+v err=%v original=%+v",
			receipt, err, crashing.handoff)
	}

	d3StartRunOnly(t, f, state, manager, registry, recorder)
	_, committed, current := d3AwaitAutonomousRun(t, f, receiptID)
	if committed.ID != crashing.handoff.PlanID || current.ID() != run.RunID(crashing.handoff.RunID) {
		t.Fatalf("recovery substituted Plan/Run identity: plan=%s run=%s original=%+v",
			committed.ID, current.ID(), crashing.handoff)
	}
	recoveredStepIDs := current.StepIDs()
	if len(recoveredStepIDs) != 1 || recoveredStepIDs[0] != durableStepIDs[0] {
		t.Fatalf("recovery created or substituted Run Steps: before=%v after=%v", durableStepIDs, recoveredStepIDs)
	}
	if got := adapter.dispatches.Load(); got != 1 {
		t.Fatalf("Runner invocation count after receipt replay = %d, want exactly one", got)
	}
	if got := state.updates.Load(); got != 1 || state.replicas.Load() != 3 {
		t.Fatalf("Kubernetes mutation count/value after crash recovery = %d/%d, want 1/3", got, state.replicas.Load())
	}
}

type d3MismatchedHandoffProcessor struct {
	inner trigger.ReceiptProcessor
	field string
}

func (p d3MismatchedHandoffProcessor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	handoff, err := p.inner.ProcessReceipt(ctx, processing)
	if err != nil {
		return handoff, err
	}
	switch p.field {
	case "plan_id":
		handoff.PlanID = "substituted-plan"
	case "plan_digest":
		handoff.PlanDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	case "run_id":
		handoff.RunID = "substituted-run"
	}
	return handoff, nil
}

func d3UpdateTriggerSource(t *testing.T, f *d3Fixture, source trigger.Source, mutate func(*trigger.Source)) trigger.Source {
	t.Helper()
	source.Revision++
	source.UpdatedAt = time.Now().UTC()
	source.MutationID = fmt.Sprintf("d3-autonomous-source-mutation-%d", source.Revision)
	source.LastAuditEventID = fmt.Sprintf("d3-autonomous-source-audit-%d", source.Revision)
	mutate(&source)
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	manager := trigger.RegistryManager{
		Authorizer: desktopTriggerSourceAccess{app: f.app}, Repository: graph.Triggers, Audit: f.app.criticalAudit,
	}
	updated, err := manager.Put(context.Background(), source, source.Revision-1, f.actor, source.MutationID, source.LastAuditEventID)
	if err != nil {
		t.Fatalf("mutate audited Trigger Source revision: %v", err)
	}
	return updated
}

type d3ApprovalProcessor struct {
	inner   trigger.ReceiptProcessor
	app     *App
	commits plan.CommitRepository
}

func (p *d3ApprovalProcessor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	handoff, err := p.inner.ProcessReceipt(ctx, processing)
	if !errors.Is(err, run.ErrApprovalPending) {
		return handoff, err
	}
	receipt := processing.Receipt()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	sum := sha256.Sum256([]byte(owner.OrganizationID + "\x00" + owner.TeamID + "\x00" + receipt.ID))
	commitKey := "acm-" + hex.EncodeToString(sum[:16])
	committed, lookupErr := p.commits.GetCommitByIdempotency(ctx, owner, commitKey)
	if lookupErr != nil {
		return trigger.Handoff{}, lookupErr
	}
	if committed.Plan.Payload.Approvals.Quorum == 0 {
		return trigger.Handoff{}, err
	}
	if _, approvalErr := d3AppendPlanApproval(p.app, committed.Plan); approvalErr != nil {
		return trigger.Handoff{}, approvalErr
	}
	return p.inner.ProcessReceipt(ctx, processing)
}

func d3AppendPlanApproval(app *App, committed plan.Plan) (plan.ApprovalEvent, error) {
	return app.AppendPlanApproval(PlanApprovalInput{
		PlanID:         committed.ID,
		Decision:       plan.DecisionApprove,
		Scope:          append([]string(nil), committed.Payload.Approvals.RequiredScopes...),
		IdempotencyKey: "d3-autonomous-approval-" + committed.ID,
	})
}

func d3RunWorkerForTrigger(t *testing.T, f *d3Fixture, recorder *d3RecordingAudit, manager planidentity.PlanConnectionManager) *trigger.Worker {
	t.Helper()
	f.app.criticalAudit = recorder
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	worker, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager)
	if err != nil {
		t.Fatalf("compose production Trigger worker: %v", err)
	}
	worker.Processor = &d3ApprovalProcessor{inner: worker.Processor, app: f.app, commits: graph.Plans}
	return worker
}

func d3AssertNoKubernetesMutation(t *testing.T, state *d3KubeAPI, adapter *d3CountingScaleAdapter) {
	t.Helper()
	if got := adapter.dispatches.Load(); got != 0 {
		t.Fatalf("denied Autonomous path invoked Runner %d time(s)", got)
	}
	if got := state.updates.Load(); got != 0 {
		t.Fatalf("denied Autonomous path mutated Kubernetes %d time(s)", got)
	}
	if got := state.unconfirmedDispatch.Load(); got != 0 {
		t.Fatalf("denied Autonomous path dispatched without Critical Audit %d time(s)", got)
	}
}

func d3WaitRunDenied(t *testing.T, f *d3Fixture, receipt trigger.Receipt) run.Run {
	t.Helper()
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	// The denial matrix deliberately substitutes either receipt.PlanID or
	// receipt.RunID. Resolve the original durable Run through whichever immutable
	// handoff identity remains trustworthy; never rely solely on the mutated field.
	runs, _, err := graph.Runs.ListRuns(context.Background(), owner, run.RunFilter{}, run.PageCursor{}, 100)
	if err != nil {
		t.Fatalf("list durable Runs for denied receipt Plan %q / Run %q: %v", receipt.PlanID, receipt.RunID, err)
	}
	var runID run.RunID
	for _, candidate := range runs {
		if candidate.PlanID() != receipt.PlanID && candidate.ID() != run.RunID(receipt.RunID) {
			continue
		}
		if runID != "" {
			t.Fatalf("receipt identities unexpectedly resolve to multiple durable Runs: Plan=%q Run=%q", receipt.PlanID, receipt.RunID)
		}
		runID = candidate.ID()
	}
	if runID == "" {
		t.Fatalf("no durable Run found for either receipt identity: Plan=%q Run=%q", receipt.PlanID, receipt.RunID)
	}
	var current run.Run
	rrEventually(t, "Autonomous Run to be blocked by current SecurityGate evidence", func() bool {
		var err error
		current, err = graph.Runs.GetRun(context.Background(), owner, runID)
		if err != nil {
			return false
		}
		switch current.State() {
		case run.RunBlocked, run.RunFailed, run.RunUnknown, run.RunCancelled, run.RunExpired, run.RunInterrupted:
			return true
		default:
			return false
		}
	})
	if current.State() == run.RunSucceeded {
		t.Fatal("denied Autonomous Run unexpectedly succeeded")
	}
	return current
}

func d3ChangeScalePolicyBudget(t *testing.T, f *d3Fixture) {
	t.Helper()
	ctx := context.Background()
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	policies, err := graph.Autonomy.ListPolicies(ctx, owner, true)
	if err != nil {
		t.Fatalf("list Scale Policies for Budget mutation: %v", err)
	}
	for _, policy := range policies {
		if policy.Scope.ActionID != "kubernetes.deployment.scale" {
			continue
		}
		if len(policy.Constraints.BudgetRules) != 1 {
			t.Fatalf("expected one committed Policy Budget rule, got %d", len(policy.Constraints.BudgetRules))
		}
		constraints := policy.Constraints
		constraints.BudgetRules = append([]autonomy.BudgetRule(nil), constraints.BudgetRules...)
		constraints.BudgetRules[0].Limit++
		constraints.BudgetRules[0].Revision++
		constraints.BudgetRules[0].PolicyRevision = policy.Revision + 1
		actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: f.user.ID}
		if _, err := f.app.autonomy.UpdatePolicy(ctx, actor, owner, policy.ID, policy.Revision,
			autonomy.PolicyInput{Scope: policy.Scope, Constraints: constraints}); err != nil {
			t.Fatalf("change Policy Budget after Plan/Run commit: %v", err)
		}
		return
	}
	t.Fatal("Scale Policy not found for Budget mutation")
}

func TestDesktopAutonomousDenialMatrixNeverMutatesKubernetes(t *testing.T) {
	cases := []struct {
		name                string
		afterHandoff        bool
		mutateBeforeCompose bool
		handoffMismatch     string
		mutateBefore        func(*testing.T, *d3Fixture, *d3KubeAPI, trigger.Source, identity.Identity, authorization.Grant, authorization.LocalPermissionGrant)
		mutateAfter         func(*testing.T, *d3Fixture, *d3KubeAPI, *trigger.Receipt)
	}{
		{name: "missing processor configuration", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			t.Setenv(desktopTriggerProcessorPrincipalEnv, "")
		}},
		{name: "unknown processor principal", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			t.Setenv(desktopTriggerProcessorPrincipalEnv, "missing-desktop-processor")
		}},
		{name: "revoked Source and Mapping revision", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, source trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			d3UpdateTriggerSource(t, f, source, func(next *trigger.Source) { next.State = "revoked" })
		}},
		{name: "changed MappingDigest", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, source trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			d3UpdateTriggerSource(t, f, source, func(next *trigger.Source) {
				next.Mappings["deployment.changed@1"][0].InputTemplate = json.RawMessage(`{"expectedReplicas":2,"replicas":4}`)
			})
		}},
		{name: "revoked processor principal", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, processor identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			if _, err := f.identities.Suspend(context.Background(), identity.TransitionRequest{
				Actor: f.actor, Ref: processor.Ref, ExpectedRevision: processor.Revision,
				MutationID: "d3-autonomous-processor-suspend",
			}); err != nil {
				t.Fatalf("suspend processor principal: %v", err)
			}
		}},
		{name: "missing processing Grant", mutateBeforeCompose: true, mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, grant authorization.Grant, _ authorization.LocalPermissionGrant) {
			service, actor, err := f.app.desktopProcessorAuthorizationService(context.Background())
			if err != nil {
				t.Fatalf("compose authorization service: %v", err)
			}
			if _, err := service.RevokeGrant(context.Background(), authorization.RevokeGrantRequest{
				Actor: actor, ID: grant.ID, ExpectedRevision: grant.Revision, MutationID: "d3-autonomous-processing-missing",
			}); err != nil {
				t.Fatalf("remove processing Grant before worker composition: %v", err)
			}
		}},
		{name: "revoked processing Grant", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, grant authorization.Grant, _ authorization.LocalPermissionGrant) {
			service, actor, err := f.app.desktopProcessorAuthorizationService(context.Background())
			if err != nil {
				t.Fatalf("compose authorization service: %v", err)
			}
			if _, err := service.RevokeGrant(context.Background(), authorization.RevokeGrantRequest{
				Actor: actor, ID: grant.ID, ExpectedRevision: grant.Revision, MutationID: "d3-autonomous-processing-revoke",
			}); err != nil {
				t.Fatalf("revoke processing Grant: %v", err)
			}
		}},
		{name: "revoked Source Action Grant", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			if _, err := f.grantService.RevokeGrant(context.Background(), authorization.RevokeGrantRequest{
				Actor: f.actor, ID: f.grant.ID, ExpectedRevision: f.grant.Revision, MutationID: "d3-autonomous-action-grant-revoke",
			}); err != nil {
				t.Fatalf("revoke Source Action Grant: %v", err)
			}
		}},
		{name: "revoked local operate grant", mutateBefore: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ trigger.Source, _ identity.Identity, _ authorization.Grant, local authorization.LocalPermissionGrant) {
			service, actor, err := f.app.desktopProcessorAuthorizationService(context.Background())
			if err != nil {
				t.Fatalf("compose authorization service: %v", err)
			}
			if _, err := service.RevokeLocalPermissionGrant(context.Background(), authorization.RevokeLocalPermissionGrantRequest{
				Actor: actor, ID: local.ID, ExpectedRevision: local.Revision, MutationID: "d3-autonomous-local-operate-revoke",
			}); err != nil {
				t.Fatalf("revoke local operate grant: %v", err)
			}
		}},
		{name: "changed live Target UID", mutateBefore: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ trigger.Source, _ identity.Identity, _ authorization.Grant, _ authorization.LocalPermissionGrant) {
			state.targetUID.Store("replacement-deployment-uid")
		}},
		{name: "stale credential version", afterHandoff: true, mutateAfter: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ *trigger.Receipt) {
			f.broker.versionErr = credential.ErrVersionConflict
		}},
		{name: "changed Budget rules", afterHandoff: true, mutateAfter: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ *trigger.Receipt) {
			d3ChangeScalePolicyBudget(t, f)
		}},
		{name: "stale typed Scale preflight", afterHandoff: true, mutateAfter: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ *trigger.Receipt) {
			state.replicas.Store(4)
		}},
		{name: "Kubernetes Authorization API denies Scale", afterHandoff: true, mutateAfter: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ *trigger.Receipt) {
			state.rbacAllowed.Store(false)
		}},
		{name: "Kubernetes Authorization API unavailable", afterHandoff: true, mutateAfter: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ *trigger.Receipt) {
			state.rbacError.Store(true)
		}},
		{name: "Kubernetes Authorization API incomplete", afterHandoff: true, mutateAfter: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ *trigger.Receipt) {
			state.rbacIncomplete.Store(true)
		}},
		{name: "changed Source MappingDigest after Plan commit", afterHandoff: true, mutateAfter: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ *trigger.Receipt) {
			graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
			source, err := graph.Triggers.GetSourceByKeyID(context.Background(), d3AutonomousKeyID)
			if err != nil {
				t.Fatalf("read Source for post-commit mutation: %v", err)
			}
			d3UpdateTriggerSource(t, f, source, func(next *trigger.Source) {
				next.Mappings["deployment.changed@1"][0].InputTemplate = json.RawMessage(`{"expectedReplicas":2,"replicas":4}`)
			})
		}},
		{name: "changed Target UID after Plan commit", afterHandoff: true, mutateAfter: func(t *testing.T, _ *d3Fixture, state *d3KubeAPI, _ *trigger.Receipt) {
			state.targetUID.Store("replacement-deployment-uid")
		}},
		{name: "changed Source principal revision after Plan commit", afterHandoff: true, mutateAfter: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ *trigger.Receipt) {
			if _, err := f.identities.UpdateDisplayName(context.Background(), f.actor, f.principal.Ref,
				f.principal.Revision, "desktop-d3-source-revised", "d3-autonomous-source-identity-revision"); err != nil {
				t.Fatalf("change Source principal revision: %v", err)
			}
		}},
		{name: "changed Rollout revision after Plan commit", afterHandoff: true, mutateAfter: func(t *testing.T, f *d3Fixture, _ *d3KubeAPI, _ *trigger.Receipt) {
			ctx := context.Background()
			graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
			scope := autonomy.RolloutScope{DeploymentID: desktopDeploymentID, OrganizationID: target.LocalOrgID, ClusterID: d3ClusterID}
			record, err := graph.Controls.RolloutStore().Read(ctx, scope)
			if err != nil || record.Revision == 0 {
				t.Fatalf("read Rollout for post-commit revision change: record=%+v err=%v", record, err)
			}
			record.Config.Stop.MaxUnknownOutcomes++
			controls, err := graph.Controls.Service(desktopControlsAccess{app: f.app}, f.app.criticalAudit,
				desktopDeploymentID, target.LocalOrgID)
			if err != nil {
				t.Fatalf("compose Rollout controls service: %v", err)
			}
			actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: f.user.ID}
			if _, err := controls.SetRollout(ctx, actor, record.Config, record.Revision, "desktop-autonomous-e2e-revision"); err != nil {
				t.Fatalf("revise Rollout after Plan commit: %v", err)
			}
		}},
		{name: "receipt Plan ID conflict", afterHandoff: true, handoffMismatch: "plan_id"},
		{name: "receipt Plan digest conflict", afterHandoff: true, handoffMismatch: "plan_digest"},
		{name: "receipt Run ID conflict", afterHandoff: true, handoffMismatch: "run_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newD3Fixture(t)
			d3EnableAutonomousScalePolicy(t, f)
			recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
			server, state, manager, registry, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
			defer server.Close()
			privateKey, ingress, source, processor, processingGrant, localPermission := d3PrepareAutonomousTrigger(t, f, server.URL)
			if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
				t.Fatalf("accept signed Trigger: %v", err)
			}
			if tc.mutateBeforeCompose && tc.mutateBefore != nil {
				tc.mutateBefore(t, f, state, source, processor, processingGrant, localPermission)
				// A missing processor processing Grant must prevent worker composition.
				// Do not treat that expected startup denial as an unauthenticated Source
				// failure in the test helper.
				graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
				if _, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager); err == nil {
					t.Fatal("worker unexpectedly composed without its processing Grant")
				}
				d3AssertNoKubernetesMutation(t, state, adapter)
				return
			}
			worker := d3RunWorkerForTrigger(t, f, recorder, manager)
			if tc.handoffMismatch != "" {
				worker.Processor = d3MismatchedHandoffProcessor{inner: worker.Processor, field: tc.handoffMismatch}
			}
			if !tc.mutateBeforeCompose && tc.mutateBefore != nil {
				tc.mutateBefore(t, f, state, source, processor, processingGrant, localPermission)
			}
			if tc.name == "missing processor configuration" || tc.name == "unknown processor principal" {
				graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
				if _, err := f.app.composeDesktopTriggerWorker(graph, recorder); err == nil {
					t.Fatalf("%s unexpectedly composed a Trigger worker", tc.name)
				}
				d3AssertNoKubernetesMutation(t, state, adapter)
				return
			}
			if tc.afterHandoff {
				processed, err := d3TickWithCause(worker)
				if err != nil || processed != 1 {
					t.Fatalf("production Trigger worker did not commit Plan/Run handoff: processed=%d err=%v", processed, err)
				}
				receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
				receipt, err := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph().Triggers.GetReceiptByID(
					context.Background(), target.LocalOrgID, receiptID)
				if err != nil || receipt.State != trigger.ReceiptCompleted || receipt.PlanID == "" || receipt.RunID == "" {
					t.Fatalf("read completed Autonomous handoff before denial mutation: receipt=%+v err=%v", receipt, err)
				}
				if tc.mutateAfter != nil {
					tc.mutateAfter(t, f, state, &receipt)
				}
				d3StartRunOnly(t, f, state, manager, registry, recorder)
				d3WaitRunDenied(t, f, receipt)
				if tc.name == "Kubernetes Authorization API denies Scale" ||
					tc.name == "Kubernetes Authorization API unavailable" ||
					tc.name == "Kubernetes Authorization API incomplete" {
					if got := state.rbacChecks.Load(); got == 0 {
						t.Fatal("denial did not reach the independent Kubernetes Authorization API")
					}
				}
			} else {
				_, _ = d3TickWithCause(worker)
				receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
				receipt, err := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph().Triggers.GetReceiptByID(
					context.Background(), target.LocalOrgID, receiptID)
				if err != nil {
					t.Fatalf("read denied Trigger receipt: %v", err)
				}
				if receipt.PlanID != "" || receipt.RunID != "" {
					t.Fatalf("denied receipt unexpectedly acquired a Plan/Run handoff: %+v", receipt)
				}
			}
			d3AssertNoKubernetesMutation(t, state, adapter)
		})
	}
}

func TestDesktopAutonomousExpiredReceiptLeaseCannotCommitWithStaleFencingEpoch(t *testing.T) {
	f := newD3Fixture(t)
	d3EnableAutonomousScalePolicy(t, f)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, state, manager, _, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
	defer server.Close()
	privateKey, ingress, source, _, _, _ := d3PrepareAutonomousTrigger(t, f, server.URL)
	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
		t.Fatalf("accept signed Trigger: %v", err)
	}
	f.app.criticalAudit = recorder
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	staleWorker, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager)
	if err != nil {
		t.Fatalf("compose first Trigger worker: %v", err)
	}
	staleWorker.Lease = 30 * time.Millisecond
	staleBatch, err := staleWorker.ClaimPending(context.Background())
	if err != nil {
		t.Fatalf("first worker claim: %v", err)
	}
	receiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
	staleReceipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
	if err != nil || staleReceipt.State != trigger.ReceiptProcessing {
		t.Fatalf("first worker did not retain its processing lease: receipt=%+v err=%v", staleReceipt, err)
	}
	currentWorker, err := f.app.composeDesktopTriggerWorker(graph, recorder, manager)
	if err != nil {
		t.Fatalf("compose replacement Trigger worker: %v", err)
	}
	var currentBatch trigger.ClaimBatch
	rrEventually(t, "the replacement worker to reclaim the receipt after its lease expires", func() bool {
		candidate, claimErr := currentWorker.ClaimPending(context.Background())
		if claimErr != nil {
			return false
		}
		currentReceipt, readErr := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
		if readErr != nil || currentReceipt.State != trigger.ReceiptProcessing ||
			currentReceipt.FencingEpoch <= staleReceipt.FencingEpoch {
			return false
		}
		currentBatch = candidate
		return true
	})
	if processed, err := staleWorker.ProcessClaimed(context.Background(), staleBatch); err == nil || processed != 0 {
		t.Fatalf("stale fencing epoch was not rejected: processed=%d err=%v", processed, err)
	}
	receipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, receiptID)
	if err != nil || receipt.State != trigger.ReceiptProcessing ||
		receipt.FencingEpoch <= staleReceipt.FencingEpoch {
		t.Fatalf("receipt did not retain the replacement worker's fenced claim: receipt=%+v err=%v", receipt, err)
	}
	_ = currentBatch // deliberately not processed: this test isolates stale-epoch denial.
	d3AssertNoKubernetesMutation(t, state, adapter)
}

func TestDesktopAutonomousStoppedRolloutDeniesNextRunBeforeRunnerInvocation(t *testing.T) {
	f := newD3Fixture(t)
	d3EnableAutonomousScalePolicy(t, f)
	recorder := &d3RecordingAudit{CriticalRecorder: f.app.criticalAudit}
	server, state, manager, registry, adapter := d3ManagerAndRegistry(t, f, recorder.actionConfirmed.Load)
	defer server.Close()
	privateKey, ingress, source, _, _, _ := d3PrepareAutonomousTrigger(t, f, server.URL)

	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelope(t, source, privateKey)); err != nil {
		t.Fatalf("accept first signed Trigger: %v", err)
	}
	firstWorker := d3RunWorkerForTrigger(t, f, recorder, manager)
	if processed, err := d3TickWithCause(firstWorker); err != nil || processed != 1 {
		t.Fatalf("create first durable Autonomous Plan/Run: processed=%d err=%v", processed, err)
	}
	firstReceiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, d3AutonomousEventID)
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	firstReceipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, firstReceiptID)
	if err != nil || firstReceipt.State != trigger.ReceiptCompleted || firstReceipt.RunID == "" {
		t.Fatalf("first Autonomous handoff is not complete: receipt=%+v err=%v", firstReceipt, err)
	}

	// The API applies the Scale update but drops the HTTP response. Readback is then
	// unavailable, so the Run must become Unknown and trip StopCriteria rather than retry.
	state.dropUpdateResponse.Store(true)
	d3StartRunOnly(t, f, state, manager, registry, recorder)
	firstRun := d3WaitRunDenied(t, f, firstReceipt)
	if firstRun.State() != run.RunUnknown {
		t.Fatalf("lost response plus unavailable readback must resolve as Unknown, got %s", firstRun.State())
	}
	if got := adapter.dispatches.Load(); got != 1 {
		t.Fatalf("ambiguous external result did not reach exactly one Runner boundary: %d", got)
	}
	if got := state.updates.Load(); got != 1 || state.replicas.Load() != 3 {
		t.Fatalf("the API-side effect before response loss = updates:%d replicas:%d, want one applied mutation", got, state.replicas.Load())
	}
	f.app.stopRunRuntime()
	// Reopen the real File-backed graph before accepting the next receipt. The Unknown
	// Run and Rollout stop latch must survive restart and prevent a blind second invocation.
	graph = d3ReopenApplication(t, f, recorder)
	ingress = &trigger.Ingress{Registry: graph.Triggers, Inbox: graph.Triggers}
	client, dynamicClient := d3KubeClientsForServer(t, server.URL)
	manager, registry, adapter = d3ManagerAndRegistryForClient(t, f, client, dynamicClient, recorder.actionConfirmed.Load)
	state.failReadback.Store(false)
	source, err = graph.Triggers.GetSourceByKeyID(context.Background(), d3AutonomousKeyID)
	if err != nil {
		t.Fatalf("reload Trigger Source after Desktop restart: %v", err)
	}
	source = d3UpdateTriggerSource(t, f, source, func(next *trigger.Source) {
		next.Mappings["deployment.changed@1"][0].InputTemplate = json.RawMessage(`{"expectedReplicas":3,"replicas":4}`)
	})

	scope := autonomy.RolloutScope{DeploymentID: desktopDeploymentID, OrganizationID: target.LocalOrgID, ClusterID: d3ClusterID}
	stop, err := graph.Controls.StopState(context.Background(), scope, 1)
	if err != nil || !stop.Stopped || stop.UnknownOutcomes+stop.FailedSteps == 0 {
		t.Fatalf("Rollout StopCriteria did not persist its failed/unknown outcome latch: state=%+v err=%v", stop, err)
	}

	secondTriggerID := "d3-autonomous-event-after-stop"
	if _, err := ingress.Accept(context.Background(), d3SignedTriggerEnvelopeForID(t, source, privateKey, secondTriggerID)); err != nil {
		t.Fatalf("accept second signed Trigger after Rollout stop: %v", err)
	}
	secondWorker := d3RunWorkerForTrigger(t, f, recorder, manager)
	if processed, err := secondWorker.Tick(context.Background()); err != nil || processed != 1 {
		t.Fatalf("create second durable Autonomous Plan/Run: processed=%d err=%v", processed, err)
	}
	secondReceiptID := trigger.ReceiptID(target.LocalOrgID, source.ID, secondTriggerID)
	secondReceipt, err := graph.Triggers.GetReceiptByID(context.Background(), target.LocalOrgID, secondReceiptID)
	if err != nil || secondReceipt.State != trigger.ReceiptCompleted || secondReceipt.RunID == "" {
		t.Fatalf("second Autonomous handoff is not complete: receipt=%+v err=%v", secondReceipt, err)
	}

	d3StartRunOnly(t, f, state, manager, registry, recorder)
	secondRun := d3WaitRunDenied(t, f, secondReceipt)
	if secondRun.State() != run.RunBlocked && secondRun.State() != run.RunFailed {
		t.Fatalf("stopped Rollout did not block the subsequent Run: %s", secondRun.State())
	}
	if got := adapter.dispatches.Load(); got != 0 {
		t.Fatalf("stopped Rollout invoked the post-restart Runner: count=%d", got)
	}
	if got := state.updates.Load(); got != 1 {
		t.Fatalf("unknown outcome was blindly repeated after restart: Kubernetes mutations=%d, want exactly one", got)
	}
}

func d3ReopenApplication(t *testing.T, f *d3Fixture, recorder *d3RecordingAudit) *phase3file.Store {
	t.Helper()
	ctx := context.Background()
	if f.app != nil {
		f.app.shutdown(ctx)
	}
	opened := openProductionPlanApp(t, f.root, f.sealer, f.catalog, "admin", d3AdminPassword)
	a := opened.app
	f.app = a
	user, err := a.auth.Current()
	if err != nil {
		t.Fatalf("read Desktop user after restart: %v", err)
	}
	f.user = user
	f.actor = identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}

	baseBroker, err := BuildBroker(BrokerOptions{
		Desktop: true, Keyring: f.keyring, Store: opened.graph.Credentials,
		Challenges: credential.NewMemoryChallengeStore(), Audit: a.criticalAudit, DataDir: f.root,
	})
	if err != nil {
		t.Fatalf("rebuild production credential broker after restart: %v", err)
	}
	f.broker = &d3Broker{Service: baseBroker}
	a.broker = f.broker
	a.initPlan()
	if a.planErr != nil || a.planService == nil || a.planTrustedIdentity == nil || a.planGrantEvaluator == nil {
		t.Fatalf("recompose production Plan services after restart: %v", a.planErr)
	}
	owners := store.NewTargetOwnership(a.store)
	ids, err := identity.NewService(opened.graph.Identity, a.criticalAudit,
		desktopIdentityAdminAuthorizer{app: a}, desktopIdentityClusterOwners{owners: owners})
	if err != nil {
		t.Fatalf("rebuild identity service after restart: %v", err)
	}
	f.identities = ids
	f.principal, err = ids.Resolve(ctx, f.principal.Ref)
	if err != nil {
		t.Fatalf("resolve persisted Source principal after restart: %v", err)
	}
	f.grantService, err = authorization.NewService(opened.graph.Authorization, opened.graph.Authorization, a.criticalAudit,
		d3GrantAdmin{}, desktopAuthorizationOwners{clusters: a.store.Clusters(), owners: owners, coord: opened.graph.Coord},
		desktopIdentityStateReader{identities: ids})
	if err != nil {
		t.Fatalf("rebuild authorization service after restart: %v", err)
	}
	if opened.graph.Triggers == nil {
		if err := opened.graph.OpenTriggers(a.criticalAudit); err != nil {
			t.Fatalf("reopen durable Trigger inbox after application restart: %v", err)
		}
	}
	// Preserve the test's audit-order observer while switching its durable backend
	// to the newly opened Critical Audit journal.
	recorder.CriticalRecorder = a.criticalAudit
	return opened.graph
}
