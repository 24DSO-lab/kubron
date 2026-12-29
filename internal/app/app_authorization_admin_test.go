// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestTechnicalAuthorizationAdminRequiresAuthenticatedWebPostgresAndAudit(t *testing.T) {
	a := &App{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, _, err := a.authorizationAdmin(ctx); !errors.Is(err, authorization.ErrUnavailable) {
		t.Fatalf("authorization administration without a Web session must fail closed, got %v", err)
	}
	if _, err := a.ListTechnicalIdentityGrants(identity.PrincipalRef{}); err == nil {
		t.Fatalf("grant listing without a Web session must fail closed, got %v", err)
	}
}

func TestTechnicalAuthorizationAdminMethodsAndViewsDoNotExposeAuditReplaySecrets(t *testing.T) {
	methods := reflect.TypeOf((*App)(nil))
	for _, name := range []string{
		"ListTechnicalIdentityGrants", "CreateTechnicalIdentityGrant", "UpdateTechnicalIdentityGrant", "RevokeTechnicalIdentityGrant",
		"ListTechnicalIdentityLocalPermissionGrants", "ListTechnicalIdentityLocalPermissionGrantsForOwnerScope",
		"ListTechnicalIdentityDelegations", "CreateTechnicalIdentityDelegation", "UpdateTechnicalIdentityDelegation",
		"SuspendTechnicalIdentityDelegation", "ResumeTechnicalIdentityDelegation", "RevokeTechnicalIdentityDelegation",
	} {
		if _, ok := methods.MethodByName(name); !ok {
			t.Errorf("Wails App does not expose %s", name)
		}
	}
	for _, typ := range []reflect.Type{
		reflect.TypeOf(AuthorizationGrantView{}),
		reflect.TypeOf(LocalPermissionGrantView{}),
		reflect.TypeOf(AuthorizationDelegationView{}),
	} {
		for i := 0; i < typ.NumField(); i++ {
			name := strings.ToLower(typ.Field(i).Name)
			for _, forbidden := range []string{"secret", "token", "credential", "kubeconfig", "mutationid", "auditeventid"} {
				if strings.Contains(name, forbidden) {
					t.Errorf("%s exposes forbidden field %q", typ.Name(), typ.Field(i).Name)
				}
			}
		}
	}
}

func TestAuthorizationExpiryUsesRFC3339Strings(t *testing.T) {
	got, err := parseAuthorizationExpiry("2026-12-26T12:30:00+02:00")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 26, 10, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("parsed expiry = %s, want %s", got, want)
	}
	if formatted := authorizationExpiryView(got); formatted != "2026-12-26T10:30:00Z" {
		t.Fatalf("formatted expiry = %q", formatted)
	}
	if zero, err := parseAuthorizationExpiry(""); err != nil || !zero.IsZero() {
		t.Fatalf("empty expiry = %s, %v; want zero time", zero, err)
	}
	if _, err := parseAuthorizationExpiry("not-a-timestamp"); err == nil {
		t.Fatal("invalid expiry must be rejected")
	}
}

func TestAuthorizationConstraintsUseRFC3339Strings(t *testing.T) {
	input := AuthorizationConstraintView{
		AllowedEnvironments: []string{"production"},
		DenyDestructive:     true,
		NotBefore:           "2026-12-26T12:30:00+02:00",
	}
	parsed, err := parseAuthorizationConstraints(input)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.NotBefore == nil || parsed.NotBefore.UTC().Format(time.RFC3339Nano) != "2026-12-26T10:30:00Z" {
		t.Fatalf("parsed NotBefore = %v", parsed.NotBefore)
	}
	if got := authorizationConstraintsView(parsed); got.NotBefore != "2026-12-26T10:30:00Z" || !got.DenyDestructive {
		t.Fatalf("serialized constraints = %#v", got)
	}
	if _, err := parseAuthorizationConstraints(AuthorizationConstraintView{NotBefore: "not-a-timestamp"}); err == nil {
		t.Fatal("invalid NotBefore must be rejected")
	}
}

func TestListTechnicalIdentityLocalPermissionGrantsRequiresWebSession(t *testing.T) {
	app := &App{}
	if _, err := app.ListTechnicalIdentityLocalPermissionGrants(identity.PrincipalRef{}, ""); err == nil {
		t.Fatalf("local permission list without Web session must fail closed, got %v", err)
	}
	if _, err := app.ListTechnicalIdentityLocalPermissionGrantsForOwnerScope("team-a"); err == nil {
		t.Fatalf("owner-scoped local permission list without Web session must fail closed, got %v", err)
	}
}
