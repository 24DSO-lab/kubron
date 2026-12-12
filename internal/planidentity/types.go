// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity resolves and enforces the identity committed in an immutable Plan.
package planidentity

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ExecutionIdentity is the canonical Lane B/D1 identity. It is an alias, not a
// parallel representation, so both packages pass the exact same value.
type ExecutionIdentity = scale.PlanBoundIdentity

// PlanBoundK8sClientGetter is the Lane B contract.
type PlanBoundK8sClientGetter = scale.PlanBoundK8sClientGetter

// ClusterOwnerResolver independently resolves the current owner of an exact cluster.
type ClusterOwnerResolver interface {
	ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error)
}

// SnapshotResolver resolves immutable target snapshots by their exact reference.
type SnapshotResolver interface {
	ResolveSnapshot(context.Context, string) (target.TargetSnapshot, error)
}

// TrustedIdentityResolver resolves current principal, binding and credential metadata
// independently of Plan Owner, using the immutable principal selector and exact Plan fields.
type TrustedIdentityResolver interface {
	ResolvePlanIdentity(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error)
}
