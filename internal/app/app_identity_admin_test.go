// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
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
