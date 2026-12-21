// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func useTempKubronDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	SetKubronDir(dir)
	t.Cleanup(func() { SetKubronDir("") })
	return dir
}

func TestLoadKubronConfigMissingFileIsEmpty(t *testing.T) {
	useTempKubronDir(t)
	cfg, err := LoadKubronConfig()
	if err != nil {
		t.Fatalf("missing file must not be an error: %v", err)
	}
	if cfg.LastActiveCluster != "" {
		t.Fatalf("expected an empty config, got %+v", cfg)
	}
}

func TestLoadKubronConfigCorruptFileIsAnError(t *testing.T) {
	dir := useTempKubronDir(t)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"lastActiveCluster": `), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKubronConfig(); err == nil {
		t.Fatal("a corrupt config must be reported, not replaced by defaults silently")
	}
}

// Файл старого формата читается (лишние поля игнорируются), а следующая запись оставляет только lastActiveCluster.
func TestLegacyConfigFieldsAreDroppedOnNextWrite(t *testing.T) {
	dir := useTempKubronDir(t)
	path := filepath.Join(dir, "config.json")
	legacy := `{"lastActiveCluster":"old","theme":"light","autoRefreshInterval":1}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadKubronConfig()
	if err != nil || cfg.LastActiveCluster != "old" {
		t.Fatalf("legacy file: cfg=%+v err=%v", cfg, err)
	}
	if err := SetLastActiveCluster("new"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("written file is not valid JSON: %v", err)
	}
	if len(fields) != 1 || fields["lastActiveCluster"] != "new" {
		t.Fatalf("expected only lastActiveCluster=new, got %v", fields)
	}
}

func TestSetLastActiveClusterReplacesCorruptFile(t *testing.T) {
	dir := useTempKubronDir(t)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetLastActiveCluster("c1"); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadKubronConfig()
	if err != nil || cfg.LastActiveCluster != "c1" {
		t.Fatalf("after replacing the corrupt file: cfg=%+v err=%v", cfg, err)
	}
}

// Параллельные записи не портят файл и не оставляют временных файлов, а читатель никогда не видит наполовину
// записанный файл (запись атомарная: временный файл и переименование).
func TestSetLastActiveClusterConcurrentWritesKeepFileValid(t *testing.T) {
	dir := useTempKubronDir(t)
	if err := SetLastActiveCluster("seed"); err != nil { // файл существует, читатель не примет «нет файла» за успех гонки
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := LoadKubronConfig(); err != nil {
				t.Errorf("a reader saw a partial file: %v", err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := SetLastActiveCluster(fmt.Sprintf("cluster-%d", i)); err != nil {
				t.Errorf("write %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	close(stop)
	readers.Wait()
	cfg, err := LoadKubronConfig()
	if err != nil {
		t.Fatalf("the file is unreadable after concurrent writes: %v", err)
	}
	if !strings.HasPrefix(cfg.LastActiveCluster, "cluster-") {
		t.Fatalf("unexpected value %q", cfg.LastActiveCluster)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "config.json" {
			t.Errorf("unexpected leftover file %q", e.Name())
		}
	}
}

func TestSetLastActiveClusterFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	dir := useTempKubronDir(t)
	if err := SetLastActiveCluster("c1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json permissions = %o, want 600", perm)
	}
}
