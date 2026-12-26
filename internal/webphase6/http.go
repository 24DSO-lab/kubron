// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/server"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const controlsBodyLimit = 64 << 10

// triggerReceiptStatus is the deliberately small, tenant-scoped observation
// contract. It excludes the signed envelope, target reference, payload digest and
// all source credentials/public-key material.
type triggerReceiptStatus struct {
	ReceiptID    string               `json:"receiptId"`
	SourceID     string               `json:"sourceId"`
	TriggerID    string               `json:"triggerId"`
	State        trigger.ReceiptState `json:"state"`
	FencingEpoch uint64               `json:"fencingEpoch"`
	ReasonCode   string               `json:"reasonCode,omitempty"`
	PlanID       string               `json:"planId,omitempty"`
	RunID        string               `json:"runId,omitempty"`
	CreatedAt    time.Time            `json:"createdAt"`
	UpdatedAt    time.Time            `json:"updatedAt"`
}

type HTTPHandler struct {
	controls               *autonomy.ControlsService
	controlsFactory        func(autonomy.IDGenerator, autonomy.Clock) (*autonomy.ControlsService, error)
	repositories           *pgstore.AutonomyControls
	criticalAudit          audit.CriticalRecorder
	access                 *webControlsAccess
	guard                  *server.Guard
	deploymentID           string
	organizationID         string
	auditOrganizationID    string
	triggerManager         *trigger.RegistryManager
	triggerBackend         *pgstore.TriggerBackend
	runs                   runObservationReader
	parents                parentObservationRepository
	plans                  parentEvidenceReader
	autonomyService        autonomyConfigurationReader
	autonomyServiceFactory func(autonomy.IDGenerator, autonomy.Clock) (*autonomy.Service, error)
	localPermissionService *authorization.Service
	localPermissionBackend authorization.LocalPermissionGrantBackend
}

type runObservationReader interface {
	GetRun(context.Context, runDomain.OwnerScope, runDomain.RunID) (runDomain.Run, error)
	ListRuns(context.Context, runDomain.OwnerScope, runDomain.RunFilter, runDomain.PageCursor, int) ([]runDomain.Run, runDomain.PageCursor, error)
	ListSteps(context.Context, runDomain.OwnerScope, runDomain.RunID, runDomain.PageCursor, int) ([]runDomain.Step, runDomain.PageCursor, error)
}

type autonomyConfigurationReader interface {
	ListPoliciesBounded(context.Context, autonomy.OwnerScope, bool, int) ([]autonomy.Policy, bool, error)
	ListProfilesBounded(context.Context, autonomy.OwnerScope, bool, int) ([]autonomy.Profile, bool, error)
	ListBindingsBounded(context.Context, autonomy.OwnerScope, bool, int) ([]autonomy.Binding, bool, error)
}

func NewHTTPHandler(pg *pgstore.Store, deploymentID, auditOrganizationID string, operatorIDs []string, guard *server.Guard) *HTTPHandler {
	h := &HTTPHandler{guard: guard, deploymentID: deploymentID, auditOrganizationID: auditOrganizationID}
	if pg == nil || guard == nil || !identity.ValidID(deploymentID) ||
		!identity.ValidID(auditOrganizationID) || auditOrganizationID != pg.OrgID() {
		return h
	}
	access, err := newWebControlsAccessWithDirectory(pg.Users(), pg.OrgID(), store.NewTargetOwnership(store.FromPostgres(pg)), operatorIDs, pg.Directory())
	if err != nil {
		return h
	}
	backend := pg.TriggerBackend()
	h.access, h.organizationID, h.triggerBackend = access, pg.OrgID(), backend
	h.criticalAudit = pg.CriticalRecorder()
	h.triggerManager = &trigger.RegistryManager{Authorizer: access, Repository: backend, Audit: h.criticalAudit}
	h.repositories = pg.AutonomyControls()
	h.autonomyService, _ = store.NewAutonomyService(store.FromPostgres(pg), store.LocalIdentity{})
	h.autonomyServiceFactory = func(ids autonomy.IDGenerator, clock autonomy.Clock) (*autonomy.Service, error) {
		return store.NewAutonomyServiceWithIDsAndClock(store.FromPostgres(pg), store.LocalIdentity{}, ids, clock)
	}
	h.runs, _ = pg.RunRepository()
	h.parents, _ = pg.ParentRunRepository()
	h.plans, _ = pg.PlanRepository()
	localBackend := pg.AuthorizationBackend()
	localAdmin := webLocalPermissionAdmin{access: access}
	localService, localErr := authorization.NewService(localBackend, localBackend, pg.CriticalRecorder(), localAdmin,
		processorTargetFactsReader{clusters: store.FromPostgres(pg).Clusters(), owners: store.NewTargetOwnership(store.FromPostgres(pg))},
		localPermissionIdentityReader{backend: pg.IdentityBackend(), outcomes: pg.CriticalRecorder()},
		authorization.WithLocalPermissionBackend(localBackend), authorization.WithLocalPermissionAdminAuthorizer(localAdmin))
	if localErr == nil {
		h.localPermissionService, h.localPermissionBackend = localService, localBackend
	}
	h.controlsFactory = func(ids autonomy.IDGenerator, clock autonomy.Clock) (*autonomy.ControlsService, error) {
		return NewControlsServiceWithIDs(pg, deploymentID, auditOrganizationID, operatorIDs, ids, clock)
	}
	if controls, err := h.controlsFactory(nil, nil); err == nil {
		h.controls = controls
	}
	return h
}

