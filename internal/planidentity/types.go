// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity provides the shared Plan-bound Execution Identity infrastructure.
// It contains the canonical identity types and interfaces used by both Web and Desktop runtimes,
// ensuring the production RBAC reviewer shares exact identity resolution as the Scale adapter.
package planidentity

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ExecutionIdentity is the canonical Plan-bound Execution Identity derived from the
// committed Plan's IdentityBinding and resolved TargetSnapshot. It contains no
// credential bytes and represents exactly what a Kubernetes client must be resolved for.
//
// This type mirrors scale.PlanBoundIdentity but is the shared canonical type for
// both Web and Desktop runtimes.
type ExecutionIdentity struct {
	ClusterID                 string
	PrincipalRef              string // identity.PrincipalRef ID
	PrincipalRevision         uint64
	CredentialBindingRef      string // identity.CredentialBinding ID
	CredentialBindingRevision uint64
	CredentialVersion         uint64
}

// Validate checks that the ExecutionIdentity has all required fields populated.
func (e ExecutionIdentity) Validate() error {
	if e.ClusterID == "" {
		return errors.New("execution identity: empty cluster id")
	}
	if e.PrincipalRef == "" {
		return errors.New("execution identity: empty principal ref")
	}
	if e.PrincipalRevision == 0 {
		return errors.New("execution identity: zero principal revision")
	}
	if e.CredentialBindingRef == "" {
		return errors.New("execution identity: empty credential binding ref")
	}
	if e.CredentialBindingRevision == 0 {
		return errors.New("execution identity: zero credential binding revision")
	}
	if e.CredentialVersion == 0 {
		return errors.New("execution identity: zero credential version")
	}
	return nil
}

// PrincipalRef is an alias to identity.PrincipalRef for the Plan-bound context.
// It is a reference to a principal (Team/Service/User) without being a credential or proof of access.
type PrincipalRef = identity.PrincipalRef

// CredentialBinding is an alias to identity.CredentialBinding for the Plan-bound context.
// It represents the explicit assignment of one principal to one cluster without containing secrets.
type CredentialBinding = identity.CredentialBinding

// PlanBoundK8sClientGetter resolves a Kubernetes client bound to the exact
// Plan-bound Execution Identity. Credential bytes never cross this interface.
// Implementations must fail closed when they cannot prove the identity binding.
type PlanBoundK8sClientGetter interface {
	ClientForPlanIdentity(ctx context.Context, identity ExecutionIdentity) (scale.K8sClientInterface, error)
}

// PlanBoundKubernetesRBACReviewer performs Kubernetes RBAC SelfSubjectAccessReviews
// for the exact Plan-bound Execution Identity. It uses the same identity resolver
// and client provider as the Scale adapter — no separate code paths.
type PlanBoundKubernetesRBACReviewer interface {
	// CanCreate checks if the identity can create the given resource.
	CanCreate(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string) (bool, error)
	// CanUpdate checks if the identity can update the given resource.
	CanUpdate(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error)
	// CanDelete checks if the identity can delete the given resource.
	CanDelete(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error)
	// CanGet checks if the identity can get the given resource.
	CanGet(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string, name string) (bool, error)
	// CanList checks if the identity can list the given resource.
	CanList(ctx context.Context, identity ExecutionIdentity, gvr string, namespace string) (bool, error)
}

// SnapshotResolver resolves a TargetSnapshot by reference.
type SnapshotResolver interface {
	ResolveSnapshot(ctx context.Context, ref string) (target.TargetSnapshot, error)
}