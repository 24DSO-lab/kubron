// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// ActionAdapter is the provider-specific boundary for one statically wired Action family.
// It receives immutable, typed invocation data and has no Run/Step repository capability.
type ActionAdapter interface {
	Observe(context.Context, ActionCall) (Observation, error)
	Dispatch(context.Context, ActionCall) (InvocationResult, error)
	VerifyFresh(context.Context, ActionCall, Observation, InvocationResult) (Verification, error)
	ReconcileFresh(context.Context, ActionCall) (Verification, error)
}

// StaticRunner is the explicit composition point between the Engine's typed Runner port
// and a compiled-in Action adapter. It performs no discovery, reflection or plugin loading.
type StaticRunner struct{ adapter ActionAdapter }

func NewStaticRunner(adapter ActionAdapter) (*StaticRunner, error) {
	if adapter == nil {
		return nil, errors.New("run engine: nil action adapter")
	}
	return &StaticRunner{adapter: adapter}, nil
}

func (r *StaticRunner) ObservePreconditions(ctx context.Context, call ActionCall) (Observation, error) {
	return r.adapter.Observe(ctx, call)
}
func (r *StaticRunner) Invoke(ctx context.Context, call ActionCall) (InvocationResult, error) {
	return r.adapter.Dispatch(ctx, call)
}
func (r *StaticRunner) Verify(ctx context.Context, call ActionCall, observation Observation, result InvocationResult) (Verification, error) {
	return r.adapter.VerifyFresh(ctx, call, observation, result)
}
func (r *StaticRunner) Reconcile(ctx context.Context, call ActionCall) (Verification, error) {
	return r.adapter.ReconcileFresh(ctx, call)
}

var _ Runner = (*StaticRunner)(nil)

// CommittedPlanRepository is the read-only persistence boundary used by the Plan domain.
// Implementations must scope lookups by the supplied owner and return committed Plans only.
type CommittedPlanRepository interface {
	GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error)
}

// RepositoryPlanReader adapts the immutable Plan repository to the Engine's narrow reader.
// It intentionally bypasses mutable Drafts and never accepts a caller-provided Plan value.
type RepositoryPlanReader struct{ repository CommittedPlanRepository }

func NewRepositoryPlanReader(repository CommittedPlanRepository) (*RepositoryPlanReader, error) {
	if repository == nil {
		return nil, errors.New("run engine: nil committed plan repository")
	}
	return &RepositoryPlanReader{repository: repository}, nil
}

func (r *RepositoryPlanReader) GetCommittedPlan(ctx context.Context, owner plan.OwnerScope, id string) (plan.Plan, error) {
	if r == nil || r.repository == nil || owner.Validate() != nil || id == "" {
		return plan.Plan{}, ErrIntegrity
	}
	committed, err := r.repository.GetPlan(ctx, owner, id)
	if err != nil {
		return plan.Plan{}, err
	}
	if err := committed.Validate(); err != nil || committed.ID != id || !committed.Owner.Equal(owner) {
		return plan.Plan{}, ErrIntegrity
	}
	return committed, nil
}

var _ PlanReader = (*RepositoryPlanReader)(nil)

// CatalogResolver adapts the immutable built-in Action Catalog. It never falls back to
// another Action version and marks only explicitly read-only Actions as side-effect-free.
type CatalogResolver struct{ catalog *actioncatalog.Catalog }

func NewCatalogResolver(catalog *actioncatalog.Catalog) (*CatalogResolver, error) {
	if catalog == nil || catalog.IsHistorical() {
		return nil, errors.New("run engine: unavailable current Action Catalog")
	}
	return &CatalogResolver{catalog: catalog}, nil
}

func (r *CatalogResolver) Resolve(ctx context.Context, ref plan.ActionRef) (ActionContract, error) {
	if ctx.Err() != nil || r == nil || r.catalog == nil || ref.Validate() != nil {
		return ActionContract{}, ErrIntegrity
	}
	definition, err := r.catalog.Action(actioncatalog.Ref{ID: ref.ID, Version: ref.Version})
	if err != nil {
		return ActionContract{}, err
	}
	contract := ActionContract{Action: ref, Retry: RetryNever,
		RequiresPreflight: ref == (plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion})}
	if definition.Execution == actioncatalog.ExecutionReadOnly {
		contract.ReadOnly = true
		contract.SideEffectFree = true
	}
	if definition.Budget != nil && definition.Budget.TimeoutMillis > 0 {
		contract.Timeout = time.Duration(definition.Budget.TimeoutMillis) * time.Millisecond
	}
	switch definition.Retry {
	case actioncatalog.RetryNever, "":
		contract.Retry = RetryNever
	case actioncatalog.RetryAfterReconciliation:
		contract.Retry = RetryIdempotentAfterReconciliation
	default:
		return ActionContract{}, ErrUnsafeAction
	}
	if contract.Timeout <= 0 {
		return ActionContract{}, ErrUnsafeAction
	}
	return contract, nil
}

var _ ActionCatalog = (*CatalogResolver)(nil)
