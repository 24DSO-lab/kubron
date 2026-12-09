// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package securitygate is the production engine.SecurityGate (ADR-0047 §2). It revalidates,
// immediately before a Step is claimed for execution and again before every potential side
// effect, that the committed Plan is still intact and approved, owned by the Run's tenant,
// allowlisted for Phase 4, and that every durable fact it was bound to is still current.
//
// The gate holds no permissive fallback: it never consults a browser session, the logged-in
// initiator or ambient Desktop identity, and it has no "allow" configuration. A missing
// dependency makes New fail (an explicit integration blocker); any failed or unavailable check
// yields no decision.
package securitygate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

const (
	defaultDecisionTTL = 30 * time.Second
	maxDecisionTTL     = time.Minute
)

// Facts revalidates the durable facts a committed Plan was bound to (revisions of policy,
// profile, bindings, identity, credential binding, grants, delegation, target and catalog).
type Facts interface {
	ValidateExecutionFacts(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error
}

// FactsFunc adapts a function to Facts.
type FactsFunc func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error

func (f FactsFunc) ValidateExecutionFacts(ctx context.Context, o plan.OwnerScope, p plan.Plan) error {
	return f(ctx, o, p)
}

// WebFacts binds the gate to the PostgreSQL revision sources (pgstore.PlanRepository).
func WebFacts(v interface {
	ValidateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error
}) (Facts, error) {
	if v == nil {
		return nil, errors.New("run engine security gate: nil Web facts source")
	}
	return FactsFunc(v.ValidateForExecution), nil
}

// DesktopFacts binds the gate to the Desktop/File fence validator, which rechecks the shared
// fence, the local user, its RBAC digest and the catalog version.
func DesktopFacts(v plan.RevisionValidator) (Facts, error) {
	if v == nil {
		return nil, errors.New("run engine security gate: nil Desktop revision validator")
	}
	return FactsFunc(func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
		return v.ValidateRevisionVector(ctx, owner, p.Payload.Revisions)
	}), nil
}

// Approvals reads the append-only approval events for a Plan.
type Approvals interface {
	ListApprovals(ctx context.Context, owner plan.OwnerScope, planID string) ([]plan.ApprovalEvent, error)
}

// Allowlist is the Phase 4 execution allowlist (production.Registry).
type Allowlist interface {
	Allowed(plan.ActionRef) bool
}

type Config struct {
	Facts       Facts
	Approvals   Approvals
	Allowlist   Allowlist
	Clock       engine.Clock
	DecisionTTL time.Duration // zero selects 30s; values above one minute are rejected
}

type Gate struct{ c Config }

var _ engine.SecurityGate = (*Gate)(nil)

// New fails if any required production dependency is missing: there is no degraded mode.
func New(c Config) (*Gate, error) {
	switch {
	case c.Facts == nil:
		return nil, errors.New("run engine security gate: missing durable facts validator")
	case c.Approvals == nil:
		return nil, errors.New("run engine security gate: missing approval reader")
	case c.Allowlist == nil:
		return nil, errors.New("run engine security gate: missing execution allowlist")
	case c.Clock == nil:
		return nil, errors.New("run engine security gate: missing clock")
	}
	if c.DecisionTTL == 0 {
		c.DecisionTTL = defaultDecisionTTL
	}
	if c.DecisionTTL < 0 || c.DecisionTTL > maxDecisionTTL {
		return nil, errors.New("run engine security gate: decision TTL out of range")
	}
	return &Gate{c: c}, nil
}

func (g *Gate) Revalidate(ctx context.Context, req engine.SecurityRequest) (engine.SecurityDecision, error) {
	if g == nil || ctx.Err() != nil {
		return engine.SecurityDecision{}, engine.ErrBlocked
	}
	now := g.c.Clock().UTC()
	p, run, step := req.Plan, req.Run, req.Step

	// Plan integrity and exact binding to the Run/Step. Never trust the Run's own copy.
	if err := p.Validate(); err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: plan integrity", engine.ErrIntegrity)
	}
	if p.ID != run.PlanID || p.Digest != run.PlanDigest || run.ID != step.RunID {
		return engine.SecurityDecision{}, fmt.Errorf("%w: run is not bound to this plan", engine.ErrIntegrity)
	}
	if !p.Owner.Equal(run.Owner) || !p.Owner.Equal(step.Owner) {
		return engine.SecurityDecision{}, fmt.Errorf("%w: tenant ownership", engine.ErrIntegrity)
	}
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) {
		return engine.SecurityDecision{}, fmt.Errorf("%w: plan expired", engine.ErrBlocked)
	}

	// Phase 4 allowlist, enforced again here independently of the Engine catalog wrapper.
	if step.Action != req.Action.Action || !req.Action.ReadOnly || !req.Action.SideEffectFree || !g.c.Allowlist.Allowed(step.Action) {
		return engine.SecurityDecision{}, engine.ErrUnsafeAction
	}

	// Approval is evaluated from append-only events bound to this exact Plan. It is a
	// precondition, never a grant.
	events, err := g.c.Approvals.ListApprovals(ctx, p.Owner, p.ID)
	if err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval events unavailable", engine.ErrBlocked)
	}
	summary, err := plan.EffectiveApproval(p, events, now)
	if err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval evaluation", engine.ErrBlocked)
	}
	if summary.State != plan.ApprovalNotRequired && summary.State != plan.ApprovalApproved {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval state %s", engine.ErrBlocked, summary.State)
	}

	// Identity, credential binding, grants, delegation and policy/profile/binding revisions.
	if err := g.c.Facts.ValidateExecutionFacts(ctx, p.Owner, p); err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: durable facts: %v", engine.ErrBlocked, err)
	}
	if ctx.Err() != nil {
		return engine.SecurityDecision{}, engine.ErrBlocked
	}

	h := sha256.New()
	for _, part := range []string{run.ID, p.Digest, step.ID, step.Action.ID, fmt.Sprint(step.Action.Version), fmt.Sprint(req.BeforeDispatch), now.Format(time.RFC3339Nano)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return engine.SecurityDecision{
		Allowed: true, DecisionRef: "dec." + hex.EncodeToString(h.Sum(nil))[:32],
		CheckedAt: now, ExpiresAt: now.Add(g.c.DecisionTTL),
	}, nil
}
