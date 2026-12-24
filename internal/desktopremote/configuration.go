// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"math"
	"net/http"
	"net/url"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
)

const pathAutonomyConfiguration = "/api/autonomy/configuration"

type AutonomyScopeView struct {
	Kind           string `json:"kind"`
	OrganizationID string `json:"organizationId"`
	TeamID         string `json:"teamId,omitempty"`
	ClusterID      string `json:"clusterId,omitempty"`
	Namespace      string `json:"namespace,omitempty"`
	Workload       string `json:"workload,omitempty"`
	WorkloadUID    string `json:"workloadUid,omitempty"`
	ObjectUID      string `json:"objectUid,omitempty"`
	ActionID       string `json:"actionId,omitempty"`
	ActionVersion  uint64 `json:"actionVersion,omitempty"`
	TargetGroupID  string `json:"targetGroupId,omitempty"`
}
type AutonomyOwnerView struct {
	Kind           string `json:"kind"`
	OrganizationID string `json:"organizationId"`
	TeamID         string `json:"teamId,omitempty"`
}
type AutonomyActionView struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}
type AutonomyBudgetRuleView struct {
	SchemaVersion   uint16                   `json:"schemaVersion"`
	ID              string                   `json:"id"`
	Owner           AutonomyOwnerView        `json:"owner"`
	Scope           AutonomyScopeView        `json:"scope"`
	Dimension       string                   `json:"dimension"`
	Limit           uint64                   `json:"limit"`
	Window          AutonomyBudgetWindowView `json:"window"`
	Revision        uint64                   `json:"revision"`
	PolicyRef       string                   `json:"policyRef,omitempty"`
	PolicyRevision  uint64                   `json:"policyRevision,omitempty"`
	ProfileRef      string                   `json:"profileRef,omitempty"`
	ProfileRevision uint64                   `json:"profileRevision,omitempty"`
	ImpactActionID  string                   `json:"impactActionId,omitempty"`
	ImpactVersion   uint64                   `json:"impactActionVersion,omitempty"`
	ImpactRevision  uint64                   `json:"impactContractRevision,omitempty"`
	ImpactDigest    string                   `json:"impactContractDigest,omitempty"`
	ImpactUnit      string                   `json:"impactUnit,omitempty"`
	Lifecycle       string                   `json:"lifecycle"`
}
type AutonomyBudgetWindowView struct {
	Kind         string `json:"kind"`
	Duration     int64  `json:"duration"`
	CalendarUnit string `json:"calendarUnit,omitempty"`
	TimeZone     string `json:"timeZone,omitempty"`
}
type AutonomyTimeWindowRuleView struct {
	SchemaVersion uint16 `json:"schemaVersion"`
	ID            string `json:"id"`
	Revision      uint64 `json:"revision"`
	TimeZone      string `json:"timeZone"`
	Days          []int  `json:"days"`
	StartMinute   int    `json:"startMinute"`
	EndMinute     int    `json:"endMinute"`
	CrossMidnight string `json:"crossMidnight"`
}
type AutonomyLegacyBudgetView struct {
	MaxExecutions uint64 `json:"maxExecutions"`
	Period        int64  `json:"period"`
	MaxConcurrent uint32 `json:"maxConcurrent"`
}
type AutonomyLegacyTimeWindowView struct {
	StartMinute int   `json:"startMinute"`
	EndMinute   int   `json:"endMinute"`
	Days        []int `json:"days"`
}
type AutonomyConstraintsView struct {
	ModeCeiling         string                         `json:"modeCeiling"`
	AllowedActions      []AutonomyActionView           `json:"allowedActions"`
	DeniedActions       []AutonomyActionView           `json:"deniedActions"`
	MaxRisk             uint8                          `json:"maxRisk"`
	RequiredApprovals   []string                       `json:"requiredApprovals"`
	Budgets             []AutonomyLegacyBudgetView     `json:"budgets"`
	BudgetRules         []AutonomyBudgetRuleView       `json:"budgetRules"`
	AllowedTimeWindows  []AutonomyLegacyTimeWindowView `json:"allowedTimeWindows"`
	TimeWindowRules     []AutonomyTimeWindowRuleView   `json:"timeWindowRules"`
	RequireVerification bool                           `json:"requireVerification"`
	RequireRecovery     bool                           `json:"requireRecovery"`
	RequireAudit        bool                           `json:"requireAudit"`
}
type AutonomyPolicyView struct {
	ID          string                  `json:"id"`
	Owner       AutonomyOwnerView       `json:"owner"`
	Scope       AutonomyScopeView       `json:"scope"`
	Constraints AutonomyConstraintsView `json:"constraints"`
	Revision    uint64                  `json:"revision"`
	Lifecycle   string                  `json:"lifecycle"`
	CreatedAt   string                  `json:"createdAt"`
	UpdatedAt   string                  `json:"updatedAt"`
}
type AutonomyProfileView struct {
	ID          string                  `json:"id"`
	Owner       AutonomyOwnerView       `json:"owner"`
	Constraints AutonomyConstraintsView `json:"constraints"`
	Revision    uint64                  `json:"revision"`
	Lifecycle   string                  `json:"lifecycle"`
	CreatedAt   string                  `json:"createdAt"`
	UpdatedAt   string                  `json:"updatedAt"`
}
type AutonomyBindingView struct {
	ID        string            `json:"id"`
	ProfileID string            `json:"profileId"`
	Owner     AutonomyOwnerView `json:"owner"`
	Scope     AutonomyScopeView `json:"scope"`
	Revision  uint64            `json:"revision"`
	Lifecycle string            `json:"lifecycle"`
	CreatedAt string            `json:"createdAt"`
	UpdatedAt string            `json:"updatedAt"`
}
type AutonomyConfigurationResult struct {
	Result   string                `json:"result"`
	Policies []AutonomyPolicyView  `json:"policies"`
	Profiles []AutonomyProfileView `json:"profiles"`
	Bindings []AutonomyBindingView `json:"bindings"`
}

