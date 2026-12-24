// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

const (
	maxAutonomyConfigurationObjects = 500
	maxAutonomyConfigurationBytes   = 1 << 20
)

type autonomyConfigurationResponse struct {
	Policies []autonomyPolicyDTO  `json:"policies"`
	Profiles []autonomyProfileDTO `json:"profiles"`
	Bindings []autonomyBindingDTO `json:"bindings"`
}

func encodeAutonomyConfiguration(response autonomyConfigurationResponse) ([]byte, error) {
	if len(response.Policies)+len(response.Profiles)+len(response.Bindings) > maxAutonomyConfigurationObjects {
		return nil, autonomy.ErrUnavailable
	}
	data, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	if len(data) > maxAutonomyConfigurationBytes {
		return nil, autonomy.ErrUnavailable
	}
	return data, nil
}

// The configuration DTOs are an explicit read contract. They deliberately omit
// mutation provenance actor IDs and never expose repository/domain structs directly.
type autonomyScopeDTO struct {
	Kind           autonomy.ScopeKind `json:"kind"`
	OrganizationID string             `json:"organizationId"`
	TeamID         string             `json:"teamId,omitempty"`
	ClusterID      string             `json:"clusterId,omitempty"`
	Namespace      string             `json:"namespace,omitempty"`
	Workload       string             `json:"workload,omitempty"`
	WorkloadUID    string             `json:"workloadUid,omitempty"`
	ObjectUID      string             `json:"objectUid,omitempty"`
	ActionID       string             `json:"actionId,omitempty"`
	ActionVersion  uint64             `json:"actionVersion,omitempty"`
	TargetGroupID  string             `json:"targetGroupId,omitempty"`
}

type autonomyOwnerDTO struct {
	Kind           autonomy.OwnerKind `json:"kind"`
	OrganizationID string             `json:"organizationId"`
	TeamID         string             `json:"teamId,omitempty"`
}

type autonomyActionDTO struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

type autonomyLegacyBudgetDTO struct {
	MaxExecutions uint64        `json:"maxExecutions"`
	Period        time.Duration `json:"period"`
	MaxConcurrent uint32        `json:"maxConcurrent"`
}

type autonomyLegacyWindowDTO struct {
	StartMinute int            `json:"startMinute"`
	EndMinute   int            `json:"endMinute"`
	Days        []time.Weekday `json:"days"`
}

type autonomyBudgetWindowDTO struct {
	Kind         autonomy.BudgetWindowKind   `json:"kind"`
	Duration     time.Duration               `json:"duration"`
	CalendarUnit autonomy.BudgetCalendarUnit `json:"calendarUnit,omitempty"`
	TimeZone     string                      `json:"timeZone,omitempty"`
}

type autonomyBudgetRuleDTO struct {
	SchemaVersion   uint16                   `json:"schemaVersion"`
	ID              string                   `json:"id"`
	Owner           autonomyOwnerDTO         `json:"owner"`
	Scope           autonomyScopeDTO         `json:"scope"`
	Dimension       autonomy.BudgetDimension `json:"dimension"`
	Limit           uint64                   `json:"limit"`
	Window          autonomyBudgetWindowDTO  `json:"window"`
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
	Lifecycle       autonomy.Lifecycle       `json:"lifecycle"`
}

type autonomyTimeWindowRuleDTO struct {
	SchemaVersion uint16                       `json:"schemaVersion"`
	ID            string                       `json:"id"`
	Revision      uint64                       `json:"revision"`
	TimeZone      string                       `json:"timeZone"`
	Days          []time.Weekday               `json:"days"`
	StartMinute   int                          `json:"startMinute"`
	EndMinute     int                          `json:"endMinute"`
	CrossMidnight autonomy.CrossMidnightPolicy `json:"crossMidnight"`
}

type autonomyConstraintsDTO struct {
	ModeCeiling         autonomy.Mode               `json:"modeCeiling"`
	AllowedActions      []autonomyActionDTO         `json:"allowedActions"`
	DeniedActions       []autonomyActionDTO         `json:"deniedActions"`
	MaxRisk             uint8                       `json:"maxRisk"`
	RequiredApprovals   []string                    `json:"requiredApprovals"`
	Budgets             []autonomyLegacyBudgetDTO   `json:"budgets"`
	BudgetRules         []autonomyBudgetRuleDTO     `json:"budgetRules"`
	AllowedTimeWindows  []autonomyLegacyWindowDTO   `json:"allowedTimeWindows"`
	TimeWindowRules     []autonomyTimeWindowRuleDTO `json:"timeWindowRules"`
	RequireVerification bool                        `json:"requireVerification"`
	RequireRecovery     bool                        `json:"requireRecovery"`
	RequireAudit        bool                        `json:"requireAudit"`
}

