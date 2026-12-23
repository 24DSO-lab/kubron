// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

func TestRunObservationDTOsExcludeInternalReferences(t *testing.T) {
	runRaw, err := json.Marshal(runStatus{
		RunID: "run-1", PlanID: "plan-1", State: runDomain.RunRunning,
		Version: 3, CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	stepRaw, err := json.Marshal(stepStatus{
		StepID: "step-1", RunID: "run-1", ActionID: "kubernetes.deployment.scale",
		ActionVersion: 1, State: runDomain.StepPending, Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{runRaw, stepRaw} {
		for _, forbidden := range []string{
			"inputRef", "inputDigest", "targetBinding", "identityBinding", "clusterId",
			"lease", "fencing", "auditEvent", "idempotencyKey", "requestDigest",
			"trigger", "credential", "payload",
		} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("observation DTO leaked %q: %s", forbidden, raw)
			}
		}
	}
}

func TestRunObservationCursorValidation(t *testing.T) {
	validRun, err := encodeRunPageCursor(runPageCursor{ID: "run-1", CreatedAt: time.Unix(10, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRunPageCursor(validRun, true); err != nil {
		t.Fatalf("valid Run cursor: %v", err)
	}
	if _, err := decodeRunPageCursor(validRun, false); err == nil {
		t.Fatal("Run cursor accepted as Step cursor")
	}
	validStep, err := encodeRunPageCursor(runPageCursor{ID: "step-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRunPageCursor(validStep, false); err != nil {
		t.Fatalf("valid Step cursor: %v", err)
	}
	if _, err := decodeRunPageCursor(validStep, true); err == nil {
		t.Fatal("Step cursor accepted as Run cursor")
	}
	if _, err := decodeRunPageCursor("not-base64", true); err == nil {
		t.Fatal("malformed cursor accepted")
	}
}

func TestRunObservationAuthorizationIsTenantAdminAndOrganizationBound(t *testing.T) {
	access := controlsAccessFixture(t)
	ctx := context.Background()
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, "org-1", auth.PermUsersManage); err != nil {
		t.Fatalf("organization administrator denied read access: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-user"}, "org-1", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("ordinary tenant user gained Run observation: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, "org-other", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("administrator crossed organization boundary: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: "service_principal", ID: "processor"}, "org-1", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("non-interactive principal gained interactive Run observation: %v", err)
	}
}
