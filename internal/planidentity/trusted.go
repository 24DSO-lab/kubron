// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
)

var (
	ErrIdentityMismatch            = errors.New("plan identity: trusted identity mismatch")
	ErrCredentialVersionMismatch   = errors.New("plan identity: credential version mismatch")
	ErrCredentialExpired           = errors.New("plan identity: credential expired")
	ErrIdentityResolverUnavailable = errors.New("plan identity: trusted identity resolver unavailable")
)

type IdentityRecords interface {
	List(context.Context, identity.OwnerScope) ([]identity.Identity, error)
	Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
	ResolveBinding(context.Context, identity.PrincipalRef, string) (identity.CredentialBinding, error)
}

type PrincipalCredentialLister interface {
	ListPrincipal(context.Context, identity.PrincipalRef) ([]credential.Meta, error)
}

// TrustedResolver composes the existing identity domain and credential broker metadata API.
// It does not own persistence or credentials; all records are resolved through the existing services.
type TrustedResolver struct {
	identities  IdentityRecords
	credentials PrincipalCredentialLister
	now         func() time.Time
}

func NewTrustedResolver(ids IdentityRecords, credentials PrincipalCredentialLister) *TrustedResolver {
	return &TrustedResolver{identities: ids, credentials: credentials, now: time.Now}
}

func (r *TrustedResolver) ResolvePlanIdentity(ctx context.Context, owner plan.OwnerScope, binding plan.IdentityBinding) (identity.PrincipalRef, error) {
	if r == nil || nilDependency(r.identities) || nilDependency(r.credentials) {
		return identity.PrincipalRef{}, ErrIdentityResolverUnavailable
	}
	if err := owner.Validate(); err != nil {
		return identity.PrincipalRef{}, err
	}
	if err := binding.Validate(); err != nil || binding.Kind == plan.IdentityBindingLocalUser || binding.CredentialVersion == 0 {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	wantOwner := identity.OwnerScope{OrgID: owner.OrganizationID}
	if owner.Kind == plan.OwnerTeam {
		wantOwner.Kind, wantOwner.TeamID = identity.OwnerTeam, owner.TeamID
	} else {
		wantOwner.Kind = identity.OwnerOrganization
	}
	if err := wantOwner.Validate(); err != nil {
		return identity.PrincipalRef{}, err
	}

	listed, err := r.identities.List(ctx, wantOwner)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: list principals: %w", err)
	}
	var principal identity.PrincipalRef
	found := false
	for _, candidate := range listed {
		if candidate.Ref.ID != binding.PrincipalRef {
			continue
		}
		if found {
			return identity.PrincipalRef{}, ErrIdentityMismatch
		}
		principal, found = candidate.Ref, true
	}
	if !found || !principal.IsTechnical() {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}

	current, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve principal: %w", err)
	}
	if current.Ref != principal || current.Revision != binding.PrincipalRevision || current.Owner != wantOwner {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}

	currentBinding, err := r.identities.ResolveBinding(ctx, principal, binding.ClusterID)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential binding: %w", err)
	}
	if currentBinding.ID != binding.CredentialBindingRef || currentBinding.Revision != binding.CredentialBindingRevision ||
		currentBinding.ClusterID != binding.ClusterID || currentBinding.Principal != principal || currentBinding.State != identity.BindingActive {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}

	metas, err := r.credentials.ListPrincipal(ctx, principal)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential metadata: %w", err)
	}
	var meta *credential.Meta
	for i := range metas {
		m := &metas[i]
		if m.ClusterID == binding.ClusterID && m.BindingID == binding.CredentialBindingRef {
			if meta != nil {
				return identity.PrincipalRef{}, ErrIdentityMismatch
			}
			meta = m
		}
	}
	if meta == nil || meta.Version <= 0 {
		return identity.PrincipalRef{}, credential.ErrNotFound
	}
	if uint64(meta.Version) != binding.CredentialVersion {
		return identity.PrincipalRef{}, ErrCredentialVersionMismatch
	}
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	if meta.ExpiresAt != nil && !meta.ExpiresAt.After(now()) {
		return identity.PrincipalRef{}, ErrCredentialExpired
	}
	return principal, nil
}
