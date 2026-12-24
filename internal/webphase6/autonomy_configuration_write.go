// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// autonomyMutationRequest intentionally accepts only mutable domain inputs. Owner,
// actor, provenance, lifecycle and revision are always derived or checked server-side.
type autonomyMutationRequest struct {
	Operation        string               `json:"operation"`
	Resource         string               `json:"resource"`
	ID               string               `json:"id,omitempty"`
	ExpectedRevision uint64               `json:"expectedRevision,omitempty"`
	Scope            autonomy.ScopeRef    `json:"scope,omitempty"`
	Constraints      autonomy.Constraints `json:"constraints,omitempty"`
	ProfileID        string               `json:"profileId,omitempty"`
}

type autonomyMutationResponse struct {
	Result   string `json:"result"`
	Resource string `json:"resource"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
}

func (h *HTTPHandler) mutateAutonomyConfiguration(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if h.autonomyServiceFactory == nil || h.criticalAudit == nil || !identity.ValidID(h.organizationID) {
		writeAPIError(w, 503, "unavailable", "Autonomy configuration is not configured")
		return
	}
	if err := h.access.tenantAdmin(r.Context(), actor, h.organizationID, auth.PermUsersManage); err != nil {
		writeDomainError(w, err)
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, controlsBodyLimit))
	dec.DisallowUnknownFields()
	var input autonomyMutationRequest
	if err := dec.Decode(&input); err != nil {
		writeAPIError(w, 400, "bad_request", "invalid Autonomy mutation")
		return
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeAPIError(w, 400, "bad_request", "invalid Autonomy mutation")
		return
	}
	input.Operation = strings.ToLower(strings.TrimSpace(input.Operation))
	input.Resource = strings.ToLower(strings.TrimSpace(input.Resource))
	if input.Resource != "policy" && input.Resource != "profile" && input.Resource != "binding" {
		writeAPIError(w, 400, "bad_request", "unsupported Autonomy resource")
		return
	}
	if input.Operation != "create" && input.Operation != "update" && input.Operation != "deactivate" {
		writeAPIError(w, 400, "bad_request", "unsupported Autonomy operation")
		return
	}
	if input.Operation == "create" && (input.ID != "" || input.ExpectedRevision != 0) ||
		input.Operation != "create" && (!identity.ValidID(input.ID) || input.ExpectedRevision == 0) {
		writeAPIError(w, 400, "bad_request", "invalid Autonomy revision or identifier")
		return
	}
	ids := idempotencyIDs{key: key}
	eventID, err := ids.NewID("ev-")
	if err != nil {
		writeAPIError(w, 400, "bad_request", "invalid idempotency key")
		return
	}
	clock, proceed := h.prepareAutonomyCommand(w, r, eventID)
	if !proceed {
		return
	}
	svc, err := h.autonomyServiceFactory(ids, clock)
	if err != nil || svc == nil {
		writeAPIError(w, 503, "unavailable", "Autonomy configuration is not configured")
		return
	}
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: h.organizationID}
	if input.Scope.OrganizationID == "" {
		input.Scope.OrganizationID = h.organizationID
	}
	if input.Scope.Kind == "" && (input.Resource == "policy" || input.Resource == "binding") {
		input.Scope.Kind = autonomy.ScopeOrganization
	}
	var id string
	var revision uint64
	switch input.Resource {
	case "policy":
		var value autonomy.Policy
		switch input.Operation {
		case "create":
			value, err = svc.CreatePolicy(r.Context(), actor, owner, autonomy.PolicyInput{Scope: input.Scope, Constraints: input.Constraints})
		case "update":
			value, err = svc.UpdatePolicy(r.Context(), actor, owner, input.ID, input.ExpectedRevision, autonomy.PolicyInput{Scope: input.Scope, Constraints: input.Constraints})
		case "deactivate":
			value, err = svc.DeactivatePolicy(r.Context(), actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	case "profile":
		var value autonomy.Profile
		switch input.Operation {
		case "create":
			value, err = svc.CreateProfile(r.Context(), actor, owner, autonomy.ProfileInput{Constraints: input.Constraints})
		case "update":
			value, err = svc.UpdateProfile(r.Context(), actor, owner, input.ID, input.ExpectedRevision, autonomy.ProfileInput{Constraints: input.Constraints})
		case "deactivate":
			value, err = svc.DeactivateProfile(r.Context(), actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	case "binding":
		var value autonomy.Binding
		switch input.Operation {
		case "create":
			value, err = svc.CreateBinding(r.Context(), actor, owner, autonomy.BindingInput{ProfileID: input.ProfileID, Scope: input.Scope})
		case "update":
			value, err = svc.UpdateBinding(r.Context(), actor, owner, input.ID, input.ExpectedRevision, autonomy.BindingInput{ProfileID: input.ProfileID, Scope: input.Scope})
		case "deactivate":
			value, err = svc.DeactivateBinding(r.Context(), actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, http.StatusOK, autonomyMutationResponse{Result: "ok", Resource: input.Resource, ID: id, Revision: revision})
}

// prepareAutonomyCommand reuses the original intent timestamp on exact same-key
// retries. A durable intent without a proven outcome is never replayed.
func (h *HTTPHandler) prepareAutonomyCommand(w http.ResponseWriter, r *http.Request, eventID string) (autonomy.Clock, bool) {
	if h == nil || h.criticalAudit == nil || !identity.ValidID(h.auditOrganizationID) {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	reader, ok := h.criticalAudit.(audit.CriticalIntentReader)
	if !ok {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	outcome, outcomeErr := h.criticalAudit.GetOutcome(r.Context(), h.auditOrganizationID, eventID)
	if errors.Is(outcomeErr, audit.ErrCriticalNotFound) {
		_, intentErr := reader.GetIntent(r.Context(), h.auditOrganizationID, eventID)
		if errors.Is(intentErr, audit.ErrCriticalNotFound) {
			return autonomyCommandClock(time.Now().UTC(), time.Time{}), true
		}
		if intentErr == nil {
			writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown"})
			return nil, false
		}
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	if outcomeErr != nil {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	switch outcome.Result {
	case audit.CriticalFailed:
		writeAPIJSON(w, 409, commandStatus{CommandID: eventID, State: "failed", ReasonCode: outcome.ReasonCode})
		return nil, false
	case audit.CriticalUnknown:
		writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown", ReasonCode: outcome.ReasonCode})
		return nil, false
	case audit.CriticalSucceeded:
	default:
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	intent, intentErr := reader.GetIntent(r.Context(), h.auditOrganizationID, eventID)
	if intentErr != nil || intent.EventID != eventID || intent.OrgID != h.auditOrganizationID || intent.OccurredAt.IsZero() {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return nil, false
	}
	occurred := intent.OccurredAt.UTC()
	return autonomyCommandClock(occurred, outcome.CompletedAt.UTC()), true
}

// The domain service consumes the command time before the audit writer records the intent.
// The third clock read is the audit completion time and is replayed verbatim on same-key retries.
func autonomyCommandClock(occurred, completed time.Time) autonomy.Clock {
	calls := 0
	return func() time.Time {
		calls++
		if calls <= 2 {
			return occurred
		}
		if completed.IsZero() {
			completed = time.Now().UTC()
		}
		return completed
	}
}
