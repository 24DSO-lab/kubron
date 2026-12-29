// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestDesktopProcessorProvisioningWailsMethodsAreExportedAndRequirePermission(t *testing.T) {
	methods := []string{
		"GetDesktopAutonomousProvisioning",
		"CreateDesktopTriggerProcessorPrincipal",
		"RevokeDesktopTriggerProcessorPrincipal",
		"CreateDesktopTriggerProcessingGrant",
		"RevokeDesktopTriggerProcessingGrant",
		"SetDesktopTriggerProcessorPrincipal",
		"CreateDesktopLocalPermissionGrant",
		"RevokeDesktopLocalPermissionGrant",
		"ListDesktopLocalPermissionGrants",
		"CreateDesktopSourceScaleGrant",
		"BeginDesktopPrincipalCredentialProvisioning",
		"AnswerDesktopPrincipalCredentialProvisioning",
		"PollDesktopPrincipalCredentialProvisioning",
		"CancelDesktopPrincipalCredentialProvisioning",
	}
	typ := reflect.TypeOf((*App)(nil))
	for _, name := range methods {
		if _, ok := typ.MethodByName(name); !ok {
			t.Errorf("Wails App does not expose %s", name)
		}
	}
	a := &App{} // no authenticated Desktop session
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	calls := map[string]func() error{
		"GetDesktopAutonomousProvisioning":       func() error { _, err := a.GetDesktopAutonomousProvisioning(); return err },
		"CreateDesktopTriggerProcessorPrincipal": func() error { _, err := a.CreateDesktopTriggerProcessorPrincipal("test-processor-create"); return err },
		"RevokeDesktopTriggerProcessorPrincipal": func() error {
			_, err := a.RevokeDesktopTriggerProcessorPrincipal("processor-id", 1, "test-processor-revoke")
			return err
		},
		"CreateDesktopTriggerProcessingGrant": func() error {
			_, err := a.CreateDesktopTriggerProcessingGrant("processor-id", "cluster-id", future, "test-processing-create")
			return err
		},
		"RevokeDesktopTriggerProcessingGrant": func() error {
			_, err := a.RevokeDesktopTriggerProcessingGrant("grant-id", 1, "test-processing-revoke")
			return err
		},
		"SetDesktopTriggerProcessorPrincipal": func() error { return a.SetDesktopTriggerProcessorPrincipal("processor-id") },
		"CreateDesktopLocalPermissionGrant": func() error {
			_, err := a.CreateDesktopLocalPermissionGrant("source-id", "cluster-id", future, "test-local-create")
			return err
		},
		"RevokeDesktopLocalPermissionGrant": func() error {
			_, err := a.RevokeDesktopLocalPermissionGrant("source-id", "grant-id", 1, "test-local-revoke")
			return err
		},
		"ListDesktopLocalPermissionGrants": func() error { _, err := a.ListDesktopLocalPermissionGrants("source-id"); return err },
		"CreateDesktopSourceScaleGrant": func() error {
			_, err := a.CreateDesktopSourceScaleGrant("source-id", "cluster-id", future, "test-source-create")
			return err
		},
		"BeginDesktopPrincipalCredentialProvisioning": func() error {
			_, err := a.BeginDesktopPrincipalCredentialProvisioning("source-id", "cluster-id")
			return err
		},
		"AnswerDesktopPrincipalCredentialProvisioning": func() error {
			_, err := a.AnswerDesktopPrincipalCredentialProvisioning("session", "event", "source-id", 1, "cluster-id", "binding", 1, "challenge", credential.Answer{})
			return err
		},
		"PollDesktopPrincipalCredentialProvisioning": func() error {
			_, err := a.PollDesktopPrincipalCredentialProvisioning("session", "event", "source-id", 1, "cluster-id", "binding", 1, "challenge")
			return err
		},
		"CancelDesktopPrincipalCredentialProvisioning": func() error {
			return a.CancelDesktopPrincipalCredentialProvisioning("session", "event", "source-id", 1, "cluster-id", "binding", 1, "challenge")
		},
	}
	for _, name := range methods {
		t.Run(name, func(t *testing.T) {
			if err := calls[name](); err == nil {
				t.Fatalf("%s unexpectedly succeeded without an authenticated administrator", name)
			}
		})
	}
}

func TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope(t *testing.T) {
	f := newD3Fixture(t)
	t.Setenv(desktopTriggerProcessorPrincipalEnv, "")

	processor, err := f.app.CreateDesktopTriggerProcessorPrincipal("d3-processor-ui-create")
	if err != nil {
		t.Fatalf("create Processor through Desktop application service: %v", err)
	}
	if processor.Kind != string(identity.PrincipalService) || processor.OrgID != target.LocalOrgID ||
		processor.TeamID != "" || processor.State != string(identity.IdentityActive) || processor.Revision == 0 ||
		processor.DisplayName != desktopTriggerProcessorDisplayName {
		t.Fatalf("created Processor is not an active local Organization ServicePrincipal: %+v", processor)
	}
	processorRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: processor.ID, OrgID: target.LocalOrgID}
	if _, err := f.app.CreateTechnicalIdentity("service", target.LocalOrgID, "", desktopTriggerProcessorDisplayName, "d3-generic-processor-create"); err == nil {
		t.Fatal("generic identity creation can manufacture a reserved Processor identity")
	}
	if _, err := f.app.UpdateTechnicalIdentityDisplayName(f.principal.Ref, f.principal.Revision,
		desktopTriggerProcessorDisplayName, "d3-source-rename-to-processor"); err == nil {
		t.Fatal("generic identity update can rename a Source principal into a Processor")
	}
	if _, err := f.app.AssignTechnicalIdentityCredentialBinding(processorRef, d3ClusterID, "d3-processor-binding"); err == nil {
		t.Fatal("generic credential binding can be assigned to the Processor identity")
	}
	if _, err := f.app.SuspendTechnicalIdentity(processorRef, processor.Revision, "d3-generic-processor-suspend"); err == nil {
		t.Fatal("generic identity transition can suspend the Processor outside its dedicated lifecycle")
	}
	if _, err := f.app.CreateTechnicalIdentityGrant(processorRef,
		[]authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-generic-processor-action"); err == nil {
		t.Fatal("generic Source Action grant can be issued to the Processor identity")
	}
	processingAction := []authorization.OperationAction{{OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID}}
	if _, err := f.app.CreateTechnicalIdentityGrant(f.principal.Ref, processingAction,
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-source-processing-grant"); err == nil {
		t.Fatal("generic authorization API can grant Processor processing authority to a Source principal")
	}
	if _, err := f.app.UpdateTechnicalIdentityGrant(f.grant.ID, f.grant.Revision, processingAction,
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-source-processing-update"); err == nil {
		t.Fatal("generic grant update can convert a Source Action grant into Processor processing authority")
	}
	if _, err := f.app.CreateTechnicalIdentityDelegation("", processorRef,
		[]authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-generic-processor-delegation"); err == nil {
		t.Fatal("generic delegation can be created for the Processor identity")
	}
	if _, err := f.app.CreateTechnicalIdentityDelegation("", f.principal.Ref, processingAction,
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-source-processing-delegation"); err == nil {
		t.Fatal("generic delegation can grant Processor processing authority to a Source principal")
	}

	// The generic Source identity must never be accepted as a Processor.
	if _, err := f.app.CreateDesktopTriggerProcessingGrant(f.principal.Ref.ID, d3ClusterID,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-wrong-processor-grant"); err == nil {
		t.Fatal("processing Grant was created for a non-Processor Source principal")
	}
	if _, err := f.app.RevokeDesktopTriggerProcessorPrincipal(f.principal.Ref.ID, f.principal.Revision, "d3-wrong-processor-revoke"); err == nil {
		t.Fatal("Processor revoke endpoint revoked a non-Processor Source identity")
	}
	if _, err := f.app.RevokeDesktopTriggerProcessingGrant(f.grant.ID, f.grant.Revision, "d3-wrong-grant-revoke"); err == nil {
		t.Fatal("Processor revoke endpoint accepted an unrelated Source Action grant")
	}
	if _, err := f.app.CreateDesktopLocalPermissionGrant(processor.ID, d3ClusterID,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-processor-local-grant"); err == nil {
		t.Fatal("LocalPermissionGrant was created for the Processor identity")
	}
	if _, err := f.app.ListDesktopLocalPermissionGrants(processor.ID); err == nil {
		t.Fatal("Processor identity was accepted by the Source LocalPermissionGrant listing")
	}

	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	if _, err := f.app.CreateDesktopTriggerProcessingGrant(processor.ID, "missing-local-cluster", expires, "d3-processor-invalid-cluster"); err == nil {
		t.Fatal("processing Grant was created for a cluster that does not exist")
	}
	if _, err := f.app.CreateDesktopTriggerProcessingGrant(processor.ID, d3ClusterID, "not-an-expiry", "d3-processor-invalid-expiry"); err == nil {
		t.Fatal("processing Grant was created without a valid mandatory expiry")
	}
	sourceLocalGrant, err := f.app.CreateDesktopLocalPermissionGrant(f.principal.Ref.ID, d3ClusterID,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-source-local-grant")
	if err != nil {
		t.Fatalf("create short-lived Source operate grant: %v", err)
	}
	if _, err := f.app.RevokeDesktopLocalPermissionGrant(processor.ID, sourceLocalGrant.ID, sourceLocalGrant.Revision, "d3-cross-source-revoke"); err == nil {
		t.Fatal("Processor identity was able to revoke a Source LocalPermissionGrant")
	}
	if _, err := f.app.RevokeDesktopLocalPermissionGrant(f.principal.Ref.ID, sourceLocalGrant.ID, sourceLocalGrant.Revision, "d3-source-local-revoke"); err != nil {
		t.Fatalf("revoke Source LocalPermissionGrant through its exact principal scope: %v", err)
	}
	grant, err := f.app.CreateDesktopTriggerProcessingGrant(processor.ID, d3ClusterID, expires, "d3-processor-grant-create")
	if err != nil {
		t.Fatalf("create cluster-scoped processing Grant: %v", err)
	}
	if grant.Principal.ID != processor.ID || grant.Principal.OrgID != target.LocalOrgID ||
		grant.Targets.OrgID != target.LocalOrgID || len(grant.Targets.ClusterIDs) != 1 ||
		grant.Targets.ClusterIDs[0] != d3ClusterID || len(grant.Targets.TeamIDs) != 0 ||
		len(grant.Targets.Namespaces) != 0 || len(grant.Targets.Objects) != 0 ||
		len(grant.Actions) != 1 || grant.Actions[0].OperationID != authorization.ProcessingOperationID ||
		grant.Actions[0].ActionID != authorization.ProcessingActionID || grant.State != string(authorization.GrantActive) ||
		grant.Revision == 0 || grant.ExpiresAt == "" {
		t.Fatalf("processing Grant is broader than the reserved action/cluster scope: %+v", grant)
	}
	if _, err := f.app.UpdateTechnicalIdentityGrant(grant.ID, grant.Revision,
		[]authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{d3ClusterID}},
		AuthorizationConstraintView{}, time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-generic-processor-grant-update"); err == nil {
		t.Fatal("generic grant update can mutate the reserved Processor processing Grant")
	}
	if _, err := f.app.RevokeTechnicalIdentityGrant(grant.ID, grant.Revision, "d3-generic-processor-grant-revoke"); err == nil {
		t.Fatal("generic grant revoke can mutate the reserved Processor processing Grant")
	}

	if err := f.app.SetDesktopTriggerProcessorPrincipal(processor.ID); err != nil {
		t.Fatalf("save Processor selection through Desktop configuration service: %v", err)
	}
	// Model the process that loaded this Processor before its processing Grant was
	// created: the grant is now valid, but the worker was not composed at startup.
	f.app.triggerProcessorActiveID = processor.ID
	f.app.triggerProcessorReason = "processing_grant_unavailable"
	state, err := f.app.GetDesktopAutonomousProvisioning()
	if err != nil {
		t.Fatalf("read Desktop Processor provisioning state: %v", err)
	}
	if state.ConfiguredProcessorPrincipalID != processor.ID || state.ActiveProcessorPrincipalID != processor.ID ||
		!state.RestartRequired || state.WorkerRunning || state.WorkerReason != "restart_required" {
		t.Fatalf("saved Processor selection/lifecycle state is inaccurate: %+v", state)
	}
	found := false
	for _, item := range state.ProcessorIdentities {
		if item.ID == processor.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("Processor identity is absent from provisioning state")
	}
	found = false
	for _, item := range state.ProcessingGrants {
		if item.ID == grant.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("processing Grant is absent from provisioning state")
	}

	// Revocation is compare-and-swap: a stale revision must not mutate the Grant.
	if _, err := f.app.RevokeDesktopTriggerProcessingGrant(grant.ID, grant.Revision+1, "d3-processor-grant-stale"); err == nil {
		t.Fatal("stale processing Grant revision unexpectedly revoked the Grant")
	}
	revokedGrant, err := f.app.RevokeDesktopTriggerProcessingGrant(grant.ID, grant.Revision, "d3-processor-grant-revoke")
	if err != nil || revokedGrant.State != string(authorization.GrantRevoked) {
		t.Fatalf("revoke processing Grant through audited service: state=%s err=%v", revokedGrant.State, err)
	}
	revokedIdentity, err := f.app.RevokeDesktopTriggerProcessorPrincipal(processor.ID, processor.Revision, "d3-processor-identity-revoke")
	if err != nil || revokedIdentity.State != string(identity.IdentityRevoked) {
		t.Fatalf("revoke Processor through audited identity service: state=%s err=%v", revokedIdentity.State, err)
	}
}