func validConfigScope(v AutonomyScopeView) bool {
	if !identity.ValidID(v.OrganizationID) || v.TeamID != "" && !identity.ValidID(v.TeamID) {
		return false
	}
	switch v.Kind {
	case "organization":
		return true
	case "cluster":
		return identity.ValidID(v.ClusterID)
	case "namespace":
		return identity.ValidID(v.ClusterID) && v.Namespace != ""
	case "workload":
		return identity.ValidID(v.ClusterID) && v.Namespace != "" && ((v.Workload != "" && v.WorkloadUID == "") || (v.Workload == "" && identity.ValidID(v.WorkloadUID)))
	case "object":
		return identity.ValidID(v.ClusterID) && identity.ValidID(v.ObjectUID)
	case "action":
		return identity.ValidID(v.ClusterID) && identity.ValidID(v.ObjectUID) && identity.ValidID(v.ActionID) && v.ActionVersion > 0
	case "target_group":
		return identity.ValidID(v.TargetGroupID)
	default:
		return false
	}
}

func validConfigOwner(v AutonomyOwnerView) bool {
	if !identity.ValidID(v.OrganizationID) {
		return false
	}
	switch v.Kind {
	case "organization":
		return v.TeamID == ""
	case "team":
		return identity.ValidID(v.TeamID)
	default:
		return false
	}
}

func validConfigBudgetWindow(v AutonomyBudgetWindowView, dimension string) bool {
	switch v.Kind {
	case "none":
		return v.Duration == 0 && v.CalendarUnit == "" && v.TimeZone == "" && (dimension == "concurrent_runs" || dimension == "blast_radius")
	case "fixed":
		return v.Duration > 0 && v.CalendarUnit == "" && v.TimeZone == "" && (dimension == "runs_per_window" || dimension == "action_attempts_per_window" || dimension == "unique_targets_per_window" || dimension == "minimum_interval")
	case "calendar":
		if v.Duration != 0 || v.TimeZone == "" || (dimension != "runs_per_window" && dimension != "action_attempts_per_window" && dimension != "unique_targets_per_window") {
			return false
		}
		if _, err := time.LoadLocation(v.TimeZone); err != nil {
			return false
		}
		return v.CalendarUnit == "day" || v.CalendarUnit == "week" || v.CalendarUnit == "month"
	default:
		return false
	}
}

