// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/schedule"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

type DesktopScheduleInput struct {
	PlanID       string                `json:"plan_id"`
	PlanDigest   string                `json:"plan_digest"`
	Cron         string                `json:"cron"`
	TimeZone     string                `json:"time_zone"`
	MissedPolicy schedule.MissedPolicy `json:"missed_policy"`
}

func (a *App) desktopScheduleGraph() (*phase3file.Store, error) {
	if a == nil || a.webPlan || a.store == nil {
		return nil, schedule.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return nil, schedule.ErrUnavailable
	}
	g := graphStore.Phase3Graph()
	if g == nil || g.Schedules == nil || g.Plans == nil || g.Runs == nil {
		return nil, schedule.ErrUnavailable
	}
	return g, nil
}

func (a *App) CreateDesktopSchedule(input DesktopScheduleInput) (schedule.Schedule, error) {
	if err := a.authz(auth.PermOperate); err != nil {
		return schedule.Schedule{}, err
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return schedule.Schedule{}, err
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return schedule.Schedule{}, schedule.ErrUnavailable
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	p, err := g.Plans.GetPlan(context.Background(), owner, input.PlanID)
	if err != nil || p.Validate() != nil || !p.Owner.Equal(owner) || p.Digest != input.PlanDigest ||
		p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous || !time.Now().Before(p.Payload.Expiry.CommitExpiresAt) {
		return schedule.Schedule{}, run.ErrPlanMismatch
	}
	mode := schedule.Mode(p.Payload.Policy.Decision)
	if mode != schedule.ModeObserve && mode != schedule.ModeAssisted && mode != schedule.ModeAutonomous {
		return schedule.Schedule{}, schedule.ErrInvalid
	}
	for _, identity := range p.Payload.Identities {
		if identity.Kind == plan.IdentityBindingLocalUser {
			return schedule.Schedule{}, run.ErrForbidden
		}
	}
	if input.MissedPolicy == schedule.MissedCoalesce && mode != schedule.ModeObserve {
		return schedule.Schedule{}, schedule.ErrInvalid
	}
	id, err := (target.RandomIDs{}).NewID("schedule")
	if err != nil {
		return schedule.Schedule{}, schedule.ErrUnavailable
	}
	s := schedule.Schedule{ID: id, Owner: owner, PlanID: p.ID, PlanDigest: p.Digest, Cron: input.Cron,
		TimeZone: input.TimeZone, Mode: mode, Missed: input.MissedPolicy, Enabled: true,
		CreatedBy: plan.ActorRef{Kind: "user", ID: user.ID}, CreatedAt: time.Now().UTC(), Revision: 1}
	if err := s.Validate(); err != nil {
		return schedule.Schedule{}, err
	}
	if err := g.Schedules.Create(context.Background(), s); err != nil {
		return schedule.Schedule{}, err
	}
	if a.audit != nil {
		a.audit.Record(auditEventSchedule(user.ID, "CreateDesktopSchedule", s.ID))
	}
	return s, nil
}

func (a *App) ListDesktopSchedules() ([]schedule.Schedule, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return nil, err
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return nil, err
	}
	items, err := g.Schedules.List(context.Background())
	if err != nil {
		return nil, err
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	for _, s := range items {
		if !s.Owner.Equal(owner) {
			return nil, schedule.ErrUnavailable
		}
	}
	return items, nil
}

func (a *App) ListDesktopScheduleOccurrences(id string) ([]schedule.Occurrence, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return nil, err
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return nil, err
	}
	s, err := g.Schedules.Get(context.Background(), id)
	if err != nil {
		return nil, err
	}
	if !s.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}) {
		return nil, schedule.ErrNotFound
	}
	return g.Schedules.ListOccurrences(context.Background(), id)
}

