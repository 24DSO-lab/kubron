// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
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
	// ResolveByID performs a trusted lookup by immutable principal kind+ID, without Plan Owner filtering.
	ResolveByID(context.Context, identity.PrincipalKind, string) (identity.Identity, error)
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

func validTechnicalCredentialKind(kind credential.Kind) bool {
	switch kind {
	case credential.KindStatic, credential.KindOIDC, credential.KindEKS, credential.KindGKE,
		credential.KindAKS, credential.KindExec:
		return true
	default:
		return false
	}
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

	// PrincipalRef is only a selector. Resolve the actual record by immutable kind+ID;
	// never search within Plan.Owner and infer principal ownership from that tenant.
	rawRef, err := base64.RawStdEncoding.DecodeString(binding.PrincipalRef)
	if err != nil {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	parts := strings.Split(string(rawRef), "\x00")
	if len(parts) != 2 || parts[1] == "" {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	kind := identity.PrincipalKind(parts[0])
	if kind != identity.PrincipalTeam && kind != identity.PrincipalService {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	current, err := r.identities.ResolveByID(ctx, kind, parts[1])
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve principal independently: %w", err)
	}
	principal := current.Ref
	actualOwner, ownerErr := principal.Owner()
	if ownerErr != nil || current.Ref.Kind != kind || current.Ref.ID != parts[1] ||
		current.Validate() != nil || current.Owner.Validate() != nil || current.Owner != actualOwner ||
		current.Revision != binding.PrincipalRevision || current.State != identity.IdentityActive {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	// Plan Owner is a tenant boundary, not the Principal Owner. Organization ServicePrincipals
	// ServicePrincipals may be used by Team-owned Plans in the same Organization. A TeamPrincipal may be used by an Organization Plan only for its own Team target; a Team-owned Plan cannot borrow another Team's TeamPrincipal.
	if current.Owner.OrgID != owner.OrganizationID {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	switch kind {
	case identity.PrincipalService:
		if current.Owner.Kind != identity.OwnerOrganization {
			return identity.PrincipalRef{}, ErrIdentityMismatch
		}
	case identity.PrincipalTeam:
		if current.Owner.Kind != identity.OwnerTeam || current.Owner.TeamID == "" ||
			(owner.Kind == plan.OwnerTeam && current.Owner.TeamID != owner.TeamID) {
			return identity.PrincipalRef{}, ErrIdentityMismatch
		}
	}

	currentBinding, err := r.identities.ResolveBinding(ctx, principal, binding.ClusterID)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential binding: %w", err)
	}
	if currentBinding.Validate() != nil || currentBinding.ID != binding.CredentialBindingRef ||
		currentBinding.Revision != binding.CredentialBindingRevision ||
		currentBinding.ClusterID != binding.ClusterID || currentBinding.Principal != principal ||
		currentBinding.State != identity.BindingActive {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}

	metas, err := r.credentials.ListPrincipal(ctx, principal)
	if err != nil {
		return identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential metadata: %w", err)
	}
	var meta *credential.Meta
	for i := range metas {
		m := &metas[i]
		if m.ClusterID != binding.ClusterID || m.BindingID != binding.CredentialBindingRef {
			continue
		}
		if meta != nil {
			return identity.PrincipalRef{}, ErrIdentityMismatch
		}
		meta = m
	}
	if meta == nil {
		return identity.PrincipalRef{}, credential.ErrNotFound
	}
	// ListPrincipal is a trusted storage seam, but its result is still checked as an
	// exact credential-binding record. A foreign principal, mixed legacy key, stale
	// envelope or malformed metadata must never be treated as the Plan's credential.
	if meta.ValidateAny() != nil || meta.Scope != credential.ScopePrincipal ||
		meta.Key.Principal != principal || meta.ClusterID != binding.ClusterID ||
		meta.BindingID != binding.CredentialBindingRef || meta.Version <= 0 ||
		!identity.ValidID(meta.KeyID) || meta.EncFormat != credential.EncEnvelopeV1 ||
		!validTechnicalCredentialKind(meta.Kind) {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	if uint64(meta.Version) != binding.CredentialVersion {
		return identity.PrincipalRef{}, ErrCredentialVersionMismatch
	}
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	currentTime := now()
	if currentTime.IsZero() || meta.UpdatedAt.IsZero() {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	if meta.ExpiresAt != nil && !meta.ExpiresAt.After(currentTime) {
		return identity.PrincipalRef{}, ErrCredentialExpired
	}
	return principal, nil
}