func validConfigBudgetRule(v AutonomyBudgetRuleView) bool {
	if v.SchemaVersion != 1 || !identity.ValidID(v.ID) || !validConfigOwner(v.Owner) || !validConfigScope(v.Scope) || v.Owner.OrganizationID != v.Scope.OrganizationID || v.Owner.Kind == "team" && v.Owner.TeamID != v.Scope.TeamID || v.Limit == 0 || v.Limit > math.MaxInt64 || v.Revision == 0 || v.Lifecycle != "active" {
		return false
	}
	switch v.Dimension {
	case "runs_per_window", "action_attempts_per_window", "concurrent_runs", "unique_targets_per_window", "blast_radius", "minimum_interval":
	default:
		return false
	}
	if !validConfigBudgetWindow(v.Window, v.Dimension) || v.Dimension == "minimum_interval" && v.Window.Kind != "fixed" {
		return false
	}
	if (v.PolicyRef == "") != (v.PolicyRevision == 0) || v.PolicyRef != "" && !identity.ValidID(v.PolicyRef) ||
		(v.ProfileRef == "") != (v.ProfileRevision == 0) || v.ProfileRef != "" && !identity.ValidID(v.ProfileRef) || v.PolicyRef == "" && v.ProfileRef == "" {
		return false
	}
	if v.Dimension == "blast_radius" {
		if !identity.ValidID(v.ImpactActionID) || v.ImpactVersion == 0 || v.ImpactRevision == 0 || len(v.ImpactDigest) != 71 || v.ImpactDigest[:7] != "sha256:" || !identity.ValidID(v.ImpactUnit) {
			return false
		}
		for _, digit := range v.ImpactDigest[7:] {
			if !(digit >= '0' && digit <= '9' || digit >= 'a' && digit <= 'f') {
				return false
			}
		}
		return true
	}
	return v.ImpactActionID == "" && v.ImpactVersion == 0 && v.ImpactRevision == 0 && v.ImpactDigest == "" && v.ImpactUnit == ""
}

