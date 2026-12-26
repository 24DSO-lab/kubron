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

	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestTechnicalIdentityAdminRequiresAuthenticatedWebPostgresAndCriticalAudit(t *testing.T) {
	a := &App{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, _, err := a.technicalIdentityAdmin(ctx); !errors.Is(err, identity.ErrUnavailable) {
		t.Fatalf("technical identity administration without a Web session must fail closed, got %v", err)
	}
	if _, err := a.ListTechnicalIdentityOwnerScopes(); !errors.Is(err, identity.ErrUnavailable) {
		t.Fatalf("owner scope discovery without a Web session must fail closed, got %v", err)
	}
}

func TestTechnicalIdentityReadAuthorizationFailsClosedWithoutSession(t *testing.T) {
	a := &App{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "sid-example", OrgID: "org-example"}

	if err := a.authorizeTechnicalIdentityRead(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "user-example"}, ref); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("read authorization without a session must deny, got %v", err)
	}
}

func TestTechnicalIdentityAdminMethodsAreExportedWithoutSecretDTOFields(t *testing.T) {
	methods := reflect.TypeOf((*App)(nil))
	for _, name := range []string{
		"ListTechnicalIdentityOwnerScopes",
		"ListTechnicalIdentities",
		"GetTechnicalIdentity",
		"CreateTechnicalIdentity",
		"UpdateTechnicalIdentityDisplayName",
		"SuspendTechnicalIdentity",
		"ResumeTechnicalIdentity",
		"RevokeTechnicalIdentity",
		"ListTechnicalIdentityBindings",
		"AssignTechnicalIdentityCredentialBinding",
		"ActivateTechnicalIdentityCredentialBinding",
		"RevokeTechnicalIdentityCredentialBinding",
	} {
		if _, ok := methods.MethodByName(name); !ok {
			t.Errorf("Wails App does not expose %s", name)
		}
	}

	for _, typ := range []reflect.Type{
		reflect.TypeOf(TechnicalIdentityView{}),
		reflect.TypeOf(TechnicalIdentityBindingView{}),
		reflect.TypeOf(TechnicalIdentityPrincipalView{}),
	} {
		for i := 0; i < typ.NumField(); i++ {
			name := strings.ToLower(typ.Field(i).Name)
			for _, forbidden := range []string{"secret", "token", "credential", "kubeconfig", "grant", "delegation"} {
				if strings.Contains(name, forbidden) {
					t.Errorf("%s exposes forbidden security material field %q", typ.Name(), typ.Field(i).Name)
				}
			}
		}
	}
}
