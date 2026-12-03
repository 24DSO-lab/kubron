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
	Score       uint8           `json:"score"`
	Level       RiskLevel       `json:"level"`
	Impact      RiskImpact      `json:"impact"`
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

// ResourceScope describes the Kubernetes target granularity an Action accepts.
type ResourceScope string

const (
	ResourceScopeCluster   ResourceScope = "cluster"
	ResourceScopeNamespace ResourceScope = "namespace"
	ResourceScopeResource  ResourceScope = "resource"
	ResourceScopeObject    ResourceScope = "object"
)

type ResourceKind struct {
	Group   string        `json:"group"`
	Version string        `json:"version"`
	Kind    string        `json:"kind"`
	Scope   ResourceScope `json:"scope"`
}

type TargetConstraints struct {
	Scope                  ResourceScope `json:"scope"`
	AllowedKinds           []ResourceKind `json:"allowedKinds,omitempty"`
	RequireUID             bool           `json:"requireUID,omitempty"`
	RequireResourceVersion bool           `json:"requireResourceVersion,omitempty"`
}

type CapabilityRequirement struct {
	ID string `json:"id"`
}

// AuthorizationRequirements deliberately contains no app-RBAC permission names.
// Kubron grants continue to authorize the exact OperationID + ActionID pair (ADR-0037);
// capability identifiers are descriptive catalog requirements pending a trusted resolver.
type AuthorizationRequirements struct {
	RequiredCapabilities []CapabilityRequirement `json:"requiredCapabilities,omitempty"`
}

type ContractRef struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

type RetryClass string

const (
	RetryNever                 RetryClass = "never"
	RetryAfterReconciliation RetryClass = "after-reconciliation"
)

type RecoveryClass string

const (
	RecoveryManualReconciliation RecoveryClass = "manual-reconciliation"
	RecoveryCompensationAction   RecoveryClass = "compensation-action"
)

type RecoveryContract struct {
	Class             RecoveryClass `json:"class"`
	Reconciliation    ContractRef   `json:"reconciliation"`
	CompensationAction *Ref          `json:"compensationAction,omitempty"`
}

type ApprovalRequirements struct {
	Quorum                               uint16   `json:"quorum,omitempty"`
	RequireApproverDistinctFromInitiator bool     `json:"requireApproverDistinctFromInitiator,omitempty"`
	RequireDistinctApprovers             bool     `json:"requireDistinctApprovers,omitempty"`
	AllowedApproverKinds                 []string `json:"allowedApproverKinds,omitempty"`
	RequiredScopes                       []string `json:"requiredScopes,omitempty"`
}

type ExecutionBudget struct {
	TimeoutMillis uint32 `json:"timeoutMillis,omitempty"`
	MaxTargets    uint32 `json:"maxTargets,omitempty"`
	MaxRequests   uint32 `json:"maxRequests,omitempty"`
}

type AuditRequirements struct {
	Critical bool     `json:"critical,omitempty"`
	Events   []string `json:"events,omitempty"`
}

