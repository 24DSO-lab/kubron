// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/server"
)

type localPermissionIdentityReader struct {
	backend  *pgstore.IdentityBackend
	outcomes authorization.OutcomeReader
}

func (r localPermissionIdentityReader) GetPrincipalState(ctx context.Context, principal identity.PrincipalRef) (identity.IdentityState, error) {
	if r.backend == nil {
		return "", authorization.ErrUnavailable
	}
	got, err := r.backend.Get(ctx, principal)
	if err != nil {
		return "", err
	}
	if r.outcomes == nil {
		return "", authorization.ErrUnavailable
	}
	outcome, err := r.outcomes.GetOutcome(ctx, principal.OrgID, got.LastAuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != got.Revision {
		return "", authorization.ErrUnavailable
	}
	return got.State, nil
}
func (r localPermissionIdentityReader) GetPrincipalRevision(ctx context.Context, principal identity.PrincipalRef) (uint64, error) {
	if r.backend == nil {
		return 0, authorization.ErrUnavailable
	}
	got, err := r.backend.Get(ctx, principal)
	if err != nil {
		return 0, err
	}
	if r.outcomes == nil {
		return 0, authorization.ErrUnavailable
	}
	outcome, err := r.outcomes.GetOutcome(ctx, principal.OrgID, got.LastAuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != got.Revision {
		return 0, authorization.ErrUnavailable
	}
	return got.Revision, nil
}

type webLocalPermissionAdmin struct{ access *webControlsAccess }

func (webLocalPermissionAdmin) AuthorizeGrantAdmin(context.Context, identity.ActorRef, identity.PrincipalRef, authorization.AdminAction) error {
	return identity.ErrForbidden
}
func (webLocalPermissionAdmin) AuthorizeDelegationAdmin(context.Context, identity.ActorRef, string, authorization.AdminAction) error {
	return identity.ErrForbidden
}

func (a webLocalPermissionAdmin) AuthorizeLocalPermissionGrant(ctx context.Context, actor identity.ActorRef, principal identity.PrincipalRef,
	clusterID, ownerTeamID string, action authorization.LocalPermissionAdminAction, createdBy identity.ActorRef) error {
	if a.access == nil || actor.Kind != identity.ActorUser || principal.Kind != identity.PrincipalService || principal.TeamID != "" ||
		principal.OrgID != a.access.orgID || !identity.ValidID(clusterID) {
		return identity.ErrForbidden
	}
	user, err := a.access.activeUser(ctx, actor.ID)
	if err != nil {
		if errors.Is(err, autonomy.ErrForbidden) {
			return identity.ErrForbidden
		}
		return authorization.ErrUnavailable
	}
	orgAdmin := auth.Role(user.Role) == auth.RoleAdmin && auth.Role(user.Role).Has(auth.PermOperate)
	teamAdmin := false
	if ownerTeamID != "" && a.access.directory != nil {
		members, memberErr := a.access.directory.Members(ownerTeamID)
		if memberErr != nil && !errors.Is(memberErr, auth.ErrTeamNotFound) {
			return autonomy.ErrUnavailable
		}
		for _, member := range members {
			if member.UserID == actor.ID && member.Role == auth.RoleAdmin && member.Role.Has(auth.PermOperate) {
				teamAdmin = true
			}
		}
	}
	switch action {
	case authorization.LocalPermissionCreate:
		if ownerTeamID == "" && orgAdmin {
			return nil
		}
		if ownerTeamID != "" && teamAdmin {
			return nil
		}
		return identity.ErrForbidden
	case authorization.LocalPermissionRevoke:
		if orgAdmin {
			return nil
		}
		if ownerTeamID != "" && actor == createdBy && teamAdmin {
			return nil
		}
		if ownerTeamID == "" && actor == createdBy && orgAdmin {
			return nil
		}
		return identity.ErrForbidden
	case authorization.LocalPermissionRead:
		if orgAdmin || (ownerTeamID != "" && teamAdmin) {
			return nil
		}
		return identity.ErrForbidden
	default:
		return identity.ErrForbidden
	}
}

func (h *HTTPHandler) mutateLocalPermission(w http.ResponseWriter, r *http.Request, session server.Session) {
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: session.UserID}
	if r.URL.Path == "/api/local-permissions" {
		var request struct {
			PrincipalID string    `json:"principalId"`
			ClusterID   string    `json:"clusterId"`
			ExpiresAt   time.Time `json:"expiresAt"`
			MutationID  string    `json:"mutationId"`
		}
		if err := decodeLocalPermissionBody(w, r, &request); err != nil || !identity.ValidID(request.PrincipalID) || !identity.ValidID(request.ClusterID) || !identity.ValidID(request.MutationID) || request.ExpiresAt.IsZero() {
			writeAPIError(w, 400, "bad_request", "invalid local permission request")
			return
		}
		grant, err := h.localPermissionService.CreateLocalPermissionGrant(r.Context(), authorization.CreateLocalPermissionGrantRequest{
			Actor: actor, Principal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: request.PrincipalID, OrgID: h.organizationID},
			ClusterID: request.ClusterID, ExpiresAt: request.ExpiresAt, MutationID: request.MutationID,
		})
		if err != nil {
			writeLocalPermissionError(w, err)
			return
		}
		writeAPIJSON(w, http.StatusCreated, localPermissionDTO(grant))
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/local-permissions/"), "/")
	if len(parts) != 2 || parts[1] != "revoke" {
		writeAPIError(w, 404, "not_found", "resource not found")
		return
	}
	id, err := url.PathUnescape(parts[0])
	if err != nil || !identity.ValidID(id) {
		writeAPIError(w, 400, "bad_request", "invalid grant ID")
		return
	}
	var request struct {
		ExpectedRevision uint64 `json:"expectedRevision"`
		MutationID       string `json:"mutationId"`
	}
	if decodeLocalPermissionBody(w, r, &request) != nil || request.ExpectedRevision == 0 || !identity.ValidID(request.MutationID) {
		writeAPIError(w, 400, "bad_request", "invalid revoke request")
		return
	}
	grant, err := h.localPermissionService.RevokeLocalPermissionGrant(r.Context(), authorization.RevokeLocalPermissionGrantRequest{
		Actor: actor, ID: id, ExpectedRevision: request.ExpectedRevision, MutationID: request.MutationID,
	})
	if err != nil {
		writeLocalPermissionError(w, err)
		return
	}
	writeAPIJSON(w, http.StatusOK, localPermissionDTO(grant))
}

func (h *HTTPHandler) readLocalPermission(w http.ResponseWriter, r *http.Request, session server.Session) {
	if !strings.HasPrefix(r.URL.Path, "/api/local-permissions/") {
		writeAPIError(w, 400, "bad_request", "grant ID is required")
		return
	}
	id, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/api/local-permissions/"))
	if err != nil || !identity.ValidID(id) || strings.Contains(id, "/") {
		writeAPIError(w, 400, "bad_request", "invalid grant ID")
		return
	}
	grant, err := h.localPermissionBackend.GetLocalPermissionGrant(r.Context(), id)
	if err != nil {
		writeLocalPermissionError(w, err)
		return
	}
	ownerTeamID := grant.TeamID
	if h.access.owners != nil {
		owner, ownerErr := h.access.owners.ResolveClusterOwner(r.Context(), grant.ClusterID)
		if ownerErr == nil {
			ownerTeamID = owner.TeamID
		}
	}
	admin := webLocalPermissionAdmin{access: h.access}
	if err := admin.AuthorizeLocalPermissionGrant(r.Context(), identity.ActorRef{Kind: identity.ActorUser, ID: session.UserID}, grant.Principal,
		grant.ClusterID, ownerTeamID, authorization.LocalPermissionRead, grant.CreatedBy); err != nil {
		writeDomainError(w, err)
		return
	}
	writeAPIJSON(w, http.StatusOK, localPermissionDTO(grant))
}

type localPermissionView struct {
	ID               string                                  `json:"id"`
	Revision         uint64                                  `json:"revision"`
	PrincipalID      string                                  `json:"principalId"`
	Permission       string                                  `json:"permission"`
	ClusterID        string                                  `json:"clusterId"`
	TeamID           string                                  `json:"teamId,omitempty"`
	State            authorization.LocalPermissionGrantState `json:"state"`
	ExpiresAt        time.Time                               `json:"expiresAt"`
	CreatedBy        identity.ActorRef                       `json:"createdBy"`
	LastMutationID   string                                  `json:"lastMutationId"`
	LastAuditEventID string                                  `json:"lastAuditEventId"`
}

func localPermissionDTO(g authorization.LocalPermissionGrant) localPermissionView {
	return localPermissionView{ID: g.ID, Revision: g.Revision, PrincipalID: g.Principal.ID, Permission: string(g.Permission),
		ClusterID: g.ClusterID, TeamID: g.TeamID, State: g.State, ExpiresAt: g.ExpiresAt, CreatedBy: g.CreatedBy,
		LastMutationID: g.LastMutationID, LastAuditEventID: g.LastAuditEventID}
}

func decodeLocalPermissionBody(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, controlsBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("extra body value")
		}
		return err
	}
	return nil
}

func writeLocalPermissionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, authorization.ErrNotFound):
		writeAPIError(w, 404, "not_found", "local permission grant not found")
	case errors.Is(err, authorization.ErrForbidden):
		writeAPIError(w, 403, "forbidden", "operation is not permitted")
	case errors.Is(err, authorization.ErrConflict):
		writeAPIError(w, 409, "conflict", "local permission grant changed")
	case errors.Is(err, authorization.ErrInvalid):
		writeAPIError(w, 400, "bad_request", "invalid local permission request")
	default:
		writeAPIError(w, 503, "unavailable", "local permission service unavailable")
	}
}
