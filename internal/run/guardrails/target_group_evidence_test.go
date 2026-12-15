// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package guardrails

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

const (
	groupPlanDigest = "sha256:" + "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	otherDigest     = "sha256:" + "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
)

func mustEvidence(t *testing.T, org, group string, rev uint64, target TargetIdentity, planID, planDigest string) *TargetGroupEvidence {
	t.Helper()
	e, err := NewTargetGroupEvidence(org, group, rev, target, planID, planDigest)
	if err != nil {
		t.Fatal(err)
	}
	return &e
}

// groupCommand is a reservation of a TargetGroup-scoped budget with matching, valid evidence.
func groupCommand(t *testing.T) ReservationCommand {
	t.Helper()
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "group-runs", Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: "org-1", TargetGroupID: "group-1"}, Dimension: autonomy.BudgetRunsPerWindow, Limit: 4, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: validProvenance()}
	window, err := ResolveBudgetWindow(rule, at)
	if err != nil {
		t.Fatal(err)
	}
	target := validTarget()
	return ReservationCommand{
		KeyBase:    ReservationKey{OrganizationID: "org-1", Owner: owner, PlanID: "plan-1", PlanDigest: groupPlanDigest, RunID: "run-1"},
		PlanDigest: groupPlanDigest, Action: autonomy.ActionRef{ID: "action.test", Version: 1}, Target: target, PolicyRevision: 1, At: at,
		Charges:             []BudgetCharge{{Rule: rule, Amount: 1, Window: window}},
		AuditRef:            "audit-1",
		PlanTargetGroup:     TargetGroupPin{ID: "group-1", Revision: 4},
		TargetGroupEvidence: mustEvidence(t, "org-1", "group-1", 4, target, "plan-1", groupPlanDigest),
	}
}

func TestTargetGroupScopeIsAuthorizedOnlyByMatchingEvidence(t *testing.T) {
	if err := groupCommand(t).Validate(); err != nil {
		t.Fatalf("valid evidence was denied: %v", err)
	}
	otherTarget := func(mutate func(*TargetIdentity)) TargetIdentity {
		id := validTarget()
		mutate(&id)
		return id
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ReservationCommand)
	}{
		{"other organization", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-2", "group-1", 4, c.Target, "plan-1", groupPlanDigest)
		}},
		{"other target group id", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-2", 4, c.Target, "plan-1", groupPlanDigest)
		}},
		{"stale revision", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 3, c.Target, "plan-1", groupPlanDigest)
		}},
		{"newer revision than the plan pins", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 5, c.Target, "plan-1", groupPlanDigest)
		}},
		{"other target uid", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 4, otherTarget(func(i *TargetIdentity) { i.UID = "uid-2" }), "plan-1", groupPlanDigest)
		}},
		{"other target api version", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 4, otherTarget(func(i *TargetIdentity) { i.APIVersion = "v1beta1" }), "plan-1", groupPlanDigest)
		}},
		{"other target kind", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 4, otherTarget(func(i *TargetIdentity) { i.Kind = "ReplicaSet" }), "plan-1", groupPlanDigest)
		}},
		{"other plan id", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 4, c.Target, "plan-2", groupPlanDigest)
		}},
		{"other plan digest", func(c *ReservationCommand) {
			c.TargetGroupEvidence = mustEvidence(t, "org-1", "group-1", 4, c.Target, "plan-1", otherDigest)
		}},
		{"command target differs from evidence", func(c *ReservationCommand) {
			c.Target.UID = "uid-2"
		}},
		{"plan pins a different group", func(c *ReservationCommand) { c.PlanTargetGroup.ID = "group-2" }},
		{"plan pins a different revision", func(c *ReservationCommand) { c.PlanTargetGroup.Revision = 5 }},
		{"missing plan pin", func(c *ReservationCommand) { c.PlanTargetGroup = TargetGroupPin{} }},
		{"missing evidence", func(c *ReservationCommand) { c.TargetGroupEvidence = nil }},
		{"zero value evidence", func(c *ReservationCommand) { c.TargetGroupEvidence = &TargetGroupEvidence{} }},
		{"rule names another group than the plan", func(c *ReservationCommand) {
			c.Charges = append([]BudgetCharge(nil), c.Charges...)
			c.Charges[0].Rule.Scope.TargetGroupID = "group-2"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := groupCommand(t)
			tc.mutate(&cmd)
			if err := cmd.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid (deny)", err)
			}
		})
	}
}

