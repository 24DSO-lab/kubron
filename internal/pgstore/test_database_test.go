// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/secretbox"
)

var (
	testTemplateOnce     sync.Once
	testTemplateURL      string
	testTemplateErr      error
	testDatabaseSeq      atomic.Uint64
	testDatabaseURLs     sync.Map
	testDatabaseURLsByT  sync.Map
	testDatabaseCreateMu sync.Mutex
)

func ensureTestDatabaseTemplate(baseURL, key string) (string, error) {
	testTemplateOnce.Do(func() {
		name := fmt.Sprintf("kubron_template_%d", os.Getpid())
		adminURL, err := databaseURLWithName(baseURL, "postgres")
		if err != nil {
			testTemplateErr = err
			return
		}
		ctx := context.Background()
		admin, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			testTemplateErr = err
			return
		}
		_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
		_ = admin.Close(ctx)
		if err != nil {
			testTemplateErr = err
			return
		}

		templateURL, err := databaseURLWithName(baseURL, name)
		if err != nil {
			testTemplateErr = err
			return
		}
		testTemplateURL = templateURL
		keys, err := secretbox.ParseKeyring(key)
		if err != nil {
			testTemplateErr = err
			return
		}
		store, err := Open(ctx, templateURL, keys)
		if err != nil {
			testTemplateErr = err
			return
		}
		if _, err = store.Migrate(ctx); err == nil {
			err = store.Init(ctx)
		}
		if err == nil {
			_, err = store.pool.Exec(ctx, `
				INSERT INTO organization_revision_fences (organization_id, revision)
				VALUES ('org-a', 1), ('org-b', 1)
				ON CONFLICT (organization_id) DO NOTHING`)
		}
		store.Close()
		if err != nil {
			testTemplateErr = err
			return
		}
		testTemplateURL = templateURL
	})
	return testTemplateURL, testTemplateErr
}

func createIsolatedTestDatabase(baseURL, templateURL string) (string, func(), error) {
	name := fmt.Sprintf("kubron_test_%d_%d", os.Getpid(), testDatabaseSeq.Add(1))
	adminURL, err := databaseURLWithName(baseURL, "postgres")
	if err != nil {
		return "", nil, err
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return "", nil, err
	}
	templateName, err := databaseName(templateURL)
	if err != nil {
		_ = admin.Close(ctx)
		return "", nil, err
	}
	testDatabaseCreateMu.Lock()
	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE "+pgx.Identifier{templateName}.Sanitize())
	testDatabaseCreateMu.Unlock()
	closeErr := admin.Close(ctx)
	if err != nil {
		return "", nil, err
	}
	if closeErr != nil {
		return "", nil, closeErr
	}
	testURL, err := databaseURLWithName(baseURL, name)
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		conn, connectErr := pgx.Connect(context.Background(), adminURL)
		if connectErr != nil {
			return
		}
		_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		_ = conn.Close(context.Background())
	}
	return testURL, cleanup, nil
}

func databaseURLWithName(rawURL, name string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", fmt.Errorf("unsupported PostgreSQL URL scheme %q", u.Scheme)
	}
	u.Path = "/" + name
	return u.String(), nil
}

func databaseName(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("invalid database name in URL")
	}
	return name, nil
}

func testDatabaseURLForT(t *testing.T) string {
	value, ok := testDatabaseURLsByT.Load(t)
	if !ok {
		t.Fatalf("no isolated PostgreSQL database registered for this test")
	}
	return value.(string)
}

func testDatabaseURL(store *Store) string {
	value, ok := testDatabaseURLs.Load(store)
	if !ok {
		return ""
	}
	return value.(string)
}

func TestMain(m *testing.M) {
	code := m.Run()
	cleanupTestDatabaseTemplate()
	os.Exit(code)
}

func cleanupTestDatabaseTemplate() {
	if testTemplateURL == "" {
		return
	}
	adminURL, err := databaseURLWithName(testTemplateURL, "postgres")
	if err != nil {
		return
	}
	conn, err := pgx.Connect(context.Background(), adminURL)
	if err != nil {
		return
	}
	name, err := databaseName(testTemplateURL)
	if err == nil {
		_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	}
	_ = conn.Close(context.Background())
}
