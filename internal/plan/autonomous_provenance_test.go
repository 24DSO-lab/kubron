// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// legacyGoldenDigest was computed with the code before AutonomousProvenance existed. It must never change:
// historical Plans are neither migrated nor reinterpreted.
const legacyGoldenDigest = "sha256:a624c4ac4ee352f950d0b59a76cca9321af60c2a34ebc720e7abf19cff71f8cf"

func fixedLegacyPayload() Payload {
	p := validPayload()
	fixed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p.Provenance.CreatedAt = fixed
	p.Expiry = ExpiryConstraints{CommitExpiresAt: fixed.Add(time.Hour), ApprovalExpiresAt: fixed.Add(30 * time.Minute)}
	return p
}

func TestLegacyPlanDigestIsByteForByteUnchanged(t *testing.T) {
	p := fixedLegacyPayload()
	got, err := PayloadDigest(p)
	if err != nil || got != legacyGoldenDigest {
		t.Fatalf("legacy digest changed: got %s err=%v, want %s", got, err, legacyGoldenDigest)
	}
	raw, _ := json.Marshal(p.canonical())
	if strings.Contains(string(raw), "autonomous") {
		t.Fatalf("legacy canonical encoding must not mention autonomous provenance: %s", raw)
	}
}

func validAutonomousPayload() Payload {
	p := fixedLegacyPayload()
	target := autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}
	action := ActionRef{ID: "act.test", Version: 1}
	p.Provenance = Provenance{Initiator: ActorRef{Kind: "service", ID: "proc-1"}, TriggerKind: TriggerKindAutonomous,
		TriggerRef: "trg-1", CreatedAt: p.Provenance.CreatedAt}
	p.Identities[0] = IdentityBinding{
		Kind: IdentityBindingTechnical, PrincipalRef: "c2VydmljZQBzcmMtMQ", PrincipalRevision: 3,
		CredentialBindingRef: "binding-src", CredentialBindingRevision: 4,
		CredentialVersion: 2, ClusterID: "cluster-1",
	}
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}
	created := p.Provenance.CreatedAt
	rule := func(id string, dim autonomy.BudgetDimension, limit, rev uint64) autonomy.BudgetRule {
		return autonomy.BudgetRule{SchemaVersion: 1, ID: id, Owner: owner, Scope: scope, Dimension: dim, Limit: limit, Revision: rev,
			Window:    autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
			PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active,
			Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "u1", UpdatedByKind: "user", UpdatedByID: "u1", CreatedAt: created, UpdatedAt: created}}
	}
	effective := &autonomy.EffectiveConstraints{
		Mode: autonomy.Autonomous, MaxRisk: 50,
		BudgetRules: []autonomy.BudgetRule{rule("rule-b", autonomy.BudgetRunsPerWindow, 5, 1), rule("rule-a", autonomy.BudgetActionAttempts, 3, 2)},
		TimeWindowSets: [][]autonomy.TimeWindowRule{{{SchemaVersion: 1, ID: "tw-1", Revision: 1, TimeZone: "Europe/Amsterdam",
			StartMinute: 60, EndMinute: 120, CrossMidnight: autonomy.NoCrossMidnight}}},
	}
	ref := []PolicyFactRef{{Ref: "policy-1", Revision: 1}}
	p.Policy = PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true, Risk: 10,
		Effective: effective, Policies: ref,
		ActionDecisions: []ActionPolicyDecision{{Action: action, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true,
			Risk: 10, Effective: effective}},
	}
	p.Autonomous = &AutonomousProvenance{
		SchemaVersion: AutonomousProvenanceVersion,
		Source:        SourceProvenance{ID: "src-1", Type: "webhook", OrganizationID: "org-1", Revision: 3, MappingDigest: Digest([]byte("mapping"))},
		Trigger: TriggerProvenance{ID: "trg-1", EventType: "alert_fired", EventVersion: 1, ObservedAt: p.Provenance.CreatedAt,
			CorrelationID: "corr-1", PayloadDigest: Digest([]byte("event"))},
		SourcePrincipal:         PrincipalProvenance{Kind: "service", ID: "src-1", Revision: 3},
		ProcessorPrincipal:      PrincipalProvenance{Kind: "service", ID: "proc-1", Revision: 1},
		ProcessingAuthorization: ProcessingAuthorizationProvenance{OperationID: "phase6.autonomous", ActionID: "receipt.process", PrincipalRevision: 1, Grants: []AuthorizationRevision{{ID: "grant-processing", Revision: 1}}},
		Receipt:                 ReceiptProvenance{ID: "rcpt-1", Digest: Digest([]byte("receipt")), State: "processing", FencingEpoch: 7},
		DeploymentID:            "deploy-1", Target: target, Action: action, ActionInputDigest: p.Operation.Actions[0].InputDigest,
		Budgets: []BudgetProvenance{
			{RuleID: "rule-b", Revision: 1, Dimension: string(autonomy.BudgetRunsPerWindow), Limit: 5},
			{RuleID: "rule-a", Revision: 2, Dimension: string(autonomy.BudgetActionAttempts), Limit: 3},
		},
		TimeWindow: &TimeWindowProvenance{RuleRef: "tw-1", RuleRevision: 1, TimeZone: "Europe/Amsterdam", TZDataVersion: "2026a"},
		Rollout:    &RolloutProvenance{ID: "roll-1", Revision: 2, Stage: "canary", Target: target},
	}
	return p
}

