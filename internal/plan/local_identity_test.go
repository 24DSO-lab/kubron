// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
)

func TestResolveLocalUserIdentityBindingRequiresOneExactUnexpiredUserCredential(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	valid := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: "user-1"},
		Kind: credential.KindStatic, Version: 7, UpdatedAt: now.Add(-time.Minute), KeyID: "key-1", EncFormat: credential.EncEnvelopeV1,
	}
	binding, err := ResolveLocalUserIdentityBinding(ActorRef{Kind: "user", ID: "user-1"}, "cluster-1", []credential.Meta{valid}, now)
	if err != nil {
		t.Fatalf("resolve local identity: %v", err)
	}
	if binding.Kind != IdentityBindingLocalUser || binding.LocalUserID != "user-1" ||
		binding.ClusterID != "cluster-1" || binding.CredentialVersion != 7 {
		t.Fatalf("unexpected local identity binding: %+v", binding)
	}
}

func TestResolveLocalUserIdentityBindingFailsClosedForMissingExpiredAmbiguousOrNonUserCredentials(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	valid := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: "user-1"},
		Kind: credential.KindStatic, Version: 7, UpdatedAt: now.Add(-time.Minute), KeyID: "key-1", EncFormat: credential.EncEnvelopeV1,
	}
	expiredAt := now
	expired := valid
	expired.ExpiresAt = &expiredAt
	team := valid
	team.Scope = credential.ScopeTeam
	for name, records := range map[string][]credential.Meta{
		"missing":         nil,
		"expired":         {expired},
		"ambiguous":       {valid, func() credential.Meta { next := valid; next.Version++; return next }()},
		"non-user scope":  {team},
		"invalid version": {func() credential.Meta { next := valid; next.Version = 0; return next }()},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ResolveLocalUserIdentityBinding(ActorRef{Kind: "user", ID: "user-1"}, "cluster-1", records, now); err == nil {
				t.Fatal("unsafe local credential state was accepted")
			}
		})
	}
}
