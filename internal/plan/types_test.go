// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func validPayload() Payload {
	now := time.Now().UTC().Truncate(time.Second)
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"a": {Version: 1, Type: actioncatalog.TypeInteger}, "b": {Version: 1, Type: actioncatalog.TypeString},
	}, Required: []string{"a", "b"}}
	values, inputDigest, _ := actioncatalog.NormalizeAndDigest(schema, map[string]any{"a": json.Number("1"), "b": "x"})
	input, _ := json.Marshal(values)
	return Payload{
		CanonicalizationVersion: CanonicalizationVersion,
		Operation:               OperationPayload{Operation: OperationRef{ID: "op.test", Version: 1}, Actions: []ActionInput{{Action: ActionRef{ID: "act.test", Version: 1}, SchemaVersion: 1, CanonicalInputs: input, InputDigest: inputDigest}}},
		CatalogVersion:          Digest([]byte("catalog")),
		Target:                  TargetBinding{SnapshotRef: "snap-1", SnapshotDigest: Digest([]byte("snapshot"))},
		Identities:              []IdentityBinding{{PrincipalRef: "svc-1", PrincipalRevision: 1, CredentialBindingRef: "cred-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:              Provenance{Initiator: ActorRef{Kind: "user", ID: "user-1"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:               RevisionVector{FenceDomain: "org", FenceRevision: 1, Items: []Revision{{Domain: "identity", Ref: "svc-1", Value: 1}, {Domain: "target", Ref: "snap-1", Value: 1}}},
		Policy:                  PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals:               ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Expiry:                  ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour), ApprovalExpiresAt: now.Add(30 * time.Minute)},
	}
}
func TestVersionOnePayloadRequiresExactCredentialVersion(t *testing.T) {
	payload := validPayload()
	payload.Policy = PolicyDecision{
		Version: PolicyDecisionVersion, NoApplicablePolicy: true,
		Decision: string(autonomy.Observe), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe},
		ActionDecisions: []ActionPolicyDecision{{
			Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Observe),
			Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe},
		}},
		ReasonCodes: []string{"no_applicable_policy"},
	}
	if err := payload.Validate(); err == nil {
		t.Fatal("version-one payload without an exact credential version was accepted")
	}
	payload.Identities[0].CredentialVersion = 4
	if err := payload.Validate(); err != nil {
		t.Fatalf("version-one payload with exact credential version rejected: %v", err)
	}
}

func TestIdentityBindingSupportsExplicitLocalUserWithoutTechnicalPrincipal(t *testing.T) {
	local := IdentityBinding{
		Kind: IdentityBindingLocalUser, LocalUserID: "user-1",
		CredentialVersion: 3, ClusterID: "cluster-1",
	}
	if err := local.Validate(); err != nil {
		t.Fatalf("valid local-user identity binding rejected: %v", err)
	}
	for name, invalidBinding := range map[string]IdentityBinding{
		"missing user":                 {Kind: IdentityBindingLocalUser, CredentialVersion: 3, ClusterID: "cluster-1"},
		"missing credential version":   {Kind: IdentityBindingLocalUser, LocalUserID: "user-1", ClusterID: "cluster-1"},
		"technical principal mixed in": {Kind: IdentityBindingLocalUser, LocalUserID: "user-1", CredentialVersion: 3, ClusterID: "cluster-1", PrincipalRef: "service-1", PrincipalRevision: 1},
		"unknown kind":                 {Kind: "system", LocalUserID: "user-1", CredentialVersion: 3, ClusterID: "cluster-1"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := invalidBinding.Validate(); err == nil {
				t.Fatal("invalid identity binding was accepted")
			}
		})
	}
}

func TestLegacyTechnicalIdentityBindingWireShapeRemainsUnchanged(t *testing.T) {
	binding := IdentityBinding{
		PrincipalRef: "svc-1", PrincipalRevision: 1,
		CredentialBindingRef: "cred-1", CredentialBindingRevision: 1,
		ClusterID: "cluster-1",
	}
	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"principal_ref":"svc-1","principal_revision":1,"credential_binding_ref":"cred-1","credential_binding_revision":1,"cluster_id":"cluster-1"}`
	if string(raw) != want {
		t.Fatalf("legacy identity binding encoding changed: got %s, want %s", raw, want)
	}
}

func TestPayloadDigestDeterministicAcrossRevisionOrder(t *testing.T) {
	p := validPayload()
	a, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Revisions.Items[0], p.Revisions.Items[1] = p.Revisions.Items[1], p.Revisions.Items[0]
	b, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("digest differs: %s != %s", a, b)
	}
}
func TestPayloadDigestBindsSecurityFields(t *testing.T) {
	p := validPayload()
	a, _ := PayloadDigest(p)
	p.Target.SnapshotDigest = Digest([]byte("other"))
	b, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("target mutation did not change digest")
	}
}
func TestActionInputRejectsMalformedDigest(t *testing.T) {
	p := validPayload()
	p.Operation.Actions[0].InputDigest = "sha256:not-hex"
	if err := p.Validate(); err == nil {
		t.Fatal("expected malformed digest rejection")
	}
}
func TestCanonicalJSON(t *testing.T) {
	got, err := CanonicalJSON([]byte(` { "z": 2, "a": 1 } `))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":1,"z":2}` {
		t.Fatalf("unexpected canonical JSON: %s", got)
	}
	if _, err := CanonicalJSON([]byte(`{} {}`)); err == nil {
		t.Fatal("expected trailing JSON rejection")
	}
}
func TestDraftNotAPlan(t *testing.T) {
	d := Draft{ID: "draft-1", Owner: OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, Revision: 1, Payload: validPayload(), UpdatedAt: time.Now()}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := EffectiveApproval(Plan{}, nil, time.Now()); err == nil {
		t.Fatal("draft/zero Plan must not be approved")
	}
}

