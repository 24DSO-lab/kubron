// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"crypto/sha256"
	"encoding/hex"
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
	if h.autonomyServiceFactory == nil || h.criticalAudit == nil || !identity.ValidID(h.organizationID) || h.auditOrganizationID != h.organizationID {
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
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: h.organizationID}
	if input.Scope.OrganizationID == "" {
		input.Scope.OrganizationID = h.organizationID
	}
	if input.Scope.Kind == "" && (input.Resource == "policy" || input.Resource == "binding") {
		input.Scope.Kind = autonomy.ScopeOrganization
	}
	digest, err := autonomyMutationDigest(input)
	if err != nil {
		writeAPIError(w, 400, "bad_request", "invalid Autonomy mutation")
		return
	}
	expectedIntent, expectedRevision, err := autonomyExpectedIntent(ids, actor, h.organizationID, input, digest)
	if err != nil {
		writeAPIError(w, 400, "bad_request", "invalid Autonomy mutation")
		return
	}
	clock, proceed := h.prepareAutonomyCommand(w, r, expectedIntent, expectedRevision)
	if !proceed {
		return
	}
	svc, err := h.autonomyServiceFactory(ids, clock)
	if err != nil || svc == nil {
		writeAPIError(w, 503, "unavailable", "Autonomy configuration is not configured")
		return
	}
	ctx := audit.WithCriticalRequestDigest(r.Context(), digest)
	var id string
	var revision uint64
	switch input.Resource {
	case "policy":
		var value autonomy.Policy
		switch input.Operation {
		case "create":
			value, err = svc.CreatePolicy(ctx, actor, owner, autonomy.PolicyInput{Scope: input.Scope, Constraints: input.Constraints})
		case "update":
			value, err = svc.UpdatePolicy(ctx, actor, owner, input.ID, input.ExpectedRevision, autonomy.PolicyInput{Scope: input.Scope, Constraints: input.Constraints})
		case "deactivate":
			value, err = svc.DeactivatePolicy(ctx, actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	case "profile":
		var value autonomy.Profile
		switch input.Operation {
		case "create":
			value, err = svc.CreateProfile(ctx, actor, owner, autonomy.ProfileInput{Constraints: input.Constraints})
		case "update":
			value, err = svc.UpdateProfile(ctx, actor, owner, input.ID, input.ExpectedRevision, autonomy.ProfileInput{Constraints: input.Constraints})
		case "deactivate":
			value, err = svc.DeactivateProfile(ctx, actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	case "binding":
		var value autonomy.Binding
		switch input.Operation {
		case "create":
			value, err = svc.CreateBinding(ctx, actor, owner, autonomy.BindingInput{ProfileID: input.ProfileID, Scope: input.Scope})
		case "update":
			value, err = svc.UpdateBinding(ctx, actor, owner, input.ID, input.ExpectedRevision, autonomy.BindingInput{ProfileID: input.ProfileID, Scope: input.Scope})
		case "deactivate":
			value, err = svc.DeactivateBinding(ctx, actor, owner, input.ID, input.ExpectedRevision)
		}
		id, revision = value.ID, value.Revision
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, http.StatusOK, autonomyMutationResponse{Result: "ok", Resource: input.Resource, ID: id, Revision: revision})
}

// autonomyMutationDigest hashes the complete normalized command, not the resulting aggregate.
// This lets the API reject idempotency-key reuse before a domain-service replay shortcut.
func autonomyMutationDigest(input autonomyMutationRequest) (string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func autonomyExpectedIntent(ids idempotencyIDs, actor autonomy.Actor, orgID string, input autonomyMutationRequest, digest string) (audit.CriticalIntent, uint64, error) {
	eventID, err := ids.NewID("ev-")
	if err != nil {
		return audit.CriticalIntent{}, 0, err
	}
	mutationID, err := ids.NewID("mut-")
	if err != nil {
		return audit.CriticalIntent{}, 0, err
	}
	resourceID := input.ID
	revision := input.ExpectedRevision
	if input.Operation == "create" {
		revision = 0
		prefix := map[string]string{"policy": "pol", "profile": "prf", "binding": "bnd"}[input.Resource]
		resourceID, err = ids.NewID(prefix)
		if err != nil {
			return audit.CriticalIntent{}, 0, err
		}
	}
	if input.Operation != "create" && input.ExpectedRevision == ^uint64(0) {
		return audit.CriticalIntent{}, 0, autonomy.ErrInvalid
	}
	action := "autonomy-" + input.Resource + "-" + input.Operation
	resourceType := "autonomy_" + input.Resource
	intent := audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: digest,
		ActorKind: actor.Kind, ActorID: actor.ID, OrgID: orgID,
		Action: action, ResourceType: resourceType, ResourceID: resourceID,
		ExpectedRevision: revision,
	}
	resultRevision := uint64(1)
	if input.Operation != "create" {
		resultRevision = input.ExpectedRevision + 1
	}
	return intent, resultRevision, nil
}

func sameAutonomyCommandIntent(got, expected audit.CriticalIntent) bool {
	return !got.OccurredAt.IsZero() && got.EventID == expected.EventID &&
		got.MutationID == expected.MutationID && got.RequestDigest == expected.RequestDigest &&
		got.ActorKind == expected.ActorKind && got.ActorID == expected.ActorID &&
		got.PrincipalKind == expected.PrincipalKind && got.PrincipalID == expected.PrincipalID &&
		got.OrgID == expected.OrgID && got.TeamID == expected.TeamID && got.ClusterID == expected.ClusterID &&
		got.Action == expected.Action && got.ResourceType == expected.ResourceType &&
		got.ResourceID == expected.ResourceID && got.ExpectedRevision == expected.ExpectedRevision
}

// prepareAutonomyCommand admits only a command whose complete identity matches the durable intent.
// A pending/unknown intent is never replayed; a succeeded replay also proves its recorded resource revision.
func (h *HTTPHandler) prepareAutonomyCommand(w http.ResponseWriter, r *http.Request, expected audit.CriticalIntent, expectedRevision uint64) (autonomy.Clock, bool) {
	unknown := func() (autonomy.Clock, bool) {
		writeAPIJSON(w, 503, commandStatus{CommandID: expected.EventID, State: "unknown"})
		return nil, false
	}
	conflict := func() (autonomy.Clock, bool) {
		writeAPIError(w, 409, "idempotency_conflict", "Idempotency key was already used for a different Autonomy command")
		return nil, false
	}
	if h == nil || h.criticalAudit == nil || !identity.ValidID(h.auditOrganizationID) || expected.OrgID != h.auditOrganizationID {
		return unknown()
	}
	reader, ok := h.criticalAudit.(audit.CriticalIntentReader)
	if !ok {
		return unknown()
	}
	outcome, outcomeErr := h.criticalAudit.GetOutcome(r.Context(), h.auditOrganizationID, expected.EventID)
	if errors.Is(outcomeErr, audit.ErrCriticalNotFound) {
		intent, intentErr := reader.GetIntent(r.Context(), h.auditOrganizationID, expected.EventID)
		if errors.Is(intentErr, audit.ErrCriticalNotFound) {
			return autonomyCommandClock(time.Now().UTC(), time.Time{}), true
		}
		if intentErr != nil {
			return unknown()
		}
		if !sameAutonomyCommandIntent(intent, expected) {
			return conflict()
		}
		writeAPIJSON(w, 202, commandStatus{CommandID: expected.EventID, State: "unknown"})
		return nil, false
	}
	if outcomeErr != nil {
		return unknown()
	}
	if outcome.EventID != expected.EventID {
		return unknown()
	}
	intent, intentErr := reader.GetIntent(r.Context(), h.auditOrganizationID, expected.EventID)
	if intentErr != nil {
		return unknown()
	}
	if !sameAutonomyCommandIntent(intent, expected) {
		return conflict()
	}
	switch outcome.Result {
	case audit.CriticalFailed:
		writeAPIJSON(w, 409, commandStatus{CommandID: expected.EventID, State: "failed", ReasonCode: outcome.ReasonCode})
		return nil, false
	case audit.CriticalUnknown:
		writeAPIJSON(w, 202, commandStatus{CommandID: expected.EventID, State: "unknown", ReasonCode: outcome.ReasonCode})
		return nil, false
	case audit.CriticalSucceeded:
		if outcome.ResourceRevision != expectedRevision || outcome.CompletedAt.IsZero() {
			return unknown()
		}
	default:
		return unknown()
	}
	return autonomyCommandClock(intent.OccurredAt.UTC(), outcome.CompletedAt.UTC()), true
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
