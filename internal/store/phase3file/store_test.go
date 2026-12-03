// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package phase3file

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
)

type testRevisionValidator struct{}

func (testRevisionValidator) ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error {
	return nil
}

func TestOpenInjectsOneCoordinatorIntoEveryRepository(t *testing.T) {
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "phase3-test"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir(), credential.NewSealer(envelope), testRevisionValidator{}, time.Now)
	if err != nil {
		t.Fatalf("open Phase 3 File graph: %v", err)
	}
	if store.Coord == nil {
		t.Fatal("shared coordinator is nil")
	}
	want := reflect.ValueOf(store.Coord).Pointer()
	components := []struct {
		name  string
		value any
	}{
		{name: "Target", value: store.Target},
		{name: "Autonomy", value: store.Autonomy},
		{name: "Identity", value: store.Identity},
		{name: "Authorization", value: store.Authorization},
		{name: "Credentials", value: store.Credentials},
		{name: "Plans", value: store.Plans},
	}
	for _, component := range components {
		field := reflect.ValueOf(component.value).Elem().FieldByName("coord")
		if !field.IsValid() || field.Kind() != reflect.Ptr || field.IsNil() {
			t.Fatalf("%s has no injected coordinator", component.name)
		}
		if got := field.Pointer(); got != want {
			t.Fatalf("%s uses coordinator %x, want shared coordinator %x", component.name, got, want)
		}
	}
	var _ *revisioncoord.Coordinator = store.Coord
}
