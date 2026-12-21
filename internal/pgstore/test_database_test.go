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

	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/jackc/pgx/v5"
)

var (
	testTemplateURL string
	testAdminURL    string
	testTemplateDB  string
	testDBSequence  atomic.Uint64
	testDBMu        sync.Mutex
	testDBByT       = make(map[*testing.T]string)
)

// TestMain migrates one template database per test process. Individual tests
// clone it so schema changes and fixtures never leak between tests.
func TestMain(m *testing.M) {
	baseURL := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if baseURL == "" {
		os.Exit(m.Run())
	}

	adminURL, templateURL, templateDB, err := prepareTestTemplate(baseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "prepare PostgreSQL test template: %v\n", err)
		os.Exit(1)
	}
	testAdminURL, testTemplateURL, testTemplateDB = adminURL, templateURL, templateDB

	code := m.Run()
	if err := dropTestDatabase(adminURL, templateDB); err != nil {
		fmt.Fprintf(os.Stderr, "drop PostgreSQL test template: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func prepareTestTemplate(baseURL string) (adminURL, templateURL, templateDB string, err error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", "", "", fmt.Errorf("parse database URL: %w", err)
	}
	if !strings.Contains(parsed.Path, "test") {
		return "", "", "", fmt.Errorf("test database name must contain \"test\"")
	}
	admin := *parsed
	admin.Path = "/postgres"
	admin.RawPath = ""
	adminURL = admin.String()

	templateDB = fmt.Sprintf("kubron_test_tpl_%d", os.Getpid())
	if err := dropTestDatabase(adminURL, templateDB); err != nil {
		return "", "", "", fmt.Errorf("remove stale template database: %w", err)
	}
	conn, err := pgx.Connect(context.Background(), adminURL)
	if err != nil {
		return "", "", "", err
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(context.Background(), "CREATE DATABASE "+pgx.Identifier{templateDB}.Sanitize()+" TEMPLATE template0"); err != nil {
		return "", "", "", err
	}
	template := *parsed
	template.Path = "/" + templateDB
	template.RawPath = ""
	templateURL = template.String()
	keys, err := secretbox.ParseKeyring(keyString("template"))
	if err != nil {
		_ = dropTestDatabase(adminURL, templateDB)
		return "", "", "", err
	}
	store, err := Open(context.Background(), templateURL, keys)
	if err != nil {
		_ = dropTestDatabase(adminURL, templateDB)
		return "", "", "", err
	}
	_, migrateErr := store.Migrate(context.Background())
	store.Close()
	if migrateErr != nil {
		_ = dropTestDatabase(adminURL, templateDB)
		return "", "", "", migrateErr
	}
	return adminURL, templateURL, templateDB, nil
}

// testDatabaseURL returns a database dedicated to t. The template already
// contains the complete migration chain; test setup only initializes fixtures.
func testDatabaseURL(t *testing.T) string {
	t.Helper()
	if testTemplateURL == "" {
		return os.Getenv("KUBRON_TEST_DATABASE_URL")
	}

	testDBMu.Lock()
	if database, ok := testDBByT[t]; ok {
		testDBMu.Unlock()
		return databaseURLFor(testTemplateURL, database)
	}
	database := fmt.Sprintf("kubron_test_%d_%d", os.Getpid(), testDBSequence.Add(1))
	conn, err := pgx.Connect(context.Background(), testAdminURL)
	if err == nil {
		_, err = conn.Exec(context.Background(), "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()+" TEMPLATE "+pgx.Identifier{testTemplateDB}.Sanitize())
		_ = conn.Close(context.Background())
	}
	if err != nil {
		testDBMu.Unlock()
		t.Fatalf("create isolated PostgreSQL database: %v", err)
	}
	testDBByT[t] = database
	testDBMu.Unlock()

	t.Cleanup(func() {
		if err := dropTestDatabase(testAdminURL, database); err != nil {
			t.Errorf("drop isolated PostgreSQL database %q: %v", database, err)
		}
		testDBMu.Lock()
		delete(testDBByT, t)
		testDBMu.Unlock()
	})
	return databaseURLFor(testTemplateURL, database)
}

func databaseURLFor(baseURL, database string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return baseURL
	}
	parsed.Path = "/" + database
	parsed.RawPath = ""
	return parsed.String()
}

func dropTestDatabase(adminURL, database string) error {
	conn, err := pgx.Connect(context.Background(), adminURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	identifier := pgx.Identifier{database}.Sanitize()
	if _, err := conn.Exec(context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", database); err != nil {
		return err
	}
	_, err = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+identifier)
	return err
}
