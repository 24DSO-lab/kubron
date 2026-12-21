// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package auth

import "testing"

func TestLoginExternalRevokesRoleWhenIdentityProviderDemotes(t *testing.T) {
	s, _ := newTestService(t)
	if _, err := s.Setup("admin", goodPass); err != nil {
		t.Fatal(err)
	}
	s.Logout()
	pol := ExternalPolicy{AutoCreate: true, DefaultRole: RoleUser}
	id := externalTestIdentity()
	id.Role, id.RoleMapped = "admin", true
	u, err := s.LoginExternal(t.Context(), id, pol)
	if err != nil || u.Role != RoleAdmin {
		t.Fatalf("first sign-in: %+v %v", u, err)
	}
	s.Logout()
	// The user left the admin group: the provider-authoritative default role replaces admin.
	id.Role, id.RoleMapped = "user", true
	u, err = s.LoginExternal(t.Context(), id, pol)
	if err != nil || u.Role != RoleUser {
		t.Fatalf("role not revoked: %+v %v", u, err)
	}
	s.Logout()
	// An unmapped sign-in (no mapping configured or claim absent) leaves a manually set role untouched.
	if _, err := s.Login(t.Context(), "admin", goodPass); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateRole(u.ID, RoleOperator); err != nil {
		t.Fatal(err)
	}
	s.Logout()
	id.Role, id.RoleMapped = "user", false
	u, err = s.LoginExternal(t.Context(), id, pol)
	if err != nil || u.Role != RoleOperator {
		t.Fatalf("unmapped sign-in changed the role: %+v %v", u, err)
	}
}