// CriticalAuditJob exposes the trusted reconciliation job to the existing leader-locked supervisor.
func (h *HTTPHandler) CriticalAuditJob(logf func(string, ...any)) *jobs.Job {
	if h == nil {
		return nil
	}
	return NewCriticalAuditJob(h.controls, logf)
}

func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.guard == nil || h.access == nil ||
		(h.controls == nil && h.triggerManager == nil && h.runs == nil && h.autonomyService == nil && h.localPermissionService == nil) {
		writeAPIError(w, 503, "unavailable", "Web Runtime is not configured")
		return
	}
	mutating := r.Method == http.MethodPost
	if r.Method != http.MethodGet && !mutating {
		w.Header().Set("Allow", "GET, POST")
		writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		return
	}
	session, err := h.guard.AuthenticateAPIRequest(w, r, mutating)
	if err != nil {
		if errors.Is(err, server.ErrAPIResponseWritten) {
			return
		}
		switch {
		case errors.Is(err, server.ErrSessionStoreUnavailable), errors.Is(err, server.ErrBearerUnavailable):
			writeAPIError(w, 503, "unavailable", "authentication service unavailable")
		case errors.Is(err, server.ErrBearerInsecureTransport):
			writeAPIError(w, 403, "secure_transport_required", "Bearer authentication requires HTTPS")
		case errors.Is(err, server.ErrInvalidCSRF):
			writeAPIError(w, 403, "csrf", "invalid or missing CSRF token")
		default:
			writeAPIError(w, 401, "unauthenticated", "authentication required")
		}
		return
	}
	actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: session.UserID}
	switch {
	case r.URL.Path == "/api/parents" || strings.HasPrefix(r.URL.Path, "/api/parents/"):
		if mutating {
			w.Header().Set("Allow", "GET")
			writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		} else {
			h.observeParents(w, r, actor)
		}
	case r.URL.Path == "/api/runs":
		if mutating {
			w.Header().Set("Allow", "GET")
			writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		} else {
			h.listRuns(w, r, actor)
		}
	case strings.HasPrefix(r.URL.Path, "/api/runs/"):
		if mutating {
			w.Header().Set("Allow", "GET")
			writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		} else {
			h.getRunResource(w, r, actor)
		}
	case r.URL.Path == "/api/autonomy/configuration":
		if mutating {
			h.mutateAutonomyConfiguration(w, r, actor)
		} else {
			h.getAutonomyConfiguration(w, r, actor)
		}
	case r.URL.Path == "/api/local-permissions" || strings.HasPrefix(r.URL.Path, "/api/local-permissions/"):
		if h.localPermissionService == nil || h.localPermissionBackend == nil {
			writeAPIError(w, 503, "unavailable", "local permission management is not configured")
		} else if mutating {
			h.mutateLocalPermission(w, r, session)
		} else {
			h.readLocalPermission(w, r, session)
		}
	case r.URL.Path == "/api/triggers/sources":
		if mutating {
			h.putTriggerSource(w, r, session)
		} else {
			h.listTriggerSources(w, r, actor)
		}
	case strings.HasPrefix(r.URL.Path, "/api/triggers/receipts/"):
		if mutating {
			w.Header().Set("Allow", "GET")
			writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		} else {
			h.getTriggerReceiptStatus(w, r, actor)
		}
	case strings.HasPrefix(r.URL.Path, "/api/triggers/sources/"):
		if mutating {
			w.Header().Set("Allow", "GET")
			writeAPIError(w, 405, "method_not_allowed", "method not allowed")
		} else {
			h.getTriggerSource(w, r, actor)
		}
	case r.URL.Path == "/api/autonomy/kill-switches":
		if h.controls == nil || h.repositories == nil {
			writeAPIError(w, 503, "unavailable", "autonomy controls are not configured")
		} else if mutating {
			h.setKillSwitch(w, r, actor)
		} else {
			h.getKillSwitch(w, r, actor)
		}
	case r.URL.Path == "/api/autonomy/rollouts":
		if h.controls == nil || h.repositories == nil {
			writeAPIError(w, 503, "unavailable", "autonomy controls are not configured")
		} else if mutating {
			h.setRollout(w, r, actor)
		} else {
			h.getRollout(w, r, actor)
		}
	default:
		writeAPIError(w, 404, "not_found", "resource not found")
	}
}