func TestAutonomousPayloadValidatesAndDigestIsDeterministic(t *testing.T) {
	p := validAutonomousPayload()
	if p.Autonomous.Trigger.PayloadDigest == p.Autonomous.Receipt.Digest {
		t.Fatal("payload digest and canonical receipt digest must remain independent")
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid autonomous payload rejected: %v", err)
	}
	d1, err := PayloadDigest(p)
	if err != nil || d1 == legacyGoldenDigest {
		t.Fatalf("digest: %s %v", d1, err)
	}
	// Collection order must not change the digest.
	q := validAutonomousPayload()
	q.Autonomous.Budgets[0], q.Autonomous.Budgets[1] = q.Autonomous.Budgets[1], q.Autonomous.Budgets[0]
	if d2, _ := PayloadDigest(q); d2 != d1 {
		t.Fatal("budget order changed the digest")
	}
	// JSON round trip is lossless.
	raw, _ := json.Marshal(p)
	var back Payload
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if d3, err := PayloadDigest(back); err != nil || d3 != d1 {
		t.Fatalf("round trip digest %s %v", d3, err)
	}
}

func TestAutonomousEffectiveConstraintsCanonicalDigestIsOrderIndependent(t *testing.T) {
	build := func() Payload {
		p := validAutonomousPayload()
		second := autonomy.TimeWindowRule{SchemaVersion: 1, ID: "tw-2", Revision: 2, TimeZone: "UTC",
			StartMinute: 180, EndMinute: 240, CrossMidnight: autonomy.NoCrossMidnight}
		third := autonomy.TimeWindowRule{SchemaVersion: 1, ID: "tw-3", Revision: 3, TimeZone: "Europe/Amsterdam",
			StartMinute: 300, EndMinute: 360, CrossMidnight: autonomy.NoCrossMidnight}
		p.Policy.Effective.TimeWindowSets[0] = append(p.Policy.Effective.TimeWindowSets[0], second)
		p.Policy.Effective.TimeWindowSets = append(p.Policy.Effective.TimeWindowSets, []autonomy.TimeWindowRule{third})
		return p
	}
	first := build()
	want, err := PayloadDigest(first)
	if err != nil {
		t.Fatal(err)
	}
	permuted := build()
	permuted.Policy.Effective.BudgetRules[0], permuted.Policy.Effective.BudgetRules[1] =
		permuted.Policy.Effective.BudgetRules[1], permuted.Policy.Effective.BudgetRules[0]
	permuted.Policy.Effective.TimeWindowSets[0][0], permuted.Policy.Effective.TimeWindowSets[0][1] =
		permuted.Policy.Effective.TimeWindowSets[0][1], permuted.Policy.Effective.TimeWindowSets[0][0]
	permuted.Policy.Effective.TimeWindowSets[0], permuted.Policy.Effective.TimeWindowSets[1] =
		permuted.Policy.Effective.TimeWindowSets[1], permuted.Policy.Effective.TimeWindowSets[0]
	got, err := PayloadDigest(permuted)
	if err != nil || got != want {
		t.Fatalf("effective constraint order changed digest: got %s want %s err=%v", got, want, err)
	}
}

