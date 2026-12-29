// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// WebTriggerSourceInput is the public configuration contract. Private signing keys are
// owned by the external source and are never accepted or returned by Kubron.
type WebTriggerSourceInput struct {
	ID                 string                           `json:"id"`
	SourceType         string                           `json:"sourceType"`
	Principal          identity.PrincipalRef            `json:"principal"`
	KeyID              string                           `json:"keyId"`
	PublicKey          []byte                           `json:"publicKey,omitempty"`
	AllowedEvents      []trigger.EventVersion           `json:"allowedEvents"`
	Mappings           map[string][]trigger.ActionCandidate `json:"mappings"`
	TargetBindings     map[string]trigger.TargetBinding `json:"targetBindings"`
	MaxEventAgeSeconds int64                            `json:"maxEventAgeSeconds"`
	RateLimitPerMinute int                              `json:"rateLimitPerMinute"`
	State              trigger.SourceState              `json:"state"`
}

// WebTriggerSourceView omits public key bytes and all audit mutation identifiers.
type WebTriggerSourceView struct {
	ID                 string                           `json:"id"`
	SourceType         string                           `json:"sourceType"`
	Principal          identity.PrincipalRef            `json:"principal"`
	KeyID              string                           `json:"keyId"`
	AllowedEvents      []trigger.EventVersion           `json:"allowedEvents"`
	Mappings           map[string][]trigger.ActionCandidate `json:"mappings"`
	TargetBindings     map[string]trigger.TargetBinding `json:"targetBindings"`
	MaxEventAgeSeconds int64                            `json:"maxEventAgeSeconds"`
	RateLimitPerMinute int                              `json:"rateLimitPerMinute"`
	State              trigger.SourceState              `json:"state"`
	Revision           uint64                           `json:"revision"`
	CreatedAt          time.Time                        `json:"createdAt"`
	UpdatedAt          time.Time                        `json:"updatedAt"`
}

type webTriggerSourceAccess struct{ app *App }

func (w webTriggerSourceAccess) AuthorizeTriggerSourceMutation(ctx context.Context, actor identity.ActorRef, organizationID, _ string) error {
	if w.app == nil || ctx.Err() != nil || actor.Kind != identity.ActorUser || !w.app.sessionView {
		return trigger.ErrUnauthenticated
	}
	pg, ok := w.app.postgresStore()
	if !ok || pg.OrgID() != organizationID {
		return trigger.ErrUnauthenticated
	}
	return (webIdentityAdminAuthorizer{app: w.app}).authorizeOwner(ctx, actor,
		identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: organizationID})
}