type ActionDefinition struct {
	ID          string         `json:"id"`
	Version     uint64         `json:"version"`
	Execution   ExecutionClass `json:"executionClass"`
	Risk        Risk           `json:"risk"`
	InputSchema   Schema                    `json:"inputSchema"`
	Targets       TargetConstraints         `json:"targets"`
	Authorization AuthorizationRequirements `json:"authorization"`
	Preconditions []ContractRef             `json:"preconditions,omitempty"`
	Postconditions []ContractRef            `json:"postconditions,omitempty"`
	Approvals     ApprovalRequirements      `json:"approvals,omitempty"`
	Retry         RetryClass                `json:"retry,omitempty"`
	Idempotency  ContractRef               `json:"idempotency,omitempty"`
	Verification ContractRef               `json:"verification,omitempty"`
	Recovery     RecoveryContract          `json:"recovery,omitempty"`
	Budget        ExecutionBudget           `json:"budget,omitempty"`
	Audit         AuditRequirements         `json:"audit,omitempty"`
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
	if err := validateTargets(a.Targets); err != nil {
		return err
	}
	if err := validateAuthorization(a.Authorization); err != nil {
		return err
	}
	if err := validateContractRefs(a.Preconditions, "action.preconditions"); err != nil {
		return err
	}
	if err := validateContractRefs(a.Postconditions, "action.postconditions"); err != nil {
		return err
	}
	if err := validateApprovals(a.Approvals); err != nil {
		return err
	}
	if err := validateSchema(a.InputSchema, true); err != nil {
		return err
	}
	if a.Execution == ExecutionMutating {
		if len(a.Preconditions) == 0 || len(a.Postconditions) == 0 ||
			!validContractRef(a.Idempotency) || !validContractRef(a.Verification) || !validContractRef(a.Recovery.Reconciliation) ||
			(a.Retry != RetryNever && a.Retry != RetryAfterReconciliation) ||
			a.Budget.TimeoutMillis == 0 || a.Budget.MaxTargets == 0 || a.Budget.MaxRequests == 0 ||
			!a.Audit.Critical {
			return invalid("action.mutating_contract")
		}
		switch a.Recovery.Class {
		case RecoveryManualReconciliation:
			if a.Recovery.CompensationAction != nil {
				return invalid("action.recovery")
			}
		case RecoveryCompensationAction:
			if a.Recovery.CompensationAction == nil || !validID(a.Recovery.CompensationAction.ID) || a.Recovery.CompensationAction.Version == 0 {
				return invalid("action.recovery")
			}
		default:
			return invalid("action.recovery")
		}
	} else if a.Retry != "" || a.Idempotency.ID != "" || a.Recovery.Class != "" || a.Recovery.CompensationAction != nil {
		return invalid("action.non_mutating_contract")
	}
	if len(a.Audit.Events) > 128 {
		return invalid("action.audit.events")
	}
	seenEvents := map[string]bool{}
	for _, event := range a.Audit.Events {
		if !validID(event) || seenEvents[event] {
			return invalid("action.audit.events")
		}
		seenEvents[event] = true
	}
	return nil
}

func validateTargets(t TargetConstraints) error {
	switch t.Scope {
	case ResourceScopeCluster, ResourceScopeNamespace:
		if len(t.AllowedKinds) != 0 || t.RequireUID || t.RequireResourceVersion {
			return invalid("action.targets")
		}
	case ResourceScopeResource:
		if len(t.AllowedKinds) == 0 || t.RequireUID || t.RequireResourceVersion {
			return invalid("action.targets")
		}
	case ResourceScopeObject:
		if len(t.AllowedKinds) == 0 || !t.RequireUID {
			return invalid("action.targets")
		}
	default:
		return invalid("action.targets.scope")
	}
	seen := map[ResourceKind]bool{}
	for _, k := range t.AllowedKinds {
		if !validAPIToken(k.Version) || !validKubernetesKind(k.Kind) ||
			(k.Group != "" && !validAPIToken(k.Group)) {
			return invalid("action.targets.kind")
		}
		if k.Scope != ResourceScopeNamespace && k.Scope != ResourceScopeCluster {
			return invalid("action.targets.kind.scope")
		}
		if seen[k] {
			return invalid("action.targets.duplicate_kind")
		}
		seen[k] = true
	}
	return nil
}

func validateAuthorization(a AuthorizationRequirements) error {
	if len(a.RequiredCapabilities) > 128 {
		return invalid("action.authorization.capabilities")
	}
	seen := map[string]bool{}
	for _, c := range a.RequiredCapabilities {
		if !validID(c.ID) || seen[c.ID] {
			return invalid("action.authorization.capabilities")
		}
		seen[c.ID] = true
	}
	return nil
}

func validContractRef(r ContractRef) bool { return validID(r.ID) && r.Version > 0 }

func validateContractRefs(refs []ContractRef, field string) error {
	seen := map[ContractRef]bool{}
	for _, r := range refs {
		if !validContractRef(r) || seen[r] {
			return invalid(field)
		}
		seen[r] = true
	}
	return nil
}

func validateApprovals(a ApprovalRequirements) error {
	if a.Quorum > 100 {
		return invalid("action.approvals.quorum")
	}
	seenKinds := map[string]bool{}
	for _, kind := range a.AllowedApproverKinds {
		if !validID(kind) || seenKinds[kind] {
			return invalid("action.approvals.approver_kinds")
		}
		seenKinds[kind] = true
	}
	seenScopes := map[string]bool{}
	for _, scope := range a.RequiredScopes {
		if !validID(scope) || seenScopes[scope] {
			return invalid("action.approvals.scopes")
		}
		seenScopes[scope] = true
	}
	return nil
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
		if s.Items != nil || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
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
	riskPattern = regexp.MustCompile("^[a-z][a-z0-9]*([_-][a-z0-9]+)*$")
)

var apiTokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}// Copyright 2026 The Kubron Authors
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
	Score       uint8           `json:"score"`
	Level       RiskLevel       `json:"level"`
	Impact      RiskImpact      `json:"impact"`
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

// ResourceScope describes the Kubernetes target granularity an Action accepts.
type ResourceScope string

const (
	ResourceScopeCluster   ResourceScope = "cluster"
	ResourceScopeNamespace ResourceScope = "namespace"
	ResourceScopeResource  ResourceScope = "resource"
	ResourceScopeObject    ResourceScope = "object"
)

type ResourceKind struct {
	Group   string        `json:"group"`
	Version string        `json:"version"`
	Kind    string        `json:"kind"`
	Scope   ResourceScope `json:"scope"`
}

type TargetConstraints struct {
	Scope                  ResourceScope `json:"scope"`
	AllowedKinds           []ResourceKind `json:"allowedKinds,omitempty"`
	RequireUID             bool           `json:"requireUID,omitempty"`
	RequireResourceVersion bool           `json:"requireResourceVersion,omitempty"`
}

type CapabilityRequirement struct {
	ID string `json:"id"`
}

// AuthorizationRequirements deliberately contains no app-RBAC permission names.
// Kubron grants continue to authorize the exact OperationID + ActionID pair (ADR-0037);
// capability identifiers are descriptive catalog requirements pending a trusted resolver.
type AuthorizationRequirements struct {
	RequiredCapabilities []CapabilityRequirement `json:"requiredCapabilities,omitempty"`
}

type ContractRef struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

type RetryClass string

const (
	RetryNever                 RetryClass = "never"
	RetryAfterReconciliation RetryClass = "after-reconciliation"
)

type RecoveryClass string

const (
	RecoveryManualReconciliation RecoveryClass = "manual-reconciliation"
	RecoveryCompensationAction   RecoveryClass = "compensation-action"
)

type RecoveryContract struct {
	Class             RecoveryClass `json:"class"`
	Reconciliation    ContractRef   `json:"reconciliation"`
	CompensationAction *Ref          `json:"compensationAction,omitempty"`
}

type ApprovalRequirements struct {
	Quorum                               uint16   `json:"quorum,omitempty"`
	RequireApproverDistinctFromInitiator bool     `json:"requireApproverDistinctFromInitiator,omitempty"`
	RequireDistinctApprovers             bool     `json:"requireDistinctApprovers,omitempty"`
	AllowedApproverKinds                 []string `json:"allowedApproverKinds,omitempty"`
	RequiredScopes                       []string `json:"requiredScopes,omitempty"`
}

type ExecutionBudget struct {
	TimeoutMillis uint32 `json:"timeoutMillis,omitempty"`
	MaxTargets    uint32 `json:"maxTargets,omitempty"`
	MaxRequests   uint32 `json:"maxRequests,omitempty"`
}

type AuditRequirements struct {
	Critical bool     `json:"critical,omitempty"`
	Events   []string `json:"events,omitempty"`
}

type ActionDefinition struct {
	ID          string         `json:"id"`
	Version     uint64         `json:"version"`
	Execution   ExecutionClass `json:"executionClass"`
	Risk        Risk           `json:"risk"`
	InputSchema   Schema                    `json:"inputSchema"`
	Targets       TargetConstraints         `json:"targets"`
	Authorization AuthorizationRequirements `json:"authorization"`
	Preconditions []ContractRef             `json:"preconditions,omitempty"`
	Postconditions []ContractRef            `json:"postconditions,omitempty"`
	Approvals     ApprovalRequirements      `json:"approvals,omitempty"`
	Retry         RetryClass                `json:"retry,omitempty"`
	Idempotency  ContractRef               `json:"idempotency,omitempty"`
	Verification ContractRef               `json:"verification,omitempty"`
	Recovery     RecoveryContract          `json:"recovery,omitempty"`
	Budget        ExecutionBudget           `json:"budget,omitempty"`
	Audit         AuditRequirements         `json:"audit,omitempty"`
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
	if err := validateTargets(a.Targets); err != nil {
		return err
	}
	if err := validateAuthorization(a.Authorization); err != nil {
		return err
	}
	if err := validateContractRefs(a.Preconditions, "action.preconditions"); err != nil {
		return err
	}
	if err := validateContractRefs(a.Postconditions, "action.postconditions"); err != nil {
		return err
	}
	if err := validateApprovals(a.Approvals); err != nil {
		return err
	}
	if err := validateSchema(a.InputSchema, true); err != nil {
		return err
	}
	if a.Execution == ExecutionMutating {
		if len(a.Preconditions) == 0 || len(a.Postconditions) == 0 ||
			!validContractRef(a.Idempotency) || !validContractRef(a.Verification) || !validContractRef(a.Recovery.Reconciliation) ||
			(a.Retry != RetryNever && a.Retry != RetryAfterReconciliation) ||
			a.Budget.TimeoutMillis == 0 || a.Budget.MaxTargets == 0 || a.Budget.MaxRequests == 0 ||
			!a.Audit.Critical {
			return invalid("action.mutating_contract")
		}
		switch a.Recovery.Class {
		case RecoveryManualReconciliation:
			if a.Recovery.CompensationAction != nil {
				return invalid("action.recovery")
			}
		case RecoveryCompensationAction:
			if a.Recovery.CompensationAction == nil || !validID(a.Recovery.CompensationAction.ID) || a.Recovery.CompensationAction.Version == 0 {
				return invalid("action.recovery")
			}
		default:
			return invalid("action.recovery")
		}
	}
	for _, event := range a.Audit.Events {
		if !validID(event) {
			return invalid("action.audit.events")
		}
	}
	return nil
}

