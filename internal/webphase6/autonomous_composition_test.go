// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/testsupport/pgtest"
)

func autonomousCompositionPostgres(t *testing.T) (*pgstore.Store, *secretbox.Keyring) {
	pg, keys, _ := autonomousCompositionPostgresWithDSN(t)
	return pg, keys
}

func autonomousCompositionPostgresWithDSN(t *testing.T) (*pgstore.Store, *secretbox.Keyring, string) {
	t.Helper()
	baseURL := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if baseURL == "" {
		if os.Getenv("KUBRON_REQUIRE_POSTGRES") != "" {
			t.Fatal("KUBRON_TEST_DATABASE_URL is required when KUBRON_REQUIRE_POSTGRES is set")
		}
		t.Skip("KUBRON_TEST_DATABASE_URL is not set")
	}
	if !strings.Contains(baseURL[strings.LastIndex(baseURL, "/"):], "test") {
		t.Fatal("KUBRON_TEST_DATABASE_URL must include a test marker in the database path or query")
	}

	migrations, err := pgstore.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	databaseURL := pgtest.NewDB(t, baseURL, migrations)
	rawKey := make([]byte, secretbox.KeySize)
	if _, err := rand.Read(rawKey); err != nil {
		t.Fatal(err)
	}
	keys, err := secretbox.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(rawKey))
	if err != nil {
		t.Fatal(err)
	}
	pg, err := pgstore.Open(context.Background(), databaseURL, keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	if _, err := pg.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := pg.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return pg, keys, databaseURL
}

func TestNewWebAutonomousServicesComposesPostgresProductionBoundaries(t *testing.T) {
	pg, keys := autonomousCompositionPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	mappings := map[string]string{pg.OrgID(): "phase6-processor"}
	verifier, err := NewPostgresAutonomousProcessingVerifier(pg, mappings)
	if err != nil {
		t.Fatalf("compose PostgreSQL processing verifier: %v", err)
	}
	identities, err := app.NewWebExecutionIdentityService(pg)
	if err != nil {
		t.Fatalf("compose Web execution identities: %v", err)
	}
	broker, err := app.BuildBroker(app.BrokerOptions{
		Keyring: keys, Store: pg.Credentials(), Challenges: pg.Challenges(),
		Identities: identities, Audit: pg.CriticalRecorder(),
	})
	if err != nil {
		t.Fatalf("compose PostgreSQL credential broker: %v", err)
	}
	defer broker.Close()
	objectReader, err := NewPlanBoundPrincipalTargetReader(PlanBoundPrincipalTargetReaderDeps{
		Identities: identities, Credentials: broker, Broker: broker, Connections: k8s.NewManager(),
	})
	if err != nil {
		t.Fatalf("compose production plan-bound target reader: %v", err)
	}
	owners := store.NewTargetOwnership(store.FromPostgres(pg))
	targets, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
		Snapshots: pg,
		Owners:    owners,
		Objects:   objectReader,
	})
	if err != nil {
		t.Fatalf("compose trusted target resolver: %v", err)
	}
	plans, runs, err := app.NewWebAutonomousServices(pg, catalog, "phase6-deployment", mappings, targets, verifier)
	if err != nil {
		t.Fatalf("compose production Autonomous Plan/Run services: %v", err)
	}
	if plans == nil || runs == nil {
		t.Fatalf("production Autonomous services are incomplete: plans=%v runs=%v", plans, runs)
	}

	composition, err := NewRunRuntimeComposition(pg, "phase6-deployment", pg.OrgID(), AutonomousCompositionDeps{
		Catalog: catalog, Broker: broker, ExecutionIdentities: identities, ProcessorPrincipals: mappings,
	})
	if err != nil {
		t.Fatalf("compose production dispatch evidence and boundary: %v", err)
	}
	if composition.Boundary == nil || composition.AutonomousEvidence == nil || composition.Budget == nil || composition.Trust == nil {
		t.Fatalf("production Phase 6 composition is incomplete: boundary=%v evidence=%v budget=%v trust=%v",
			composition.Boundary, composition.AutonomousEvidence, composition.Budget, composition.Trust)
	}
	if production.Production().Len() != 0 {
		t.Fatal("composition test must not enable an Action in the production allowlist")
	}
}