func (a *App) webTriggerSourceAdmin() (*pgstore.Store, *pgstore.TriggerBackend, *identity.Service, identity.ActorRef, context.Context, context.CancelFunc, error) {
	if a == nil || !a.sessionView || a.auth == nil {
		return nil, nil, nil, identity.ActorRef{}, nil, func() {}, trigger.ErrUnauthenticated
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, nil, nil, identity.ActorRef{}, nil, func() {}, trigger.ErrUnauthenticated
	}
	if _, err := a.auth.Check(auth.PermUsersManage); err != nil {
		return nil, nil, nil, identity.ActorRef{}, nil, func() {}, trigger.ErrUnauthenticated
	}
	pg, ok := a.postgresStore()
	if !ok || pg == nil || pg.CriticalRecorder() == nil {
		return nil, nil, nil, identity.ActorRef{}, nil, func() {}, trigger.ErrUnavailable
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	identityService, err := identity.NewService(pg.IdentityBackend(), pg.CriticalRecorder(),
		webIdentityAdminAuthorizer{app: a}, webIdentityClusterOwner{owners: store.NewTargetOwnership(a.store)})
	if err != nil {
		return nil, nil, nil, identity.ActorRef{}, nil, func() {}, trigger.ErrUnavailable
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	return pg, pg.TriggerBackend(), identityService, actor, ctx, cancel, nil
}

func webTriggerSourceView(source trigger.Source) WebTriggerSourceView {
	return WebTriggerSourceView{
		ID: source.ID, SourceType: source.SourceType, Principal: source.Principal, KeyID: source.KeyID,
		AllowedEvents: append([]trigger.EventVersion(nil), source.AllowedEvents...),
		Mappings: source.Mappings, TargetBindings: source.TargetBindings,
		MaxEventAgeSeconds: int64(source.MaxEventAge / time.Second),
		RateLimitPerMinute: source.RateLimitPerMinute, State: source.State, Revision: source.Revision,
		CreatedAt: source.CreatedAt, UpdatedAt: source.UpdatedAt,
	}
}

func (a *App) ListWebTriggerSources() ([]WebTriggerSourceView, error) {
	_, backend, _, _, ctx, cancel, err := a.webTriggerSourceAdmin()
	if err != nil { return nil, err }
	defer cancel()
	if backend == nil { return nil, trigger.ErrUnavailable }
	sources, err := backend.ListSources(ctx, 100)
	if err != nil { return nil, err }
	out := make([]WebTriggerSourceView, 0, len(sources))
	for _, source := range sources { out = append(out, webTriggerSourceView(source)) }
	return out, nil
}

func (a *App) PutWebTriggerSource(input WebTriggerSourceInput, expectedRevision uint64) (WebTriggerSourceView, error) {
	return a.putWebTriggerSource(input, expectedRevision, false)
}

// RevokeWebTriggerSource is terminal and revision-fenced; a revoked source cannot be re-enabled.
func (a *App) RevokeWebTriggerSource(keyID string, expectedRevision uint64) (WebTriggerSourceView, error) {
	pg, backend, _, _, ctx, cancel, err := a.webTriggerSourceAdmin()
	if err != nil { return WebTriggerSourceView{}, err }
	if backend == nil { cancel(); return WebTriggerSourceView{}, trigger.ErrUnavailable }
	current, err := backend.GetSourceForManagement(ctx, keyID)
	cancel()
	if err != nil || current.Revision != expectedRevision || current.State == trigger.SourceRevoked {
		return WebTriggerSourceView{}, trigger.ErrConflict
	}
	return a.putWebTriggerSource(WebTriggerSourceInput{
		ID: current.ID, SourceType: current.SourceType, Principal: current.Principal, KeyID: current.KeyID,
		PublicKey: append([]byte(nil), current.PublicKey...), AllowedEvents: current.AllowedEvents,
		Mappings: current.Mappings, TargetBindings: current.TargetBindings,
		MaxEventAgeSeconds: int64(current.MaxEventAge / time.Second),
		RateLimitPerMinute: current.RateLimitPerMinute, State: trigger.SourceRevoked,
	}, expectedRevision, true)
}

func (a *App) putWebTriggerSource(input WebTriggerSourceInput, expectedRevision uint64, revoke bool) (WebTriggerSourceView, error) {
	pg, backend, identities, actor, ctx, cancel, err := a.webTriggerSourceAdmin()
	if err != nil { return WebTriggerSourceView{}, err }
	defer cancel()
	if backend == nil || input.Principal.Kind != identity.PrincipalService ||
		input.Principal.OrgID != pg.OrgID() || input.Principal.TeamID != "" ||
		input.Principal.Validate() != nil || expectedRevision == ^uint64(0) {
		return WebTriggerSourceView{}, trigger.ErrInvalid
	}
	principal, err := identities.Resolve(ctx, input.Principal)
	if err != nil || principal.State != identity.IdentityActive ||
		principal.Owner.Kind != identity.OwnerOrganization || principal.Owner.OrgID != pg.OrgID() {
		return WebTriggerSourceView{}, trigger.ErrSourceDisabled
	}
	if input.State != trigger.SourceEnabled && input.State != trigger.SourceDisabled && !(revoke && input.State == trigger.SourceRevoked) {
		return WebTriggerSourceView{}, trigger.ErrInvalid
	}
	for _, event := range input.AllowedEvents {
		version, parseErr := strconv.ParseUint(event.Version, 10, 32)
		if parseErr != nil || version == 0 { return WebTriggerSourceView{}, trigger.ErrInvalid }
		candidates := input.Mappings[event.Type+"@"+event.Version]
		if len(candidates) != 1 || !candidates[0].HasStaticPlanMapping() {
			return WebTriggerSourceView{}, trigger.ErrInvalid
		}
	}
	now := time.Now().UTC()
	createdAt := now
	publicKey := append([]byte(nil), input.PublicKey...)
	if expectedRevision > 0 {
		current, readErr := backend.GetSourceForManagement(ctx, input.KeyID)
		if readErr != nil || current.ID != input.ID || current.Revision != expectedRevision || current.State == trigger.SourceRevoked {
			return WebTriggerSourceView{}, trigger.ErrConflict
		}
		createdAt = current.CreatedAt
		if len(publicKey) == 0 { publicKey = append([]byte(nil), current.PublicKey...) }
	}
	mutationID, err := desktopTriggerID("mut-")
	if err != nil { return WebTriggerSourceView{}, err }
	auditEventID, err := desktopTriggerID("evt-")
	if err != nil { return WebTriggerSourceView{}, err }
	source := trigger.Source{
		ID: input.ID, OrganizationID: pg.OrgID(), SourceType: input.SourceType, Principal: input.Principal,
		KeyID: input.KeyID, PublicKey: publicKey, AllowedEvents: append([]trigger.EventVersion(nil), input.AllowedEvents...),
		Mappings: input.Mappings, TargetBindings: input.TargetBindings,
		MaxEventAge: time.Duration(input.MaxEventAgeSeconds) * time.Second,
		RateLimitPerMinute: input.RateLimitPerMinute, State: input.State,
		Revision: expectedRevision + 1, CreatedAt: createdAt, UpdatedAt: now,
		MutationID: mutationID, LastAuditEventID: auditEventID,
	}
	manager := trigger.RegistryManager{Authorizer: webTriggerSourceAccess{app: a}, Repository: backend, Audit: pg.CriticalRecorder()}
	stored, err := manager.Put(ctx, source, expectedRevision, actor, mutationID, auditEventID)
	if err != nil { return WebTriggerSourceView{}, err }
	return webTriggerSourceView(stored), nil
}
