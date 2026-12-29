// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func mustCatalog(t *testing.T, definitions ...Definition) *Catalog {
	t.Helper()
	catalog, err := New(definitions...)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func actionDefinition(def ActionDefinition) Definition       { return Definition{Action: &def} }
func operationDefinition(def OperationDefinition) Definition { return Definition{Operation: &def} }

func sampleAction(id string, version uint64) ActionDefinition {
	idempotency := ContractRef{ID: "deployment.scale.idempotency", Version: 1}
	verification := ContractRef{ID: "deployment.scale.verify", Version: 1}
	return ActionDefinition{
		ID: id, Version: version, ContractVersion: SupportedActionContractVersion, Execution: ExecutionMutating,
		Risk: Risk{Score: 40, Level: "medium", Impact: "workload", BlastRadius: "namespace"},
		Targets: &TargetConstraints{
			Scope:        ResourceScopeObject,
			AllowedKinds: []ResourceKind{{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Scope: ResourceScopeNamespace}},
			RequireUID:   true, RequireResourceVersion: true,
		},
		Authorization:  &AuthorizationRequirements{RequiredCapabilities: []CapabilityRequirement{{ID: "workload.scale"}}, RequiredLocalPermissions: []string{"operate"}},
		Preconditions:  []ContractRef{{ID: "deployment.exists", Version: 1}},
		Postconditions: []ContractRef{{ID: "deployment.replicas", Version: 1}},
		Retry:          RetryAfterReconciliation,
		Idempotency:    &idempotency,
		Verification:   &verification,
		Recovery:       &RecoveryContract{Class: RecoveryManualReconciliation, Reconciliation: ContractRef{ID: "deployment.scale.reconcile", Version: 1}},
		Budget:         &ExecutionBudget{TimeoutMillis: 30000, MaxTargets: 1, MaxRequests: 3},
		Audit:          &AuditRequirements{Critical: true, Events: []string{"action.intent", "action.outcome"}},
		InputSchema: Schema{Version: 1, Type: TypeObject, Properties: map[string]Schema{
			"namespace": {Version: 1, Type: TypeString, HasDefault: true, Default: "default", MinLength: ptr(uint32(1)), MaxLength: ptr(uint32(63))},
			"replicas":  {Version: 1, Type: TypeInteger, Minimum: ptr(int64(0)), Maximum: ptr(int64(20))},
		}, Required: []string{"replicas"}},
	}
}