func TestPolicyDecisionValidateAllowlist(t *testing.T) {
	for _, decision := range []string{string(autonomy.Observe), string(autonomy.Assisted), string(autonomy.Autonomous)} {
		t.Run(decision, func(t *testing.T) {
			p := validPayload()
			p.Policy.Decision = decision
			if err := p.Policy.Validate(); err != nil {
				t.Fatalf("supported decision %q rejected: %v", decision, err)
			}
		})
	}
	for name, decision := range map[string]string{
		"empty": "", "unknown": "permit", "uppercase": "ASSISTED",
		"title_case": "Assisted", "leading_space": " assisted",
		"trailing_space": "assisted ", "surrounding_space": " assisted ",
	} {
		t.Run(name, func(t *testing.T) {
			p := validPayload()
			p.Policy.Decision = decision
			if err := p.Policy.Validate(); err == nil {
				t.Fatalf("unsupported decision %q accepted", decision)
			}
		})
	}
}

func TestPolicyDecisionVersionOneNoApplicablePolicy(t *testing.T) {
	p := PolicyDecision{
		Version: PolicyDecisionVersion, NoApplicablePolicy: true,
		Decision: string(autonomy.Observe), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe},
		ActionDecisions: []ActionPolicyDecision{{Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Observe), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe}}},
		ReasonCodes:     []string{"no_applicable_policy"},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid no-policy Observe decision rejected: %v", err)
	}
	if p.PolicyRef != "" || p.PolicyRevision != 0 || len(p.Policies) != 0 {
		t.Fatal("no-policy decision must not invent policy references")
	}
}

func TestPolicyDecisionVersionOneRequiresExplicitNoPolicyReason(t *testing.T) {
	p := PolicyDecision{Version: PolicyDecisionVersion, NoApplicablePolicy: true, Decision: string(autonomy.Observe), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe}}
	if err := p.Validate(); err == nil {
		t.Fatal("no-policy decision without explicit reason was accepted")
	}
	p.ReasonCodes = []string{"no_applicable_policy"}
	p.Decision = string(autonomy.Autonomous)
	if err := p.Validate(); err == nil {
		t.Fatal("no-policy decision allowing autonomous mode was accepted")
	}
}

func TestPolicyDecisionVersionOneRetainsAllAppliedRevisions(t *testing.T) {
	p := PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted), Risk: 40,
		Effective:       &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 40},
		ActionDecisions: []ActionPolicyDecision{{Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true, Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 40}, Policies: []PolicyFactRef{{Ref: "org-policy", Revision: 2}, {Ref: "cluster-policy", Revision: 7}}, Profiles: []PolicyFactRef{{Ref: "profile-a", Revision: 3}, {Ref: "profile-b", Revision: 5}}, Bindings: []PolicyFactRef{{Ref: "binding-a", Revision: 4}, {Ref: "binding-b", Revision: 6}}}},
		Allowed:         true,
		Policies:        []PolicyFactRef{{Ref: "org-policy", Revision: 2}, {Ref: "cluster-policy", Revision: 7}},
		Profiles:        []PolicyFactRef{{Ref: "profile-a", Revision: 3}, {Ref: "profile-b", Revision: 5}},
		Bindings:        []PolicyFactRef{{Ref: "binding-a", Revision: 4}, {Ref: "binding-b", Revision: 6}},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("complete multi-level decision rejected: %v", err)
	}
}