func TestTargetGroupEvidenceRejectsIncompleteIssuance(t *testing.T) {
	target := validTarget()
	noUID := target
	noUID.UID = ""
	for name, args := range map[string]func() (TargetGroupEvidence, error){
		"no organization": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("", "g", 1, target, "p", groupPlanDigest)
		},
		"no group": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("o", "", 1, target, "p", groupPlanDigest)
		},
		"no revision": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("o", "g", 0, target, "p", groupPlanDigest)
		},
		"incomplete target": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("o", "g", 1, noUID, "p", groupPlanDigest)
		},
		"no plan": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("o", "g", 1, target, "", groupPlanDigest)
		},
		"malformed plan digest": func() (TargetGroupEvidence, error) {
			return NewTargetGroupEvidence("o", "g", 1, target, "p", "sha256:short")
		},
	} {
		t.Run(name, func(t *testing.T) {
			if e, err := args(); !errors.Is(err, ErrInvalid) || e.Verify() == nil {
				t.Fatalf("incomplete evidence was issued: %v", err)
			}
		})
	}
}

func TestTargetGroupEvidenceDetectsTamperingAndForgery(t *testing.T) {
	valid := func() TargetGroupEvidence {
		return *mustEvidence(t, "org-1", "group-1", 4, validTarget(), "plan-1", groupPlanDigest)
	}
	if err := valid().Verify(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*TargetGroupEvidence){
		"organization": func(e *TargetGroupEvidence) { e.organizationID = "org-2" },
		"group":        func(e *TargetGroupEvidence) { e.targetGroupID = "group-2" },
		"revision":     func(e *TargetGroupEvidence) { e.groupRevision++ },
		"target":       func(e *TargetGroupEvidence) { e.target.UID = "uid-2" },
		"plan id":      func(e *TargetGroupEvidence) { e.planID = "plan-2" },
		"plan digest":  func(e *TargetGroupEvidence) { e.planDigest = otherDigest },
		"seal":         func(e *TargetGroupEvidence) { e.seal = otherDigest },
		"empty seal":   func(e *TargetGroupEvidence) { e.seal = "" },
	} {
		t.Run(name, func(t *testing.T) {
			e := valid()
			mutate(&e)
			if e.Verify() == nil {
				t.Fatal("tampered evidence verified")
			}
			cmd := groupCommand(t)
			cmd.TargetGroupEvidence = &e
			if err := cmd.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("command with tampered evidence: %v", err)
			}
		})
	}
	// A hand-built value with every field set but no valid seal is a forgery.
	forged := TargetGroupEvidence{organizationID: "org-1", targetGroupID: "group-1", groupRevision: 4, target: validTarget(), planID: "plan-1", planDigest: groupPlanDigest, seal: "sha256:" + strings.Repeat("0", 64)}
	if forged.Verify() == nil {
		t.Fatal("forged evidence verified")
	}
}

// Evidence is optional unless a rule needs it, but whatever is attached must verify,
// and evidence for a group never authorizes a differently scoped rule or another group.
func TestTargetGroupEvidenceDoesNotLeakIntoOtherScopes(t *testing.T) {
	cmd := groupCommand(t)
	cmd.Charges = append([]BudgetCharge(nil), cmd.Charges...)
	cmd.Charges[0].Rule.Scope = autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}
	if err := cmd.Validate(); err != nil {
		t.Fatalf("organization scope with unused valid evidence: %v", err)
	}
	cmd.TargetGroupEvidence = &TargetGroupEvidence{}
	if err := cmd.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("attached but invalid evidence must deny even for another scope: %v", err)
	}
	// The scope check on its own still never authorizes a group.
	if scopeMatches(autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: "org-1", TargetGroupID: "group-1"}, validTarget(), autonomy.ActionRef{ID: "a", Version: 1}) {
		t.Fatal("scopeMatches must stay fail-closed for TargetGroup")
	}
}

// Membership evidence must come from the trusted Plan evaluator. Go cannot restrict a
// constructor, so production callers are limited to an explicit allow-list of packages.
func TestTargetGroupEvidenceIsIssuedOnlyByTrustedPackages(t *testing.T) {
	allowed := []string{filepath.Join("internal", "run", "guardrails"), filepath.Join("internal", "plan")}
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(src), "NewTargetGroupEvidence(") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, a := range allowed {
			if strings.HasPrefix(rel, a+string(filepath.Separator)) {
				return nil
			}
		}
		t.Errorf("%s issues TargetGroup evidence but is not an allowed trusted issuer", rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