func sampleLegacyAction() ActionDefinition {
	a := sampleAction("deployment.scale", 1)
	a.ContractVersion = 0
	a.Targets = nil
	a.Authorization = nil
	a.Preconditions = nil
	a.Postconditions = nil
	a.Approvals = nil
	a.Retry = ""
	a.Idempotency = nil
	a.Verification = nil
	a.Recovery = nil
	a.Budget = nil
	a.Audit = nil
	return a
}
func TestCatalogVersionRegistrationOrderIndependent(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: 1}}}
	a := mustCatalog(t, actionDefinition(action), operationDefinition(op))
	b := mustCatalog(t, operationDefinition(op), actionDefinition(action))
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
	defV1 := sampleAction("deployment.scale", 1)
	defV2 := sampleAction("deployment.scale", 2)
	c1 := mustCatalog(t, actionDefinition(defV1))
	c2 := mustCatalog(t, actionDefinition(defV1), actionDefinition(defV2))
	before, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	after, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("adding a definition version did not change catalog digest")
	}
	for _, version := range []uint64{1, 2} {
		if _, err := c2.Action(Ref{ID: "deployment.scale", Version: version}); err != nil {
			t.Fatalf("version %d not resolvable: %v", version, err)
		}
	}
	if _, err := New(actionDefinition(defV1), actionDefinition(defV1)); !errors.Is(err, ErrAlreadyRegistered) {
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
	def := sampleAction("deployment.scale", 1)
	c := mustCatalog(t, actionDefinition(def))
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
	c := mustCatalog(t, actionDefinition(sampleAction("deployment.scale", 1)))
	if _, err := c.ExecutionAdapter(Ref{ID: "deployment.scale", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("mutating action unexpectedly has adapter: %v", err)
	}
}

func TestUnknownActionRejected(t *testing.T) {
	c := mustCatalog(t)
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

func TestCatalogRejectsDanglingOperationReference(t *testing.T) {
	op := OperationDefinition{ID: "workload.inspect", Version: 1, ActionRefs: []Ref{{ID: "missing.action", Version: 1}}}
	if _, err := New(operationDefinition(op)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected dangling action reference rejection, got %v", err)
	}
}

func TestNumberNormalizationIsExactAndCanonical(t *testing.T) {
	schema := Schema{Version: 1, Type: TypeObject, Properties: map[string]Schema{
		"ratio": {Version: 1, Type: TypeNumber},
	}}
	one, digestOne, err := NormalizeAndDigest(schema, map[string]any{"ratio": json.Number("1.0")})
	if err != nil {
		t.Fatal(err)
	}
	two, digestTwo, err := NormalizeAndDigest(schema, map[string]any{"ratio": json.Number("1.00")})
	if err != nil {
		t.Fatal(err)
	}
	if one["ratio"] != json.Number("1") || two["ratio"] != json.Number("1") || digestOne != digestTwo {
		t.Fatalf("equivalent decimal inputs were not canonicalized: %#v %#v", one, two)
	}
	if _, err := Normalize(schema, map[string]any{"ratio": json.Number("9007199254740993")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsafe numeric magnitude was accepted: %v", err)
	}
}

func TestActionRiskMetadataUsesTypedCanonicalTokens(t *testing.T) {
	cases := map[string]func(*ActionDefinition){
		"empty level":       func(a *ActionDefinition) { a.Risk.Level = "" },
		"whitespace":        func(a *ActionDefinition) { a.Risk.Level = "high risk" },
		"uppercase":         func(a *ActionDefinition) { a.Risk.Impact = "Workload" },
		"leading separator": func(a *ActionDefinition) { a.Risk.BlastRadius = "_team" },
		"too long":          func(a *ActionDefinition) { a.Risk.Level = RiskLevel("a" + string(make([]byte, 64))) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			def := sampleAction("deployment.scale", 1)
			mutate(&def)
			if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid risk metadata, got %v", err)
			}
		})
	}
}

func TestCatalogDigestChangesForRiskMetadata(t *testing.T) {
	before := sampleAction("deployment.inspect", 1)
	after := before
	after.Risk.Score++
	a := mustCatalog(t, actionDefinition(before))
	b := mustCatalog(t, actionDefinition(after))
	av, err := a.Version()
	if err != nil {
		t.Fatal(err)
	}
	bv, err := b.Version()
	if err != nil {
		t.Fatal(err)
	}
	if av == bv {
		t.Fatal("security-relevant risk change did not change catalog digest")
	}
}

func TestSchemaRejectsIgnoredFields(t *testing.T) {
	base := Schema{Version: 1, Type: TypeObject, Properties: map[string]Schema{
		"value": {Version: 1, Type: TypeString},
	}}
	cases := map[string]func(*Schema){
		"additional properties on scalar": func(s *Schema) {
			child := s.Properties["value"]
			child.AdditionalProperties = true
			s.Properties["value"] = child
		},
		"default without enable flag": func(s *Schema) {
			child := s.Properties["value"]
			child.Default = "silently-ignored"
			s.Properties["value"] = child
		},
		"array bounds on object": func(s *Schema) {
			s.MinItems = ptr(uint32(1))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			schema := cloneSchema(base)
			mutate(&schema)
			if _, err := Normalize(schema, map[string]any{"value": "ok"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ignored schema field to be rejected, got %v", err)
			}
		})
	}
}

func TestCanonicalizationV1PreservesExistingDefinitionDigest(t *testing.T) {
	catalog, err := NewHistorical(actionDefinition(sampleLegacyAction()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Version()
	if err != nil {
		t.Fatal(err)
	}
	const want = "sha256:e94a511aff456eebf619b7e0ad08ddb1d8da38c1febdebc56470fda6c9de5298"
	if got != want {
		t.Fatalf("canonicalization v1 digest changed: got %s want %s", got, want)
	}
}

func TestMutatingActionRequiresCompleteSafetyContract(t *testing.T) {
	cases := map[string]func(*ActionDefinition){
		"preconditions":        func(a *ActionDefinition) { a.Preconditions = nil },
		"postconditions":       func(a *ActionDefinition) { a.Postconditions = nil },
		"idempotency":          func(a *ActionDefinition) { a.Idempotency = nil },
		"verification":         func(a *ActionDefinition) { a.Verification = nil },
		"reconciliation":       func(a *ActionDefinition) { a.Recovery.Reconciliation = ContractRef{} },
		"retry classification": func(a *ActionDefinition) { a.Retry = "" },
		"timeout":              func(a *ActionDefinition) { a.Budget.TimeoutMillis = 0 },
		"target budget":        func(a *ActionDefinition) { a.Budget.MaxTargets = 0 },
		"request budget":       func(a *ActionDefinition) { a.Budget.MaxRequests = 0 },
		"critical audit":       func(a *ActionDefinition) { a.Audit.Critical = false },
		"audit events":         func(a *ActionDefinition) { a.Audit.Events = nil },
		"recovery class":       func(a *ActionDefinition) { a.Recovery.Class = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			def := sampleAction("deployment.scale", 1)
			mutate(&def)
			if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected incomplete mutating contract to fail, got %v", err)
			}
		})
	}
}

func TestActionMetadataCanonicalizesSetFields(t *testing.T) {
	a := sampleAction("deployment.scale", 1)
	b := sampleAction("deployment.scale", 1)
	b.Targets.AllowedKinds = []ResourceKind{
		{Group: "batch", Version: "v1", Kind: "Job", Resource: "jobs", Scope: ResourceScopeNamespace},
		a.Targets.AllowedKinds[0],
	}
	a.Targets.AllowedKinds = []ResourceKind{
		a.Targets.AllowedKinds[0],
		{Group: "batch", Version: "v1", Kind: "Job", Resource: "jobs", Scope: ResourceScopeNamespace},
	}
	a.Authorization.RequiredCapabilities = []CapabilityRequirement{{ID: "workload.scale"}, {ID: "workload.read"}}
	b.Authorization.RequiredCapabilities = []CapabilityRequirement{{ID: "workload.read"}, {ID: "workload.scale"}}
	a.Preconditions = []ContractRef{{ID: "target.exists", Version: 1}, {ID: "identity.valid", Version: 2}}
	b.Preconditions = []ContractRef{{ID: "identity.valid", Version: 2}, {ID: "target.exists", Version: 1}}
	a.Audit.Events = []string{"action.intent", "action.outcome"}
	b.Audit.Events = []string{"action.outcome", "action.intent"}
	ca := mustCatalog(t, actionDefinition(a))
	cb := mustCatalog(t, actionDefinition(b))
	av, err := ca.Version()
	if err != nil {
		t.Fatal(err)
	}
	bv, err := cb.Version()
	if err != nil {
		t.Fatal(err)
	}
	if av != bv {
		t.Fatalf("set ordering changed catalog digest: %s != %s", av, bv)
	}
}

func TestCatalogRegistryResolvesHistoricalSnapshots(t *testing.T) {
	v1, err := NewHistorical(actionDefinition(sampleLegacyAction()))
	if err != nil {
		t.Fatal(err)
	}
	v2 := mustCatalog(t, actionDefinition(sampleAction("deployment.scale", 1)), actionDefinition(sampleAction("deployment.scale", 2)))
	v1Version, err := v1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2Version, err := v2.Version()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewRegistry(v1, v2)
	if err != nil {
		t.Fatal(err)
	}
	old, err := registry.Resolve(v1Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Action(Ref{ID: "deployment.scale", Version: 1}); err != nil {
		t.Fatalf("historical action version unavailable: %v", err)
	}
	current, err := registry.Resolve(v2Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := current.Action(Ref{ID: "deployment.scale", Version: 2}); err != nil {
		t.Fatalf("current action version unavailable: %v", err)
	}
	if _, err := registry.Resolve("sha256:0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, ErrCatalogVersionNotFound) {
		t.Fatalf("unknown catalog version was not rejected: %v", err)
	}
}

func TestCatalogRejectsInvalidCompensationReference(t *testing.T) {
	def := sampleAction("deployment.scale", 1)
	def.Recovery.Class = RecoveryCompensationAction
	def.Recovery.CompensationAction = &Ref{ID: "missing.compensation", Version: 1}
	if _, err := New(actionDefinition(def)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected missing compensation action to fail closed, got %v", err)
	}
}

func TestCatalogDigestChangesForSafetyContract(t *testing.T) {
	before := sampleAction("deployment.scale", 1)
	after := sampleAction("deployment.scale", 1)
	after.Verification.Version++
	a := mustCatalog(t, actionDefinition(before))
	b := mustCatalog(t, actionDefinition(after))
	av, err := a.Version()
	if err != nil {
		t.Fatal(err)
	}
	bv, err := b.Version()
	if err != nil {
		t.Fatal(err)
	}
	if av == bv {
		t.Fatal("safety contract change did not change catalog digest")
	}
}

func TestSchemaSetOrderingDoesNotChangeCatalogDigest(t *testing.T) {
	a := sampleAction("deployment.scale", 1)
	b := sampleAction("deployment.scale", 1)
	a.InputSchema.Required = []string{"replicas", "namespace"}
	b.InputSchema.Required = []string{"namespace", "replicas"}
	a.InputSchema.Properties["mode"] = Schema{Version: 1, Type: TypeString, Enum: []string{"safe", "fast"}}
	b.InputSchema.Properties["mode"] = Schema{Version: 1, Type: TypeString, Enum: []string{"fast", "safe"}}
	ca := mustCatalog(t, actionDefinition(a))
	cb := mustCatalog(t, actionDefinition(b))
	av, err := ca.Version()
	if err != nil {
		t.Fatal(err)
	}
	bv, err := cb.Version()
	if err != nil {
		t.Fatal(err)
	}
	if av != bv {
		t.Fatalf("schema set ordering changed catalog digest: %s != %s", av, bv)
	}
}

func TestTargetConstraintsRejectMalformedKinds(t *testing.T) {
	cases := map[string]func(*ActionDefinition){
		"missing kind":           func(a *ActionDefinition) { a.Targets.AllowedKinds[0].Kind = "" },
		"invalid group":          func(a *ActionDefinition) { a.Targets.AllowedKinds[0].Group = "apps/" },
		"invalid version":        func(a *ActionDefinition) { a.Targets.AllowedKinds[0].Version = "v1 beta" },
		"uid missing for object": func(a *ActionDefinition) { a.Targets.RequireUID = false },
		"resource version for collection": func(a *ActionDefinition) {
			a.Targets.Scope = ResourceScopeResource
			a.Targets.RequireUID = false
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			def := sampleAction("deployment.scale", 1)
			mutate(&def)
			if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid target constraints, got %v", err)
			}
		})
	}
}

func TestActionFactsRequireExactOperationAndActionVersions(t *testing.T) {
	action := sampleAction("deployment.scale", 2)
	action.Risk.Destructive = true
	op := OperationDefinition{ID: "workload.scale", Version: 3, ActionRefs: []Ref{{ID: action.ID, Version: action.Version}}}
	catalog := mustCatalog(t, actionDefinition(action), operationDefinition(op))
	facts, err := catalog.ActionFacts(
		Ref{ID: op.ID, Version: op.Version},
		Ref{ID: action.ID, Version: action.Version},
	)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Historical || facts.Operation != (Ref{ID: op.ID, Version: op.Version}) ||
		facts.Action != (Ref{ID: action.ID, Version: action.Version}) ||
		!facts.Risk.Destructive || facts.Execution != ExecutionMutating {
		t.Fatalf("unexpected exact-version facts: %#v", facts)
	}
	facts.RequiredCapabilities[0].ID = "caller.mutated"
	again, err := catalog.ActionFacts(Ref{ID: op.ID, Version: op.Version}, Ref{ID: action.ID, Version: action.Version})
	if err != nil {
		t.Fatal(err)
	}
	if again.RequiredCapabilities[0].ID != "workload.scale" {
		t.Fatal("action facts share mutable capability metadata")
	}
	if _, err := catalog.ActionFacts(Ref{ID: op.ID, Version: op.Version + 1}, Ref{ID: action.ID, Version: action.Version}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown Operation version was accepted: %v", err)
	}
	if _, err := catalog.ActionFacts(Ref{ID: op.ID, Version: op.Version}, Ref{ID: action.ID, Version: action.Version + 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unreferenced Action version was accepted: %v", err)
	}
}

func TestActionDefinitionCopiesSafetyMetadata(t *testing.T) {
	def := sampleAction("deployment.scale", 1)
	catalog := mustCatalog(t, actionDefinition(def))
	def.Targets.AllowedKinds[0].Kind = "Pod"
	def.Authorization.RequiredCapabilities[0].ID = "mutated"
	def.Preconditions[0].ID = "mutated"
	def.Audit.Events[0] = "mutated"
	loaded, err := catalog.Action(Ref{ID: "deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	loaded.Targets.AllowedKinds[0].Kind = "Pod"
	loaded.Authorization.RequiredCapabilities[0].ID = "mutated"
	loaded.Preconditions[0].ID = "mutated"
	loaded.Audit.Events[0] = "mutated"
	again, err := catalog.Action(Ref{ID: "deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if again.Targets.AllowedKinds[0].Kind != "Deployment" ||
		again.Authorization.RequiredCapabilities[0].ID != "workload.scale" ||
		again.Preconditions[0].ID != "deployment.exists" ||
		again.Audit.Events[0] != "action.intent" {
		t.Fatalf("caller mutated registered safety metadata: %#v", again)
	}
}

func TestHistoricalCatalogIsExplicitlyReadOnlyMetadata(t *testing.T) {
	legacy := actionDefinition(sampleLegacyAction())
	if _, err := New(legacy); !errors.Is(err, ErrInvalid) {
		t.Fatalf("new catalog accepted a legacy definition without typed safety metadata: %v", err)
	}
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: "deployment.scale", Version: 1}}}
	catalog, err := NewHistorical(legacy, operationDefinition(op))
	if err != nil {
		t.Fatal(err)
	}
	facts, err := catalog.ActionFacts(
		Ref{ID: "workload.scale", Version: 1},
		Ref{ID: "deployment.scale", Version: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.Historical {
		t.Fatal("legacy catalog facts were not marked historical")
	}
	if _, err := catalog.ExecutionAdapter(Ref{ID: "deployment.scale", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("historical action unexpectedly became executable: %v", err)
	}
}

func TestNewRejectsLegacyPlanningDefinitions(t *testing.T) {
	legacy := sampleLegacyAction()
	legacy.Execution = ExecutionPlanning
	if _, err := New(actionDefinition(legacy)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("new catalog accepted legacy planning definition without typed safety metadata: %v", err)
	}
}

func TestCompensationCyclesAreRejected(t *testing.T) {
	first := sampleAction("deployment.scale", 1)
	second := sampleAction("deployment.rollback", 1)
	first.Recovery.Class = RecoveryCompensationAction
	first.Recovery.CompensationAction = &Ref{ID: second.ID, Version: second.Version}
	second.Recovery.Class = RecoveryCompensationAction
	second.Recovery.CompensationAction = &Ref{ID: first.ID, Version: first.Version}
	if _, err := New(actionDefinition(first), actionDefinition(second)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("recursive compensation cycle was accepted: %v", err)
	}
}

// TestCriticalAuditEventsUseTheADR0038Protocol rejects arbitrary event-like identifiers.
func TestCriticalAuditEventsUseTheADR0038Protocol(t *testing.T) {
	valid := sampleAction("deployment.scale", 1)
	if _, err := New(actionDefinition(valid)); err != nil {
		t.Fatalf("protocol intent/outcome events were rejected: %v", err)
	}

	for _, event := range []string{"action.unknown", "critical.intent", "delete.pod", "action.intent.extra"} {
		t.Run(event, func(t *testing.T) {
			def := sampleAction("deployment.scale", 1)
			def.Audit.Events = []string{event, "action.outcome"}
			if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("unregistered critical event %q was accepted: %v", event, err)
			}
		})
	}

	for _, events := range [][]string{{"action.intent"}, {"action.outcome"}, {}} {
		def := sampleAction("deployment.scale", 1)
		def.Audit.Events = events
		if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("mutating action without both intent and outcome was accepted: events=%v err=%v", events, err)
		}
	}
}

// TestNonCriticalAuditEventsRemainExtensible ensures the Critical Audit taxonomy does not
// become a second registry for ordinary best-effort audit event names.
func TestNonCriticalAuditEventsRemainExtensible(t *testing.T) {
	def := sampleAction("deployment.inspect", 1)
	def.Execution = ExecutionPlanning
	def.Retry = ""
	def.Idempotency = nil
	def.Verification = nil
	def.Recovery = nil
	def.Audit.Critical = false
	def.Audit.Events = []string{"operation.preview"}
	if _, err := New(actionDefinition(def)); err != nil {
		t.Fatalf("ordinary non-critical audit event was rejected: %v", err)
	}
}

func TestLocalPermissionsAreValidatedAndPartOfCatalogFacts(t *testing.T) {
	def := sampleAction("workload.scale", 1)
	op := OperationDefinition{
		ID: "workload.scale.op", Version: 1,
		ActionRefs: []Ref{{ID: "workload.scale", Version: 1}},
	}
	catalog := mustCatalog(t, actionDefinition(def), operationDefinition(op))
	facts, err := catalog.ActionFacts(
		Ref{ID: "workload.scale.op", Version: 1},
		Ref{ID: "workload.scale", Version: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.RequiredLocalPermissions) != 1 || facts.RequiredLocalPermissions[0] != "operate" {
		t.Fatalf("local permission facts were not exposed: %+v", facts.RequiredLocalPermissions)
	}

	changed := sampleAction("workload.scale", 1)
	changed.Authorization.RequiredLocalPermissions = []string{"write"}
	other := mustCatalog(t, actionDefinition(changed))
	before, _ := catalog.Version()
	after, _ := other.Version()
	if before == after {
		t.Fatal("local permission change did not change catalog digest")
	}
}

func TestAuthorizationRequiresExplicitLocalPermission(t *testing.T) {
	def := sampleAction("workload.scale", 1)
	def.Authorization.RequiredLocalPermissions = nil
	if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing local RBAC requirement was accepted: %v", err)
	}

	def = sampleAction("workload.scale", 1)
	def.Authorization.RequiredLocalPermissions = []string{"operate", "operate"}
	if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate local RBAC requirement was accepted: %v", err)
	}

	def = sampleAction("workload.scale", 1)
	def.Authorization.RequiredLocalPermissions = []string{"not.a.real.permission"}
	if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown local RBAC requirement was accepted: %v", err)
	}
}

func TestCrossFieldRuleDeltaValidationAtRegistration(t *testing.T) {
	cases := map[string]func(*ActionDefinition){
		"unknown rule type": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{{Type: "unknown", Fields: [2]string{"a", "b"}, MaxDelta: 1}}
		},
		"empty field": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"", "b"}, MaxDelta: 1}}
		},
		"same field": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "a"}, MaxDelta: 1}}
		},
		"negative maxDelta": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "b"}, MaxDelta: -1}}
		},
		"field not in schema": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"missing", "b"}, MaxDelta: 1}}
		},
		"field not integer": func(a *ActionDefinition) {
			a.InputSchema.Properties["str"] = Schema{Version: 1, Type: TypeString}
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"str", "replicas"}, MaxDelta: 1}}
		},
		"duplicate rule": func(a *ActionDefinition) {
			a.CrossFieldRules = []CrossFieldRule{
				{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
				{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
			}
		},
		"non-object root schema": func(a *ActionDefinition) {
			a.InputSchema = Schema{Version: 1, Type: TypeString}
			a.CrossFieldRules = []CrossFieldRule{{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "b"}, MaxDelta: 1}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			def := sampleAction("deployment.scale", 1)
			mutate(&def)
			if _, err := New(actionDefinition(def)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid cross-field rule, got %v", err)
			}
		})
	}
}

