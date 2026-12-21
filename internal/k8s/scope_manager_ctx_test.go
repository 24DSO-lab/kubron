// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Список ресурсов, начатый видом сессии, обрывается при закрытии вида: запрос к кластеру не дочитывается впустую от
// имени уже закрытой сессии. Раньше родителем был context.Background(), и Close на него не действовал.
func TestScopedListStopsWhenTheViewIsClosed(t *testing.T) {
	root := NewManager()
	root.pool.put("c", &ClusterConnection{Name: "c"})
	view := root.ForSession()
	view.activeKey = "c"

	started := make(chan struct{})
	list := func(ctx context.Context, _ *ClusterConnection, ns string) ([]string, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return []string{ns}, nil
		}
	}
	errc := make(chan error, 1)
	go func() {
		_, err := scopedListTimeout(view, time.Minute, "Test", "", "pods", []string{"ns"}, list, func(s string) string { return s })
		errc <- err
	}()
	<-started
	view.Close()

	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("the list was interrupted, but no error was reported")
		}
		if !errors.Is(err, context.Canceled) {
			t.Logf("interrupted with %v (not wrapped as context.Canceled)", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the list kept running after the view was closed")
	}
}

// Вид без отмены (десктоп) работает как прежде: Close ничего не обрывает, список дочитывается.
func TestScopedListOfAViewWithoutCancellationIsUnaffected(t *testing.T) {
	root := NewManager()
	root.pool.put("c", &ClusterConnection{Name: "c"})
	root.activeKey = "c"
	root.Close() // у корневого вида нет отмены

	got, err := scopedListTimeout(root, time.Minute, "Test", "", "pods", []string{"ns"},
		func(_ context.Context, _ *ClusterConnection, ns string) ([]string, error) { return []string{ns}, nil },
		func(s string) string { return s })
	if err != nil || len(got) != 1 || got[0] != "ns" {
		t.Fatalf("got %v, %v", got, err)
	}
}
