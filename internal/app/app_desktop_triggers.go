// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
	triggerfile "github.com/24DSO-lab/kubron/internal/trigger/filestore"
)

// DesktopTriggerSource is the Wails-safe Trigger source projection. Timestamps are
// RFC3339 strings; mutation/audit identifiers and Organization ownership are server-set.
type DesktopTriggerSource struct {
	ID                 string
	SourceType         string
	Principal          identity.PrincipalRef
	KeyID              string
	PublicKey          []byte
	AllowedEvents      []trigger.EventVersion
	Mappings           map[string][]trigger.ActionCandidate
	TargetBindings     map[string]trigger.TargetBinding
	MaxEventAgeSeconds int64
	RateLimitPerMinute int
	State              trigger.SourceState
	Revision           uint64
	CreatedAt          string
	UpdatedAt          string
}

type desktopTriggerSourceAccess struct{ app *App }

func (a desktopTriggerSourceAccess) AuthorizeTriggerSourceMutation(ctx context.Context,
	actor identity.ActorRef, organizationID, _ string) error {
	if a.app == nil || actor.Kind != identity.ActorUser || organizationID != target.LocalOrgID {
		return autonomy.ErrForbidden
	}
	return desktopControlsAccess(a).authorize(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actor.ID})
}

func (a *App) desktopTriggerStore() (*triggerfile.Store, audit.CriticalRecorder, error) {
	if a == nil || a.store == nil || a.auth == nil {
		return nil, nil, trigger.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return nil, nil, trigger.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	if graph == nil || graph.Identity == nil {
		return nil, nil, trigger.ErrUnavailable
	}
	recorder := a.criticalAudit
	if recorder == nil {
		var err error
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			return nil, nil, trigger.ErrUnavailable
		}
		a.criticalAudit = recorder
	}
	if graph.Triggers == nil {
		if err := graph.OpenTriggers(recorder); err != nil {
			return nil, nil, trigger.ErrUnavailable
		}
	}
	return graph.Triggers, recorder, nil
}

