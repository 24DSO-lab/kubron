// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	ErrInvalid              = errors.New("actioncatalog: invalid definition or input")
	ErrNotFound             = errors.New("actioncatalog: definition not found")
	ErrAlreadyRegistered    = errors.New("actioncatalog: definition already registered")
	ErrUnsupportedSchema    = errors.New("actioncatalog: unsupported schema version")
	ErrExecutionUnavailable = errors.New("actioncatalog: execution is unavailable")
)

const SupportedSchemaVersion uint32 = 1

type ExecutionClass string

const (
	ExecutionReadOnly ExecutionClass = "read-only"
	ExecutionPlanning ExecutionClass = "planning-only"
	ExecutionMutating ExecutionClass = "mutating"
)

// Risk dimensions are distinct domain types. Their vocabularies remain opaque identifiers:
// ADR-0043 requires risk class, impact and blast-radius metadata but does not define finite
// enumerations. Validation therefore enforces canonical token syntax without inventing policy values.
type RiskLevel string
type RiskImpact string
type RiskBlastRadius string

type Risk struct {
	Score       uint8          `json:"score"`
	Level       RiskLevel      `json:"level"`
	Impact      RiskImpact     `json:"impact"`
	BlastRadius RiskBlastRadius `json:"blastRadius"`
}

type ValueType string

const (
	TypeObject  ValueType = "object"
	TypeString  ValueType = "string"
	TypeInteger ValueType = "integer"
	TypeNumber  ValueType = "number"
	TypeBoolean ValueType = "boolean"
	TypeArray   ValueType = "array"
)

type Schema struct {
	Version              uint32            `json:"version"`
	Type                 ValueType         `json:"type"`
	Properties           map[string]Schema `json:"properties,omitempty"`
	Required             []string          `json:"required,omitempty"`
	Items                *Schema           `json:"items,omitempty"`
	Enum                 []string          `json:"enum,omitempty"`
	Default              any               `json:"default,omitempty"`
	HasDefault           bool              `json:"hasDefault,omitempty"`
	MinLength            *uint32           `json:"minLength,omitempty"`
	MaxLength            *uint32           `json:"maxLength,omitempty"`
	Minimum              *int64            `json:"minimum,omitempty"`
	Maximum              *int64            `json:"maximum,omitempty"`
	MinItems             *uint32           `json:"minItems,omitempty"`
	MaxItems             *uint32           `json:"maxItems,omitempty"`
	AdditionalProperties bool              `json:"additionalProperties,omitempty"`
}

type ActionDefinition struct {
	ID          string         `json:"id"`
	Version     uint64         `json:"version"`
	Execution   ExecutionClass `json:"executionClass"`
	Risk        Risk           `json:"risk"`
	InputSchema Schema         `json:"inputSchema"`
}

type OperationDefinition struct {
	ID         string `json:"id"`
	Version    uint64 `json:"version"`
	ActionRefs []Ref  `json:"actions"`
}

type Ref struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}
type Definition struct {
	Operation *OperationDefinition `json:"operation,omitempty"`
	Action    *ActionDefinition    `json:"action,omitempty"`
}

func (d Definition) validate() error {
	if (d.Operation == nil) == (d.Action == nil) {
		return invalid("definition")
	}
	if d.Operation != nil {
		if !validID(d.Operation.ID) || d.Operation.Version == 0 || len(d.Operation.ActionRefs) == 0 {
			return invalid("operation")
		}
		seen := map[Ref]bool{}
		for _, ref := range d.Operation.ActionRefs {
			if !validID(ref.ID) || ref.Version == 0 || seen[ref] {
				return invalid("operation.actions")
			}
			seen[ref] = true
		}
		return nil
	}
	a := d.Action
	if !validID(a.ID) || a.Version == 0 {
		return invalid("action.identity")
	}
	switch a.Execution {
	case ExecutionReadOnly, ExecutionPlanning, ExecutionMutating:
	default:
		return invalid("action.executionClass")
	}
	if a.Risk.Score > 100 ||
		!validRiskToken(string(a.Risk.Level)) ||
		!validRiskToken(string(a.Risk.Impact)) ||
		!validRiskToken(string(a.Risk.BlastRadius)) {
		return invalid("action.risk")
	}
	return validateSchema(a.InputSchema, true)
}