type autonomyPolicyDTO struct {
	ID          string                 `json:"id"`
	Owner       autonomyOwnerDTO       `json:"owner"`
	Scope       autonomyScopeDTO       `json:"scope"`
	Constraints autonomyConstraintsDTO `json:"constraints"`
	Revision    uint64                 `json:"revision"`
	Lifecycle   autonomy.Lifecycle     `json:"lifecycle"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
}

type autonomyProfileDTO struct {
	ID          string                 `json:"id"`
	Owner       autonomyOwnerDTO       `json:"owner"`
	Constraints autonomyConstraintsDTO `json:"constraints"`
	Revision    uint64                 `json:"revision"`
	Lifecycle   autonomy.Lifecycle     `json:"lifecycle"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
}

type autonomyBindingDTO struct {
	ID        string             `json:"id"`
	ProfileID string             `json:"profileId"`
	Owner     autonomyOwnerDTO   `json:"owner"`
	Scope     autonomyScopeDTO   `json:"scope"`
	Revision  uint64             `json:"revision"`
	Lifecycle autonomy.Lifecycle `json:"lifecycle"`
	CreatedAt time.Time          `json:"createdAt"`
	UpdatedAt time.Time          `json:"updatedAt"`
}

func autonomyOwnerView(v autonomy.OwnerScope) autonomyOwnerDTO {
	return autonomyOwnerDTO{Kind: v.Kind, OrganizationID: v.OrganizationID, TeamID: v.TeamID}
}

func autonomyScopeView(v autonomy.ScopeRef) autonomyScopeDTO {
	return autonomyScopeDTO{
		Kind: v.Kind, OrganizationID: v.OrganizationID, TeamID: v.TeamID,
		ClusterID: v.ClusterID, Namespace: v.Namespace, Workload: v.Workload,
		WorkloadUID: v.WorkloadUID, ObjectUID: v.ObjectUID, ActionID: v.ActionID,
		ActionVersion: v.ActionVersion, TargetGroupID: v.TargetGroupID,
	}
}

func autonomyConstraintsView(v autonomy.Constraints) autonomyConstraintsDTO {
	out := autonomyConstraintsDTO{
		ModeCeiling: v.ModeCeiling, MaxRisk: v.MaxRisk,
		RequiredApprovals:   append([]string{}, v.RequiredApprovals...),
		RequireVerification: v.RequireVerification, RequireRecovery: v.RequireRecovery, RequireAudit: v.RequireAudit,
		DeniedActions:      make([]autonomyActionDTO, 0, len(v.DeniedActions)),
		Budgets:            make([]autonomyLegacyBudgetDTO, 0, len(v.Budgets)),
		BudgetRules:        make([]autonomyBudgetRuleDTO, 0, len(v.BudgetRules)),
		AllowedTimeWindows: make([]autonomyLegacyWindowDTO, 0, len(v.AllowedTimeWindows)),
		TimeWindowRules:    make([]autonomyTimeWindowRuleDTO, 0, len(v.TimeWindowRules)),
	}
	if v.AllowedActions != nil {
		out.AllowedActions = make([]autonomyActionDTO, 0, len(v.AllowedActions))
		for _, a := range v.AllowedActions {
			out.AllowedActions = append(out.AllowedActions, autonomyActionDTO{ID: a.ID, Version: a.Version})
		}
	}
	for _, a := range v.DeniedActions {
		out.DeniedActions = append(out.DeniedActions, autonomyActionDTO{ID: a.ID, Version: a.Version})
	}
	for _, b := range v.Budgets {
		out.Budgets = append(out.Budgets, autonomyLegacyBudgetDTO{MaxExecutions: b.MaxExecutions, Period: b.Period, MaxConcurrent: b.MaxConcurrent})
	}
	for _, b := range v.BudgetRules {
		out.BudgetRules = append(out.BudgetRules, autonomyBudgetRuleDTO{
			SchemaVersion: b.SchemaVersion, ID: b.ID, Owner: autonomyOwnerView(b.Owner), Scope: autonomyScopeView(b.Scope), Dimension: b.Dimension,
			Limit: b.Limit, Window: autonomyBudgetWindowDTO{Kind: b.Window.Kind, Duration: b.Window.Duration, CalendarUnit: b.Window.CalendarUnit, TimeZone: b.Window.TimeZone},
			Revision: b.Revision, PolicyRef: b.PolicyRef, PolicyRevision: b.PolicyRevision, ProfileRef: b.ProfileRef,
			ProfileRevision: b.ProfileRevision, ImpactActionID: b.ImpactContract.ActionID, ImpactVersion: b.ImpactContract.ActionVersion,
			ImpactRevision: b.ImpactContract.Revision, ImpactDigest: b.ImpactContract.Digest, ImpactUnit: b.ImpactContract.Unit, Lifecycle: b.Lifecycle,
		})
	}
	for _, w := range v.AllowedTimeWindows {
		out.AllowedTimeWindows = append(out.AllowedTimeWindows, autonomyLegacyWindowDTO{StartMinute: w.StartMinute, EndMinute: w.EndMinute, Days: append([]time.Weekday{}, w.Days...)})
	}
	for _, w := range v.TimeWindowRules {
		out.TimeWindowRules = append(out.TimeWindowRules, autonomyTimeWindowRuleDTO{
			SchemaVersion: w.SchemaVersion, ID: w.ID, Revision: w.Revision, TimeZone: w.TimeZone,
			Days: append([]time.Weekday{}, w.Days...), StartMinute: w.StartMinute, EndMinute: w.EndMinute, CrossMidnight: w.CrossMidnight,
		})
	}
	return out
}