func desktopTriggerID(prefix string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", trigger.ErrUnavailable
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

func desktopTriggerSourceView(source trigger.Source) DesktopTriggerSource {
	return DesktopTriggerSource{
		ID: source.ID, SourceType: source.SourceType, Principal: source.Principal, KeyID: source.KeyID,
		PublicKey: append([]byte(nil), source.PublicKey...), AllowedEvents: append([]trigger.EventVersion(nil), source.AllowedEvents...),
		Mappings: source.Mappings, TargetBindings: source.TargetBindings,
		MaxEventAgeSeconds: int64(source.MaxEventAge / time.Second), RateLimitPerMinute: source.RateLimitPerMinute,
		State: source.State, Revision: source.Revision,
		CreatedAt: source.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: source.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (a *App) ListTriggerSources(ctx context.Context) ([]DesktopTriggerSource, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return nil, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return nil, trigger.ErrUnauthenticated
	}
	if err := (desktopControlsAccess{app: a}).authorize(ctx, actor); err != nil {
		return nil, trigger.ErrUnauthenticated
	}
	sources, _, err := a.desktopTriggerStore()
	if err != nil {
		return nil, err
	}
	records, err := sources.ListSources(ctx, target.LocalOrgID)
	if err != nil {
		return nil, err
	}
	out := make([]DesktopTriggerSource, 0, len(records))
	for _, record := range records {
		out = append(out, desktopTriggerSourceView(record))
	}
	return out, nil
}

func (a *App) ReadTriggerSource(ctx context.Context, sourceID string) (DesktopTriggerSource, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopTriggerSource{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	if err := (desktopControlsAccess{app: a}).authorize(ctx, actor); err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	sources, _, err := a.desktopTriggerStore()
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	record, err := sources.GetSourceForManagement(ctx, target.LocalOrgID, sourceID)
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	return desktopTriggerSourceView(record), nil
}

// SetTriggerSource creates or updates one local Trigger source. The private signing key
// never enters Kubron; the caller supplies only the source public key. Server-owned
// mutation IDs, audit IDs, revision and timestamps are generated here.
func (a *App) SetTriggerSource(ctx context.Context, input DesktopTriggerSource,
	expectedRevision uint64) (DesktopTriggerSource, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopTriggerSource{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	if err := (desktopTriggerSourceAccess{app: a}).AuthorizeTriggerSourceMutation(ctx,
		identity.ActorRef{Kind: identity.ActorUser, ID: actor.ID}, target.LocalOrgID, input.ID); err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	sources, recorder, err := a.desktopTriggerStore()
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	now := time.Now().UTC()
	createdAt := now
	if expectedRevision > 0 {
		current, readErr := sources.GetSourceForManagement(ctx, target.LocalOrgID, input.ID)
		if readErr != nil || current.Revision != expectedRevision {
			return DesktopTriggerSource{}, trigger.ErrConflict
		}
		createdAt = current.CreatedAt
	}
	if expectedRevision == ^uint64(0) || input.MaxEventAgeSeconds <= 0 ||
		input.MaxEventAgeSeconds > int64(trigger.MaxEventAge/time.Second) || len(input.TargetBindings) == 0 {
		return DesktopTriggerSource{}, trigger.ErrInvalid
	}
	for _, event := range input.AllowedEvents {
		version, parseErr := strconv.ParseUint(event.Version, 10, 32)
		if parseErr != nil || version == 0 {
			return DesktopTriggerSource{}, trigger.ErrInvalid
		}
		candidates := input.Mappings[event.Type+"@"+event.Version]
		if len(candidates) != 1 || !candidates[0].HasStaticPlanMapping() {
			return DesktopTriggerSource{}, trigger.ErrInvalid
		}
	}
	mutationID, err := desktopTriggerID("mut-")
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	auditEventID, err := desktopTriggerID("evt-")
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	source := trigger.Source{
		ID: input.ID, OrganizationID: target.LocalOrgID, SourceType: input.SourceType,
		Principal: input.Principal, KeyID: input.KeyID, PublicKey: append([]byte(nil), input.PublicKey...),
		AllowedEvents: append([]trigger.EventVersion(nil), input.AllowedEvents...),
		Mappings:      input.Mappings, TargetBindings: input.TargetBindings,
		MaxEventAge:        time.Duration(input.MaxEventAgeSeconds) * time.Second,
		RateLimitPerMinute: input.RateLimitPerMinute, State: input.State,
		Revision: expectedRevision + 1, CreatedAt: createdAt, UpdatedAt: now,
		MutationID: mutationID, LastAuditEventID: auditEventID,
	}
	if source.Validate() != nil {
		return DesktopTriggerSource{}, trigger.ErrInvalid
	}
	manager := trigger.RegistryManager{
		Authorizer: desktopTriggerSourceAccess{app: a}, Repository: sources, Audit: recorder,
	}
	stored, err := manager.Put(ctx, source, expectedRevision,
		identity.ActorRef{Kind: identity.ActorUser, ID: actor.ID}, mutationID, auditEventID)
	if err != nil {
		if errors.Is(err, trigger.ErrInvalid) || errors.Is(err, trigger.ErrConflict) ||
			errors.Is(err, trigger.ErrUnauthenticated) {
			return DesktopTriggerSource{}, err
		}
		return DesktopTriggerSource{}, trigger.ErrUnavailable
	}
	return desktopTriggerSourceView(stored), nil
}

// RevokeDesktopTriggerSource отзывает Trigger source с Critical Audit и проверкой ревизии.
// Отозванный источник не принимает новые события.
func (a *App) RevokeDesktopTriggerSource(sourceID string, expectedRevision uint64) (DesktopTriggerSource, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopTriggerSource{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	if err := (desktopTriggerSourceAccess{app: a}).AuthorizeTriggerSourceMutation(context.Background(),
		identity.ActorRef{Kind: identity.ActorUser, ID: actor.ID}, target.LocalOrgID, sourceID); err != nil {
		return DesktopTriggerSource{}, trigger.ErrUnauthenticated
	}
	sources, recorder, err := a.desktopTriggerStore()
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	current, readErr := sources.GetSourceForManagement(ctx, target.LocalOrgID, sourceID)
	if readErr != nil || current.Revision != expectedRevision {
		return DesktopTriggerSource{}, trigger.ErrConflict
	}
	if current.State == trigger.SourceRevoked {
		return desktopTriggerSourceView(current), nil
	}
	current.State = trigger.SourceRevoked
	current.Revision++
	current.UpdatedAt = time.Now().UTC()
	mutationID, err := desktopTriggerID("mut-")
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	auditEventID, err := desktopTriggerID("evt-")
	if err != nil {
		return DesktopTriggerSource{}, err
	}
	current.MutationID = mutationID
	current.LastAuditEventID = auditEventID
	if current.Validate() != nil {
		return DesktopTriggerSource{}, trigger.ErrInvalid
	}
	manager := trigger.RegistryManager{
		Authorizer: desktopTriggerSourceAccess{app: a}, Repository: sources, Audit: recorder,
	}
	stored, err := manager.Put(ctx, current, expectedRevision,
		identity.ActorRef{Kind: identity.ActorUser, ID: actor.ID}, mutationID, auditEventID)
	if err != nil {
		if errors.Is(err, trigger.ErrInvalid) || errors.Is(err, trigger.ErrConflict) ||
			errors.Is(err, trigger.ErrUnauthenticated) {
			return DesktopTriggerSource{}, err
		}
		return DesktopTriggerSource{}, trigger.ErrUnavailable
	}
	return desktopTriggerSourceView(stored), nil
}
