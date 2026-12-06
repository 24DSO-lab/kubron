// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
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