func TestAutonomousEffectiveConstraintFieldsAreDigestBound(t *testing.T) {
	base, err := PayloadDigest(validAutonomousPayload())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Payload){
		"budget rule":      func(p *Payload) { p.Policy.Effective.BudgetRules[0].Limit++ },
		"time window rule": func(p *Payload) { p.Policy.Effective.TimeWindowSets[0][0].EndMinute++ },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := validAutonomousPayload()
			mutate(&p)
			got, err := PayloadDigest(p)
			if err == nil && got == base {
				t.Fatalf("effective %s is neither digest-bound nor rejected", name)
			}
		})
	}
}

func TestAutonomousProvenanceFieldsAreDigestBound(t *testing.T) {
	base, _ := PayloadDigest(validAutonomousPayload())
	mutations := map[string]func(*Payload){
		"source revision":  func(p *Payload) { p.Autonomous.Source.Revision++ },
		"mapping digest":   func(p *Payload) { p.Autonomous.Source.MappingDigest = Digest([]byte("other")) },
		"payload digest":   func(p *Payload) { p.Autonomous.Trigger.PayloadDigest = Digest([]byte("other")) },
		"observed at":      func(p *Payload) { p.Autonomous.Trigger.ObservedAt = p.Autonomous.Trigger.ObservedAt.Add(time.Second) },
		"source principal": func(p *Payload) { p.Autonomous.SourcePrincipal.Revision++; p.Identities[0].PrincipalRevision++ },
		"processor principal": func(p *Payload) {
			p.Autonomous.ProcessorPrincipal.Revision++
			p.Autonomous.ProcessingAuthorization.PrincipalRevision++
		},
		"receipt digest": func(p *Payload) { p.Autonomous.Receipt.Digest = Digest([]byte("other")) },
		"fencing epoch":  func(p *Payload) { p.Autonomous.Receipt.FencingEpoch++ },
		"deployment":     func(p *Payload) { p.Autonomous.DeploymentID = "deploy-2" },
		"target uid": func(p *Payload) {
			p.Autonomous.Target.UID = "uid-2"
			p.Autonomous.Rollout.Target.UID = "uid-2"
		},
		"budget limit": func(p *Payload) {
			p.Autonomous.Budgets[0].Limit++
			p.Policy.Effective.BudgetRules[0].Limit++
		},
		"budget revision": func(p *Payload) {
			p.Autonomous.Budgets[0].Revision++
			p.Policy.Effective.BudgetRules[0].Revision++
		},
		"timezone": func(p *Payload) {
			p.Autonomous.TimeWindow.TimeZone = "UTC"
			p.Policy.Effective.TimeWindowSets[0][0].TimeZone = "UTC"
		},
		"tzdata":        func(p *Payload) { p.Autonomous.TimeWindow.TZDataVersion = "2026b" },
		"rollout stage": func(p *Payload) { p.Autonomous.Rollout.Stage = "full" },
		"rollout rev":   func(p *Payload) { p.Autonomous.Rollout.Revision++ },
		"no time window": func(p *Payload) {
			p.Autonomous.TimeWindow = nil
			p.Policy.Effective.TimeWindowSets = nil
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			p := validAutonomousPayload()
			mutate(&p)
			got, err := PayloadDigest(p)
			if err != nil {
				t.Fatalf("mutation must stay structurally valid: %v", err)
			}
			if got == base {
				t.Fatalf("%s is not covered by the Plan digest", name)
			}
		})
	}
}