type desktopProcessorGrantReader struct {
	grants []authorization.Grant
	err    error
}

func (r desktopProcessorGrantReader) ListGrants(context.Context, identity.PrincipalRef) ([]authorization.Grant, error) {
	return r.grants, r.err
}

func TestDesktopTriggerProcessingGrantRequiresActiveUnexpiredAuditedReservedScope(t *testing.T) {
	f := newD3Fixture(t)
	processor, err := f.app.CreateDesktopTriggerProcessorPrincipal("d3-processor-grant-validation-principal")
	if err != nil {
		t.Fatal(err)
	}
	view, err := f.app.CreateDesktopTriggerProcessingGrant(processor.ID, d3ClusterID,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "d3-processor-grant-validation")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	service, _, err := f.app.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := service.GetGrant(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	outcomes, ok := f.app.criticalAudit.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("Critical Audit recorder does not expose authoritative outcomes")
	}
	if err := verifyDesktopTriggerProcessorProcessingGrant(ctx, desktopProcessorGrantReader{grants: []authorization.Grant{grant}},
		outcomes, processor.ID, time.Now().UTC()); err != nil {
		t.Fatalf("valid Processor processing grant rejected: %v", err)
	}
	cases := map[string]authorization.Grant{
		"expired": func() authorization.Grant { x := grant; x.ExpiresAt = time.Now().UTC().Add(-time.Minute); return x }(),
		"revoked": func() authorization.Grant { x := grant; x.State = authorization.GrantRevoked; return x }(),
		"wrong action": func() authorization.Grant {
			x := grant
			x.Actions = []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}}
			return x
		}(),
		"extra action": func() authorization.Grant {
			x := grant
			x.Actions = append(x.Actions, authorization.OperationAction{OperationID: "other", ActionID: "other"})
			return x
		}(),
		"team scope":    func() authorization.Grant { x := grant; x.Targets.TeamIDs = []string{"team-unexpected"}; return x }(),
		"missing audit": func() authorization.Grant { x := grant; x.LastAuditEventID = ""; return x }(),
	}
	for name, candidate := range cases {
		t.Run(name, func(t *testing.T) {
			if err := verifyDesktopTriggerProcessorProcessingGrant(ctx, desktopProcessorGrantReader{grants: []authorization.Grant{candidate}},
				outcomes, processor.ID, time.Now().UTC()); err == nil {
				t.Fatal("invalid Processor processing grant was accepted")
			}
		})
	}
	if err := verifyDesktopTriggerProcessorProcessingGrant(ctx, desktopProcessorGrantReader{err: errors.New("authorization store unavailable")},
		outcomes, processor.ID, time.Now().UTC()); err == nil {
		t.Fatal("unavailable authorization store must fail closed")
	}
}