func validateTargets(t TargetConstraints) error {
	switch t.Scope {
	case ResourceScopeCluster, ResourceScopeNamespace:
		if len(t.AllowedKinds) != 0 || t.RequireUID || t.RequireResourceVersion {
			return invalid("action.targets")
		}
	case ResourceScopeResource:
		if len(t.AllowedKinds) == 0 || t.RequireUID {
			return invalid("action.targets")
		}
	case ResourceScopeObject:
		if len(t.AllowedKinds) == 0 || !t.RequireUID {
			return invalid("action.targets")
		}
	default:
		return invalid("action.targets.scope")
	}
	seen := map[ResourceKind]bool{}
	for _, k := range t.AllowedKinds {
		if !validAPIToken(k.Version) || !validKubernetesKind(k.Kind) ||
			(k.Group != "" && !validAPIToken(k.Group)) {
			return invalid("action.targets.kind")
		}
		if k.Scope != ResourceScopeNamespace && k.Scope != ResourceScopeCluster {
			return invalid("action.targets.kind.scope")
		}
		if seen[k] {
			return invalid("action.targets.duplicate_kind")
		}
		seen[k] = true
	}
	return nil
}

func validateAuthorization(a AuthorizationRequirements) error {
	if len(a.RequiredCapabilities) > 128 {
		return invalid("action.authorization.capabilities")
	}
	seen := map[string]bool{}
	for _, c := range a.RequiredCapabilities {
		if !validID(c.ID) || seen[c.ID] {
			return invalid("action.authorization.capabilities")
		}
		seen[c.ID] = true
	}
	return nil
}

func validContractRef(r ContractRef) bool { return validID(r.ID) && r.Version > 0 }

func validateContractRefs(refs []ContractRef, field string) error {
	seen := map[ContractRef]bool{}
	for _, r := range refs {
		if !validContractRef(r) || seen[r] {
			return invalid(field)
		}
		seen[r] = true
	}
	return nil
}

func validateApprovals(a ApprovalRequirements) error {
	if a.Quorum > 100 {
		return invalid("action.approvals.quorum")
	}
	seenKinds := map[string]bool{}
	for _, kind := range a.AllowedApproverKinds {
		if !validID(kind) || seenKinds[kind] {
			return invalid("action.approvals.approver_kinds")
		}
		seenKinds[kind] = true
	}
	seenScopes := map[string]bool{}
	for _, scope := range a.RequiredScopes {
		if !validID(scope) || seenScopes[scope] {
			return invalid("action.approvals.scopes")
		}
		seenScopes[scope] = true
	}
	return nil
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
		if s.Items != nil || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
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
	riskPattern = regexp.MustCompile("^[a-z][a-z0-9]*([_-][a-z0-9]+)*$")
)

)
var kindPattern = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}// Copyright 2026 The Kubron Authors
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
	Score       uint8           `json:"score"`
	Level       RiskLevel       `json:"level"`
	Impact      RiskImpact      `json:"impact"`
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

// ResourceScope describes the Kubernetes target granularity an Action accepts.
type ResourceScope string

