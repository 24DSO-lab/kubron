// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/opsplatform"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// desktopAutonomousSnapshotReader is the tenant-constrained process-worker read path for immutable snapshots.
type desktopAutonomousSnapshotReader interface {
	ResolveSnapshot(context.Context, string) (target.TargetSnapshot, error)
}

// desktopAutonomousIdentityReader exposes only audited identity and credential-binding readbacks.
type desktopAutonomousIdentityReader interface {
	Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
	ResolveBinding(context.Context, identity.PrincipalRef, string) (identity.CredentialBinding, error)
}

// desktopAutonomousCredentialReader returns confirmed metadata for one exact principal/cluster/binding tuple.
type desktopAutonomousCredentialReader interface {
	ListPrincipalForCluster(context.Context, identity.PrincipalRef, string, string) ([]credential.Meta, error)
}

// desktopAutonomousPlanConnectionManager creates only exact, version-pinned technical connections.
type desktopAutonomousPlanConnectionManager interface {
	ConnectionForPlan(k8s.ConnPlan) (*k8s.ClusterConnection, error)
}

// desktopAutonomousPrincipalPlanBuilder is injectable for contract tests; production uses PlanForPrincipalVersion.
type desktopAutonomousPrincipalPlanBuilder func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error)

// desktopPlanBoundPrincipalTargetReader performs a fresh Kubernetes GET using the Source service principal's
// currently audited binding and exact credential version. It never uses an interactive session or kubeconfig fallback.
type desktopPlanBoundPrincipalTargetReader struct {
	identities  desktopAutonomousIdentityReader
	credentials desktopAutonomousCredentialReader
	broker      credential.Broker
	connections desktopAutonomousPlanConnectionManager
	buildPlan   desktopAutonomousPrincipalPlanBuilder
	timeout     time.Duration
}

type desktopdesktopPlanBoundPrincipalTargetReaderDeps struct {
	Identities  desktopAutonomousIdentityReader
	Credentials desktopAutonomousCredentialReader
	Broker      credential.Broker
	Connections desktopAutonomousPlanConnectionManager
	BuildPlan   desktopAutonomousPrincipalPlanBuilder
	Timeout     time.Duration
}

func NewdesktopPlanBoundPrincipalTargetReader(d desktopdesktopPlanBoundPrincipalTargetReaderDeps) (*desktopPlanBoundPrincipalTargetReader, error) {
	if d.Identities == nil || d.Credentials == nil || d.Broker == nil || d.Connections == nil {
		return nil, trigger.ErrUnavailable
	}
	if d.BuildPlan == nil {
		d.BuildPlan = k8s.PlanForPrincipalVersion
	}
	if d.Timeout <= 0 {
		d.Timeout = 20 * time.Second
	}
	if d.Timeout > 30*time.Second {
		return nil, trigger.ErrInvalid
	}
	return &desktopPlanBoundPrincipalTargetReader{
		identities: d.Identities, credentials: d.Credentials, broker: d.Broker,
		connections: d.Connections, buildPlan: d.BuildPlan, timeout: d.Timeout,
	}, nil
}