func (h *HTTPHandler) listTriggerSources(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if err := h.access.tenantAdmin(r.Context(), actor, h.organizationID, auth.PermUsersManage); err != nil {
		writeDomainError(w, err)
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeAPIError(w, 400, "bad_request", "invalid source list limit")
			return
		}
		limit = n
	}
	sources, err := h.triggerBackend.ListSources(r.Context(), limit)
	if err != nil {
		writeTriggerError(w, err)
		return
	}
	writeAPIJSON(w, 200, sources)
}

func (h *HTTPHandler) getTriggerReceiptStatus(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	receiptID, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/triggers/receipts/"))
	if err != nil || !identity.ValidID(receiptID) || strings.Contains(receiptID, "/") {
		writeAPIError(w, 400, "bad_request", "invalid receipt ID")
		return
	}
	if err := h.access.tenantAdmin(r.Context(), actor, h.organizationID, auth.PermUsersManage); err != nil {
		writeDomainError(w, err)
		return
	}
	receipt, err := h.triggerBackend.GetReceiptByID(r.Context(), h.organizationID, receiptID)
	if err != nil {
		writeTriggerError(w, err)
		return
	}
	writeAPIJSON(w, 200, triggerReceiptStatus{
		ReceiptID: receipt.ID, SourceID: receipt.SourceID, TriggerID: receipt.TriggerID,
		State: receipt.State, FencingEpoch: receipt.FencingEpoch, ReasonCode: receipt.ReasonCode,
		PlanID: receipt.PlanID, RunID: receipt.RunID, CreatedAt: receipt.CreatedAt, UpdatedAt: receipt.UpdatedAt,
	})
}

func (h *HTTPHandler) getTriggerSource(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	keyID, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/triggers/sources/"))
	if err != nil || !identity.ValidID(keyID) || strings.Contains(keyID, "/") {
		writeAPIError(w, 400, "bad_request", "invalid source key ID")
		return
	}
	if err := h.access.tenantAdmin(r.Context(), actor, h.organizationID, auth.PermUsersManage); err != nil {
		writeDomainError(w, err)
		return
	}
	key, hasKey, validKey := optionalIdempotencyKey(r)
	if !validKey {
		writeAPIError(w, 400, "bad_request", "invalid Idempotency-Key header")
		return
	}
	if hasKey {
		ids := idempotencyIDs{key: key}
		mutationID, _ := ids.NewID("trigger-mutation")
		auditEventID, _ := ids.NewID("trigger-audit")
		outcome, known := h.readCommandOutcome(w, r, auditEventID)
		if !known {
			return
		}
		source, err := h.triggerBackend.GetSourceForManagement(r.Context(), keyID)
		if err != nil || source.MutationID != mutationID || source.LastAuditEventID != auditEventID ||
			source.Revision != outcome.ResourceRevision {
			writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
			return
		}
		writeAPIJSON(w, 200, source)
		return
	}
	source, err := h.triggerBackend.GetSourceForManagement(r.Context(), keyID)
	if err != nil {
		writeTriggerError(w, err)
		return
	}
	writeAPIJSON(w, 200, source)
}

