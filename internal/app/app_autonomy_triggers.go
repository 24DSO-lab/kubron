// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type WebTriggerSourceInput struct {
	ID                 string                               `json:"id"`
	SourceType         string                               `json:"sourceType"`
	Principal          identity.PrincipalRef                `json:"principal"`
	KeyID              string                               `json:"keyId"`
	PublicKey          []byte                               `json:"publicKey"`
	AllowedEvents      []trigger.EventVersion               `json:"allowedEvents"`
	Mappings           map[string][]trigger.ActionCandidate `json:"mappings"`
	TargetBindings     map[string]trigger.TargetBinding     `json:"targetBindings"`
	MaxEventAgeSeconds int64                                `json:"maxEventAgeSeconds"`
	RateLimitPerMinute int                                  `json:"rateLimitPerMinute"`
	State              trigger.SourceState                  `json:"state"`
}

type WebTriggerReceiptView struct {
	ID           string `json:"id"`
	SourceID     string `json:"sourceId"`
	TriggerID    string `json:"triggerId"`
	EventType    string `json:"eventType"`
	EventVersion string `json:"eventVersion"`
	State        string `json:"state"`
	ReasonCode   string `json:"reasonCode,omitempty"`
	PlanID       string `json:"planId,omitempty"`
	RunID        string `json:"runId,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

type WebTriggerSourceView struct {
	ID                 string                               `json:"id"`
	SourceType         string                               `json:"sourceType"`
	Principal          identity.PrincipalRef                `json:"principal"`
	KeyID              string                               `json:"keyId"`
	PublicKey          []byte                               `json:"publicKey"`
	AllowedEvents      []trigger.EventVersion               `json:"allowedEvents"`
	Mappings           map[string][]trigger.ActionCandidate `json:"mappings"`
	TargetBindings     map[string]trigger.TargetBinding     `json:"targetBindings"`
	MaxEventAgeSeconds int64                                `json:"maxEventAgeSeconds"`
	RateLimitPerMinute int                                  `json:"rateLimitPerMinute"`
	State              trigger.SourceState                  `json:"state"`
	Revision           uint64                               `json:"revision"`
	CreatedAt          string                               `json:"createdAt"`
	UpdatedAt          string                               `json:"updatedAt"`
}

type webTriggerSourceAccess struct{ app *App }

func (w webTriggerSourceAccess) AuthorizeTriggerSourceMutation(ctx context.Context, actor identity.ActorRef, organizationID, _ string) error {
	if ctx.Err() != nil || w.app == nil || !w.app.sessionView || w.app.auth == nil ||
		actor.Kind != identity.ActorUser || actor.Validate() != nil {
		return trigger.ErrUnauthenticated
	}
	pg, ok := w.app.postgresStore()
	if !ok || pg == nil || pg.OrgID() != organizationID {
		return trigger.ErrUnauthenticated
	}
	user, err := w.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return trigger.ErrUnauthenticated
	}
	if _, err := w.app.auth.Check(auth.PermUsersManage); err != nil {
		return trigger.ErrUnauthenticated
	}
	return nil
}

func (a *App) webTriggerSourceDependencies() (context.Context, context.CancelFunc, *pgstore.Store, *pgstore.TriggerBackend, audit.CriticalRecorder, identity.ActorRef, error) {
	if a == nil || !a.sessionView || a.auth == nil {
		return nil, func() {}, nil, nil, nil, identity.ActorRef{}, trigger.ErrUnavailable
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, func() {}, nil, nil, nil, identity.ActorRef{}, trigger.ErrUnauthenticated
	}
	if _, err := a.auth.Check(auth.PermUsersManage); err != nil {
		return nil, func() {}, nil, nil, nil, identity.ActorRef{}, trigger.ErrUnauthenticated
	}
	pg, ok := a.postgresStore()
	if !ok || pg == nil || pg.TriggerBackend() == nil || pg.CriticalRecorder() == nil {
		return nil, func() {}, nil, nil, nil, identity.ActorRef{}, trigger.ErrUnavailable
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	return ctx, cancel, pg, pg.TriggerBackend(), pg.CriticalRecorder(),
		identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}, nil
}

func webTriggerSourceView(source trigger.Source) WebTriggerSourceView {
	return WebTriggerSourceView{
		ID: source.ID, SourceType: source.SourceType, Principal: source.Principal, KeyID: source.KeyID,
		PublicKey: append([]byte(nil), source.PublicKey...), AllowedEvents: append([]trigger.EventVersion(nil), source.AllowedEvents...),
		Mappings: source.Mappings, TargetBindings: source.TargetBindings,
		MaxEventAgeSeconds: int64(source.MaxEventAge / time.Second), RateLimitPerMinute: source.RateLimitPerMinute,
		State: source.State, Revision: source.Revision,
		CreatedAt: source.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: source.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (a *App) ListWebTriggerSources() ([]WebTriggerSourceView, error) {
	ctx, cancel, _, backend, _, _, err := a.webTriggerSourceDependencies()
	if err != nil {
		return nil, err
	}
	defer cancel()
	sources, err := backend.ListSources(ctx, 100)
	if err != nil || len(sources) >= 100 {
		return nil, trigger.ErrUnavailable
	}
	out := make([]WebTriggerSourceView, 0, len(sources))
	for _, source := range sources {
		out = append(out, webTriggerSourceView(source))
	}
	return out, nil
}

func (a *App) GetWebTriggerSource(keyID string) (WebTriggerSourceView, error) {
	ctx, cancel, _, backend, _, _, err := a.webTriggerSourceDependencies()
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	defer cancel()
	source, err := backend.GetSourceForManagement(ctx, keyID)
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	return webTriggerSourceView(source), nil
}

func (a *App) putWebTriggerSource(ctx context.Context, pg *pgstore.Store, backend *pgstore.TriggerBackend,
	recorder audit.CriticalRecorder, actor identity.ActorRef, input WebTriggerSourceInput,
	expectedRevision uint64) (WebTriggerSourceView, error) {
	if expectedRevision == ^uint64(0) || input.MaxEventAgeSeconds <= 0 ||
		input.MaxEventAgeSeconds > int64(trigger.MaxEventAge/time.Second) || len(input.TargetBindings) == 0 {
		return WebTriggerSourceView{}, trigger.ErrInvalid
	}
	now := time.Now().UTC()
	createdAt := now
	if expectedRevision > 0 {
		current, err := backend.GetSourceForManagement(ctx, input.KeyID)
		if err != nil || current.ID != input.ID || current.Revision != expectedRevision {
			return WebTriggerSourceView{}, trigger.ErrConflict
		}
		if current.State == trigger.SourceRevoked && input.State != trigger.SourceRevoked {
			return WebTriggerSourceView{}, trigger.ErrConflict
		}
		createdAt = current.CreatedAt
		if len(input.PublicKey) == 0 {
			input.PublicKey = append([]byte(nil), current.PublicKey...)
		}
	} else if input.State != trigger.SourceDisabled {
		// New sources start disabled. Enabling is a separate, revision-fenced operation.
		return WebTriggerSourceView{}, trigger.ErrInvalid
	}
	for _, event := range input.AllowedEvents {
		version, parseErr := strconv.ParseUint(event.Version, 10, 32)
		if parseErr != nil || version == 0 {
			return WebTriggerSourceView{}, trigger.ErrInvalid
		}
		candidates := input.Mappings[event.Type+"@"+event.Version]
		if len(candidates) != 1 || !candidates[0].HasStaticPlanMapping() {
			return WebTriggerSourceView{}, trigger.ErrInvalid
		}
	}
	mutationID, err := desktopTriggerID("mut-")
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	auditEventID, err := desktopTriggerID("evt-")
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	source := trigger.Source{
		ID: input.ID, OrganizationID: pg.OrgID(), SourceType: input.SourceType, Principal: input.Principal,
		KeyID: input.KeyID, PublicKey: append([]byte(nil), input.PublicKey...),
		AllowedEvents: append([]trigger.EventVersion(nil), input.AllowedEvents...),
		Mappings:      input.Mappings, TargetBindings: input.TargetBindings,
		MaxEventAge:        time.Duration(input.MaxEventAgeSeconds) * time.Second,
		RateLimitPerMinute: input.RateLimitPerMinute, State: input.State,
		Revision: expectedRevision + 1, CreatedAt: createdAt, UpdatedAt: now,
		MutationID: mutationID, LastAuditEventID: auditEventID,
	}
	if source.Validate() != nil {
		return WebTriggerSourceView{}, trigger.ErrInvalid
	}
	manager := trigger.RegistryManager{Authorizer: webTriggerSourceAccess{app: a}, Repository: backend, Audit: recorder}
	stored, err := manager.Put(ctx, source, expectedRevision, actor, mutationID, auditEventID)
	if err != nil {
		if errors.Is(err, trigger.ErrInvalid) || errors.Is(err, trigger.ErrConflict) ||
			errors.Is(err, trigger.ErrUnauthenticated) {
			return WebTriggerSourceView{}, err
		}
		return WebTriggerSourceView{}, trigger.ErrUnavailable
	}
	return webTriggerSourceView(stored), nil
}

func (a *App) SetWebTriggerSource(input WebTriggerSourceInput, expectedRevision uint64) (WebTriggerSourceView, error) {
	ctx, cancel, pg, backend, recorder, actor, err := a.webTriggerSourceDependencies()
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	defer cancel()
	return a.putWebTriggerSource(ctx, pg, backend, recorder, actor, input, expectedRevision)
}

func setWebTriggerSourceState(ctx context.Context, a *App, pg *pgstore.Store, backend *pgstore.TriggerBackend,
	recorder audit.CriticalRecorder, actor identity.ActorRef, keyID string, expectedRevision uint64,
	state trigger.SourceState) (WebTriggerSourceView, error) {
	current, err := backend.GetSourceForManagement(ctx, keyID)
	if err != nil || current.Revision != expectedRevision {
		return WebTriggerSourceView{}, trigger.ErrConflict
	}
	if current.State == trigger.SourceRevoked && state != trigger.SourceRevoked {
		return WebTriggerSourceView{}, trigger.ErrConflict
	}
	input := WebTriggerSourceInput{
		ID: current.ID, SourceType: current.SourceType, Principal: current.Principal, KeyID: current.KeyID,
		PublicKey: append([]byte(nil), current.PublicKey...), AllowedEvents: append([]trigger.EventVersion(nil), current.AllowedEvents...),
		Mappings: current.Mappings, TargetBindings: current.TargetBindings,
		MaxEventAgeSeconds: int64(current.MaxEventAge / time.Second), RateLimitPerMinute: current.RateLimitPerMinute, State: state,
	}
	return a.putWebTriggerSource(ctx, pg, backend, recorder, actor, input, expectedRevision)
}

func (a *App) SetWebTriggerSourceState(keyID string, expectedRevision uint64, state trigger.SourceState) (WebTriggerSourceView, error) {
	ctx, cancel, pg, backend, recorder, actor, err := a.webTriggerSourceDependencies()
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	defer cancel()
	return setWebTriggerSourceState(ctx, a, pg, backend, recorder, actor, keyID, expectedRevision, state)
}

func (a *App) RevokeWebTriggerSource(keyID string, expectedRevision uint64) (WebTriggerSourceView, error) {
	ctx, cancel, pg, backend, recorder, actor, err := a.webTriggerSourceDependencies()
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	defer cancel()
	return setWebTriggerSourceState(ctx, a, pg, backend, recorder, actor, keyID, expectedRevision, trigger.SourceRevoked)
}

func (a *App) PutWebTriggerSource(input WebTriggerSourceInput, expectedRevision uint64) (WebTriggerSourceView, error) {
	ctx, cancel, pg, backend, recorder, actor, err := a.webTriggerSourceDependencies()
	if err != nil {
		return WebTriggerSourceView{}, err
	}
	defer cancel()
	return a.putWebTriggerSource(ctx, pg, backend, recorder, actor, input, expectedRevision)
}

func (a *App) ListWebTriggerReceipts(sourceID string, limit int) ([]WebTriggerReceiptView, error) {
	ctx, cancel, pg, backend, _, _, err := a.webTriggerSourceDependencies()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if limit < 1 || limit > 100 || !identity.ValidID(sourceID) {
		return nil, trigger.ErrInvalid
	}
	if _, err := backend.GetSourceByID(ctx, pg.OrgID(), sourceID); err != nil {
		return nil, trigger.ErrNotFound
	}
	receipts, err := backend.ListReceiptsForSource(ctx, pg.OrgID(), sourceID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]WebTriggerReceiptView, 0, len(receipts))
	for _, receipt := range receipts {
		out = append(out, WebTriggerReceiptView{
			ID: receipt.ID, SourceID: receipt.SourceID, TriggerID: receipt.TriggerID,
			EventType: receipt.EventType, EventVersion: receipt.EventVersion, State: string(receipt.State),
			ReasonCode: receipt.ReasonCode, PlanID: receipt.PlanID, RunID: receipt.RunID,
			CreatedAt: receipt.CreatedAt.UTC().Format(time.RFC3339Nano),
			UpdatedAt: receipt.UpdatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	return out, nil
}