const (
	ResourceScopeCluster   ResourceScope = "cluster"
	ResourceScopeNamespace ResourceScope = "namespace"
	ResourceScopeResource  ResourceScope = "resource"
	ResourceScopeObject    ResourceScope = "object"
)

type ResourceKind struct {
	Group   string        `json:"group"`
	Version string        `json:"version"`
	Kind    string        `json:"kind"`
	Scope   ResourceScope `json:"scope"`
}

type TargetConstraints struct {
	Scope                  ResourceScope `json:"scope"`
	AllowedKinds           []ResourceKind `json:"allowedKinds,omitempty"`
	RequireUID             bool           `json:"requireUID,omitempty"`
	RequireResourceVersion bool           `json:"requireResourceVersion,omitempty"`
}

type CapabilityRequirement struct {
	ID string `json:"id"`
}

// AuthorizationRequirements deliberately contains no app-RBAC permission names.
// Kubron grants continue to authorize the exact OperationID + ActionID pair (ADR-0037);
// capability identifiers are descriptive catalog requirements pending a trusted resolver.
type AuthorizationRequirements struct {
	RequiredCapabilities []CapabilityRequirement `json:"requiredCapabilities,omitempty"`
}

type ContractRef struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

type RetryClass string

const (
	RetryNever                 RetryClass = "never"
	RetryAfterReconciliation RetryClass = "after-reconciliation"
)

type RecoveryClass string

const (
	RecoveryManualReconciliation RecoveryClass = "manual-reconciliation"
	RecoveryCompensationAction   RecoveryClass = "compensation-action"
)

type RecoveryContract struct {
	Class             RecoveryClass `json:"class"`
	Reconciliation    ContractRef   `json:"reconciliation"`
	CompensationAction *Ref          `json:"compensationAction,omitempty"`
}

type ApprovalRequirements struct {
	Quorum                               uint16   `json:"quorum,omitempty"`
	RequireApproverDistinctFromInitiator bool     `json:"requireApproverDistinctFromInitiator,omitempty"`
	RequireDistinctApprovers             bool     `json:"requireDistinctApprovers,omitempty"`
	AllowedApproverKinds                 []string `json:"allowedApproverKinds,omitempty"`
	RequiredScopes                       []string `json:"requiredScopes,omitempty"`
}

type ExecutionBudget struct {
	TimeoutMillis uint32 `json:"timeoutMillis,omitempty"`
	MaxTargets    uint32 `json:"maxTargets,omitempty"`
	MaxRequests   uint32 `json:"maxRequests,omitempty"`
}

type AuditRequirements struct {
	Critical bool     `json:"critical,omitempty"`
	Events   []string `json:"events,omitempty"`
}

type ActionDefinition struct {
	ID          string         `json:"id"`
	Version     uint64         `json:"version"`
	Execution   ExecutionClass `json:"executionClass"`
	Risk        Risk           `json:"risk"`
	InputSchema   Schema                    `json:"inputSchema"`
	Targets       TargetConstraints         `json:"targets"`
	Authorization AuthorizationRequirements `json:"authorization"`
	Preconditions []ContractRef             `json:"preconditions,omitempty"`
	Postconditions []ContractRef            `json:"postconditions,omitempty"`
	Approvals     ApprovalRequirements      `json:"approvals,omitempty"`
	Retry         RetryClass                `json:"retry,omitempty"`
	Idempotency  ContractRef               `json:"idempotency,omitempty"`
	Verification ContractRef               `json:"verification,omitempty"`
	Recovery     RecoveryContract          `json:"recovery,omitempty"`
	Budget        ExecutionBudget           `json:"budget,omitempty"`
	Audit         AuditRequirements         `json:"audit,omitempty"`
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
	if err := validateTargets(a.Targets); err != nil {
		return err
	}
	if err := validateAuthorization(a.Authorization); err != nil {
		return err
	}
	if err := validateContractRefs(a.Preconditions, "action.preconditions"); err != nil {
		return err
	}
	if err := validateContractRefs(a.Postconditions, "action.postconditions"); err != nil {
		return err
	}
	if err := validateApprovals(a.Approvals); err != nil {
		return err
	}
	if err := validateSchema(a.InputSchema, true); err != nil {
		return err
	}
	if a.Execution == ExecutionMutating {
		if len(a.Preconditions) == 0 || len(a.Postconditions) == 0 ||
			!validContractRef(a.Idempotency) || !validContractRef(a.Verification) || !validContractRef(a.Recovery.Reconciliation) ||
			(a.Retry != RetryNever && a.Retry != RetryAfterReconciliation) ||
			a.Budget.TimeoutMillis == 0 || a.Budget.MaxTargets == 0 || a.Budget.MaxRequests == 0 ||
			!a.Audit.Critical {
			return invalid("action.mutating_contract")
		}
		switch a.Recovery.Class {
		case RecoveryManualReconciliation:
			if a.Recovery.CompensationAction != nil {
				return invalid("action.recovery")
			}
		case RecoveryCompensationAction:
			if a.Recovery.CompensationAction == nil || !validID(a.Recovery.CompensationAction.ID) || a.Recovery.CompensationAction.Version == 0 {
				return invalid("action.recovery")
			}
		default:
			return invalid("action.recovery")
		}
	}
	for _, event := range a.Audit.Events {
		if !validID(event) {
			return invalid("action.audit.events")
		}
	}
	return nil
}