func (h *HTTPHandler) putTriggerSource(w http.ResponseWriter, r *http.Request, session server.Session) {
	var request struct {
		Source             trigger.Source `json:"source"`
		ExpectedRevision   uint64         `json:"expectedRevision"`
		MaxEventAgeSeconds int64          `json:"maxEventAgeSeconds"`
	}
	if err := decodeBody(w, r, &request); err != nil {
		writeAPIError(w, 400, "bad_request", "invalid request body")
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	ids := idempotencyIDs{key: key}
	mutationID, _ := ids.NewID("trigger-mutation")
	auditEventID, _ := ids.NewID("trigger-audit")
	source := request.Source
	if request.MaxEventAgeSeconds < 1 || request.MaxEventAgeSeconds > 86400 || request.ExpectedRevision == math.MaxUint64 ||
		(source.OrganizationID != "" && source.OrganizationID != h.organizationID) ||
		(source.Principal.OrgID != "" && source.Principal.OrgID != h.organizationID) ||
		(source.Principal.Kind != "" && source.Principal.Kind != identity.PrincipalService) ||
		source.Principal.TeamID != "" || source.MutationID != "" || source.LastAuditEventID != "" ||
		source.Revision != 0 || !source.CreatedAt.IsZero() || !source.UpdatedAt.IsZero() || source.MaxEventAge != 0 {
		writeAPIError(w, 400, "bad_request", "invalid or server-owned source fields")
		return
	}
	source.OrganizationID = h.organizationID
	source.Principal.Kind, source.Principal.OrgID, source.Principal.TeamID = identity.PrincipalService, h.organizationID, ""
	source.MaxEventAge = time.Duration(request.MaxEventAgeSeconds) * time.Second
	source.MutationID, source.LastAuditEventID = mutationID, auditEventID
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: session.UserID}
	if err := h.access.AuthorizeTriggerSourceMutation(r.Context(), actor, h.organizationID, source.ID); err != nil {
		writeTriggerError(w, err)
		return
	}

	intentReader, ok := h.criticalAudit.(audit.CriticalIntentReader)
	if !ok {
		writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
		return
	}
	var existingIntent *audit.CriticalIntent
	now := time.Now().UTC()
	intent, intentErr := intentReader.GetIntent(r.Context(), h.organizationID, auditEventID)
	switch {
	case intentErr == nil:
		existingIntent = &intent
		now = intent.OccurredAt.UTC()
	case errors.Is(intentErr, audit.ErrCriticalNotFound):
	default:
		writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
		return
	}

	source.Revision = request.ExpectedRevision + 1
	source.CreatedAt, source.UpdatedAt = now, now
	if source.Validate() != nil {
		writeAPIError(w, 400, "bad_request", "invalid trigger source")
		return
	}
	existing, existingErr := h.triggerBackend.GetSourceForManagement(r.Context(), source.KeyID)
	switch {
	case existingErr == nil:
		if existing.ID != source.ID {
			writeAPIError(w, 409, "conflict", "source identity changed")
			return
		}
		if existing.MutationID == mutationID && existing.LastAuditEventID == auditEventID {
			source.CreatedAt, source.UpdatedAt, source.Revision = existing.CreatedAt, existing.UpdatedAt, existing.Revision
			digest, digestErr := trigger.MutationDigest(source)
			if digestErr != nil || existingIntent == nil || existingIntent.RequestDigest != digest ||
				existingIntent.MutationID != mutationID || existingIntent.ActorKind != string(identity.ActorUser) ||
				existingIntent.ActorID != session.UserID || existingIntent.OrgID != h.organizationID ||
				existingIntent.ExpectedRevision != request.ExpectedRevision ||
				existingIntent.Action != "trigger.source.put" || existingIntent.ResourceType != "trigger_source" || existingIntent.ResourceID != source.ID {
				writeAPIError(w, 409, "idempotency_conflict", "Idempotency-Key was already used for a different command")
				return
			}
			outcome, known := h.readCommandOutcome(w, r, auditEventID)
			if !known {
				return
			}
			if outcome.ResourceRevision != existing.Revision {
				writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
				return
			}
			writeAPIJSON(w, 200, existing)
			return
		}
		if existingIntent != nil {
			outcome, outcomeErr := h.criticalAudit.GetOutcome(r.Context(), h.organizationID, auditEventID)
			if outcomeErr == nil {
				switch outcome.Result {
				case audit.CriticalFailed:
					writeAPIJSON(w, 409, commandStatus{CommandID: auditEventID, State: "failed", ReasonCode: outcome.ReasonCode})
				case audit.CriticalUnknown:
					writeAPIJSON(w, 202, commandStatus{CommandID: auditEventID, State: "unknown", ReasonCode: outcome.ReasonCode})
				case audit.CriticalSucceeded:
					writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
				default:
					writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
				}
				return
			}
			if !errors.Is(outcomeErr, audit.ErrCriticalNotFound) {
				writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
				return
			}
		}
		if existing.Revision != request.ExpectedRevision {
			writeAPIError(w, 409, "conflict", "source revision changed")
			return
		}
		source.CreatedAt = existing.CreatedAt
	case errors.Is(existingErr, trigger.ErrNotFound):
		if request.ExpectedRevision != 0 {
			writeTriggerError(w, existingErr)
			return
		}
	case errors.Is(existingErr, trigger.ErrUnavailable):
		if existingIntent != nil {
			if _, known := h.readCommandOutcome(w, r, auditEventID); known {
				writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
			}
			return
		}
		writeTriggerError(w, existingErr)
		return
	default:
		writeTriggerError(w, existingErr)
		return
	}

	digest, err := trigger.MutationDigest(source)
	if err != nil {
		writeTriggerError(w, trigger.ErrInvalid)
		return
	}
	if existingIntent != nil {
		if existingIntent.MutationID != mutationID || existingIntent.RequestDigest != digest ||
			existingIntent.ActorKind != string(identity.ActorUser) || existingIntent.ActorID != session.UserID ||
			existingIntent.OrgID != h.organizationID || existingIntent.Action != "trigger.source.put" ||
			existingIntent.ResourceType != "trigger_source" || existingIntent.ResourceID != source.ID || existingIntent.ExpectedRevision != request.ExpectedRevision {
			writeAPIError(w, 409, "idempotency_conflict", "Idempotency-Key was already used for a different command")
			return
		}
		if outcome, outcomeErr := h.criticalAudit.GetOutcome(r.Context(), h.organizationID, auditEventID); outcomeErr == nil {
			switch outcome.Result {
			case audit.CriticalFailed:
				writeAPIJSON(w, 409, commandStatus{CommandID: auditEventID, State: "failed", ReasonCode: outcome.ReasonCode})
			case audit.CriticalUnknown:
				writeAPIJSON(w, 202, commandStatus{CommandID: auditEventID, State: "unknown", ReasonCode: outcome.ReasonCode})
			case audit.CriticalSucceeded:
				writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
			default:
				writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
			}
			return
		} else if !errors.Is(outcomeErr, audit.ErrCriticalNotFound) {
			writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
			return
		}
	}

	manager := *h.triggerManager
	manager.Now = func() time.Time { return now }
	updated, err := manager.Put(r.Context(), source, request.ExpectedRevision, actor, mutationID, auditEventID)
	if errors.Is(err, trigger.ErrUnavailable) {
		outcome, known := h.readCommandOutcome(w, r, auditEventID)
		if !known {
			return
		}
		current, readErr := h.triggerBackend.GetSourceForManagement(r.Context(), source.KeyID)
		if readErr == nil && current.MutationID == mutationID && current.LastAuditEventID == auditEventID &&
			current.Revision == outcome.ResourceRevision {
			writeAPIJSON(w, 200, current)
			return
		}
		writeAPIJSON(w, 503, commandStatus{CommandID: auditEventID, State: "unknown"})
		return
	}
	if err != nil {
		writeTriggerError(w, err)
		return
	}
	writeAPIJSON(w, 200, updated)
}

