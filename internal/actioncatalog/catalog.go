// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
)

const CanonicalizationVersion uint32 = 1

var ErrCatalogVersionNotFound = errors.New("actioncatalog: catalog version not found")

type Catalog struct {
	mu         sync.RWMutex
	operations map[Ref]OperationDefinition
	actions    map[Ref]ActionDefinition
	historical bool
}

// New builds the immutable catalog from trusted definitions supplied by application code.
// All definitions are validated and copied before the catalog becomes visible to callers.
func New(definitions ...Definition) (*Catalog, error) {
	return newCatalog(definitions, false)
}

// NewHistorical builds a non-executable catalog snapshot using the original canonicalization-v1
// Action shape. It exists only to resolve persisted historical Plan references; new definitions
// must use New and the current typed safety contract.
func NewHistorical(definitions ...Definition) (*Catalog, error) {
	return newCatalog(definitions, true)
}

func newCatalog(definitions []Definition, historical bool) (*Catalog, error) {
	c := &Catalog{operations: make(map[Ref]OperationDefinition), actions: make(map[Ref]ActionDefinition), historical: historical}
	for _, definition := range definitions {
		var err error
		if historical {
			err = definition.validateHistorical()
		} else {
			err = definition.validate()
		}
		if err != nil {
			return nil, err
		}
		if definition.Action != nil {
			def := cloneAction(*definition.Action)
			key := Ref{ID: def.ID, Version: def.Version}
			if _, exists := c.actions[key]; exists {
				return nil, ErrAlreadyRegistered
			}
			c.actions[key] = def
			continue
		}
		def := cloneOperation(*definition.Operation)
		key := Ref{ID: def.ID, Version: def.Version}
		if _, exists := c.operations[key]; exists {
			return nil, ErrAlreadyRegistered
		}
		c.operations[key] = def
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// IsHistorical reports whether this immutable snapshot was constructed for legacy Plan lookup.
// Historical catalogs can resolve persisted references but must never normalize new Plans.
func (c *Catalog) IsHistorical() bool { return c != nil && c.historical }

func (c *Catalog) Action(ref Ref) (ActionDefinition, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	def, ok := c.actions[ref]
	if !ok {
		return ActionDefinition{}, ErrNotFound
	}
	return cloneAction(def), nil
}

// ActionFacts resolves the exact Operation and Action versions and returns immutable trusted facts.
// It deliberately does not evaluate grants, capabilities, policy, approvals or Kubernetes RBAC.
// ActionFactsForIDs resolves the latest trusted versions for the versionless authorization-grant contract.
// The catalog is immutable; an absent or ambiguous ID never falls back to a client-supplied definition.
func (c *Catalog) ActionFactsForIDs(operationID, actionID string) (ActionFacts, error) {
	if c == nil || operationID == "" || actionID == "" {
		return ActionFacts{}, ErrNotFound
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var opRef, actionRef Ref
	for ref := range c.operations {
		if ref.ID == operationID && ref.Version > opRef.Version {
			opRef = ref
		}
	}
	for ref := range c.actions {
		if ref.ID == actionID && ref.Version > actionRef.Version {
			actionRef = ref
		}
	}
	if opRef.ID == "" || actionRef.ID == "" {
		return ActionFacts{}, ErrNotFound
	}
	op := c.operations[opRef]
	found := false
	for _, ref := range op.ActionRefs {
		if ref == actionRef {
			found = true
			break
		}
	}
	if !found {
		return ActionFacts{}, ErrNotFound
	}
	action := cloneAction(c.actions[actionRef])
	return ActionFacts{
		Historical: c.historical, Operation: opRef, Action: actionRef,
		Execution: action.Execution, Risk: action.Risk, RequiredCapabilities: actionCapabilities(action),
		RequiredLocalPermissions: actionLocalPermissions(action), Targets: action.Targets,
		Approvals: action.Approvals, AutonomousApprovals: action.AutonomousApprovals, Budget: action.Budget, Audit: action.Audit,
	}, nil
}

func (c *Catalog) ActionFacts(operationRef, actionRef Ref) (ActionFacts, error) {
	op, err := c.Operation(operationRef)
	if err != nil {
		return ActionFacts{}, err
	}
	found := false
	for _, ref := range op.ActionRefs {
		if ref == actionRef {
			found = true
			break
		}
	}
	if !found {
		return ActionFacts{}, ErrNotFound
	}
	action, err := c.Action(actionRef)
	if err != nil {
		return ActionFacts{}, err
	}
	return ActionFacts{
		Historical:               c.historical,
		Operation:                operationRef,
		Action:                   actionRef,
		Execution:                action.Execution,
		Risk:                     action.Risk,
		RequiredCapabilities:     actionCapabilities(action),
		RequiredLocalPermissions: actionLocalPermissions(action),
		Targets:                  action.Targets,
		Approvals:                action.Approvals,
		AutonomousApprovals:      action.AutonomousApprovals,
		Budget:                   action.Budget,
		Audit:                    action.Audit,
	}, nil
}

func (c *Catalog) Operation(ref Ref) (OperationDefinition, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	def, ok := c.operations[ref]
	if !ok {
		return OperationDefinition{}, ErrNotFound
	}
	return cloneOperation(def), nil
}
func (c *Catalog) ValidateInput(ref Ref, input map[string]any) (map[string]any, error) {
	def, err := c.Action(ref)
	if err != nil {
		return nil, err
	}
	normalized, err := Normalize(def.InputSchema, input)
	if err != nil {
		return nil, err
	}
	if len(def.CrossFieldRules) > 0 {
		if err := validateCrossFieldInput(def.CrossFieldRules, normalized); err != nil {
			return nil, err
		}
	}
	return normalized, nil
}

func validateCrossFieldInput(rules []CrossFieldRule, input map[string]any) error {
	for _, rule := range rules {
		if rule.Type != CrossFieldRuleDelta {
			continue // validated at registration time
		}
		v1, ok1 := input[rule.Fields[0]]
		v2, ok2 := input[rule.Fields[1]]
		if !ok1 || !ok2 {
			continue // missing fields handled by schema validation
		}
		n1, ok1 := v1.(json.Number)
		n2, ok2 := v2.(json.Number)
		if !ok1 || !ok2 {
			return invalid("crossFieldRules: input values not normalized")
		}
		i1, err1 := n1.Int64()
		i2, err2 := n2.Int64()
		if err1 != nil || err2 != nil {
			return invalid("crossFieldRules: input values not integers")
		}
		delta, overflow := safeAbsDiff(i1, i2)
		if overflow {
			// True mathematical difference exceeds MaxInt64, therefore exceeds any valid MaxDelta.
			return invalid("crossFieldRules: delta exceeds maximum")
		}
		if delta > rule.MaxDelta {
			return invalid("crossFieldRules: delta exceeds maximum")
		}
	}
	return nil
}

// safeAbsDiff returns the absolute difference |a-b| without overflow.
// If the true mathematical difference exceeds MaxInt64, it returns (MaxInt64, true).
func safeAbsDiff(a, b int64) (int64, bool) {
	// Same sign (including zero): subtraction is safe, max difference is MaxInt64.
	if (a >= 0 && b >= 0) || (a < 0 && b < 0) {
		if a >= b {
			return a - b, false
		}
		return b - a, false
	}
	// Different signs: |a-b| = |a| + |b|, which can exceed MaxInt64.
	if a >= 0 { // a >= 0, b < 0
		if a > math.MaxInt64+b { // a + (-b) would overflow
			return math.MaxInt64, true
		}
		return a - b, false // a - b = a + (-b)
	}
	// a < 0, b >= 0
	if b > math.MaxInt64+a { // b + (-a) would overflow
		return math.MaxInt64, true
	}
	return b - a, false // b - a = b + (-a)
}

// Validate verifies cross-definition references after all trusted definitions have been registered.
func (c *Catalog) Validate() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, op := range c.operations {
		for _, ref := range op.ActionRefs {
			if _, ok := c.actions[ref]; !ok {
				return fmt.Errorf("%w: operation action reference", ErrNotFound)
			}
		}
	}
	for ref, action := range c.actions {
		if action.Recovery == nil || action.Recovery.Class != RecoveryCompensationAction {
			continue
		}
		if action.Recovery.CompensationAction == nil {
			return fmt.Errorf("%w: compensation action reference", ErrInvalid)
		}
		compensation := *action.Recovery.CompensationAction
		if compensation == ref {
			return fmt.Errorf("%w: self compensation reference", ErrInvalid)
		}
		target, ok := c.actions[compensation]
		if !ok {
			return fmt.Errorf("%w: compensation action reference", ErrNotFound)
		}
		if target.Execution != ExecutionMutating {
			return fmt.Errorf("%w: compensation action must be typed mutating action", ErrInvalid)
		}
	}
	if err := validateCompensationCycles(c.actions); err != nil {
		return err
	}
	return nil
}

// validateCompensationCycles rejects recursive recovery chains. Compensation is a separate typed
// Action, but a cycle would make the recovery contract impossible to reason about safely.
func validateCompensationCycles(actions map[Ref]ActionDefinition) error {
	const (
		unvisited uint8 = iota
		visiting
		visited
	)
	states := make(map[Ref]uint8, len(actions))
	var visit func(Ref) error
	visit = func(ref Ref) error {
		switch states[ref] {
		case visiting:
			return ErrInvalid
		case visited:
			return nil
		}
		states[ref] = visiting
		action := actions[ref]
		if action.Recovery != nil && action.Recovery.Class == RecoveryCompensationAction && action.Recovery.CompensationAction != nil {
			if err := visit(*action.Recovery.CompensationAction); err != nil {
				return err
			}
		}
		states[ref] = visited
		return nil
	}
	for ref := range actions {
		if err := visit(ref); err != nil {
			return err
		}
	}
	return nil
}

// Version hashes the canonical complete definition set. Definitions are sorted by kind, ID and version;
// encoding/json sorts map keys. The algorithm version is part of the hashed envelope.
func (c *Catalog) Version() (string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, op := range c.operations {
		for _, ref := range op.ActionRefs {
			if _, ok := c.actions[ref]; !ok {
				return "", fmt.Errorf("%w: operation action reference", ErrNotFound)
			}
		}
	}
	type entry struct {
		Kind       string `json:"kind"`
		Definition any    `json:"definition"`
	}
	entries := make([]entry, 0, len(c.actions)+len(c.operations))
	for _, def := range c.actions {
		entries = append(entries, entry{Kind: "action", Definition: def})
	}
	for _, def := range c.operations {
		entries = append(entries, entry{Kind: "operation", Definition: def})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		var a, b Ref
		if entries[i].Kind == "action" {
			x := entries[i].Definition.(ActionDefinition)
			y := entries[j].Definition.(ActionDefinition)
			a = Ref{x.ID, x.Version}
			b = Ref{y.ID, y.Version}
		} else {
			x := entries[i].Definition.(OperationDefinition)
			y := entries[j].Definition.(OperationDefinition)
			a = Ref{x.ID, x.Version}
			b = Ref{y.ID, y.Version}
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Version < b.Version
	})
	payload := struct {
		Algorithm   uint32  `json:"canonicalizationVersion"`
		Definitions []entry `json:"definitions"`
	}{CanonicalizationVersion, entries}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("actioncatalog: canonicalize: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// ExecutionAdapter always fails closed in Phase 3. Definitions are descriptive metadata, not permission to execute.
func (c *Catalog) ExecutionAdapter(Ref) (any, error) { return nil, ErrExecutionUnavailable }

func cloneOperation(in OperationDefinition) OperationDefinition {
	out := in
	out.ActionRefs = append([]Ref(nil), in.ActionRefs...)
	return out
}
func cloneAction(in ActionDefinition) ActionDefinition {
	out := in
	out.InputSchema = cloneSchema(in.InputSchema)
	if in.Targets != nil {
		targets := *in.Targets
		targets.AllowedKinds = append([]ResourceKind(nil), in.Targets.AllowedKinds...)
		sort.Slice(targets.AllowedKinds, func(i, j int) bool {
			a, b := targets.AllowedKinds[i], targets.AllowedKinds[j]
			if a.Group != b.Group {
				return a.Group < b.Group
			}
			if a.Version != b.Version {
				return a.Version < b.Version
			}
			if a.Kind != b.Kind {
				return a.Kind < b.Kind
			}
			if a.Resource != b.Resource {
				return a.Resource < b.Resource
			}
			return a.Scope < b.Scope
		})
		out.Targets = &targets
	}
	if in.Authorization != nil {
		authorization := *in.Authorization
		authorization.RequiredCapabilities = append([]CapabilityRequirement(nil), in.Authorization.RequiredCapabilities...)
		authorization.RequiredLocalPermissions = append([]string(nil), in.Authorization.RequiredLocalPermissions...)
		sort.Strings(authorization.RequiredLocalPermissions)
		sort.Slice(authorization.RequiredCapabilities, func(i, j int) bool {
			return authorization.RequiredCapabilities[i].ID < authorization.RequiredCapabilities[j].ID
		})
		out.Authorization = &authorization
	}
	out.Preconditions = cloneContractRefs(in.Preconditions)
	out.Postconditions = cloneContractRefs(in.Postconditions)
	if in.Approvals != nil {
		approvals := *in.Approvals
		approvals.AllowedApproverKinds = append([]string(nil), in.Approvals.AllowedApproverKinds...)
		sort.Strings(approvals.AllowedApproverKinds)
		approvals.RequiredScopes = append([]string(nil), in.Approvals.RequiredScopes...)
		sort.Strings(approvals.RequiredScopes)
		out.Approvals = &approvals
	}
	if in.AutonomousApprovals != nil {
		approvals := *in.AutonomousApprovals
		approvals.AllowedApproverKinds = append([]string(nil), in.AutonomousApprovals.AllowedApproverKinds...)
		sort.Strings(approvals.AllowedApproverKinds)
		approvals.RequiredScopes = append([]string(nil), in.AutonomousApprovals.RequiredScopes...)
		sort.Strings(approvals.RequiredScopes)
		out.AutonomousApprovals = &approvals
	}
	if in.Idempotency != nil {
		ref := *in.Idempotency
		out.Idempotency = &ref
	}
	if in.Verification != nil {
		ref := *in.Verification
		out.Verification = &ref
	}
	if in.Recovery != nil {
		recovery := *in.Recovery
		if in.Recovery.CompensationAction != nil {
			ref := *in.Recovery.CompensationAction
			recovery.CompensationAction = &ref
		}
		out.Recovery = &recovery
	}
	if in.Budget != nil {
		budget := *in.Budget
		out.Budget = &budget
	}
	if in.Audit != nil {
		audit := *in.Audit
		audit.Events = append([]string(nil), in.Audit.Events...)
		sort.Strings(audit.Events)
		out.Audit = &audit
	}
	if len(in.CrossFieldRules) > 0 {
		out.CrossFieldRules = append([]CrossFieldRule(nil), in.CrossFieldRules...)
		// Canonicalize fields order for Delta rules: the pair (a,b) and (b,a) are semantically
		// equivalent, so sort the two field names lexicographically before catalog digest computation.
		for i := range out.CrossFieldRules {
			if out.CrossFieldRules[i].Type == CrossFieldRuleDelta {
				if out.CrossFieldRules[i].Fields[0] > out.CrossFieldRules[i].Fields[1] {
					out.CrossFieldRules[i].Fields[0], out.CrossFieldRules[i].Fields[1] =
						out.CrossFieldRules[i].Fields[1], out.CrossFieldRules[i].Fields[0]
				}
			}
		}
		sort.Slice(out.CrossFieldRules, func(i, j int) bool {
			a, b := out.CrossFieldRules[i], out.CrossFieldRules[j]
			if a.Type != b.Type {
				return a.Type < b.Type
			}
			if a.Fields[0] != b.Fields[0] {
				return a.Fields[0] < b.Fields[0]
			}
			if a.Fields[1] != b.Fields[1] {
				return a.Fields[1] < b.Fields[1]
			}
			return a.MaxDelta < b.MaxDelta
		})
	}
	return out
}

func actionLocalPermissions(action ActionDefinition) []string {
	if action.Authorization == nil {
		return nil
	}
	return append([]string(nil), action.Authorization.RequiredLocalPermissions...)
}

func actionCapabilities(action ActionDefinition) []CapabilityRequirement {
	if action.Authorization == nil {
		return nil
	}
	return append([]CapabilityRequirement(nil), action.Authorization.RequiredCapabilities...)
}

func cloneContractRefs(in []ContractRef) []ContractRef {
	out := append([]ContractRef(nil), in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Version < out[j].Version
	})
	return out
}

// Registry is an immutable index of trusted catalog snapshots. Historical snapshots must be
// supplied by application code at startup; runtime registration and user-defined mutation are absent.
type Registry struct {
	catalogs map[string]*Catalog
}

func NewRegistry(catalogs ...*Catalog) (*Registry, error) {
	r := &Registry{catalogs: make(map[string]*Catalog, len(catalogs))}
	for _, catalog := range catalogs {
		if catalog == nil {
			return nil, ErrInvalid
		}
		if err := catalog.Validate(); err != nil {
			return nil, err
		}
		version, err := catalog.Version()
		if err != nil {
			return nil, err
		}
		// Identical canonical snapshots may be constructed independently; the digest is their identity.
		r.catalogs[version] = catalog
	}
	return r, nil
}

func (r *Registry) Resolve(version string) (*Catalog, error) {
	if r == nil {
		return nil, ErrCatalogVersionNotFound
	}
	catalog, ok := r.catalogs[version]
	if !ok {
		return nil, ErrCatalogVersionNotFound
	}
	return catalog, nil
}
func cloneSchema(in Schema) Schema {
	out := in
	if in.Properties != nil {
		out.Properties = make(map[string]Schema, len(in.Properties))
		for k, v := range in.Properties {
			out.Properties[k] = cloneSchema(v)
		}
	}
	out.Required = append([]string(nil), in.Required...)
	sort.Strings(out.Required)
	out.Enum = append([]string(nil), in.Enum...)
	sort.Strings(out.Enum)
	if in.Items != nil {
		item := cloneSchema(*in.Items)
		out.Items = &item
	}
	if in.MinLength != nil {
		v := *in.MinLength
		out.MinLength = &v
	}
	if in.MaxLength != nil {
		v := *in.MaxLength
		out.MaxLength = &v
	}
	if in.Minimum != nil {
		v := *in.Minimum
		out.Minimum = &v
	}
	if in.Maximum != nil {
		v := *in.Maximum
		out.Maximum = &v
	}
	if in.MinItems != nil {
		v := *in.MinItems
		out.MinItems = &v
	}
	if in.MaxItems != nil {
		v := *in.MaxItems
		out.MaxItems = &v
	}
	if in.HasDefault {
		out.Default = cloneValue(in.Default)
	}
	return out
}
func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = cloneValue(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = cloneValue(v)
		}
		return out
	default:
		return x
	}
}


// Definitions returns a detached, deterministically ordered copy of the trusted catalog.
// Callers may use it to render an editor, but the returned definitions are never accepted
// back as authority when a Plan is created: NormalizeOperation resolves them again here.
func (c *Catalog) Definitions() ([]OperationDefinition, []ActionDefinition) {
	if c == nil {
		return nil, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()

	operations := make([]OperationDefinition, 0, len(c.operations))
	for _, definition := range c.operations {
		operations = append(operations, cloneOperation(definition))
	}
	sort.Slice(operations, func(i, j int) bool {
		if operations[i].ID != operations[j].ID {
			return operations[i].ID < operations[j].ID
		}
		return operations[i].Version < operations[j].Version
	})

	actions := make([]ActionDefinition, 0, len(c.actions))
	for _, definition := range c.actions {
		actions = append(actions, cloneAction(definition))
	}
	sort.Slice(actions, func(i, j int) bool {
		if actions[i].ID != actions[j].ID {
			return actions[i].ID < actions[j].ID
		}
		return actions[i].Version < actions[j].Version
	})
	return operations, actions
}