func (a *App) SetDesktopScheduleEnabled(id string, expectedRevision uint64, enabled bool) (schedule.Schedule, error) {
	if err := a.authz(auth.PermOperate); err != nil {
		return schedule.Schedule{}, err
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return schedule.Schedule{}, err
	}
	s, err := g.Schedules.Get(context.Background(), id)
	if err != nil {
		return schedule.Schedule{}, err
	}
	if !s.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}) || s.Revision != expectedRevision {
		return schedule.Schedule{}, schedule.ErrConflict
	}
	user, err := a.auth.Current()
	if err != nil || user == nil {
		return schedule.Schedule{}, schedule.ErrUnavailable
	}
	s.Enabled, s.Revision = enabled, expectedRevision+1
	if err := g.Schedules.Update(context.Background(), s, expectedRevision); err != nil {
		return schedule.Schedule{}, err
	}
	action := "DisableDesktopSchedule"
	if enabled {
		action = "EnableDesktopSchedule"
	}
	if a.audit != nil {
		a.audit.Record(auditEventSchedule(user.ID, action, s.ID))
	}
	return s, nil
}

func (a *App) DeleteDesktopSchedule(id string, expectedRevision uint64) error {
	if err := a.authz(auth.PermWrite); err != nil {
		return err
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return err
	}
	s, err := g.Schedules.Get(context.Background(), id)
	if err != nil {
		return err
	}
	if !s.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}) {
		return schedule.ErrNotFound
	}
	user, err := a.auth.Current()
	if err != nil || user == nil {
		return schedule.ErrUnavailable
	}
	if err := g.Schedules.Delete(context.Background(), id, expectedRevision); err != nil {
		return err
	}
	if a.audit != nil {
		a.audit.Record(auditEventSchedule(user.ID, "DeleteDesktopSchedule", s.ID))
	}
	return nil
}

func (a *App) startScheduleRuntime(ctx context.Context) {
	if a == nil || a.scheduleCancel != nil {
		return
	}
	g, err := a.desktopScheduleGraph()
	if err != nil {
		return
	}
	service, err := run.NewScheduledRunService(run.ScheduledRunServiceDeps{
		Plans: g.Plans, Actions: runActionCatalogValidator{catalog: a.planCatalog}, Runs: g.Runs,
		Authorizer: desktopScheduleRunAuthorizer{repo: g.Schedules, plans: g.Plans}, SchedulerID: "desktop",
	})
	if err != nil {
		slog.Error("desktop schedule: Run service unavailable", "error", err)
		return
	}
	rt, err := schedule.NewRuntime(g.Schedules, desktopScheduleDispatcher{service: service, audit: a.audit}, 15*time.Second, time.Now)
	if err != nil {
		slog.Error("desktop schedule: runtime unavailable", "error", err)
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	a.scheduleCancel = cancel
	a.scheduleDone = make(chan struct{})
	go func() { defer close(a.scheduleDone); rt.Start(runCtx) }()
}

func (a *App) stopScheduleRuntime() {
	if a == nil || a.scheduleCancel == nil {
		return
	}
	a.scheduleCancel()
	a.scheduleCancel = nil
	if a.scheduleDone != nil {
		<-a.scheduleDone
		a.scheduleDone = nil
	}
}

type desktopScheduleRunAuthorizer struct {
	repo  schedule.Repository
	plans run.PlanReader
}

type desktopExecutionFacts struct {
	graph               *phase3file.Store
	normal              securitygate.Facts
	revalidator         *DesktopFactRevalidator
	scheduledAuthorizer desktopScheduleRunAuthorizer
}

func (f desktopExecutionFacts) ValidateExecutionFacts(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
	if f.graph == nil || f.normal == nil {
		return run.ErrUnavailable
	}
	return f.graph.Coord.WithExclusive(ctx, func(locked context.Context) error {
		return f.normal.ValidateExecutionFacts(locked, owner, p)
	})
}

func (f desktopExecutionFacts) ValidateScheduledExecutionFacts(ctx context.Context, owner plan.OwnerScope, p plan.Plan, rn engine.Run) error {
	if f.graph == nil || f.revalidator == nil || rn.RequestedBy != (plan.ActorRef{Kind: "scheduler", ID: "desktop"}) || rn.CorrelationRef == "" ||
		rn.PlanID != p.ID || rn.PlanDigest != p.Digest || !rn.Owner.Equal(owner) {
		return run.ErrForbidden
	}
	if err := f.scheduledAuthorizer.AuthorizeScheduledRun(ctx, rn.CorrelationRef, owner, p.ID, run.Digest(p.Digest), false); err != nil {
		return err
	}
	return f.graph.Coord.WithExclusive(ctx, func(locked context.Context) error {
		return f.revalidator.ValidateScheduledForExecution(locked, owner, p)
	})
}

func (a desktopScheduleRunAuthorizer) AuthorizeScheduledRun(ctx context.Context, scheduleID string, owner plan.OwnerScope, planID string, digest run.Digest, requireEnabled bool) error {
	if a.repo == nil || a.plans == nil || ctx.Err() != nil || owner != (plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}) {
		return run.ErrForbidden
	}
	s, err := a.repo.Get(ctx, scheduleID)
	if err != nil {
		return run.ErrUnavailable
	}
	if (requireEnabled && !s.Enabled) || s.ID != scheduleID || !s.Owner.Equal(owner) || s.PlanID != planID || run.Digest(s.PlanDigest) != digest {
		return run.ErrForbidden
	}
	p, err := a.plans.GetPlan(ctx, owner, planID)
	if err != nil {
		return run.ErrUnavailable
	}
	if p.Validate() != nil || !p.Owner.Equal(owner) || p.ID != planID || run.Digest(p.Digest) != digest ||
		p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous {
		return run.ErrPlanMismatch
	}
	for _, identity := range p.Payload.Identities {
		if identity.Kind == plan.IdentityBindingLocalUser {
			return run.ErrForbidden
		}
	}
	return nil
}