func TestAutonomousProvenanceIsFailClosed(t *testing.T) {
	cases := map[string]func(*Payload){
		"kind without block":      func(p *Payload) { p.Autonomous = nil },
		"block without kind":      func(p *Payload) { p.Provenance.TriggerKind = "user" },
		"unknown schema":          func(p *Payload) { p.Autonomous.SchemaVersion = AutonomousProvenanceVersion + 1 },
		"missing source revision": func(p *Payload) { p.Autonomous.Source.Revision = 0 },
		"bad mapping digest":      func(p *Payload) { p.Autonomous.Source.MappingDigest = "x" },
		"missing correlation":     func(p *Payload) { p.Autonomous.Trigger.CorrelationID = "" },
		"zero principal revision": func(p *Payload) { p.Autonomous.SourcePrincipal.Revision = 0 },
		"missing fencing":         func(p *Payload) { p.Autonomous.Receipt.FencingEpoch = 0 },
		"partial target":          func(p *Payload) { p.Autonomous.Target.UID = "" },
		"no budgets":              func(p *Payload) { p.Autonomous.Budgets = nil },
		"unknown budget dim":      func(p *Payload) { p.Autonomous.Budgets[0].Dimension = "bogus" },
		"duplicate budget":        func(p *Payload) { p.Autonomous.Budgets[1] = p.Autonomous.Budgets[0] },
		"zero budget limit":       func(p *Payload) { p.Autonomous.Budgets[0].Limit = 0 },
		"partial time window":     func(p *Payload) { p.Autonomous.TimeWindow.TZDataVersion = "" },
		"rollout other target":    func(p *Payload) { p.Autonomous.Rollout.Target.Name = "other" },
		"initiator is a user":     func(p *Payload) { p.Provenance.Initiator = ActorRef{Kind: "user", ID: "user-1"} },
		"trigger ref mismatch":    func(p *Payload) { p.Provenance.TriggerRef = "trg-2" },
		"action mismatch":         func(p *Payload) { p.Autonomous.Action.Version = 2 },
		"input digest mismatch":   func(p *Payload) { p.Autonomous.ActionInputDigest = Digest([]byte("other")) },
		"cluster mismatch": func(p *Payload) {
			p.Autonomous.Target.ClusterID = "cluster-2"
			p.Autonomous.Rollout.Target.ClusterID = "cluster-2"
		},
		"decision not autonomous":  func(p *Payload) { p.Policy.ActionDecisions[0].Effective.Mode = autonomy.Assisted },
		"decision missing":         func(p *Payload) { p.Policy.ActionDecisions[0].Effective = nil },
		"budget limit diverges":    func(p *Payload) { p.Autonomous.Budgets[0].Limit++ },
		"budget revision diverges": func(p *Payload) { p.Autonomous.Budgets[0].Revision++ },
		"budget rule unknown": func(p *Payload) {
			p.Policy.Effective.BudgetRules = p.Policy.Effective.BudgetRules[:1]
			p.Autonomous.Budgets = p.Autonomous.Budgets[:2]
		},
		"timezone diverges":         func(p *Payload) { p.Autonomous.TimeWindow.TimeZone = "UTC" },
		"time window unreported":    func(p *Payload) { p.Autonomous.TimeWindow = nil },
		"time window not in policy": func(p *Payload) { p.Policy.Effective.TimeWindowSets = nil },
		"decision not allowed": func(p *Payload) {
			p.Policy.ActionDecisions[0].Allowed = false
			p.Policy.ActionDecisions[0].MutatingAllowed = false
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := validAutonomousPayload()
			mutate(&p)
			if err := p.Validate(); err == nil {
				t.Fatalf("%s accepted", name)
			}
			if _, err := PayloadDigest(p); err == nil {
				t.Fatalf("%s produced a digest", name)
			}
		})
	}
}

func TestAutonomousProcessorAndSourceExecutionIdentitiesMustBeDistinct(t *testing.T) {
	p := validAutonomousPayload()
	p.Autonomous.ProcessorPrincipal.ID = p.Autonomous.SourcePrincipal.ID
	if err := p.Validate(); err == nil {
		t.Fatal("processor principal must not be reused as Source execution identity")
	}
}