func validateTargets(t TargetConstraints) error {
	switch t.Scope {
	case ResourceScopeCluster, ResourceScopeNamespace:
		if len(t.AllowedKinds) != 0 || t.RequireUID || t.RequireResourceVersion {
			return invalid("action.targets")
		}
	case ResourceScopeResource:
		if len(t.AllowedKinds) == 0 || t.RequireUID {
			return invalid("action.targets")
		}
	case ResourceScopeObject:
		if len(t.AllowedKinds) == 0 || !t.RequireUID {
			return invalid("action.targets")
		}
	default:
		return invalid("action.targets.scope")
	}
	seen := map[ResourceKind]bool{}
	for _, k := range t.AllowedKinds {
		if !validAPIToken(k.Version) || !validKubernetesKind(k.Kind) ||
			(k.Group != "" && !validAPIToken(k.Group)) {
			return invalid("action.targets.kind")
		}
		if k.Scope != ResourceScopeNamespace && k.Scope != ResourceScopeCluster {
			return invalid("action.targets.kind.scope")
		}
		if seen[k] {
			return invalid("action.targets.duplicate_kind")
		}
		seen[k] = true
	}
	return nil
}

func validateAuthorization(a AuthorizationRequirements) error {
	if len(a.RequiredCapabilities) > 128 {
		return invalid("action.authorization.capabilities")
	}
	seen := map[string]bool{}
	for _, c := range a.RequiredCapabilities {
		if !validID(c.ID) || seen[c.ID] {
			return invalid("action.authorization.capabilities")
		}
		seen[c.ID] = true
	}
	return nil
}

func validContractRef(r ContractRef) bool { return validID(r.ID) && r.Version > 0 }

func validateContractRefs(refs []ContractRef, field string) error {
	seen := map[ContractRef]bool{}
	for _, r := range refs {
		if !validContractRef(r) || seen[r] {
			return invalid(field)
		}
		seen[r] = true
	}
	return nil
}

func validateApprovals(a ApprovalRequirements) error {
	if a.Quorum > 100 {
		return invalid("action.approvals.quorum")
	}
	seenKinds := map[string]bool{}
	for _, kind := range a.AllowedApproverKinds {
		if !validID(kind) || seenKinds[kind] {
			return invalid("action.approvals.approver_kinds")
		}
		seenKinds[kind] = true
	}
	seenScopes := map[string]bool{}
	for _, scope := range a.RequiredScopes {
		if !validID(scope) || seenScopes[scope] {
			return invalid("action.approvals.scopes")
		}
		seenScopes[scope] = true
	}
	return nil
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
		if s.Items != nil || len(s.Enum) > 0 || s.MinLength != nil || s.MaxLength != nil || s.Minimum != nil || s.Maximum != nil || s.MinItems != nil || s.MaxItems != nil {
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
	riskPattern = regexp.MustCompile("^[a-z][a-z0-9]*([_-][a-z0-9]+)*$")
)

)

func validID(s string) bool { return idPattern.MatchString(s) }
func validAPIToken(s string) bool { return apiTokenPattern.MatchString(s) }
func validKubernetesKind(s string) bool { return kindPattern.MatchString(s) }

// validRiskToken validates the stable, locale-independent token form without constraining
// the taxonomy to values not enumerated by the accepted ADRs.
func validRiskToken(s string) bool { return len(s) <= 64 && riskPattern.MatchString(s) }

func invalid(field string) error { return fmt.Errorf("%w: %s", ErrInvalid, strings.TrimSpace(field)) }
