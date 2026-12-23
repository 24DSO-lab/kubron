// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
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
}
type AutonomyActionView struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}
type AutonomyBudgetRuleView struct {
	ID        string `json:"id"`
	Dimension string `json:"dimension"`
	Limit     uint64 `json:"limit"`
	Window    struct {
		Kind     string        `json:"kind"`
		Duration int64 `json:"duration"`
		TimeZone string        `json:"timeZone,omitempty"`
	} `json:"window"`
}
type AutonomyTimeWindowRuleView struct {
	ID          string `json:"id"`
	TimeZone    string `json:"timeZone"`
	Days        []int  `json:"days"`
	StartMinute int    `json:"startMinute"`
	EndMinute   int    `json:"endMinute"`
}
type AutonomyConstraintsView struct {
	ModeCeiling     string                       `json:"modeCeiling"`
	AllowedActions  []AutonomyActionView         `json:"allowedActions"`
	DeniedActions   []AutonomyActionView         `json:"deniedActions"`
	MaxRisk         uint8                        `json:"maxRisk"`
	BudgetRules     []AutonomyBudgetRuleView     `json:"budgetRules"`
	TimeWindowRules []AutonomyTimeWindowRuleView `json:"timeWindowRules"`
}
type AutonomyPolicyView struct {
	ID          string                  `json:"id"`
	Scope       AutonomyScopeView       `json:"scope"`
	Constraints AutonomyConstraintsView `json:"constraints"`
	Revision    uint64                  `json:"revision"`
	Lifecycle   string                  `json:"lifecycle"`
	CreatedAt   string               `json:"createdAt"`
	UpdatedAt   string               `json:"updatedAt"`
}
type AutonomyProfileView struct {
	ID          string                  `json:"id"`
	Constraints AutonomyConstraintsView `json:"constraints"`
	Revision    uint64                  `json:"revision"`
	Lifecycle   string                  `json:"lifecycle"`
	CreatedAt   string               `json:"createdAt"`
	UpdatedAt   string               `json:"updatedAt"`
}
type AutonomyBindingView struct {
	ID        string            `json:"id"`
	ProfileID string            `json:"profileId"`
	Scope     AutonomyScopeView `json:"scope"`
	Revision  uint64            `json:"revision"`
	Lifecycle string            `json:"lifecycle"`
}
type AutonomyConfigurationResult struct {
	Result   string                `json:"result"`
	Policies []AutonomyPolicyView  `json:"policies"`
	Profiles []AutonomyProfileView `json:"profiles"`
	Bindings []AutonomyBindingView `json:"bindings"`
}

func validConfigScope(v AutonomyScopeView) bool {
	return identity.ValidID(v.OrganizationID) && (v.TeamID == "" || identity.ValidID(v.TeamID)) &&
		(v.Kind == "organization" || v.Kind == "cluster" && identity.ValidID(v.ClusterID) || v.Kind == "namespace" && identity.ValidID(v.ClusterID) && v.Namespace != "" || v.Kind == "workload" && identity.ValidID(v.ClusterID) && v.Namespace != "" && (v.Workload != "" || identity.ValidID(v.WorkloadUID)))
}
func validConfigConstraints(v AutonomyConstraintsView) bool {
	if (v.ModeCeiling != "observe" && v.ModeCeiling != "assisted" && v.ModeCeiling != "autonomous") || v.MaxRisk > 100 || len(v.AllowedActions) > 256 || len(v.DeniedActions) > 256 || len(v.BudgetRules) > 256 || len(v.TimeWindowRules) > 256 {
		return false
	}
	for _, a := range append(v.AllowedActions, v.DeniedActions...) {
		if a.ID == "" || a.Version == 0 {
			return false
		}
	}
	for _, w := range v.TimeWindowRules {
		if w.ID == "" || w.TimeZone == "" || w.StartMinute < 0 || w.StartMinute >= 1440 || w.EndMinute < 0 || w.EndMinute >= 1440 || len(w.Days) == 0 || len(w.Days) > 7 {
			return false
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
		if !identity.ValidID(v.ID) || !validConfigScope(v.Scope) || !validConfigConstraints(v.Constraints) || v.Revision == 0 || !validConfigTimestamp(v.CreatedAt) || !validConfigTimestamp(v.UpdatedAt) {
			return false
		}
	}
	for _, v := range c.Profiles {
		if !identity.ValidID(v.ID) || !validConfigConstraints(v.Constraints) || v.Revision == 0 || !validConfigTimestamp(v.CreatedAt) || !validConfigTimestamp(v.UpdatedAt) {
			return false
		}
	}
	for _, v := range c.Bindings {
		if !identity.ValidID(v.ID) || !identity.ValidID(v.ProfileID) || !validConfigScope(v.Scope) || v.Revision == 0 {
			return false
		}
	}
	return true
}

// GetAutonomyConfiguration reads the authenticated Organization's server-owned configuration; it is read-only.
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
