// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/secretbox"
)

func webRuntimeBroker(t *testing.T, pgStore *pgstore.Store, identities *identity.Service) *credential.Service {
	t.Helper()
	raw := make([]byte, secretbox.KeySize)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	keys, err := secretbox.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	// BuildBroker is the production constructor; the broker receives the exact process-owned
	// identity service and critical audit used by the Web Worker.
	broker, err := BuildBroker(BrokerOptions{
		Keyring: keys, Store: pgStore.Credentials(), Challenges: pgStore.Challenges(),
		Identities: identities, Audit: pgStore.CriticalRecorder(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return broker
}

func TestNewWebPlanBoundRunRuntimeComposesProductionScaleAllowlist(t *testing.T) {
	t.Parallel()
	pgStore := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatalf("NewWebExecutionIdentityService: %v", err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	runtime, err := NewWebPlanBoundRunRuntime(pgStore, catalog, broker, identities, RunRuntimeTuning{})
	if err != nil {
		t.Fatalf("NewWebPlanBoundRunRuntime: %v", err)
	}
	if runtime.AllowedActions() != 1 || production.Production().Len() != 0 {
		t.Fatalf("Web runtime must build exactly one dependency-bound Scale entry without mutating the empty registry template: runtime=%d template=%d",
			runtime.AllowedActions(), production.Production().Len())
	}
	scale := plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}
	if !runtime.registry.Allowed(scale) || runtime.registry.Preflight() == nil {
		t.Fatal("Web production runtime must allow only the Plan-bound Scale adapter and expose its typed preflight")
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("start composed Web runtime: %v", err)
	}
	rrStop(t, runtime)
}

func TestNewWebPlanBoundRunRuntimeRejectsMissingTopLevelDependencies(t *testing.T) {
	t.Parallel()
	pgStore := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	cases := map[string]struct {
		pg         *pgstore.Store
		catalog    *actioncatalog.Catalog
		broker     *credential.Service
		identities *identity.Service
	}{
		"PostgreSQL":                  {nil, catalog, broker, identities},
		"Action Catalog":              {pgStore, nil, broker, identities},
		"credential broker":           {pgStore, catalog, nil, identities},
		"Execution Identity Resolver": {pgStore, catalog, broker, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runtime, err := NewWebPlanBoundRunRuntime(tc.pg, tc.catalog, tc.broker, tc.identities, RunRuntimeTuning{})
			if err == nil || runtime != nil {
				t.Fatalf("constructor accepted missing %s: runtime=%v err=%v", name, runtime, err)
			}
		})
	}
}

func TestWebCredentialProvisioningAndRotationRemainUnavailableWithoutProvisioningAuthorizer(t *testing.T) {
	t.Parallel()
	pgStore := rrPostgres(t)
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	// Web intentionally injects the read/execution identity resolver and critical audit only.
	// It does not inject ProvisioningAuthorizer, so the existing credential use cases must
	// reject setup, activation recovery and revocation at provisioningStore.
	subject := credential.Subject{}
	by := credential.ProvisioningContext{}
	if _, err := broker.BeginProvisioning(context.Background(), subject, by, credential.Descriptor{Kind: credential.KindOIDC}); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("initial setup/rotation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
	if err := broker.ActivateProvisionedBinding(context.Background(), subject, by); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("technical credential activation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
	if err := broker.RevokePrincipal(context.Background(), subject, by); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("technical credential revocation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
}

// TestNewWebPlanBoundRunRuntimeUsesOnlyTheTestRegistrySeam exercises the complete Web
// Plan-bound dependency composition with an isolated registry. Production constructors above
// build the explicit Scale allowlist from the trusted Plan-bound client provider; this seam remains test-only.
func TestNewWebPlanBoundRunRuntimeUsesOnlyTheTestRegistrySeam(t *testing.T) {
	pgStore := rrPostgres(t)
	catalog := rrCatalog(t)
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	adapter := &rrAdapter{}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	if err != nil {
		t.Fatalf("create isolated test registry: %v", err)
	}
	runtime, err := newWebPlanBoundRunRuntime(pgStore, catalog, broker, identities, registry, RunRuntimeTuning{})
	if err != nil {
		t.Fatalf("compose Web Plan-bound runtime with test-only registry: %v", err)
	}
	if runtime.registry != registry || runtime.AllowedActions() != 1 || !runtime.registry.Allowed(rrAction) {
		t.Fatalf("Web runtime did not retain the isolated test registry: runtime=%p registry=%p allowed=%d",
			runtime.registry, registry, runtime.AllowedActions())
	}
	if production.Production().Len() != 0 {
		t.Fatal("test composition must not mutate the empty production registry")
	}
}

func TestNewWebAutonomousFactsResolverComposesOnPostgres(t *testing.T) {
	t.Parallel()
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewWebAutonomousFactsResolver(rrPostgres(t), catalog, "deploy-1")
	if err != nil || resolver == nil {
		t.Fatalf("compose autonomous facts resolver: %v", err)
	}
}