func (h *HTTPHandler) setKillSwitch(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	var request struct {
		Scope            autonomy.KillSwitchScope `json:"scope"`
		Active           bool                     `json:"active"`
		ExpectedRevision uint64                   `json:"expectedRevision"`
		ReasonCode       string                   `json:"reasonCode"`
	}
	if err := decodeBody(w, r, &request); err != nil {
		writeAPIError(w, 400, "bad_request", "invalid request body")
		return
	}
	if request.Scope.DeploymentID != "" && request.Scope.DeploymentID != h.deploymentID {
		writeAPIError(w, 400, "bad_request", "deployment ID is server-owned")
		return
	}
	request.Scope.DeploymentID = h.deploymentID
	if err := h.access.AuthorizeKillSwitch(r.Context(), actor, request.Scope, request.Active); err != nil {
		writeDomainError(w, err)
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	if h.controlsFactory == nil {
		writeAPIError(w, 503, "unavailable", "control service unavailable")
		return
	}
	ids := idempotencyIDs{key: key}
	eventID, _ := ids.NewID("ks")
	clock, ok := h.prepareControlCommand(w, r, eventID)
	if !ok {
		return
	}
	controls, err := h.controlsFactory(ids, clock)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	record, err := controls.SetKillSwitch(r.Context(), actor, request.Scope, request.Active, request.ExpectedRevision, request.ReasonCode)
	if errors.Is(err, audit.ErrOutcomeUnknown) {
		outcome, known := h.readCommandOutcome(w, r, eventID)
		if !known {
			return
		}
		record, err = h.repositories.KillSwitches.ByEvent(r.Context(), request.Scope, eventID)
		if err != nil || record.Revision != outcome.ResourceRevision {
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return
		}
	} else if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, 200, record)
}