func TestCrossFieldRuleDeltaValidationAtValidateInput(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	// Add expectedReplicas to schema for cross-field validation
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: action.Version}}}
	catalog := mustCatalog(t, actionDefinition(action), operationDefinition(op))
	ref := Ref{ID: action.ID, Version: action.Version}

	validCases := []map[string]any{
		{"expectedReplicas": int64(3), "replicas": int64(3)},
		{"expectedReplicas": int64(3), "replicas": int64(4)},
		{"expectedReplicas": int64(3), "replicas": int64(6)},
		{"expectedReplicas": int64(6), "replicas": int64(3)},
	}
	for _, input := range validCases {
		t.Run("valid", func(t *testing.T) {
			_, err := catalog.ValidateInput(ref, input)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	invalidCases := []map[string]any{
		{"expectedReplicas": int64(3), "replicas": int64(7)},  // delta 4
		{"expectedReplicas": int64(3), "replicas": int64(8)},  // delta 5
		{"expectedReplicas": int64(10), "replicas": int64(6)}, // delta 4
	}
	for _, input := range invalidCases {
		t.Run("invalid delta", func(t *testing.T) {
			_, err := catalog.ValidateInput(ref, input)
			if err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ErrInvalid for delta > 3, got %v", err)
			}
		})
	}

	// Schema validation should still catch type/range errors first
	typeRangeCases := []map[string]any{
		{"expectedReplicas": 3.5, "replicas": int64(3)},       // fractional
		{"expectedReplicas": int64(0), "replicas": int64(3)},  // below minimum
		{"expectedReplicas": int64(21), "replicas": int64(3)}, // above maximum
	}
	for _, input := range typeRangeCases {
		t.Run("schema validation first", func(t *testing.T) {
			_, err := catalog.ValidateInput(ref, input)
			if err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ErrInvalid for schema violation, got %v", err)
			}
		})
	}
}

