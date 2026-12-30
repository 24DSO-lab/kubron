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
	ListPrincipalForCluster(context.Context, identity.PrincipalRef, string, string) ([]credential.Meta, error)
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
	case credential.KindStatic, credential.KindClientCertificate, credential.KindOIDC, credential.KindEKS, credential.KindGKE,
		credential.KindAKS, credential.KindExec:
		return true
	default:
		return false
	}
}

// ResolvePlanIdentityBinding turns the untrusted immutable principal selector into the exact
// current technical binding and credential version. It is the only supported way for Desktop
// Plan facts to derive execution identity fields.
func (r *TrustedResolver) ResolvePlanIdentityBinding(ctx context.Context, owner plan.OwnerScope, selector, clusterID string) (plan.IdentityBinding, identity.PrincipalRef, error) {
	if r == nil || nilDependency(r.identities) || nilDependency(r.credentials) {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityResolverUnavailable
	}
	if err := owner.Validate(); err != nil || !identity.ValidID(clusterID) {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	rawRef, err := base64.RawURLEncoding.DecodeString(selector)
	if err != nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	parts := strings.Split(string(rawRef), "\x00")
	if len(parts) != 2 || !identity.ValidID(parts[1]) {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	kind := identity.PrincipalKind(parts[0])
	if kind != identity.PrincipalTeam && kind != identity.PrincipalService {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	current, err := r.identities.ResolveByID(ctx, kind, parts[1])
	if err != nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve principal independently: %w", err)
	}
	principal := current.Ref
	actualOwner, ownerErr := principal.Owner()
	if ownerErr != nil || current.Ref.Kind != kind || current.Ref.ID != parts[1] ||
		current.Validate() != nil || current.Owner.Validate() != nil || current.Owner != actualOwner ||
		current.Revision == 0 || current.State != identity.IdentityActive {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	// Plan Owner is a tenant boundary, not the Principal Owner. Organization ServicePrincipals
	// may be used by Team-owned Plans in the same Organization. A TeamPrincipal may be used by
	// an Organization Plan only for its own Team; a Team-owned Plan cannot borrow another Team.
	if current.Owner.OrgID != owner.OrganizationID {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	switch kind {
	case identity.PrincipalService:
		if current.Owner.Kind != identity.OwnerOrganization {
			return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
		}
	case identity.PrincipalTeam:
		if current.Owner.Kind != identity.OwnerTeam || current.Owner.TeamID == "" ||
			(owner.Kind == plan.OwnerTeam && current.Owner.TeamID != owner.TeamID) {
			return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
		}
	}

	currentBinding, err := r.identities.ResolveBinding(ctx, principal, clusterID)
	if err != nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential binding: %w", err)
	}
	if currentBinding.Validate() != nil || currentBinding.ID == "" || currentBinding.Revision == 0 ||
		currentBinding.ClusterID != clusterID || currentBinding.Principal != principal ||
		currentBinding.State != identity.BindingActive {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	metas, err := r.credentials.ListPrincipalForCluster(ctx, principal, clusterID, currentBinding.ID)
	if err != nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, fmt.Errorf("plan identity: resolve credential metadata: %w", err)
	}
	if len(metas) != 1 {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	meta := &metas[0]
	if meta == nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, credential.ErrNotFound
	}
	if meta.ValidateAny() != nil || meta.Scope != credential.ScopePrincipal ||
		meta.Key.Principal != principal || meta.ClusterID != clusterID ||
		meta.BindingID != currentBinding.ID || meta.Version <= 0 ||
		!identity.ValidID(meta.KeyID) || meta.EncFormat != credential.EncEnvelopeV1 ||
		!validTechnicalCredentialKind(meta.Kind) {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	now := time.Now
	if r.now != nil {
		now = r.now
	}
	currentTime := now()
	if currentTime.IsZero() || meta.UpdatedAt.IsZero() {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	if meta.ExpiresAt != nil && !meta.ExpiresAt.After(currentTime) {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrCredentialExpired
	}
	binding := plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: current.Revision,
		CredentialBindingRef: currentBinding.ID, CredentialBindingRevision: currentBinding.Revision,
		CredentialVersion: uint64(meta.Version), ClusterID: clusterID,
	}
	if binding.Validate() != nil {
		return plan.IdentityBinding{}, identity.PrincipalRef{}, ErrIdentityMismatch
	}
	return binding, principal, nil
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
	resolved, principal, err := r.ResolvePlanIdentityBinding(ctx, owner, binding.PrincipalRef, binding.ClusterID)
	if err != nil {
		return identity.PrincipalRef{}, err
	}
	if resolved.CredentialVersion != binding.CredentialVersion {
		return identity.PrincipalRef{}, ErrCredentialVersionMismatch
	}
	expected := binding
	if expected.Kind == "" {
		expected.Kind = plan.IdentityBindingTechnical
	}
	if resolved != expected {
		return identity.PrincipalRef{}, ErrIdentityMismatch
	}
	return principal, nil
}