func validConfigConstraints(v AutonomyConstraintsView) bool {
	if v.DeniedActions == nil || v.RequiredApprovals == nil || v.Budgets == nil || v.BudgetRules == nil || v.AllowedTimeWindows == nil || v.TimeWindowRules == nil ||
		(v.ModeCeiling != "observe" && v.ModeCeiling != "assisted" && v.ModeCeiling != "autonomous") || v.MaxRisk > 100 || len(v.AllowedActions) > 256 || len(v.DeniedActions) > 256 || len(v.RequiredApprovals) > 256 || len(v.Budgets) > 256 || len(v.BudgetRules) > 256 || len(v.AllowedTimeWindows) > 256 || len(v.TimeWindowRules) > 256 {
		return false
	}
	for _, a := range append(v.AllowedActions, v.DeniedActions...) {
		if a.ID == "" || a.Version == 0 {
			return false
		}
	}
	for _, approval := range v.RequiredApprovals {
		if !identity.ValidID(approval) {
			return false
		}
	}
	for _, b := range v.Budgets {
		if b.MaxExecutions == 0 && b.MaxConcurrent == 0 || b.MaxExecutions > 0 && b.Period <= 0 || b.Period < 0 {
			return false
		}
	}
	for _, w := range v.AllowedTimeWindows {
		if w.StartMinute < 0 || w.StartMinute >= w.EndMinute || w.EndMinute >= 1440 {
			return false
		}
		seen := [7]bool{}
		for _, day := range w.Days {
			if day < 0 || day > 6 || seen[day] {
				return false
			}
			seen[day] = true
		}
	}
	for _, b := range v.BudgetRules {
		if !validConfigBudgetRule(b) {
			return false
		}
	}
	for _, w := range v.TimeWindowRules {
		if w.SchemaVersion != 1 || !identity.ValidID(w.ID) || w.Revision == 0 || w.TimeZone == "" || w.StartMinute < 0 || w.StartMinute >= 1440 || w.EndMinute < 0 || w.EndMinute >= 1440 || w.StartMinute == w.EndMinute || len(w.Days) == 0 || len(w.Days) > 7 {
			return false
		}
		if _, err := time.LoadLocation(w.TimeZone); err != nil {
			return false
		}
		if w.EndMinute < w.StartMinute && w.CrossMidnight != "allow" || w.EndMinute > w.StartMinute && w.CrossMidnight != "none" {
			return false
		}
		seen := [7]bool{}
		for _, day := range w.Days {
			if day < 0 || day > 6 || seen[day] {
				return false
			}
			seen[day] = true
		}
	}
	return true
}
func validConfigTimestamp(value string) bool {
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

func (c AutonomyConfigurationResult) valid() bool {
	if len(c.Policies) > 500 || len(c.Profiles) > 500 || len(c.Bindings) > 500 {
		return false
	}
	for _, v := range c.Policies {
		if !identity.ValidID(v.ID) || !validConfigOwner(v.Owner) || !validConfigScope(v.Scope) || v.Owner.OrganizationID != v.Scope.OrganizationID || v.Owner.Kind == "team" && v.Owner.TeamID != v.Scope.TeamID || !validConfigConstraints(v.Constraints) || v.Revision == 0 || !validConfigTimestamp(v.CreatedAt) || !validConfigTimestamp(v.UpdatedAt) {
			return false
		}
	}
	for _, v := range c.Profiles {
		if !identity.ValidID(v.ID) || !validConfigOwner(v.Owner) || !validConfigConstraints(v.Constraints) || v.Revision == 0 || !validConfigTimestamp(v.CreatedAt) || !validConfigTimestamp(v.UpdatedAt) {
			return false
		}
	}
	for _, v := range c.Bindings {
		if !identity.ValidID(v.ID) || !identity.ValidID(v.ProfileID) || !validConfigOwner(v.Owner) || !validConfigScope(v.Scope) || v.Owner.OrganizationID != v.Scope.OrganizationID || v.Owner.Kind == "team" && v.Owner.TeamID != v.Scope.TeamID || v.Revision == 0 || !validConfigTimestamp(v.CreatedAt) || !validConfigTimestamp(v.UpdatedAt) {
			return false
		}
	}
	return true
}


// GetAutonomyConfiguration reads server-owned configuration in the authenticated user's current owner scopes; it is read-only.

func (b *Bridge) GetAutonomyConfiguration(includeDeactivated bool) (AutonomyConfigurationResult, error) {
	out := AutonomyConfigurationResult{Result: ResultInvalid, Policies: []AutonomyPolicyView{}, Profiles: []AutonomyProfileView{}, Bindings: []AutonomyBindingView{}}
	query := make(url.Values)
	if includeDeactivated {
		query.Set("includeDeactivated", "true")
	}
	result, err := b.call(http.MethodGet, pathAutonomyConfiguration, query, nil, &out)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if !out.valid() {
		out.Result = ResultUnavailable
		out.Policies = []AutonomyPolicyView{}
		out.Profiles = []AutonomyProfileView{}
		out.Bindings = []AutonomyBindingView{}
		return out, nil
	}
	out.Result = ResultOK
	return out, nil
}

// AutonomyMutationInput contains only editable fields. Owner, provenance, lifecycle
// and server revision metadata are never accepted from Desktop.
type AutonomyMutationInput struct {
	Operation        string                  `json:"operation"`
	Resource         string                  `json:"resource"`
	ID               string                  `json:"id,omitempty"`
	ExpectedRevision uint64                  `json:"expectedRevision,omitempty"`
	Scope            AutonomyScopeView       `json:"scope,omitempty"`
	Constraints      AutonomyConstraintsView `json:"constraints,omitempty"`
	ProfileID        string                  `json:"profileId,omitempty"`
}

type AutonomyMutationResult struct {
	Result   string `json:"result"`
	Resource string `json:"resource"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
}

// MutateAutonomyConfiguration sends one logical command with a vault-persisted
// idempotency key. Unknown outcomes keep the key so the exact command can be retried.
func (b *Bridge) MutateAutonomyConfiguration(input AutonomyMutationInput) (AutonomyMutationResult, error) {
	out := AutonomyMutationResult{Result: ResultInvalid}
	if (input.Operation != "create" && input.Operation != "update" && input.Operation != "deactivate") ||
		(input.Resource != "policy" && input.Resource != "profile" && input.Resource != "binding") ||
		(input.Operation == "create" && (input.ID != "" || input.ExpectedRevision != 0)) ||
		(input.Operation != "create" && (!identity.ValidID(input.ID) || input.ExpectedRevision == 0)) {
		return out, nil
	}
	s, err := b.current()
	if err != nil {
		return out, err
	}
	fingerprint := commandFingerprint(input)
	if fingerprint == "" {
		return out, nil
	}
	scope := "autonomy:" + input.Resource + ":" + input.ID
	key, _, result := b.beginCommand(s, scope, fingerprint)
	if result != "" {
		out.Result = result
		return out, nil
	}
	result, err = b.callWithKey(http.MethodPost, pathAutonomyConfiguration, nil, input, &out, key)
	if err != nil {
		out.Result = ResultUnknown
		return out, err
	}
	out.Result = result
	switch result {
	case ResultOK, ResultForbidden, ResultInvalid, ResultConflict, ResultNotFound, ResultRateLimited, ResultRejected, ResultSignInRequired:
		b.resolveCommand(s, scope, key)
	}
	return out, nil
}