type desktopScheduleDispatcher struct {
	service *run.ScheduledRunService
	audit   *audit.Logger
}

func (d desktopScheduleDispatcher) Resolve(ctx context.Context, s schedule.Schedule, o schedule.Occurrence) (string, bool, error) {
	key, err := run.ScheduledOccurrenceKey(s.ID, o.Scheduled)
	if err != nil {
		return "", false, err
	}
	receipt, found, err := d.service.ResolveScheduledRun(ctx, s.ID, s.Owner, s.PlanID, run.Digest(s.PlanDigest), key)
	if err != nil {
		if errors.Is(err, run.ErrForbidden) || errors.Is(err, run.ErrPlanMismatch) {
			return "", false, schedule.ErrRejected
		}
		return "", false, err
	}
	if !found {
		return "", false, nil
	}
	return string(receipt.Run().ID()), true, nil
}

func (d desktopScheduleDispatcher) Create(ctx context.Context, s schedule.Schedule, o schedule.Occurrence) (string, error) {
	key, err := run.ScheduledOccurrenceKey(s.ID, o.Scheduled)
	if err != nil {
		return "", err
	}
	receipt, err := d.service.CreateScheduledRun(ctx, s.ID, s.Owner, s.PlanID, run.Digest(s.PlanDigest), key)
	if err != nil {
		if errors.Is(err, run.ErrForbidden) || errors.Is(err, run.ErrPlanMismatch) {
			return "", schedule.ErrRejected
		}
		return "", err
	}
	if d.audit != nil {
		d.audit.Record(audit.Event{User: "scheduler", Action: "CreateScheduledRun", Result: audit.ResultOK,
			Detail: "schedule=" + s.ID + " occurrence=" + string(key) + " run=" + string(receipt.Run().ID()), Source: "desktop"})
	}
	return string(receipt.Run().ID()), nil
}

// auditEventSchedule keeps schedule audit provenance small and avoids copying mutable configuration.
func auditEventSchedule(user, action, id string) audit.Event {
	return audit.Event{User: user, Action: action, Result: audit.ResultOK, Detail: "schedule=" + id, Source: "desktop"}
}