func (h *HTTPHandler) getKillSwitch(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	q := r.URL.Query()
	version := uint64(0)
	if raw := q.Get("actionVersion"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			writeAPIError(w, 400, "bad_request", "invalid action version")
			return
		}
		version = n
	}
	scope := autonomy.KillSwitchScope{Kind: autonomy.KillScopeKind(q.Get("kind")), DeploymentID: h.deploymentID,
		OrganizationID: q.Get("organizationId"), ClusterID: q.Get("clusterId"), ActionID: q.Get("actionId"), ActionVersion: version}
	if err := scope.Validate(); err != nil {
		writeDomainError(w, autonomy.ErrInvalid)
		return
	}
	if err := h.access.AuthorizeKillSwitchRead(r.Context(), actor, scope); err != nil {
		writeDomainError(w, err)
		return
	}
	key, hasKey, validKey := optionalIdempotencyKey(r)
	if !validKey {
		writeAPIError(w, 400, "bad_request", "invalid Idempotency-Key header")
		return
	}
	if hasKey {
		eventID, _ := (idempotencyIDs{key: key}).NewID("ks")
		outcome, ok := h.readCommandOutcome(w, r, eventID)
		if !ok {
			return
		}
		record, readErr := h.repositories.KillSwitches.ByEvent(r.Context(), scope, eventID)
		if readErr != nil || record.Revision != outcome.ResourceRevision {
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return
		}
		writeAPIJSON(w, 200, record)
		return
	}
	record, err := h.repositories.KillSwitches.Read(r.Context(), scope)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, 200, record)
}

func (h *HTTPHandler) setRollout(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	var request struct {
		Config           autonomy.RolloutConfig `json:"config"`
		ExpectedRevision uint64                 `json:"expectedRevision"`
		ReasonCode       string                 `json:"reasonCode"`
	}
	if err := decodeBody(w, r, &request); err != nil {
		writeAPIError(w, 400, "bad_request", "invalid request body")
		return
	}
	if request.Config.Scope.DeploymentID != "" && request.Config.Scope.DeploymentID != h.deploymentID {
		writeAPIError(w, 400, "bad_request", "deployment ID is server-owned")
		return
	}
	request.Config.Scope.DeploymentID = h.deploymentID
	if err := h.access.AuthorizeRollout(r.Context(), actor, request.Config.Scope); err != nil {
		writeDomainError(w, err)
		return
	}
	key, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	if h.controlsFactory == nil {
		writeAPIError(w, 503, "unavailable", "control service unavailable")
		return
	}
	ids := idempotencyIDs{key: key}
	eventID, _ := ids.NewID("ro")
	clock, ok := h.prepareControlCommand(w, r, eventID)
	if !ok {
		return
	}
	controls, err := h.controlsFactory(ids, clock)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	record, err := controls.SetRollout(r.Context(), actor, request.Config, request.ExpectedRevision, request.ReasonCode)
	if errors.Is(err, audit.ErrOutcomeUnknown) {
		outcome, known := h.readCommandOutcome(w, r, eventID)
		if !known {
			return
		}
		record, err = h.repositories.Rollouts.ByEvent(r.Context(), request.Config.Scope, eventID)
		if err != nil || record.Revision != outcome.ResourceRevision {
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return
		}
	} else if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, 200, record)
}

