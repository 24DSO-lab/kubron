// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package guardrails

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func validTarget() TargetIdentity {
	return TargetIdentity{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "app", UID: "uid-1"}
}

func mustDigest(t *testing.T, id TargetIdentity) string {
	t.Helper()
	d, err := id.Digest()
	if err != nil {
		t.Fatalf("digest of %+v: %v", id, err)
	}
	return d
}

func TestTargetIdentityEveryComponentIsSignificant(t *testing.T) {
	base := validTarget()
	baseDigest := mustDigest(t, base)
	for _, tc := range []struct {
		name   string
		mutate func(*TargetIdentity)
	}{
		{"cluster", func(i *TargetIdentity) { i.ClusterID = "cluster-2" }},
		{"api group", func(i *TargetIdentity) { i.APIGroup = "extensions" }},
		{"api version", func(i *TargetIdentity) { i.APIVersion = "v1beta1" }},
		{"kind", func(i *TargetIdentity) { i.Kind = "StatefulSet" }},
		{"resource", func(i *TargetIdentity) { i.APIResource = "statefulsets" }},
		{"namespace", func(i *TargetIdentity) { i.Namespace = "other" }},
		{"name", func(i *TargetIdentity) { i.Name = "other" }},
		{"uid", func(i *TargetIdentity) { i.UID = "uid-2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			tc.mutate(&other)
			if got := mustDigest(t, other); got == baseDigest {
				t.Fatalf("changing %s did not change the identity digest", tc.name)
			}
		})
	}
}

func TestTargetIdentityRejectsMissingMandatoryComponents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*TargetIdentity)
	}{
		{"cluster", func(i *TargetIdentity) { i.ClusterID = "" }},
		{"api version", func(i *TargetIdentity) { i.APIVersion = "" }},
		{"kind", func(i *TargetIdentity) { i.Kind = "" }},
		{"resource", func(i *TargetIdentity) { i.APIResource = "" }},
		{"name", func(i *TargetIdentity) { i.Name = "" }},
		{"uid", func(i *TargetIdentity) { i.UID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := validTarget()
			tc.mutate(&id)
			if err := id.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
			if d, err := id.Digest(); !errors.Is(err, ErrInvalid) || d != "" {
				t.Fatalf("Digest() = %q, %v; a digest must never be produced for an incomplete identity", d, err)
			}
		})
	}
}

// UID is the only stable object identity: a name or namespace/name pair, however
// complete, is never accepted in its place.
func TestTargetIdentityHasNoNameFallbackForUID(t *testing.T) {
	id := validTarget()
	id.UID = ""
	if id.Validate() == nil {
		t.Fatal("identity without UID was accepted")
	}
	id.UID = "   "
	if id.Validate() == nil {
		t.Fatal("whitespace-only UID was accepted")
	}
	id.UID = id.Namespace + "/" + id.Name
	if err := id.Validate(); err != nil {
		t.Fatalf("an opaque UID value is the caller's trusted input, got %v", err)
	}
}

func TestTargetIdentityAllowsEmptyGroupAndNamespaceOnly(t *testing.T) {
	core := TargetIdentity{ClusterID: "c", APIVersion: "v1", Kind: "Node", APIResource: "nodes", Name: "n1", UID: "u"} // core group, cluster scoped
	if err := core.Validate(); err != nil {
		t.Fatalf("core-group cluster-scoped identity rejected: %v", err)
	}
	namespaced := core
	namespaced.Kind, namespaced.APIResource, namespaced.Namespace = "Pod", "pods", "default"
	if mustDigest(t, core) == mustDigest(t, namespaced) {
		t.Fatal("cluster-scoped and namespaced identities collided")
	}
}

