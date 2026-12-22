// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgtest

import "testing"

func TestWithDatabase(t *testing.T) {
	got, err := withDatabase("postgres://u:p@127.0.0.1:5432/base_test?dbname=base_test&sslmode=disable", "clone")
	if err != nil {
		t.Fatal(err)
	}
	if want := "postgres://u:p@127.0.0.1:5432/clone?sslmode=disable"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := withDatabase("host=localhost dbname=base_test", "clone"); err == nil {
		t.Fatal("a keyword/value DSN must be rejected")
	}
}
