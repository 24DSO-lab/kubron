// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package production

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Phase 5 keeps production Scale disabled: the production allowlist is empty and the only
// constructor that can enable Scale is never referenced by non-test code outside this package.
func TestProductionAllowlistStaysEmpty(t *testing.T) {
	if n := Production().Len(); n != 0 {
		t.Fatalf("production allowlist has %d entries, want 0", n)
	}
}

func TestScaleRegistryIsReferencedOnlyByTests(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", ".git", "node_modules", "frontend":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			filepath.Base(path) == "registry.go" && filepath.Base(filepath.Dir(path)) == "production" {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(raw), "ScaleRegistry(") {
			offenders = append(offenders, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) != 0 {
		t.Fatalf("production code references ScaleRegistry: %v", offenders)
	}
}
