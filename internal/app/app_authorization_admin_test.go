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
	if _, err := a.ListTechnicalIdentityGrants(identity.PrincipalRef{}); !errors.Is(err, authorization.ErrUnavailable) {
		t.Fatalf("grant listing without a Web session must fail closed, got %v", err)
	}
}

func TestTechnicalAuthorizationAdminMethodsAndViewsDoNotExposeAuditReplaySecrets(t *testing.T) {
	methods := reflect.TypeOf((*App)(nil))
	for _, name := range []string{
		"ListTechnicalIdentityGrants", "CreateTechnicalIdentityGrant", "UpdateTechnicalIdentityGrant", "RevokeTechnicalIdentityGrant",
		"ListTechnicalIdentityDelegations", "CreateTechnicalIdentityDelegation", "UpdateTechnicalIdentityDelegation",
		"SuspendTechnicalIdentityDelegation", "ResumeTechnicalIdentityDelegation", "RevokeTechnicalIdentityDelegation",
	} {
		if _, ok := methods.MethodByName(name); !ok {
			t.Errorf("Wails App does not expose %s", name)
		}
	}
	for _, typ := range []reflect.Type{
		reflect.TypeOf(AuthorizationGrantView{}),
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
