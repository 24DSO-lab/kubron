// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package sso

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func completeWithClaims(t *testing.T, claims map[string]any) (Identity, error) {
	t.Helper()
	f := newFakeIDP(t)
	t.Cleanup(f.close)
	p := f.provider(t)
	flow, query := f.begin(t, p)
	f.claims = claims
	return p.Complete(context.Background(), flow, query)
}

func TestCompleteEmailFallbackRules(t *testing.T) {
	// Entra ID style: preferred_username is a UPN and email_verified is not sent at all.
	id, err := completeWithClaims(t, map[string]any{"preferred_username": "alice@corp.example", "email": "alice@corp.example"})
	if err != nil || id.Username != "alice" {
		t.Fatalf("absent email_verified: %+v %v", id, err)
	}
	// An explicitly unconfirmed address must not name an account.
	_, err = completeWithClaims(t, map[string]any{"preferred_username": "bad name", "email": "admin@evil.example", "email_verified": false})
	if !errors.Is(err, ErrNoUsername) {
		t.Fatalf("unverified email accepted: %v", err)
	}
	// String-typed booleans (Cognito style) are understood.
	id, err = completeWithClaims(t, map[string]any{"preferred_username": "bad name", "email": "bob@corp.example", "email_verified": "true"})
	if err != nil || id.Username != "bob" || !id.EmailVerified {
		t.Fatalf("string email_verified: %+v %v", id, err)
	}
	// A usable username claim always wins over the email.
	id, err = completeWithClaims(t, map[string]any{"preferred_username": "carol", "email": "x@corp.example", "email_verified": true})
	if err != nil || id.Username != "carol" {
		t.Fatalf("claim username: %+v %v", id, err)
	}
}

func TestCompleteDisablesEmailFallbackWhenLinkingExistingAccounts(t *testing.T) {
	f := newFakeIDP(t)
	defer f.close()
	p := f.provider(t)
	p.cfg.LinkExisting = true
	flow, query := f.begin(t, p)
	// An email local part must never be able to claim a pre-existing local account such as "admin".
	f.claims = map[string]any{"preferred_username": "admin@evil.example", "email": "admin@evil.example"}
	if _, err := p.Complete(context.Background(), flow, query); !errors.Is(err, ErrNoUsername) {
		t.Fatalf("email fallback active with LinkExisting: %v", err)
	}
	flow, query = f.begin(t, p)
	f.claims = map[string]any{"preferred_username": "alice", "email": "alice@corp.example"}
	if id, err := p.Complete(context.Background(), flow, query); err != nil || id.Username != "alice" {
		t.Fatalf("claim username rejected: %+v %v", id, err)
	}
}

func TestCompleteDistinguishesAbsentAndEmptyGroups(t *testing.T) {
	base := func() map[string]any { return map[string]any{"preferred_username": "alice"} }
	id, err := completeWithClaims(t, base())
	if err != nil || id.Groups != nil {
		t.Fatalf("absent claim must stay nil: %#v %v", id.Groups, err)
	}
	claims := base()
	claims["groups"] = []string{}
	id, err = completeWithClaims(t, claims)
	if err != nil || id.Groups == nil || len(id.Groups) != 0 {
		t.Fatalf("empty claim must be non-nil and empty: %#v %v", id.Groups, err)
	}
	claims = base()
	claims["groups"] = "ops, admins"
	id, err = completeWithClaims(t, claims)
	if err != nil || len(id.Groups) != 2 || id.Groups[0] != "ops" || id.Groups[1] != "admins" {
		t.Fatalf("string claim: %#v %v", id.Groups, err)
	}
}

func TestLoadConfigErrorsNameTheSetting(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"KUBRON_OIDC_CLIENT_ID": "kubron"}, "KUBRON_OIDC_ISSUER"},
		{map[string]string{"KUBRON_OIDC_ISSUER": "https://id.example.test"}, "KUBRON_OIDC_CLIENT_ID"},
		{map[string]string{"KUBRON_OIDC_ISSUER": "http://id.example.test", "KUBRON_OIDC_CLIENT_ID": "k"}, "KUBRON_OIDC_ISSUER"},
		{map[string]string{"KUBRON_OIDC_ISSUER": "https://id.example.test", "KUBRON_OIDC_CLIENT_ID": "k", "KUBRON_OIDC_DEFAULT_ROLE": "root"}, "KUBRON_OIDC_DEFAULT_ROLE"},
		{map[string]string{"KUBRON_OIDC_ISSUER": "https://id.example.test", "KUBRON_OIDC_CLIENT_ID": "k", "KUBRON_OIDC_AUTO_CREATE": "maybe"}, "KUBRON_OIDC_AUTO_CREATE"},
	}
	for _, tc := range cases {
		_, err := LoadConfig(func(k string) string { return tc.env[k] })
		if !errors.Is(err, ErrInvalidConfig) || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("env %v: error %v must wrap ErrInvalidConfig and name %s", tc.env, err, tc.want)
		}
	}
}

func TestProviderDiscoveryDoesNotSerializeCallers(t *testing.T) {
	f := newFakeIDP(t)
	defer f.close()
	p := f.provider(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A cancelled caller must fail on its own without holding the lock that other callers need.
	if _, err := p.provider(ctx); err == nil {
		t.Fatal("cancelled discovery succeeded")
	}
	if _, err := p.provider(context.Background()); err != nil {
		t.Fatalf("later caller blocked or failed: %v", err)
	}
}
