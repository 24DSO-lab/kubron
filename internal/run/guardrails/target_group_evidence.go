// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package guardrails

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// TargetGroupPin is the TargetGroup identity and revision a Plan is pinned to. Both
// are already committed to by the Plan digest; the dispatch boundary copies them
// from the Plan, never from a trigger payload or a request.
type TargetGroupPin struct {
	ID       string
	Revision uint64
}

// TargetGroupEvidence is the minimal immutable statement, issued by the trusted
// Plan evaluator, that one exact target was a member of one exact revision of a
// TargetGroup for one exact Plan. Budget repositories never compute membership:
// they only verify that the evidence is intact and matches the reservation command.
//
// Fields are unexported, so the only way to obtain a non-zero value is
// NewTargetGroupEvidence, which seals every field. The zero value, and any value
// whose fields no longer match their seal, fails Verify and therefore denies.
type TargetGroupEvidence struct {
	organizationID string
	targetGroupID  string
	groupRevision  uint64
	target         TargetIdentity
	planID         string
	planDigest     string
	seal           string
}

// NewTargetGroupEvidence must be called only by the trusted Plan evaluator, after it
// resolved membership from the Plan's target snapshot. It rejects incomplete input.
func NewTargetGroupEvidence(organizationID, targetGroupID string, groupRevision uint64, target TargetIdentity, planID, planDigest string) (TargetGroupEvidence, error) {
	e := TargetGroupEvidence{organizationID: organizationID, targetGroupID: targetGroupID, groupRevision: groupRevision, target: target, planID: planID, planDigest: planDigest}
	seal, err := e.computeSeal()
	if err != nil {
		return TargetGroupEvidence{}, ErrInvalid
	}
	e.seal = seal
	return e, nil
}

func (e TargetGroupEvidence) OrganizationID() string { return e.organizationID }
func (e TargetGroupEvidence) TargetGroupID() string  { return e.targetGroupID }
func (e TargetGroupEvidence) GroupRevision() uint64  { return e.groupRevision }
func (e TargetGroupEvidence) Target() TargetIdentity { return e.target }
func (e TargetGroupEvidence) PlanID() string         { return e.planID }
func (e TargetGroupEvidence) PlanDigest() string     { return e.planDigest }

func (e TargetGroupEvidence) computeSeal() (string, error) {
	if e.organizationID == "" || e.targetGroupID == "" || e.groupRevision == 0 || e.planID == "" || !digest(e.planDigest) {
		return "", ErrInvalid
	}
	targetDigest, err := e.target.Digest()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("kubron.guardrails.target-group-evidence.v1")
	for _, f := range []string{e.organizationID, e.targetGroupID, fmt.Sprint(e.groupRevision), targetDigest, e.planID, e.planDigest} {
		fmt.Fprintf(&b, "|%d:%s", len(f), f)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Verify reports whether the evidence is complete and unaltered since it was issued.
func (e TargetGroupEvidence) Verify() error {
	want, err := e.computeSeal()
	if err != nil || e.seal != want {
		return ErrInvalid
	}
	return nil
}

// authorizesGroupScope reports whether e proves, for this command, that the target
// belongs to the group named by a TargetGroup-scoped rule. Every binding must hold:
// Organization, group ID, group revision as pinned by the Plan, the complete target
// identity, the PlanID and the Plan digest. Any miss denies.
func (c ReservationCommand) authorizesGroupScope(scope autonomy.ScopeRef) bool {
	e := c.TargetGroupEvidence
	if e == nil || e.Verify() != nil {
		return false
	}
	targetDigest, err := c.Target.Digest()
	if err != nil {
		return false
	}
	evidenceTarget, err := e.target.Digest()
	if err != nil {
		return false
	}
	return scope.Kind == autonomy.ScopeTargetGroup &&
		c.PlanTargetGroup.ID != "" && c.PlanTargetGroup.Revision != 0 &&
		e.organizationID == c.KeyBase.OrganizationID && e.organizationID == scope.OrganizationID &&
		e.targetGroupID == scope.TargetGroupID && e.targetGroupID == c.PlanTargetGroup.ID &&
		e.groupRevision == c.PlanTargetGroup.Revision &&
		evidenceTarget == targetDigest &&
		e.planID == c.KeyBase.PlanID && e.planDigest == c.PlanDigest
}