func TestPolicyDecisionVersionOneRejectsMixedAndDuplicateReferences(t *testing.T) {
	tests := map[string]PolicyDecision{
		"mixed legacy fields": {
			Version: PolicyDecisionVersion, PolicyRef: "legacy", PolicyRevision: 1,
			Decision: string(autonomy.Assisted), Policies: []PolicyFactRef{{Ref: "org", Revision: 1}},
		},
		"duplicate reference": {
			Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted),
			ActionDecisions: []ActionPolicyDecision{{Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Assisted), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted}}},
			Effective:       &autonomy.EffectiveConstraints{Mode: autonomy.Assisted},
			Policies:        []PolicyFactRef{{Ref: "org", Revision: 1}, {Ref: "org", Revision: 1}},
		},
		"zero revision": {
			Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted),
			ActionDecisions: []ActionPolicyDecision{{Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Assisted), Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted}}},
			Policies:        []PolicyFactRef{{Ref: "org", Revision: 0}},
		},
	}
	for name, decision := range tests {
		t.Run(name, func(t *testing.T) {
			if err := decision.Validate(); err == nil {
				t.Fatal("invalid policy decision was accepted")
			}
		})
	}
}

func TestPolicyDecisionCanonicalDigestIsOrderIndependent(t *testing.T) {
	p := validPayload()
	p.Identities[0].CredentialVersion = 1
	p.Policy = PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted), Risk: 20,
		Effective:       &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 20},
		ActionDecisions: []ActionPolicyDecision{{Action: ActionRef{ID: "act.test", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true, Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 20}, Policies: []PolicyFactRef{{Ref: "z-policy", Revision: 2}, {Ref: "a-policy", Revision: 1}}, Profiles: []PolicyFactRef{{Ref: "z-profile", Revision: 4}, {Ref: "a-profile", Revision: 3}}, Bindings: []PolicyFactRef{{Ref: "z-binding", Revision: 6}, {Ref: "a-binding", Revision: 5}}}},
		Allowed:         true,
		Policies:        []PolicyFactRef{{Ref: "z-policy", Revision: 2}, {Ref: "a-policy", Revision: 1}},
		Profiles:        []PolicyFactRef{{Ref: "z-profile", Revision: 4}, {Ref: "a-profile", Revision: 3}},
		Bindings:        []PolicyFactRef{{Ref: "z-binding", Revision: 6}, {Ref: "a-binding", Revision: 5}},
	}
	first, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Policy.Policies[0], p.Policy.Policies[1] = p.Policy.Policies[1], p.Policy.Policies[0]
	p.Policy.Profiles[0], p.Policy.Profiles[1] = p.Policy.Profiles[1], p.Policy.Profiles[0]
	p.Policy.Bindings[0], p.Policy.Bindings[1] = p.Policy.Bindings[1], p.Policy.Bindings[0]
	second, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("policy order changed digest: %s != %s", first, second)
	}
}

func TestPolicyDecisionVersionOneRetainsEveryActionDecision(t *testing.T) {
	p := PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Observe), Allowed: false,
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 60},
		Policies:  []PolicyFactRef{{Ref: "policy-1", Revision: 2}},
		ActionDecisions: []ActionPolicyDecision{
			{Action: ActionRef{ID: "act.z", Version: 2}, Decision: string(autonomy.Assisted), Allowed: true, Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 60}, Policies: []PolicyFactRef{{Ref: "policy-1", Revision: 2}}},
			{Action: ActionRef{ID: "act.a", Version: 1}, Decision: string(autonomy.Observe), Allowed: false, Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Observe}},
		},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("per-action decisions rejected: %v", err)
	}
	canonical := canonicalPolicyDecision(p)
	if canonical.ActionDecisions[0].Action.ID != "act.a" || canonical.ActionDecisions[1].Action.ID != "act.z" {
		t.Fatalf("action decisions are not canonical: %+v", canonical.ActionDecisions)
	}
	p.ActionDecisions[1].Action = p.ActionDecisions[0].Action
	if err := p.Validate(); err == nil {
		t.Fatal("duplicate action decision accepted")
	}
}

func TestPolicyDecisionLegacyJSONRemainsReadable(t *testing.T) {
	const raw = `{"policy_ref":"policy-1","policy_revision":3,"decision":"observe","risk":0}`
	var decision PolicyDecision
	if err := json.Unmarshal([]byte(raw), &decision); err != nil {
		t.Fatal(err)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("legacy policy decision rejected: %v", err)
	}
	if decision.Version != 0 || decision.PolicyRef != "policy-1" || decision.PolicyRevision != 3 {
		t.Fatalf("legacy fields were not preserved: %+v", decision)
	}
}

