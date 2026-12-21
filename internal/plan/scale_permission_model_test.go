// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"reflect"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
)

// Scale reuses the existing local permission `operate`. Introducing a Scale-specific permission or
// widening to `write`/`clusters.manage` would change the permission model and needs its own ADR.
func TestScaleRequiresExactlyExistingOperatePermission(t *testing.T) {
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	facts, err := CatalogAdapter{Catalog: catalog}.ActionFacts(
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		ActionRef{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{string(auth.PermOperate)}; !reflect.DeepEqual(facts.RequiredLocalPermissions, want) {
		t.Fatalf("Scale local permissions = %v, want %v", facts.RequiredLocalPermissions, want)
	}
	if !auth.RoleOperator.Has(auth.PermOperate) || auth.RoleOperator.Has(auth.PermWrite) ||
		auth.RoleOperator.Has(auth.PermClusterManage) {
		t.Fatal("operator must hold operate but neither write nor clusters.manage")
	}
	if auth.RoleUser.Has(auth.PermOperate) {
		t.Fatal("read-only user must not hold operate")
	}
	for _, invented := range []string{"scale", "cluster.scale", "cluster.write"} {
		if auth.KnownPermission(auth.Permission(invented)) {
			t.Fatalf("permission %q must not exist without a separate ADR", invented)
		}
	}
}