func TestCrossFieldRulesPreservedInCatalogVersion(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: action.Version}}}
	c1 := mustCatalog(t, actionDefinition(action), operationDefinition(op))

	// Change cross-field rule
	action2 := sampleAction("deployment.scale", 1)
	action2.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action2.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 5},
	}
	op2 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action2.ID, Version: action2.Version}}}
	c2 := mustCatalog(t, actionDefinition(action2), operationDefinition(op2))

	v1, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v1 == v2 {
		t.Fatal("cross-field rule change did not change catalog digest")
	}
}

func TestValidateInputRejectsUnknownAction(t *testing.T) {
	catalog := mustCatalog(t)
	if _, err := catalog.ValidateInput(Ref{ID: "not.registered", Version: 1}, map[string]any{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected unknown action rejection, got %v", err)
	}
}

func TestCrossFieldRulesDeterministicCanonicalization(t *testing.T) {
	// Same rules in different orders must produce identical catalog digest
	action1 := sampleAction("deployment.scale", 1)
	action1.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action1.InputSchema.Properties["a"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action1.InputSchema.Properties["b"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action1.InputSchema.Required = []string{"expectedReplicas", "replicas", "a", "b"}
	action1.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "b"}, MaxDelta: 1},
	}
	op1 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action1.ID, Version: action1.Version}}}

	action2 := sampleAction("deployment.scale", 1)
	action2.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Properties["a"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Properties["b"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Required = []string{"expectedReplicas", "replicas", "a", "b"}
	action2.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "b"}, MaxDelta: 1},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	op2 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action2.ID, Version: action2.Version}}}

	c1 := mustCatalog(t, actionDefinition(action1), operationDefinition(op1))
	c2 := mustCatalog(t, actionDefinition(action2), operationDefinition(op2))

	v1, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v1 != v2 {
		t.Fatalf("same cross-field rules in different order changed catalog digest: %s != %s", v1, v2)
	}
}