func TestTargetIdentityRejectsUnsafeComponents(t *testing.T) {
	for name, mutate := range map[string]func(*TargetIdentity){
		"leading space":    func(i *TargetIdentity) { i.Name = " app" },
		"trailing newline": func(i *TargetIdentity) { i.Kind = "Deployment\n" },
		"nul byte":         func(i *TargetIdentity) { i.APIVersion = "v1\x00" },
		"control char":     func(i *TargetIdentity) { i.Namespace = "de\x1ffault" },
		"invalid utf8":     func(i *TargetIdentity) { i.UID = "uid-\xff" },
		"oversized name":   func(i *TargetIdentity) { i.Name = strings.Repeat("a", maxTargetComponentLen+1) },
		"oversized uid":    func(i *TargetIdentity) { i.UID = strings.Repeat("u", maxTargetUIDLen+1) },
		"padded group":     func(i *TargetIdentity) { i.APIGroup = "apps " },
	} {
		t.Run(name, func(t *testing.T) {
			id := validTarget()
			mutate(&id)
			if err := id.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestTargetIdentityCanonicalDigestIsDeterministicAndBoundarySafe(t *testing.T) {
	a, b := validTarget(), validTarget() // two separately built, fully equal identities
	if mustDigest(t, a) != mustDigest(t, b) {
		t.Fatal("equal identities produced different digests")
	}
	if d := mustDigest(t, a); !digest(d) {
		t.Fatalf("digest %q is not in the sha256:<64 hex> form the ledger constraint requires", d)
	}
	// Moving bytes across a field boundary must never yield the same digest.
	left, right := validTarget(), validTarget()
	left.APIGroup, left.APIVersion = "ab", "c"
	right.APIGroup, right.APIVersion = "a", "bc"
	if mustDigest(t, left) == mustDigest(t, right) {
		t.Fatal("group/version boundary shift collided")
	}
	left, right = validTarget(), validTarget()
	left.Kind, left.APIResource = "Deployment", "x"
	right.Kind, right.APIResource = "Deploymentx", ""
	if right.Validate() == nil {
		t.Fatal("empty resource must be rejected")
	}
	// Delimiter characters inside a value cannot forge another field.
	left, right = validTarget(), validTarget()
	left.Name = "app"
	right.Name = "app|uid=5:uid-1"
	if mustDigest(t, left) == mustDigest(t, right) {
		t.Fatal("delimiter injection collided")
	}
}

// The encoding is persisted in budget ledgers, so a change to it must be deliberate.
func TestTargetIdentityDigestGolden(t *testing.T) {
	const want = "sha256:b9ebd891cd37b072d19531a843011ffc7578cef806248a9645c9f9d00273b501"
	if got := mustDigest(t, validTarget()); got != want {
		t.Fatalf("canonical digest changed: got %s want %s", got, want)
	}
}

func uniqueTargetCommand(t *testing.T, target TargetIdentity) ReservationCommand {
	t.Helper()
	at := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "unique", Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Dimension: autonomy.BudgetUniqueTargets, Limit: 1, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: validProvenance()}
	window, err := ResolveBudgetWindow(rule, at)
	if err != nil {
		t.Fatal(err)
	}
	planDigest := "sha256:" + strings.Repeat("b", 64)
	td, _ := target.Digest()
	return ReservationCommand{
		KeyBase:    ReservationKey{OrganizationID: "org-1", Owner: owner, PlanID: "plan-1", PlanDigest: planDigest, RunID: "run-1"},
		PlanDigest: planDigest, Action: autonomy.ActionRef{ID: "action.test", Version: 1}, Target: target, PolicyRevision: 1, At: at,
		Charges:  []BudgetCharge{{Rule: rule, Amount: 1, Window: window, TargetDigest: td}},
		AuditRef: "audit-1",
	}
}

func TestReservationCommandBindsChargeToCompleteTargetIdentity(t *testing.T) {
	cmd := uniqueTargetCommand(t, validTarget())
	if err := cmd.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*TargetIdentity){
		"version": func(i *TargetIdentity) { i.APIVersion = "v1beta1" },
		"kind":    func(i *TargetIdentity) { i.Kind = "ReplicaSet" },
		"uid":     func(i *TargetIdentity) { i.UID = "uid-2" },
	} {
		t.Run(name, func(t *testing.T) {
			forged := cmd
			forged.Target = validTarget()
			mutate(&forged.Target) // the charge digest still names the original target
			if err := forged.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("charge digest of another identity was accepted: %v", err)
			}
		})
	}
	noUID := cmd
	noUID.Target.UID = ""
	if err := noUID.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("command without target UID was accepted: %v", err)
	}
}