func (h *HTTPHandler) getAutonomyConfiguration(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if h.autonomyService == nil {
		writeAPIError(w, 503, "unavailable", "Autonomy configuration is not configured")
		return
	}
	owners, err := h.access.visibleRunOwners(r.Context(), actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	includeDeactivated := false
	if raw := r.URL.Query().Get("includeDeactivated"); raw != "" {
		value, parseErr := strconv.ParseBool(raw)
		if parseErr != nil {
			writeAPIError(w, 400, "bad_request", "invalid includeDeactivated parameter")
			return
		}
		includeDeactivated = value
	}
	policyViews := make([]autonomyPolicyDTO, 0)
	profileViews := make([]autonomyProfileDTO, 0)
	bindingViews := make([]autonomyBindingDTO, 0)
	for _, runOwner := range owners {
		if authErr := h.access.authorizeRunOwner(r.Context(), actor, runOwner); authErr != nil {
			writeDomainError(w, authErr)
			return
		}
		owner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(runOwner.Kind), OrganizationID: runOwner.OrganizationID, TeamID: runOwner.TeamID}
		policies, morePolicies, listErr := h.autonomyService.ListPoliciesBounded(r.Context(), owner, includeDeactivated, maxAutonomyConfigurationObjects)
		if listErr != nil {
			writeAutonomyConfigError(w, listErr)
			return
		}
		if morePolicies || len(policyViews)+len(policies) > maxAutonomyConfigurationObjects {
			writeAutonomyConfigurationLimitError(w)
			return
		}
		for _, v := range policies {
			policyViews = append(policyViews, autonomyPolicyDTO{ID: v.ID, Owner: autonomyOwnerView(v.Owner), Scope: autonomyScopeView(v.Scope), Constraints: autonomyConstraintsView(v.Constraints), Revision: v.Revision, Lifecycle: v.Lifecycle, CreatedAt: v.Provenance.CreatedAt, UpdatedAt: v.Provenance.UpdatedAt})
		}
		profiles, moreProfiles, listErr := h.autonomyService.ListProfilesBounded(r.Context(), owner, includeDeactivated, maxAutonomyConfigurationObjects)
		if listErr != nil {
			writeAutonomyConfigError(w, listErr)
			return
		}
		if moreProfiles || len(profileViews)+len(profiles) > maxAutonomyConfigurationObjects {
			writeAutonomyConfigurationLimitError(w)
			return
		}
		for _, v := range profiles {
			profileViews = append(profileViews, autonomyProfileDTO{ID: v.ID, Owner: autonomyOwnerView(v.Owner), Constraints: autonomyConstraintsView(v.Constraints), Revision: v.Revision, Lifecycle: v.Lifecycle, CreatedAt: v.Provenance.CreatedAt, UpdatedAt: v.Provenance.UpdatedAt})
		}
		bindings, moreBindings, listErr := h.autonomyService.ListBindingsBounded(r.Context(), owner, includeDeactivated, maxAutonomyConfigurationObjects)
		if listErr != nil {
			writeAutonomyConfigError(w, listErr)
			return
		}
		if moreBindings || len(bindingViews)+len(bindings) > maxAutonomyConfigurationObjects {
			writeAutonomyConfigurationLimitError(w)
			return
		}
		for _, v := range bindings {
			bindingViews = append(bindingViews, autonomyBindingDTO{ID: v.ID, ProfileID: v.ProfileID, Owner: autonomyOwnerView(v.Owner), Scope: autonomyScopeView(v.Scope), Revision: v.Revision, Lifecycle: v.Lifecycle, CreatedAt: v.Provenance.CreatedAt, UpdatedAt: v.Provenance.UpdatedAt})
		}
	}
	for _, owner := range owners {
		if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
			writeDomainError(w, authErr)
			return
		}
	}
	data, err := encodeAutonomyConfiguration(autonomyConfigurationResponse{Policies: policyViews, Profiles: profileViews, Bindings: bindingViews})
	if err != nil {
		writeAutonomyConfigurationLimitError(w)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func writeAutonomyConfigurationLimitError(w http.ResponseWriter) {
	writeAPIError(w, http.StatusServiceUnavailable, "unavailable", "Autonomy configuration exceeds the supported response limit")
}

func writeAutonomyConfigError(w http.ResponseWriter, err error) {
	switch {
	case err == autonomy.ErrNotFound:
		writeAPIError(w, 404, "not_found", "Autonomy configuration not found")
	case err == autonomy.ErrInvalid:
		writeAPIError(w, 400, "bad_request", "invalid Autonomy configuration query")
	case err == autonomy.ErrForbidden:
		writeAPIError(w, 403, "forbidden", "Autonomy configuration access denied")
	default:
		writeAPIError(w, 503, "unavailable", "Autonomy configuration is unavailable")
	}
}