func TestCrossFieldRulesContentChangeAltersCatalogVersion(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: action.Version}}}
	c1 := mustCatalog(t, actionDefinition(action), operationDefinition(op))

	// Change MaxDelta
	action2 := sampleAction("deployment.scale", 1)
	action2.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action2.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 5},
	}
	op2 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action2.ID, Version: action2.Version}}}
	c2 := mustCatalog(t, actionDefinition(action2), operationDefinition(op2))

	v1, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v1 == v2 {
		t.Fatal("cross-field rule content change did not change catalog digest")
	}
}

func TestCrossFieldRulesRejectDuplicatesIncludingReverseOrder(t *testing.T) {
	// Duplicate rules with same fields in reverse order should be rejected at registration
	action := sampleAction("deployment.scale", 1)
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"replicas", "expectedReplicas"}, MaxDelta: 3}, // reverse order - duplicate
	}
	if _, err := New(actionDefinition(action)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected duplicate cross-field rule with reversed fields to be rejected, got %v", err)
	}
}

func TestHistoricalCatalogRejectsCrossFieldRules(t *testing.T) {
	// NewHistorical must reject CrossFieldRules in historical definitions
	legacy := sampleLegacyAction()
	legacy.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	if _, err := NewHistorical(actionDefinition(legacy)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected NewHistorical to reject CrossFieldRules, got %v", err)
	}
}

