// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
)

// ResolveLocalUserIdentityBinding selects the one exact, usable legacy user-scoped credential
// for a cluster. It never falls back to team or technical credentials and never invents a binding.
// The caller must obtain records from the trusted credential store for actor.ID while holding
// the shared revision coordinator.
func ResolveLocalUserIdentityBinding(actor ActorRef, clusterID string, records []credential.Meta, now time.Time) (IdentityBinding, error) {
	if actor.Kind != "user" || !validID(actor.ID) || !validID(clusterID) || now.IsZero() {
		return IdentityBinding{}, ErrForbidden
	}
	var selected *credential.Meta
	for i := range records {
		record := &records[i]
		if record.ClusterID != clusterID {
			continue
		}
		if record.Scope != credential.ScopeUser || record.OwnerID != actor.ID || record.ValidateAny() != nil ||
			record.Version <= 0 || record.UpdatedAt.IsZero() || !validID(record.KeyID) ||
			record.EncFormat != credential.EncEnvelopeV1 || !validCredentialKind(record.Kind) {
			return IdentityBinding{}, ErrUnavailable
		}
		if record.ExpiresAt != nil && !record.ExpiresAt.After(now) {
			return IdentityBinding{}, ErrUnavailable
		}
		if selected != nil {
			return IdentityBinding{}, ErrUnavailable
		}
		selected = record
	}
	if selected == nil {
		return IdentityBinding{}, ErrUnavailable
	}
	binding := IdentityBinding{
		Kind: IdentityBindingLocalUser, LocalUserID: actor.ID,
		CredentialVersion: uint64(selected.Version), ClusterID: clusterID,
	}
	if err := binding.Validate(); err != nil {
		return IdentityBinding{}, ErrUnavailable
	}
	return binding, nil
}

func validCredentialKind(kind credential.Kind) bool {
	switch kind {
	case credential.KindStatic, credential.KindClientCertificate, credential.KindOIDC, credential.KindEKS, credential.KindGKE,
		credential.KindAKS, credential.KindExec:
		return true
	default:
		return false
	}
}
