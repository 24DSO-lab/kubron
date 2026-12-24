// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/schedule"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestDesktopSchedulerStartsInProcessWithoutWebServer(t *testing.T) {
	f := newRevalFixture(t)
	a := f.pa.app
	if a.webPlan {
		t.Fatal("test composition unexpectedly uses the Web Server")
	}
	a.startScheduleRuntime(context.Background())
	if a.scheduleCancel == nil || a.scheduleDone == nil {
		t.Fatal("Desktop-local scheduler did not start in the App process")
	}
	a.stopScheduleRuntime()
}

func TestDesktopScheduleLifecycleAuditIncludesCurrentActorActionAndID(t *testing.T) {
	f := newRevalFixture(t)
	a := f.pa.app
	actor, err := a.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	a.audit = audit.Open(t.TempDir())
	s := schedule.Schedule{ID: "schedule-audit-test", Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID},
		PlanID: f.plan.ID, PlanDigest: f.plan.Digest, Cron: "0 9 * * *", TimeZone: "UTC", Mode: schedule.ModeObserve,
		Missed: schedule.MissedSkip, Enabled: true, CreatedBy: plan.ActorRef{Kind: "user", ID: actor.ID},
		CreatedAt: time.Now().UTC(), Revision: 1}
	if err := f.pa.graph.Schedules.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetDesktopScheduleEnabled(s.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetDesktopScheduleEnabled(s.ID, 2, true); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteDesktopSchedule(s.ID, 3); err != nil {
		t.Fatal(err)
	}
	page, err := a.audit.Query(audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DeleteDesktopSchedule", "EnableDesktopSchedule", "DisableDesktopSchedule"}
	var scheduleEvents []audit.Event
	for _, event := range page.Events {
		if event.Detail == "schedule="+s.ID && event.Source == "desktop" {
			scheduleEvents = append(scheduleEvents, event)
		}
	}
	if len(scheduleEvents) != len(want) {
		t.Fatalf("got %d schedule audit events, want %d: %+v", len(scheduleEvents), len(want), page.Events)
	}
	for i, action := range want {
		event := scheduleEvents[i]
		if event.User != actor.ID || event.Action != action || event.Detail != "schedule="+s.ID {
			t.Errorf("event %d = %+v, want user %q action %q schedule %q", i, event, actor.ID, action, s.ID)
		}
	}
}

type changedSchedulePlanReader struct{ p plan.Plan }

func (r changedSchedulePlanReader) GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error) {
	return r.p, nil
}
func (changedSchedulePlanReader) ListApprovals(context.Context, plan.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return nil, nil
}

func TestDesktopScheduleBlocksChangedPlanBoundExecutionIdentity(t *testing.T) {
	f := newRevalFixture(t)
	technical := f.plan
	technical.Payload.Identities = append([]plan.IdentityBinding(nil), technical.Payload.Identities...)
	identity := technical.Payload.Identities[0]
	identity.Kind = plan.IdentityBindingTechnical
	identity.LocalUserID = ""
	identity.PrincipalRef = "service-principal-1"
	identity.PrincipalRevision = 2
	identity.CredentialBindingRef = "credential-binding-2"
	identity.CredentialBindingRevision = 3
	technical.Payload.Identities[0] = identity
	technical.Digest, _ = plan.PayloadDigest(technical.Payload)
	if err := technical.Validate(); err != nil {
		t.Fatalf("technical Plan fixture is invalid: %v", err)
	}
	s := schedule.Schedule{ID: "schedule-identity-test", Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID},
		PlanID: technical.ID, PlanDigest: technical.Digest, Cron: "0 9 * * *", TimeZone: "UTC", Mode: schedule.ModeObserve,
		Missed: schedule.MissedSkip, Enabled: true, CreatedBy: plan.ActorRef{Kind: "user", ID: f.user.ID},
		CreatedAt: time.Now().UTC(), Revision: 1}
	if err := f.pa.graph.Schedules.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	authorizer := desktopScheduleRunAuthorizer{repo: f.pa.graph.Schedules, plans: changedSchedulePlanReader{p: technical}}
	if err := authorizer.AuthorizeScheduledRun(context.Background(), s.ID, s.Owner, s.PlanID, run.Digest(s.PlanDigest), true); err != nil {
		t.Fatalf("unchanged technical Execution Identity was rejected: %v", err)
	}
	changed := technical
	changed.Payload.Identities = append([]plan.IdentityBinding(nil), changed.Payload.Identities...)
	identity = changed.Payload.Identities[0]
	identity.PrincipalRef = "service-principal-2"
	identity.PrincipalRevision++
	identity.CredentialBindingRef = "credential-binding-3"
	identity.CredentialBindingRevision++
	changed.Payload.Identities[0] = identity
	changed.Digest, _ = plan.PayloadDigest(changed.Payload)
	if err := changed.Validate(); err != nil {
		t.Fatalf("changed technical Plan fixture is invalid: %v", err)
	}
	authorizer = desktopScheduleRunAuthorizer{repo: f.pa.graph.Schedules, plans: changedSchedulePlanReader{p: changed}}
	err := authorizer.AuthorizeScheduledRun(context.Background(), s.ID, s.Owner, s.PlanID, run.Digest(s.PlanDigest), true)
	if !errors.Is(err, run.ErrPlanMismatch) {
		t.Fatalf("changed Plan-bound Execution Identity was not rejected by the immutable schedule binding: %v", err)
	}
}