func TestHistoricalCatalogDigestsUnchanged(t *testing.T) {
	// Existing historical Plan and Catalog digests must not change
	catalog, err := NewHistorical(actionDefinition(sampleLegacyAction()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := catalog.Version()
	if err != nil {
		t.Fatal(err)
	}
	const want = "sha256:e94a511aff456eebf619b7e0ad08ddb1d8da38c1febdebc56470fda6c9de5298"
	if got != want {
		t.Fatalf("canonicalization v1 digest changed: got %s want %s", got, want)
	}
}

// TestCrossFieldRuleDeltaCanonicalization verifies that Delta rules are canonicalized
// to lexicographic field order, so (a,b) and (b,a) produce identical catalog digests.
func TestCrossFieldRuleDeltaCanonicalization(t *testing.T) {
	baseAction := func(fields [2]string) ActionDefinition {
		action := sampleAction("deployment.scale", 1)
		action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
		action.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
		action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
		action.CrossFieldRules = []CrossFieldRule{
			{Type: CrossFieldRuleDelta, Fields: fields, MaxDelta: 3},
		}
		return action
	}

	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: "deployment.scale", Version: 1}}}

	// (a,b) and (b,a) should produce identical catalog digest
	c1 := mustCatalog(t, actionDefinition(baseAction([2]string{"expectedReplicas", "replicas"})), operationDefinition(op))
	c2 := mustCatalog(t, actionDefinition(baseAction([2]string{"replicas", "expectedReplicas"})), operationDefinition(op))

	v1, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v1 != v2 {
		t.Fatalf("field order changed catalog digest: %s != %s", v1, v2)
	}

	// Multiple rules in different orders should produce identical catalog digest
	action3 := sampleAction("deployment.scale", 1)
	action3.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action3.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action3.InputSchema.Properties["a"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action3.InputSchema.Properties["b"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action3.InputSchema.Required = []string{"expectedReplicas", "replicas", "a", "b"}
	action3.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"b", "a"}, MaxDelta: 1}, // reverse order
	}
	op3 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action3.ID, Version: action3.Version}}}

	action4 := sampleAction("deployment.scale", 1)
	action4.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action4.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action4.InputSchema.Properties["a"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action4.InputSchema.Properties["b"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action4.InputSchema.Required = []string{"expectedReplicas", "replicas", "a", "b"}
	action4.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"a", "b"}, MaxDelta: 1},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"replicas", "expectedReplicas"}, MaxDelta: 3}, // reverse order
	}
	op4 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action4.ID, Version: action4.Version}}}

	c3 := mustCatalog(t, actionDefinition(action3), operationDefinition(op3))
	c4 := mustCatalog(t, actionDefinition(action4), operationDefinition(op4))

	v3, err := c3.Version()
	if err != nil {
		t.Fatal(err)
	}
	v4, err := c4.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v3 != v4 {
		t.Fatalf("multiple rules order changed catalog digest: %s != %s", v3, v4)
	}
}

