// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package production_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/target"
)

type countingAdapter struct{ calls atomic.Int32 }

func (a *countingAdapter) Observe(context.Context, engine.ActionCall) (engine.Observation, error) {
	a.calls.Add(1)
	return engine.Observation{}, nil
}
func (a *countingAdapter) Dispatch(context.Context, engine.ActionCall) (engine.InvocationResult, error) {
	a.calls.Add(1)
	return engine.InvocationResult{}, nil
}
func (a *countingAdapter) VerifyFresh(context.Context, engine.ActionCall, engine.Observation, engine.InvocationResult) (engine.Verification, error) {
	a.calls.Add(1)
	return engine.Verification{}, nil
}
func (a *countingAdapter) ReconcileFresh(context.Context, engine.ActionCall) (engine.Verification, error) {
	a.calls.Add(1)
	return engine.Verification{}, nil
}

type okCatalog struct{}

func (okCatalog) Resolve(_ context.Context, ref plan.ActionRef) (engine.ActionContract, error) {
	return engine.ActionContract{Action: ref, ReadOnly: true, SideEffectFree: true}, nil
}

func TestProductionRegistryIsEmptyAndFailsClosed(t *testing.T) {
	r := production.Production()
	if r.Len() != 0 {
		t.Fatalf("empty registry template must have no entries, has %d", r.Len())
	}
	ref := plan.ActionRef{ID: "pod.list", Version: 1}
	if r.Allowed(ref) {
		t.Fatal("empty registry must not allow anything")
	}
	cat, err := r.Catalog(okCatalog{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Resolve(context.Background(), ref); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatalf("catalog must reject a non-allowlisted Action, got %v", err)
	}
	run := r.Runner()
	call := engine.ActionCall{Action: ref}
	if _, err := run.ObservePreconditions(context.Background(), call); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatalf("observe: %v", err)
	}
	if _, err := run.Invoke(context.Background(), call); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatalf("invoke: %v", err)
	}
	if _, err := run.Verify(context.Background(), call, engine.Observation{}, engine.InvocationResult{}); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatalf("verify: %v", err)
	}
	if _, err := run.Reconcile(context.Background(), call); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestNilRegistryFailsClosed(t *testing.T) {
	var r *production.Registry
	if r.Allowed(plan.ActionRef{ID: "x", Version: 1}) || r.Len() != 0 {
		t.Fatal("nil registry must allow nothing")
	}
	if _, err := r.Runner().Invoke(context.Background(), engine.ActionCall{Action: plan.ActionRef{ID: "x", Version: 1}}); !errors.Is(err, engine.ErrUnsafeAction) {
		t.Fatal(err)
	}
}