func TestPolicyDecisionLegacyCanonicalEncodingIsUnchanged(t *testing.T) {
	decision := PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 3, Decision: string(autonomy.Observe)}
	raw, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"policy_ref":"policy-1","policy_revision":3,"decision":"observe","risk":0}`
	if string(raw) != want {
		t.Fatalf("legacy encoding changed: got %s, want %s", raw, want)
	}
}

func TestPolicyDecisionVersionOneRequiresExactPerActionReferenceUnion(t *testing.T) {
	base := PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted), Allowed: true,
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 50}, Risk: 10,
		Policies: []PolicyFactRef{{Ref: "policy-a", Revision: 2}, {Ref: "policy-b", Revision: 3}},
		Profiles: []PolicyFactRef{{Ref: "profile-a", Revision: 4}},
		Bindings: []PolicyFactRef{{Ref: "binding-a", Revision: 5}},
		ActionDecisions: []ActionPolicyDecision{
			{Action: ActionRef{ID: "act.a", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true,
				Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 50},
				Policies:  []PolicyFactRef{{Ref: "policy-a", Revision: 2}},
				Profiles:  []PolicyFactRef{{Ref: "profile-a", Revision: 4}},
				Bindings:  []PolicyFactRef{{Ref: "binding-a", Revision: 5}}},
			{Action: ActionRef{ID: "act.b", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true,
				Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 50},
				Policies:  []PolicyFactRef{{Ref: "policy-b", Revision: 3}}},
		},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("exact per-action union rejected: %v", err)
	}
	tests := map[string]func(*PolicyDecision){
		"extra policy": func(p *PolicyDecision) {
			p.Policies = append(p.Policies, PolicyFactRef{Ref: "orphan-policy", Revision: 1})
		},
		"missing policy":  func(p *PolicyDecision) { p.Policies = p.Policies[:1] },
		"missing profile": func(p *PolicyDecision) { p.Profiles = nil },
		"missing binding": func(p *PolicyDecision) { p.Bindings = nil },
		"conflicting policy revision across actions": func(p *PolicyDecision) {
			p.ActionDecisions[1].Policies[0].Revision++
		},
		"conflicting policy revision in common list": func(p *PolicyDecision) {
			p.Policies[1].Revision++
		},
		"conflicting profile revision across actions": func(p *PolicyDecision) {
			p.ActionDecisions[1].Profiles = []PolicyFactRef{{Ref: "profile-a", Revision: 9}}
		},
		"conflicting binding revision across actions": func(p *PolicyDecision) {
			p.ActionDecisions[1].Bindings = []PolicyFactRef{{Ref: "binding-a", Revision: 9}}
		},
		"extra profile": func(p *PolicyDecision) {
			p.Profiles = append(p.Profiles, PolicyFactRef{Ref: "orphan-profile", Revision: 1})
		},
		"extra binding": func(p *PolicyDecision) {
			p.Bindings = append(p.Bindings, PolicyFactRef{Ref: "orphan-binding", Revision: 1})
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			decision := base
			decision.Policies = append([]PolicyFactRef(nil), base.Policies...)
			decision.Profiles = append([]PolicyFactRef(nil), base.Profiles...)
			decision.Bindings = append([]PolicyFactRef(nil), base.Bindings...)
			decision.ActionDecisions = append([]ActionPolicyDecision(nil), base.ActionDecisions...)
			for i := range decision.ActionDecisions {
				decision.ActionDecisions[i].Policies = append([]PolicyFactRef(nil), base.ActionDecisions[i].Policies...)
				decision.ActionDecisions[i].Profiles = append([]PolicyFactRef(nil), base.ActionDecisions[i].Profiles...)
				decision.ActionDecisions[i].Bindings = append([]PolicyFactRef(nil), base.ActionDecisions[i].Bindings...)
			}
			mutate(&decision)
			if err := decision.Validate(); err == nil {
				t.Fatal("inconsistent per-action provenance was accepted")
			}
		})
	}
}

func TestPolicyDecisionVersionOneLegacyWithoutPerActionReferencesKeepsCanonicalDigest(t *testing.T) {
	legacy := PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Assisted), Allowed: true, Risk: 10,
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 50},
		Policies:  []PolicyFactRef{{Ref: "policy-legacy", Revision: 7}},
		ActionDecisions: []ActionPolicyDecision{{
			Action: ActionRef{ID: "act.legacy", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true,
			Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 50},
		}},
	}
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy version-one decision rejected: %v", err)
	}
	before, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(canonicalPolicyDecision(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("legacy canonical representation changed: before=%s after=%s", before, after)
	}
	first, err := PolicyDecisionDigest(legacy)
	if err != nil {
		t.Fatal(err)
	}
	const legacyDigest = "sha256:769529fca2554dab8fb6c4969a072996dcfa2f265f2e171109c13590d738be9b"
	if first != legacyDigest {
		t.Fatalf("legacy version-one canonical digest changed: got %s, want %s", first, legacyDigest)
	}
	second, err := PolicyDecisionDigest(canonicalPolicyDecision(legacy))
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("legacy canonical digest changed: %s != %s", first, second)
	}
}