// TestCrossFieldRuleDeltaMaxDeltaChangesDigest verifies that changing MaxDelta changes the catalog digest.
func TestCrossFieldRuleDeltaMaxDeltaChangesDigest(t *testing.T) {
	action1 := sampleAction("deployment.scale", 1)
	action1.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action1.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action1.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action1.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
	}
	op1 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action1.ID, Version: action1.Version}}}

	action2 := sampleAction("deployment.scale", 1)
	action2.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action2.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action2.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 5},
	}
	op2 := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action2.ID, Version: action2.Version}}}

	c1 := mustCatalog(t, actionDefinition(action1), operationDefinition(op1))
	c2 := mustCatalog(t, actionDefinition(action2), operationDefinition(op2))

	v1, err := c1.Version()
	if err != nil {
		t.Fatal(err)
	}
	v2, err := c2.Version()
	if err != nil {
		t.Fatal(err)
	}
	if v1 == v2 {
		t.Fatal("MaxDelta change did not change catalog digest")
	}
}

// TestCrossFieldRuleDeltaDuplicateReverseOrderRejected verifies that duplicates
// with reversed field order are still rejected at registration.
func TestCrossFieldRuleDeltaDuplicateReverseOrderRejected(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(1)), Maximum: ptr(int64(20))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 3},
		{Type: CrossFieldRuleDelta, Fields: [2]string{"replicas", "expectedReplicas"}, MaxDelta: 3}, // reverse order - duplicate
	}
	if _, err := New(actionDefinition(action)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected duplicate cross-field rule with reversed fields to be rejected, got %v", err)
	}
}