func TestRegisteredActionIsRoutedOnlyByExactVersion(t *testing.T) {
	adapter := &countingAdapter{}
	ref := plan.ActionRef{ID: "pod.list", Version: 1}
	r, err := production.NewRegistry(production.Entry{Action: ref, Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Runner().Invoke(context.Background(), engine.ActionCall{Action: ref}); err != nil || adapter.calls.Load() != 1 {
		t.Fatalf("registered action must reach its adapter: %v %d", err, adapter.calls.Load())
	}
	other := plan.ActionRef{ID: "pod.list", Version: 2}
	if _, err := r.Runner().Invoke(context.Background(), engine.ActionCall{Action: other}); !errors.Is(err, engine.ErrUnsafeAction) || adapter.calls.Load() != 1 {
		t.Fatalf("another version must not reach the adapter: %v %d", err, adapter.calls.Load())
	}
	if _, err := production.NewRegistry(production.Entry{Action: ref, Adapter: adapter}, production.Entry{Action: ref, Adapter: adapter}); err == nil {
		t.Fatal("duplicate entries must be rejected")
	}
	if _, err := production.NewRegistry(production.Entry{Action: ref}); err == nil {
		t.Fatal("nil adapter must be rejected")
	}
}

// The registry must expose no mutator: an allowlist can only be built whole, then is immutable.
func TestRegistryHasNoMutators(t *testing.T) {
	typ := reflect.TypeOf(&production.Registry{})
	for i := 0; i < typ.NumMethod(); i++ {
		switch name := typ.Method(i).Name; name {
		case "Len", "Allowed", "Catalog", "Runner", "Preflight":
		default:
			t.Fatalf("unexpected exported Registry method %q: the allowlist must stay immutable", name)
		}
	}
}

// TestNewRegistryIsNotUsedByProductionCode proves that no non-test file can construct arbitrary
// registries or inject test adapters. The only exceptions are the Web and Desktop Plan-bound
// runtimes, where dependencies are built from trusted resolvers and immutable snapshots.
func TestNewRegistryIsNotUsedByProductionCode(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", "node_modules", ".git", "frontend":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.Contains(filepath.ToSlash(path), "/internal/run/engine/production/") {
			return nil
		}
		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		importName := ""
		for _, imp := range file.Imports {
			if strings.Trim(imp.Path.Value, `"`) == "github.com/24DSO-lab/kubron/internal/run/engine/production" {
				importName = "production"
				if imp.Name != nil {
					importName = imp.Name.Name
				}
			}
		}
		if importName == "" {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == importName {
					if sel.Sel.Name == "NewRegistry" || sel.Sel.Name == "Entry" ||
						(sel.Sel.Name == "ScaleRegistry" &&
							!strings.HasSuffix(filepath.ToSlash(path), "/internal/app/web_run_identity.go") &&
							!strings.HasSuffix(filepath.ToSlash(path), "/internal/app/app_run_runtime.go")) {
						t.Errorf("%s uses production.%s outside the approved Web Plan-bound composition", path, sel.Sel.Name)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// stubPlanBoundConnector satisfies scale.PlanBoundK8sClientGetter for registry
// creation tests. ScaleRegistry never invokes it; a non-nil value is sufficient.
type stubPlanBoundConnector struct{}

func (stubPlanBoundConnector) ClientForPlanIdentity(context.Context, scale.PlanBoundIdentity) (scale.K8sClientInterface, error) {
	return nil, nil
}

// stubSnapshotResolver satisfies scale.SnapshotResolver for registry creation tests.
type stubSnapshotResolver struct{}

func (stubSnapshotResolver) ResolveSnapshot(context.Context, string) (target.TargetSnapshot, error) {
	return target.TargetSnapshot{}, nil
}

func TestScaleRegistryRejectsNilConnector(t *testing.T) {
	r, err := production.ScaleRegistry(nil, stubSnapshotResolver{})
	if err == nil {
		t.Fatal("expected error for nil PlanBoundK8sClientGetter")
	}
	if r != nil {
		t.Fatal("expected nil registry for nil PlanBoundK8sClientGetter")
	}
}

func TestScaleRegistryRejectsNilSnapshots(t *testing.T) {
	r, err := production.ScaleRegistry(stubPlanBoundConnector{}, nil)
	if err == nil {
		t.Fatal("expected error for nil SnapshotResolver")
	}
	if r != nil {
		t.Fatal("expected nil registry for nil SnapshotResolver")
	}
}

func TestScaleRegistryRejectsAllNil(t *testing.T) {
	r, err := production.ScaleRegistry(nil, nil)
	if err == nil {
		t.Fatal("expected error for nil PlanBoundK8sClientGetter and nil SnapshotResolver")
	}
	if r != nil {
		t.Fatal("expected nil registry when both dependencies are nil")
	}
}

func TestScaleRegistryCreatesWithValidDependencies(t *testing.T) {
	r, err := production.ScaleRegistry(stubPlanBoundConnector{}, stubSnapshotResolver{})
	if err != nil {
		t.Fatalf("expected registry to be created, got: %v", err)
	}
	if r == nil {
		t.Fatal("expected non-nil registry")
	}
	if r.Len() != 1 {
		t.Fatalf("expected 1 allowlisted action, got %d", r.Len())
	}
	ref := plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}
	if !r.Allowed(ref) {
		t.Fatal("kubernetes.deployment.scale@1 must be allowlisted by ScaleRegistry")
	}
	if r.Preflight() == nil {
		t.Fatal("expected preflight from the registered scale adapter")
	}
}

func TestEmptyRegistryTemplateRemainsFailClosed(t *testing.T) {
	r := production.Production()
	if r.Len() != 0 {
		t.Fatalf("empty registry template must have no entries, has %d", r.Len())
	}
	if r.Allowed(plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}) {
		t.Fatal("bare registry template must not allow Scale without Plan-bound dependencies")
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}