// GetObjectForPrincipal reads only the exact GVR/name from the immutable snapshot.
func (r *desktopPlanBoundPrincipalTargetReader) GetObjectForPrincipal(ctx context.Context, principal identity.PrincipalRef, principalAuditEventID string, expected target.TargetIdentity) (target.ObservedObject, error) {
	if r == nil || r.identities == nil || r.credentials == nil || r.broker == nil || r.connections == nil ||
		ctx == nil || ctx.Err() != nil || principal.Validate() != nil || principal.Kind != identity.PrincipalService ||
		!identity.ValidID(principalAuditEventID) || expected.Validate() != nil || expected.Resource == "" || expected.ClusterID == "" {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	current, err := r.identities.Resolve(readCtx, principal)
	if err != nil {
		if errors.Is(err, identity.ErrUnavailable) {
			return target.ObservedObject{}, target.ErrUnavailable
		}
		return target.ObservedObject{}, target.ErrForbidden
	}
	if current.Validate() != nil {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	if current.Ref != principal || current.LastAuditEventID != principalAuditEventID || current.State != identity.IdentityActive || current.Owner.Kind != identity.OwnerOrganization ||
		current.Owner.OrgID != principal.OrgID || principal.TeamID != "" {
		return target.ObservedObject{}, target.ErrForbidden
	}
	binding, err := r.identities.ResolveBinding(readCtx, principal, expected.ClusterID)
	if err != nil {
		if errors.Is(err, identity.ErrUnavailable) {
			return target.ObservedObject{}, target.ErrUnavailable
		}
		return target.ObservedObject{}, target.ErrForbidden
	}
	if binding.Validate() != nil {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	if binding.State != identity.BindingActive || binding.Principal != principal || binding.ClusterID != expected.ClusterID {
		return target.ObservedObject{}, target.ErrForbidden
	}
	metas, err := r.credentials.ListPrincipalForCluster(readCtx, principal, expected.ClusterID, binding.ID)
	if err != nil {
		if errors.Is(err, credential.ErrAuditUnavailable) {
			return target.ObservedObject{}, target.ErrUnavailable
		}
		return target.ObservedObject{}, target.ErrForbidden
	}
	if len(metas) != 1 {
		return target.ObservedObject{}, target.ErrForbidden
	}
	meta := metas[0]
	if meta.ValidateAny() != nil || meta.Scope != credential.ScopePrincipal || meta.Key.Principal != principal ||
		meta.ClusterID != expected.ClusterID || meta.BindingID != binding.ID || meta.Version <= 0 {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	connPlan, err := r.buildPlan(readCtx, r.broker, principal, binding.ID, expected.ClusterID, uint64(meta.Version))
	if err != nil {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	conn, err := r.connections.ConnectionForPlan(connPlan)
	if err != nil || conn == nil || conn.DynamicClient == nil {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	release, err := opsplatform.SharedLimiter().Acquire(readCtx, expected.ClusterID)
	if err != nil {
		return target.ObservedObject{}, target.ErrUnavailable
	}
	defer release()

	gvr := schema.GroupVersionResource{Group: expected.Group, Version: expected.Version, Resource: expected.Resource}
	var resource dynamic.ResourceInterface
	if expected.Namespace != "" {
		resource = conn.DynamicClient.Resource(gvr).Namespace(expected.Namespace)
	} else {
		resource = conn.DynamicClient.Resource(gvr)
	}
	obj, err := resource.Get(readCtx, expected.Name, metav1.GetOptions{})
	if err != nil {
		switch {
		case apierrors.IsNotFound(err), apierrors.IsForbidden(err):
			return target.ObservedObject{}, target.ErrNotFound
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), readCtx.Err() != nil:
			return target.ObservedObject{}, target.ErrUnavailable
		default:
			return target.ObservedObject{}, target.ErrUnavailable
		}
	}
	gv, parseErr := schema.ParseGroupVersion(obj.GetAPIVersion())
	if parseErr != nil || gv.Group != expected.Group || gv.Version != expected.Version || obj.GetKind() != expected.Kind ||
		obj.GetName() != expected.Name || obj.GetNamespace() != expected.Namespace || string(obj.GetUID()) != expected.UID {
		return target.ObservedObject{}, target.ErrConflict
	}
	return target.ObservedObject{
		Group: expected.Group, Version: expected.Version, Kind: expected.Kind, Resource: expected.Resource,
		Namespace: obj.GetNamespace(), Name: obj.GetName(), UID: string(obj.GetUID()),
		ResourceVersion: obj.GetResourceVersion(),
	}, nil
}

// desktopAutonomousPrincipalObjectReader is the narrow fresh-read capability consumed by the resolver.
type desktopAutonomousPrincipalObjectReader interface {
	GetObjectForPrincipal(context.Context, identity.PrincipalRef, string, target.TargetIdentity) (target.ObservedObject, error)
}

// desktopAutonomousTargetResolver resolves one Source-scoped opaque reference to one immutable snapshot,
// rechecks cluster ownership, and confirms the snapshot UID with a fresh Kubernetes GET.
type desktopAutonomousTargetResolver struct {
	snapshots desktopAutonomousSnapshotReader
	owners    target.OwnershipResolver
	objects   desktopAutonomousPrincipalObjectReader
	timeout   time.Duration
}

type desktopdesktopAutonomousTargetResolverDeps struct {
	Snapshots desktopAutonomousSnapshotReader
	Owners    target.OwnershipResolver
	Objects   desktopAutonomousPrincipalObjectReader
	Timeout   time.Duration
}

func NewdesktopAutonomousTargetResolver(d desktopdesktopAutonomousTargetResolverDeps) (*desktopAutonomousTargetResolver, error) {
	if d.Snapshots == nil || d.Owners == nil || d.Objects == nil {
		return nil, trigger.ErrUnavailable
	}
	if d.Timeout <= 0 {
		d.Timeout = 25 * time.Second
	}
	if d.Timeout > 40*time.Second {
		return nil, trigger.ErrInvalid
	}
	return &desktopAutonomousTargetResolver{snapshots: d.Snapshots, owners: d.Owners, objects: d.Objects, timeout: d.Timeout}, nil
}

// ResolveFresh never interprets the event reference as a Kubernetes selector or resource name.
func (r *desktopAutonomousTargetResolver) ResolveFresh(ctx context.Context, processing trigger.ProcessingContext) (trigger.ExactTarget, error) {
	if r == nil || r.snapshots == nil || r.owners == nil || r.objects == nil || ctx == nil || ctx.Err() != nil {
		return trigger.ExactTarget{}, trigger.ErrUnavailable
	}
	receipt := processing.Receipt()
	principal := processing.SourcePrincipal()
	if receipt.ValidateSnapshot() != nil || receipt.OrganizationID == "" || principal != receipt.SourcePrincipal ||
		principal.Kind != identity.PrincipalService || principal.OrgID != receipt.OrganizationID || principal.TeamID != "" {
		return trigger.ExactTarget{}, trigger.ErrInvalid
	}
	binding, err := processing.TargetBinding()
	if err != nil {
		if errors.Is(err, trigger.ErrNotFound) || errors.Is(err, trigger.ErrInvalid) {
			return trigger.ExactTarget{}, trigger.ErrNotFound
		}
		return trigger.ExactTarget{}, trigger.ErrUnavailable
	}
	resolveCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	snapshot, err := r.snapshots.ResolveSnapshot(resolveCtx, binding.SnapshotRef)
	if err != nil {
		if errors.Is(err, target.ErrNotFound) {
			return trigger.ExactTarget{}, trigger.ErrNotFound
		}
		return trigger.ExactTarget{}, trigger.ErrUnavailable
	}
	if snapshot.ID != binding.SnapshotRef || snapshot.Validate() != nil {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	// A Source is Organization-scoped. It cannot inherit visibility of a Team-owned Target Group.
	if snapshot.Owner != target.OrganizationOwner(receipt.OrganizationID) {
		return trigger.ExactTarget{}, trigger.ErrNotFound
	}
	if len(snapshot.Targets) == 0 {
		return trigger.ExactTarget{}, trigger.ErrNotFound
	}
	if len(snapshot.Targets) != 1 {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	resolved := snapshot.Targets[0]
	expected := resolved.Identity
	if expected.Validate() != nil || expected.Resource == "" || expected.UID == "" {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}

	var snapshotOwner target.OwnerScope
	ownerObservations := 0
	for _, observed := range snapshot.Owners {
		if observed.ClusterID == expected.ClusterID {
			snapshotOwner = observed.Owner
			ownerObservations++
		}
	}
	if ownerObservations != 1 || snapshotOwner.Validate() != nil ||
		!target.OwnerCompatible(snapshot.Owner, target.ClusterOwner{OrgID: snapshotOwner.OrgID, TeamID: snapshotOwner.TeamID}) {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	currentOwner, err := r.owners.ResolveClusterOwner(resolveCtx, expected.ClusterID)
	if err != nil {
		switch {
		case errors.Is(err, target.ErrNotFound), errors.Is(err, target.ErrForbidden):
			return trigger.ExactTarget{}, trigger.ErrNotFound
		case errors.Is(err, target.ErrConflict), errors.Is(err, target.ErrInvalid):
			return trigger.ExactTarget{}, trigger.ErrConflict
		default:
			return trigger.ExactTarget{}, trigger.ErrUnavailable
		}
	}
	currentScope, err := currentOwner.Scope()
	if err != nil || currentScope != snapshotOwner {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}

	observed, err := r.objects.GetObjectForPrincipal(resolveCtx, principal, processing.PrincipalAuditEventID(), expected)
	if err != nil {
		switch {
		case errors.Is(err, target.ErrNotFound), errors.Is(err, target.ErrForbidden):
			return trigger.ExactTarget{}, trigger.ErrNotFound
		case errors.Is(err, target.ErrConflict):
			return trigger.ExactTarget{}, trigger.ErrConflict
		default:
			return trigger.ExactTarget{}, trigger.ErrUnavailable
		}
	}
	if observed.Group != expected.Group || observed.Version != expected.Version || observed.Kind != expected.Kind ||
		observed.Resource != expected.Resource || observed.Namespace != expected.Namespace || observed.Name != expected.Name ||
		observed.UID == "" || observed.UID != expected.UID {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	exact := trigger.ExactTarget{
		SnapshotRef: snapshot.ID, ClusterID: expected.ClusterID, APIGroup: expected.Group, APIVersion: expected.Version,
		Kind: expected.Kind, Resource: expected.Resource, Namespace: expected.Namespace, Name: expected.Name, UID: expected.UID,
	}
	if exact.Validate() != nil {
		return trigger.ExactTarget{}, trigger.ErrConflict
	}
	return exact, nil
}