func TestCrossFieldDeltaOverflowSafeValidation(t *testing.T) {
	// Test overflow-safe absolute difference in cross-field delta validation.
	// Use values within JSON safe integer range (2^53) since schema validation rejects larger values.
	const safeMax = 1 << 53 // 9007199254740992
	action := sampleAction("deployment.scale", 1)
	action.InputSchema.Properties["expectedReplicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(-safeMax)), Maximum: ptr(int64(safeMax))}
	action.InputSchema.Properties["replicas"] = Schema{Version: 1, Type: TypeInteger, Minimum: ptr(int64(-safeMax)), Maximum: ptr(int64(safeMax))}
	action.InputSchema.Required = []string{"expectedReplicas", "replicas"}
	action.CrossFieldRules = []CrossFieldRule{
		{Type: CrossFieldRuleDelta, Fields: [2]string{"expectedReplicas", "replicas"}, MaxDelta: 10},
	}
	op := OperationDefinition{ID: "workload.scale", Version: 1, ActionRefs: []Ref{{ID: action.ID, Version: action.Version}}}
	catalog := mustCatalog(t, actionDefinition(action), operationDefinition(op))
	ref := Ref{ID: action.ID, Version: action.Version}

	testCases := []struct {
		name        string
		input       map[string]any
		expectError bool
		description string
	}{
		{
			name:        "boundary values within MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(0), "replicas": int64(5)},
			expectError: false,
			description: "difference = 5 <= MaxDelta (10)",
		},
		{
			name:        "boundary values exceeding MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(0), "replicas": int64(15)},
			expectError: true,
			description: "difference = 15 > MaxDelta (10)",
		},
		{
			name:        "positive boundary within MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(safeMax), "replicas": int64(safeMax - 5)},
			expectError: false,
			description: "difference = 5 <= MaxDelta (10)",
		},
		{
			name:        "negative boundary within MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(-safeMax), "replicas": int64(-safeMax + 5)},
			expectError: false,
			description: "difference = 5 <= MaxDelta (10)",
		},
		{
			name:        "positive boundary exceeding MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(safeMax), "replicas": int64(safeMax - 15)},
			expectError: true,
			description: "difference = 15 > MaxDelta (10)",
		},
		{
			name:        "negative boundary exceeding MaxDelta",
			input:       map[string]any{"expectedReplicas": int64(-safeMax), "replicas": int64(-safeMax + 15)},
			expectError: true,
			description: "difference = 15 > MaxDelta (10)",
		},
		{
			name:        "zero and safeMax (different signs, exceeds MaxDelta)",
			input:       map[string]any{"expectedReplicas": int64(0), "replicas": int64(safeMax)},
			expectError: true,
			description: "difference = safeMax > MaxDelta (10)",
		},
		{
			name:        "zero and -safeMax (different signs, exceeds MaxDelta)",
			input:       map[string]any{"expectedReplicas": int64(0), "replicas": int64(-safeMax)},
			expectError: true,
			description: "difference = safeMax > MaxDelta (10)",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := catalog.ValidateInput(ref, tc.input)
			if tc.expectError {
				if err == nil || !errors.Is(err, ErrInvalid) {
					t.Fatalf("expected ErrInvalid for %s (%s), got %v", tc.name, tc.description, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error for %s (%s): %v", tc.name, tc.description, err)
				}
			}
		})
	}
}

func TestSafeAbsDiffUnit(t *testing.T) {
	// Unit tests for safeAbsDiff function covering edge cases including theoretical overflow scenarios
	testCases := []struct {
		name     string
		a, b     int64
		wantDiff int64
		wantOver bool
	}{
		{"zero and zero", 0, 0, 0, false},
		{"positive same", 10, 5, 5, false},
		{"negative same", -10, -5, 5, false},
		{"mixed signs small", 5, -3, 8, false},
		{"mixed signs small reverse", -5, 3, 8, false},
		{"MaxInt64 and 0", math.MaxInt64, 0, math.MaxInt64, false},
		{"MinInt64 and 0", math.MinInt64, 0, math.MaxInt64, true}, // -MinInt64 overflows int64
		{"MaxInt64 and MinInt64", math.MaxInt64, math.MinInt64, math.MaxInt64, true},
		{"MinInt64 and MaxInt64", math.MinInt64, math.MaxInt64, math.MaxInt64, true},
		{"MaxInt64 and MaxInt64-10", math.MaxInt64, math.MaxInt64 - 10, 10, false},
		{"MinInt64 and MinInt64+10", math.MinInt64, math.MinInt64 + 10, 10, false},
		{"large positive diff no overflow", math.MaxInt64 - 100, 100, math.MaxInt64 - 200, false},
		{"large negative diff no overflow", -math.MaxInt64 + 100, -100, math.MaxInt64 - 200, false},
		// The following would overflow if computed naively:
		{"overflow case a>0 b<0", math.MaxInt64, -1, math.MaxInt64, true},
		{"overflow case a<0 b>0", -1, math.MaxInt64, math.MaxInt64, true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gotDiff, gotOver := safeAbsDiff(tc.a, tc.b)
			if gotDiff != tc.wantDiff || gotOver != tc.wantOver {
				t.Fatalf("safeAbsDiff(%d, %d) = (%d, %v), want (%d, %v)", tc.a, tc.b, gotDiff, gotOver, tc.wantDiff, tc.wantOver)
			}
		})
	}
}


func TestDefinitionsAreSortedDetachedCopies(t *testing.T) {
	first := sampleAction("workload.scale", 2)
	second := sampleAction("incident.inspect", 1)
	operation := OperationDefinition{
		ID: "workload.manage", Version: 1,
		ActionRefs: []Ref{{ID: first.ID, Version: first.Version}, {ID: second.ID, Version: second.Version}},
	}
	catalog := mustCatalog(t,
		operationDefinition(operation),
		actionDefinition(first),
		actionDefinition(second),
	)

	operations, actions := catalog.Definitions()
	if len(operations) != 1 || len(actions) != 2 {
		t.Fatalf("unexpected definition counts: operations=%d actions=%d", len(operations), len(actions))
	}
	if actions[0].ID != "incident.inspect" || actions[1].ID != "workload.scale" {
		t.Fatalf("actions are not deterministically ordered: %+v", actions)
	}

	operations[0].ActionRefs[0].ID = "mutated"
	actions[0].InputSchema.Properties["namespace"] = Schema{Version: 1, Type: TypeBoolean}
	againOperations, againActions := catalog.Definitions()
	if againOperations[0].ActionRefs[0].ID != first.ID {
		t.Fatal("caller mutated the registered Operation")
	}
	if againActions[0].InputSchema.Properties["namespace"].Type != TypeString {
		t.Fatal("caller mutated the registered Action schema")
	}
}
