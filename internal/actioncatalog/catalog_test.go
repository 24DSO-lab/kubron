// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"encoding/json"
	"errors"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func sampleAction(id string, version uint64) ActionDefinition {
	return ActionDefinition{
		ID: id, Version: version, Execution: ExecutionMutating,
		Risk: Risk{Score: 40, Level: "medium", Impact: "workload", BlastRadius: "namespace"},
		InputSchema: Schema{Version: 1, Type: TypeObject, Properties: map[string]Schema{
			"namespace": {Version: 1, Type: TypeString, HasDefault: true, Default: "default", MinLength: ptr(uint32(1)), MaxLength: ptr(uint32(63))},
			"replicas":  {Version: 1, Type: TypeInteger, Minimum: ptr(int64(0)), Maximum: ptr(int64(20))},
		}, Required: []string{"replicas"}},
	}
}

func TestCatalogVersionRegistrationOrderIndependent(t *testing.T) {
	a, b := New(), New()
	action := sampleAction("deployment.scale", 1)
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: 1}}}
	if err := a.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	if err := a.RegisterOperation(op); err != nil {
		t.Fatal(err)
	}
	if err := b.RegisterOperation(op); err != nil {
		t.Fatal(err)
	}
	if err := b.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	av, err := a.Version()
	if err != nil {
		t.Fatal(err)
	}
	bv, err := b.Version()
	if err != nil {
		t.Fatal(err)
	}
	if av != bv {
		t.Fatalf("registration order changed digest: %s != %s", av, bv)
	}
}

func TestCatalogVersionChangesAndHistoricalVersionsRemain(t *testing.T) {
	c := New()
	if err := c.RegisterAction(sampleAction("deployment.scale", 1)); err != nil {
		t.Fatal(err)
	}
	before, _ := c.Version()
	if err := c.RegisterAction(sampleAction("deployment.scale", 2)); err != nil {
		t.Fatal(err)
	}
	after, _ := c.Version()
	if before == after {
		t.Fatal("adding a definition version did not change catalog digest")
	}
	for _, version := range []uint64{1, 2} {
		if _, err := c.Action(Ref{ID: "deployment.scale", Version: version}); err != nil {
			t.Fatalf("version %d not resolvable: %v", version, err)
		}
	}
	if err := c.RegisterAction(sampleAction("deployment.scale", 1)); !errors.Is(err, ErrAlreadyRegistered) {
		t.Fatalf("duplicate registration: %v", err)
	}
}

func TestNormalizeDefaultsAndStrictValidation(t *testing.T) {
	s := sampleAction("deployment.scale", 1).InputSchema
	got, err := Normalize(s, map[string]any{"replicas": int64(3)})
	if err != nil {
		t.Fatal(err)
	}
	if got["namespace"] != "default" {
		t.Fatalf("default not applied: %#v", got)
	}
	if got["replicas"] != json.Number("3") {
		t.Fatalf("unexpected normalized integer: %#v", got["replicas"])
	}
	cases := map[string]map[string]any{
		"unknown":            {"replicas": int64(1), "extra": true},
		"missing":            {},
		"wrong type":         {"replicas": "3"},
		"below minimum":      {"replicas": int64(-1)},
		"above maximum":      {"replicas": int64(21)},
		"fractional integer": {"replicas": 1.5},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Normalize(s, input); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected strict validation error, got %v", err)
			}
		})
	}
}

func TestDefinitionAndLookupAreImmutableCopies(t *testing.T) {
	c := New()
	def := sampleAction("deployment.scale", 1)
	if err := c.RegisterAction(def); err != nil {
		t.Fatal(err)
	}
	def.InputSchema.Properties["namespace"] = Schema{Version: 1, Type: TypeBoolean}
	loaded, err := c.Action(Ref{ID: "deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	loaded.InputSchema.Properties["namespace"] = Schema{Version: 1, Type: TypeBoolean}
	again, err := c.Action(Ref{ID: "deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if again.InputSchema.Properties["namespace"].Type != TypeString {
		t.Fatal("caller mutated registered definition")
	}
}

func TestMutatingActionHasNoExecutionAdapter(t *testing.T) {
	c := New()
	if err := c.RegisterAction(sampleAction("deployment.scale", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecutionAdapter(Ref{ID: "deployment.scale", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("mutating action unexpectedly has adapter: %v", err)
	}
}

func TestUnknownActionRejected(t *testing.T) {
	c := New()
	if _, err := c.ValidateInput(Ref{ID: "not.registered", Version: 1}, map[string]any{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected unknown action rejection, got %v", err)
	}
}

func TestInputDigestNormalizesDefaults(t *testing.T) {
	s := sampleAction("deployment.scale", 1).InputSchema
	_, without, d1 := NormalizeAndDigest(s, map[string]any{"replicas": int64(3)})
	_, with, d2 := NormalizeAndDigest(s, map[string]any{"namespace": "default", "replicas": int64(3)})
	if d1 != nil || d2 != nil {
		t.Fatalf("digest errors: %v, %v", d1, d2)
	}
	if without != with {
		t.Fatalf("defaulted and explicit equivalent inputs differ: %s != %s", without, with)
	}
}

func TestUnsupportedSchemaVersionFailsClosed(t *testing.T) {
	s := sampleAction("deployment.scale", 1).InputSchema
	s.Version = 99
	if _, err := Normalize(s, map[string]any{"replicas": int64(1)}); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("expected unsupported schema error, got %v", err)
	}
}