func (h *HTTPHandler) getRollout(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	q := r.URL.Query()
	scope := autonomy.RolloutScope{DeploymentID: h.deploymentID, OrganizationID: q.Get("organizationId"), ClusterID: q.Get("clusterId")}
	if err := scope.Validate(); err != nil {
		writeDomainError(w, autonomy.ErrInvalid)
		return
	}
	if err := h.access.AuthorizeRolloutRead(r.Context(), actor, scope); err != nil {
		writeDomainError(w, err)
		return
	}
	key, hasKey, validKey := optionalIdempotencyKey(r)
	if !validKey {
		writeAPIError(w, 400, "bad_request", "invalid Idempotency-Key header")
		return
	}
	if hasKey {
		eventID, _ := (idempotencyIDs{key: key}).NewID("ro")
		outcome, ok := h.readCommandOutcome(w, r, eventID)
		if !ok {
			return
		}
		record, readErr := h.repositories.Rollouts.ByEvent(r.Context(), scope, eventID)
		if readErr != nil || record.Revision != outcome.ResourceRevision {
			writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
			return
		}
		writeAPIJSON(w, 200, record)
		return
	}
	record, err := h.repositories.Rollouts.Read(r.Context(), scope)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, 200, record)
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, controlsBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

type commandStatus struct {
	CommandID  string `json:"commandId"`
	State      string `json:"state"`
	ReasonCode string `json:"reasonCode,omitempty"`
}

func (h *HTTPHandler) readCommandOutcome(w http.ResponseWriter, r *http.Request, eventID string) (audit.CriticalOutcome, bool) {
	if h == nil || h.criticalAudit == nil || !identity.ValidID(h.auditOrganizationID) {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return audit.CriticalOutcome{}, false
	}
	outcome, err := h.criticalAudit.GetOutcome(r.Context(), h.auditOrganizationID, eventID)
	if errors.Is(err, audit.ErrCriticalNotFound) {
		writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown"})
		return audit.CriticalOutcome{}, false
	}
	if err != nil {
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
		return audit.CriticalOutcome{}, false
	}
	switch outcome.Result {
	case audit.CriticalSucceeded:
		return outcome, true
	case audit.CriticalFailed:
		writeAPIJSON(w, 409, commandStatus{CommandID: eventID, State: "failed", ReasonCode: outcome.ReasonCode})
	case audit.CriticalUnknown:
		writeAPIJSON(w, 202, commandStatus{CommandID: eventID, State: "unknown", ReasonCode: outcome.ReasonCode})
	default:
		writeAPIJSON(w, 503, commandStatus{CommandID: eventID, State: "unknown"})
	}
	return audit.CriticalOutcome{}, false
}

func writeAPIJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeAPIJSON(w, status, map[string]string{"error": code, "message": message})
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, autonomy.ErrForbidden):
		writeAPIError(w, 403, "forbidden", "operation is not permitted")
	case errors.Is(err, autonomy.ErrInvalid):
		writeAPIError(w, 400, "bad_request", "invalid control scope or configuration")
	case errors.Is(err, autonomy.ErrConflict), errors.Is(err, autonomy.ErrKillSwitchActive),
		errors.Is(err, autonomy.ErrKillSwitchStale), errors.Is(err, autonomy.ErrRolloutDenied):
		writeAPIError(w, 409, "conflict", "control state changed or blocks this operation")
	case errors.Is(err, autonomy.ErrNotFound):
		writeAPIError(w, 404, "not_found", "control scope not found")
	case errors.Is(err, audit.ErrOutcomeUnknown):
		writeAPIError(w, 503, "outcome_unknown", "mutation outcome is unknown; read back with the same Idempotency-Key")
	case errors.Is(err, autonomy.ErrUnavailable):
		writeAPIError(w, 503, "unavailable", "control service unavailable")
	default:
		writeAPIError(w, 503, "unavailable", "control service unavailable")
	}
}

func writeTriggerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, trigger.ErrUnauthenticated):
		writeAPIError(w, 403, "forbidden", "operation is not permitted")
	case errors.Is(err, trigger.ErrInvalid):
		writeAPIError(w, 400, "bad_request", "invalid trigger source")
	case errors.Is(err, trigger.ErrConflict):
		writeAPIError(w, 409, "conflict", "trigger source revision changed")
	case errors.Is(err, trigger.ErrNotFound):
		writeAPIError(w, 404, "not_found", "trigger resource not found")
	default:
		writeAPIError(w, 503, "unavailable", "trigger source service unavailable")
	}
}
