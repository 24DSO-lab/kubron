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
