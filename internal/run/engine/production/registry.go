// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package production defines the Phase 4 execution allowlist and the fail-closed Action
// boundary used by the production Run Engine composition.
//
// The default registry template is empty. The Web Plan-bound production composition builds the
// reviewed Scale entry only after resolving the trusted execution identity, credential provider and
// immutable Target Snapshot resolver. Desktop and every other composition remain fail-closed.
package production

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// Entry binds one exact Action ID/version to its compiled-in adapter.
type Entry struct {
	Action  plan.ActionRef
	Adapter engine.ActionAdapter
}

// Registry is an immutable allowlist. It has no mutators, performs no discovery and loads no
// plugins.
type Registry struct {
	entries map[plan.ActionRef]engine.ActionAdapter
}

// Production returns an empty registry template. Web production must use ScaleRegistry with
// dependencies derived from the committed Plan; callers without those dependencies stay fail-closed.
func Production() *Registry { return &Registry{entries: map[plan.ActionRef]engine.ActionAdapter{}} }

// ScaleRegistry builds the Web production allowlist with exactly kubernetes.deployment.scale@1.
// It must receive a PlanBoundK8sClientGetter and immutable Target Snapshot resolver from the
// trusted Web composition. Both dependencies are mandatory; missing dependencies fail closed.
func ScaleRegistry(connector scale.PlanBoundK8sClientGetter, snapshots scale.SnapshotResolver) (*Registry, error) {
	if connector == nil {
		return nil, errors.New("run engine production registry: nil PlanBoundK8sClientGetter")
	}
	if snapshots == nil {
		return nil, errors.New("run engine production registry: nil SnapshotResolver")
	}
	return NewRegistry(Entry{
		Action:  plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		Adapter: scale.NewScaleAdapter(connector, snapshots),
	})
}

// NewRegistry builds a registry from explicit entries. Only the production package and tests
// may call it; production composition must use Production(). The repository architecture test
// (TestNewRegistryIsNotUsedByProductionCode) enforces this.
func NewRegistry(entries ...Entry) (*Registry, error) {
	r := &Registry{entries: make(map[plan.ActionRef]engine.ActionAdapter, len(entries))}
	for _, e := range entries {
		if e.Action.Validate() != nil || e.Adapter == nil {
			return nil, errors.New("run engine production registry: invalid entry")
		}
		if _, dup := r.entries[e.Action]; dup {
			return nil, fmt.Errorf("run engine production registry: duplicate action %s@%d", e.Action.ID, e.Action.Version)
		}
		r.entries[e.Action] = e.Adapter
	}
	return r, nil
}

// Len reports the number of allowlisted Actions.
func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	return len(r.entries)
}

// Allowed reports whether the exact Action ID/version is allowlisted and has an adapter.
func (r *Registry) Allowed(ref plan.ActionRef) bool {
	if r == nil {
		return false
	}
	a, ok := r.entries[ref]
	return ok && a != nil
}

// Catalog is a defense-in-depth resolver wrapper for callers that explicitly need an
// allowlist-filtered catalog. The production runtime uses the immutable catalog resolver directly
// and applies this registry through SecurityGate plus Runner so denied Steps become durable blocked state.
func (r *Registry) Catalog(inner engine.ActionCatalog) (engine.ActionCatalog, error) {
	if inner == nil {
		return nil, errors.New("run engine production registry: nil action catalog")
	}
	return allowlistCatalog{registry: r, inner: inner}, nil
}

// Runner returns the typed Action boundary. Calls for an Action without a registered adapter
// fail with ErrUnsafeAction and never reach any adapter.
func (r *Registry) Runner() engine.Runner { return registryRunner{registry: r} }

// Preflight returns the engine.ActionPreflight for the registered scale adapter, or nil
// when no adapter implements ActionPreflight. Production() returns nil because the
// allowlist is empty and the Scale Action is blocked at the SecurityGate before Preflight
// is ever consulted.
func (r *Registry) Preflight() engine.ActionPreflight {
	if r == nil {
		return nil
	}
	for _, a := range r.entries {
		if preflight, ok := a.(engine.ActionPreflight); ok {
			return preflight
		}
	}
	return nil
}

type allowlistCatalog struct {
	registry *Registry
	inner    engine.ActionCatalog
}

func (c allowlistCatalog) Resolve(ctx context.Context, ref plan.ActionRef) (engine.ActionContract, error) {
	if !c.registry.Allowed(ref) {
		return engine.ActionContract{}, engine.ErrUnsafeAction
	}
	return c.inner.Resolve(ctx, ref)
}

type registryRunner struct{ registry *Registry }

func (r registryRunner) adapter(call engine.ActionCall) (engine.ActionAdapter, error) {
	if r.registry == nil {
		return nil, engine.ErrUnsafeAction
	}
	a, ok := r.registry.entries[call.Action]
	if !ok || a == nil {
		return nil, engine.ErrUnsafeAction
	}
	return a, nil
}

func (r registryRunner) ObservePreconditions(ctx context.Context, c engine.ActionCall) (engine.Observation, error) {
	a, err := r.adapter(c)
	if err != nil {
		return engine.Observation{}, err
	}
	return a.Observe(ctx, c)
}
func (r registryRunner) Invoke(ctx context.Context, c engine.ActionCall) (engine.InvocationResult, error) {
	a, err := r.adapter(c)
	if err != nil {
		return engine.InvocationResult{}, err
	}
	return a.Dispatch(ctx, c)
}
func (r registryRunner) Verify(ctx context.Context, c engine.ActionCall, o engine.Observation, res engine.InvocationResult) (engine.Verification, error) {
	a, err := r.adapter(c)
	if err != nil {
		return engine.Verification{}, err
	}
	return a.VerifyFresh(ctx, c, o, res)
}
func (r registryRunner) Reconcile(ctx context.Context, c engine.ActionCall) (engine.Verification, error) {
	a, err := r.adapter(c)
	if err != nil {
		return engine.Verification{}, err
	}
	return a.ReconcileFresh(ctx, c)
}