func validateSchema(s Schema, root bool) error {
	if s.Version != SupportedSchemaVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedSchema, s.Version)
	}
	// Additional properties are never supported by the typed schema contract. Reject the flag
	// at every nesting level rather than silently ignoring it for scalar/array schemas.
	if s.AdditionalProperties {
		return invalid("schema.additionalProperties")
	}
	// A default must be explicitly enabled; otherwise a populated Default would be silently omitted
	// from normalization and from the catalog digest's effective input semantics.
	if !s.HasDefault && s.Default != nil {
		return invalid("schema.default")
	}
	switch s.Type {
	case TypeObject:
		if s.Items != nil || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil {
			return invalid("schema.object")
		}
		for name, child := range s.Properties {
			if !validID(name) {
				return invalid("schema.properties")
			}
			if err := validateSchema(child, false); err != nil {
				return err
			}
		}
		seen := map[string]bool{}
		for _, name := range s.Required {
			if _, ok := s.Properties[name]; !ok || seen[name] {
				return invalid("schema.required")
			}
			seen[name] = true
		}
	case TypeString:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.string")
		}
		if s.MinLength != nil && s.MaxLength != nil && *s.MinLength > *s.MaxLength {
			return invalid("schema.length")
		}
		if len(s.Enum) > 0 {
			seen := map[string]bool{}
			for _, v := range s.Enum {
				if seen[v] {
					return invalid("schema.enum")
				}
				seen[v] = true
			}
		}
	case TypeInteger, TypeNumber:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.number")
		}
		if s.Minimum != nil && s.Maximum != nil && *s.Minimum > *s.Maximum {
			return invalid("schema.range")
		}
	case TypeBoolean:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.boolean")
		}
	case TypeArray:
		if s.Items == nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil {
			return invalid("schema.array")
		}
		if s.MinItems != nil && s.MaxItems != nil && *s.MinItems > *s.MaxItems {
			return invalid("schema.items")
		}
		if err := validateSchema(*s.Items, false); err != nil {
			return err
		}
	default:
		return invalid("schema.type")
	}
	if s.HasDefault {
		if _, err := normalizeValue(s, s.Default, "default"); err != nil {
			return err
		}
	}
	if root && s.Type != TypeObject {
		return invalid("schema.root")
	}
	return nil
}

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+=-]{0,127}$`)
	riskPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	ErrInvalid              = errors.New("actioncatalog: invalid definition or input")
	ErrNotFound             = errors.New("actioncatalog: definition not found")
	ErrAlreadyRegistered    = errors.New("actioncatalog: definition already registered")
	ErrUnsupportedSchema    = errors.New("actioncatalog: unsupported schema version")
	ErrExecutionUnavailable = errors.New("actioncatalog: execution is unavailable")
)

const SupportedSchemaVersion uint32 = 1

type ExecutionClass string

const (
	ExecutionReadOnly ExecutionClass = "read-only"
	ExecutionPlanning ExecutionClass = "planning-only"
	ExecutionMutating ExecutionClass = "mutating"
)

// Risk dimensions are distinct domain types. Their vocabularies remain opaque identifiers:
// ADR-0043 requires risk class, impact and blast-radius metadata but does not define finite
// enumerations. Validation therefore enforces canonical token syntax without inventing policy values.
type RiskLevel string
type RiskImpact string
type RiskBlastRadius string

type Risk struct {
	Score       uint8          `json:"score"`
	Level       RiskLevel      `json:"level"`
	Impact      RiskImpact     `json:"impact"`
	BlastRadius RiskBlastRadius `json:"blastRadius"`
}

type ValueType string

const (
	TypeObject  ValueType = "object"
	TypeString  ValueType = "string"
	TypeInteger ValueType = "integer"
	TypeNumber  ValueType = "number"
	TypeBoolean ValueType = "boolean"
	TypeArray   ValueType = "array"
)

type Schema struct {
	Version              uint32            `json:"version"`
	Type                 ValueType         `json:"type"`
	Properties           map[string]Schema `json:"properties,omitempty"`
	Required             []string          `json:"required,omitempty"`
	Items                *Schema           `json:"items,omitempty"`
	Enum                 []string          `json:"enum,omitempty"`
	Default              any               `json:"default,omitempty"`
	HasDefault           bool              `json:"hasDefault,omitempty"`
	MinLength            *uint32           `json:"minLength,omitempty"`
	MaxLength            *uint32           `json:"maxLength,omitempty"`
	Minimum              *int64            `json:"minimum,omitempty"`
	Maximum              *int64            `json:"maximum,omitempty"`
	MinItems             *uint32           `json:"minItems,omitempty"`
	MaxItems             *uint32           `json:"maxItems,omitempty"`
	AdditionalProperties bool              `json:"additionalProperties,omitempty"`
}

type ActionDefinition struct {
	ID          string         `json:"id"`
	Version     uint64         `json:"version"`
	Execution   ExecutionClass `json:"executionClass"`
	Risk        Risk           `json:"risk"`
	InputSchema Schema         `json:"inputSchema"`
}

type OperationDefinition struct {
	ID         string `json:"id"`
	Version    uint64 `json:"version"`
	ActionRefs []Ref  `json:"actions"`
}

type Ref struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}
type Definition struct {
	Operation *OperationDefinition `json:"operation,omitempty"`
	Action    *ActionDefinition    `json:"action,omitempty"`
}

func (d Definition) validate() error {
	if (d.Operation == nil) == (d.Action == nil) {
		return invalid("definition")
	}
	if d.Operation != nil {
		if !validID(d.Operation.ID) || d.Operation.Version == 0 || len(d.Operation.ActionRefs) == 0 {
			return invalid("operation")
		}
		seen := map[Ref]bool{}
		for _, ref := range d.Operation.ActionRefs {
			if !validID(ref.ID) || ref.Version == 0 || seen[ref] {
				return invalid("operation.actions")
			}
			seen[ref] = true
		}
		return nil
	}
	a := d.Action
	if !validID(a.ID) || a.Version == 0 {
		return invalid("action.identity")
	}
	switch a.Execution {
	case ExecutionReadOnly, ExecutionPlanning, ExecutionMutating:
	default:
		return invalid("action.executionClass")
	}
	if a.Risk.Score > 100 ||
		!validRiskToken(string(a.Risk.Level)) ||
		!validRiskToken(string(a.Risk.Impact)) ||
		!validRiskToken(string(a.Risk.BlastRadius)) {
		return invalid("action.risk")
	}
	return validateSchema(a.InputSchema, true)
}

func validateSchema(s Schema, root bool) error {
	if s.Version != SupportedSchemaVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedSchema, s.Version)
	}
	// Additional properties are never supported by the typed schema contract. Reject the flag
	// at every nesting level rather than silently ignoring it for scalar/array schemas.
	if s.AdditionalProperties {
		return invalid("schema.additionalProperties")
	}
	// A default must be explicitly enabled; otherwise a populated Default would be silently omitted
	// from normalization and from the catalog digest's effective input semantics.
	if !s.HasDefault && s.Default != nil {
		return invalid("schema.default")
	}
	switch s.Type {
	case TypeObject:
		if s.Items != nil || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil {
			return invalid("schema.object")
		}
		for name, child := range s.Properties {
			if !validID(name) {
				return invalid("schema.properties")
			}
			if err := validateSchema(child, false); err != nil {
				return err
			}
		}
		seen := map[string]bool{}
		for _, name := range s.Required {
			if _, ok := s.Properties[name]; !ok || seen[name] {
				return invalid("schema.required")
			}
			seen[name] = true
		}
	case TypeString:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.string")
		}
		if s.MinLength != nil && s.MaxLength != nil && *s.MinLength > *s.MaxLength {
			return invalid("schema.length")
		}
		if len(s.Enum) > 0 {
			seen := map[string]bool{}
			for _, v := range s.Enum {
				if seen[v] {
					return invalid("schema.enum")
				}
				seen[v] = true
			}
		}
	case TypeInteger, TypeNumber:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.number")
		}
		if s.Minimum != nil && s.Maximum != nil && *s.Minimum > *s.Maximum {
			return invalid("schema.range")
		}
	case TypeBoolean:
		if s.Items != nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
			return invalid("schema.boolean")
		}
	case TypeArray:
		if s.Items == nil || len(s.Properties) > 0 || len(s.Required) > 0 || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil {
			return invalid("schema.array")
		}
		if s.MinItems != nil && s.MaxItems != nil && *s.MinItems > *s.MaxItems {
			return invalid("schema.items")
		}
		if err := validateSchema(*s.Items, false); err != nil {
			return err
		}
	default:
		return invalid("schema.type")
	}
	if s.HasDefault {
		if _, err := normalizeValue(s, s.Default, "default"); err != nil {
			return err
		}
	}
	if root && s.Type != TypeObject {
		return invalid("schema.root")
	}
	return nil
}

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+=-]{0,127}$`)
	riskPattern = regexp.MustCompile()
)

func validID(s string) bool { return idPattern.MatchString(s) }

// validRiskToken validates the stable, locale-independent token form without constraining
// the taxonomy to values not enumerated by the accepted ADRs.
func validRiskToken(s string) bool { return len(s) <= 64 && riskPattern.MatchString(s) }

func invalid(field string) error { return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimSpace(field)) }
