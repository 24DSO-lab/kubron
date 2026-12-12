// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"encoding/base64"
	"errors"
	"testing"
)

func TestUntrustedPrincipalSelectorForScale(t *testing.T) {
	selector := base64.RawURLEncoding.EncodeToString([]byte("service\x00service-a"))
	operation := OperationPayload{Actions: []ActionInput{{Action: ActionRef{ID: desktopScaleActionID, Version: 1}}}}
	identities := []IdentityBinding{{
		PrincipalRef: selector, PrincipalRevision: 999,
		CredentialBindingRef: "forged-binding", CredentialBindingRevision: 888,
		CredentialVersion: 777, ClusterID: "forged-cluster",
	}}
	got, err := untrustedPrincipalSelector(operation, identities)
	if err != nil {
		t.Fatalf("untrusted selector rejected: %v", err)
	}
	if got != selector {
		t.Fatalf("selector = %q, want %q", got, selector)
	}
}

func TestUntrustedPrincipalSelectorFailsClosed(t *testing.T) {
	serviceA := base64.RawURLEncoding.EncodeToString([]byte("service\x00service-a"))
	serviceB := base64.RawURLEncoding.EncodeToString([]byte("service\x00service-b"))
	scale := OperationPayload{Actions: []ActionInput{{Action: ActionRef{ID: desktopScaleActionID, Version: 1}}}}
	tests := []struct {
		name       string
		operation  OperationPayload
		identities []IdentityBinding
	}{
		{name: "missing selector", operation: scale},
		{name: "ambiguous selectors", operation: scale, identities: []IdentityBinding{
			{PrincipalRef: serviceA}, {PrincipalRef: serviceB},
		}},
		{name: "local user is not technical selector", operation: scale, identities: []IdentityBinding{
			{Kind: IdentityBindingLocalUser, LocalUserID: "local-user", PrincipalRef: serviceA},
		}},
		{name: "missing principal ref", operation: scale, identities: []IdentityBinding{{ClusterID: "cluster-a"}}},
		{name: "wrong scale version", operation: OperationPayload{Actions: []ActionInput{
			{Action: ActionRef{ID: desktopScaleActionID, Version: 2}},
		}}, identities: []IdentityBinding{{PrincipalRef: "service-a"}}},
		{name: "mixed actions", operation: OperationPayload{Actions: []ActionInput{
			{Action: ActionRef{ID: desktopScaleActionID, Version: 1}},
			{Action: ActionRef{ID: "diagnostics.logs", Version: 1}},
		}}, identities: []IdentityBinding{{PrincipalRef: "service-a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := untrustedPrincipalSelector(tt.operation, tt.identities); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestUntrustedPrincipalSelectorDoesNotAffectDiagnostics(t *testing.T) {
	operation := OperationPayload{Actions: []ActionInput{{Action: ActionRef{ID: "diagnostics.logs", Version: 1}}}}
	got, err := untrustedPrincipalSelector(operation, []IdentityBinding{{PrincipalRef: "untrusted"}})
	if err != nil {
		t.Fatalf("diagnostic selector: %v", err)
	}
	if got != "" {
		t.Fatalf("diagnostic selector = %q, want empty", got)
	}
}
