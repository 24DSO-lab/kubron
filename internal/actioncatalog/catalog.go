// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
)

const CanonicalizationVersion uint32 = 1

type Catalog struct {
	mu         sync.RWMutex
	operations map[Ref]OperationDefinition
	actions    map[Ref]ActionDefinition
}

func New() *Catalog {
	return &Catalog{operations: make(map[Ref]OperationDefinition), actions: make(map[Ref]ActionDefinition)}
}

// RegisterOperation and RegisterAction are trusted initialization APIs. Exact versions are immutable;
// registering a new version preserves every historical definition.
func (c *Catalog) RegisterOperation(def OperationDefinition) error {
	if err := (Definition{Operation: &def}).validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := Ref{ID: def.ID, Version: def.Version}
	if _, ok := c.operations[key]; ok {
		return ErrAlreadyRegistered
	}
	c.operations[key] = cloneOperation(def)
	return nil
}
func (c *Catalog) RegisterAction(def ActionDefinition) error {
	if err := (Definition{Action: &def}).validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := Ref{ID: def.ID, Version: def.Version}
	if _, ok := c.actions[key]; ok {
		return ErrAlreadyRegistered
	}
	c.actions[key] = cloneAction(def)
	return nil
}
func (c *Catalog) Action(ref Ref) (ActionDefinition, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	def, ok := c.actions[ref]
	if !ok {
		return ActionDefinition{}, ErrNotFound
	}
	return cloneAction(def), nil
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
	return Normalize(def.InputSchema, input)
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
	return out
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
	out.Enum = append([]string(nil), in.Enum...)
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
