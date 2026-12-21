// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// Привязка Critical Audit disable-перехода к доверенной Organization (Lane C, P1).
//
// Global и серверный Action не имеют собственной Organization: ControlsService пишет их мутации под
// ControlsDeps.DeploymentAuditOrganizationID. Dispatch boundary обязана требовать именно эту Organization
// (DispatchAuditTrust), а не принимать любую, в том числе Organization оператора.

const (
	ctlForeignOrg  = "org-b" // Organization, которой не доверяет deployment (в том числе «оператора»)
	ctlDisableAct  = "autonomy.killswitch.disable"
	ctlEnableAct   = "autonomy.killswitch.enable"
	ctlGlobalIndex = 0 // KillScopes: Global
	ctlOrgIndex    = 1 // Organization
	ctlClustIndex  = 2 // Cluster
	ctlActionIndex = 3 // серверный Action (без Organization)
)

// disableSpec описывает Critical Audit свидетельство disable-перехода; нулевые поля — корректное свидетельство.
type disableSpec struct {
	skipIntent    bool
	intentOrg     string               // по умолчанию — доверенная Organization deployment
	action        string               // по умолчанию — autonomy.killswitch.disable
	outcome       audit.CriticalResult // "" — outcome не записан (pending)
	outcomeRevOff uint64               // смещение ResourceRevision outcome относительно ревизии записи
}

func (d disableSpec) org(def string) string {
	if d.intentOrg != "" {
		return d.intentOrg
	}
	return def
}

// applyDisable включает scope (rev 1), затем выключает его (rev 2) с указанным Critical Audit свидетельством.
func applyDisable(t *testing.T, s *Store, scope autonomy.KillSwitchScope, defOrg string, spec disableSpec) autonomy.KillSwitchRecord {
	t.Helper()
	ctx := context.Background()
	setSwitch(t, s, scope, true, 0)
	eventID := ctlEvent()
	action := spec.action
	if action == "" {
		action = ctlDisableAct
	}
	if !spec.skipIntent {
		if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
			EventID: eventID, MutationID: eventID, RequestDigest: testAuditDigest(scope.Key(), "false", "1", "test"),
			ActorKind: ctlActor.Kind, ActorID: ctlActor.ID, OrgID: spec.org(defOrg), ClusterID: scope.ClusterID, Action: action,
			ResourceType: "autonomy_kill_switch", ResourceID: "ks-" + testScopeDigest(scope.Key())[:32], ExpectedRevision: 1,
			OccurredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := s.AutonomyControls().KillSwitches.Apply(ctx, autonomy.KillSwitchCommand{
		Scope: scope, Active: false, ExpectedRevision: 1, Actor: ctlActor, ReasonCode: "test", EventID: eventID})
	if err != nil {
		t.Fatal(err)
	}
	if spec.outcome != "" && !spec.skipIntent {
		out := audit.CriticalOutcome{EventID: eventID, Result: spec.outcome, ResourceRevision: rec.Revision + spec.outcomeRevOff,
			CompletedAt: time.Now().UTC()}
		switch spec.outcome {
		case audit.CriticalFailed:
			out.ReasonCode = "test_failed"
		case audit.CriticalUnknown:
			out.ReasonCode = "test_unknown"
		}
		if err := s.CriticalRecorder().AppendOutcome(ctx, out); err != nil {
			t.Fatal(err)
		}
	}
	return rec
}

func confirmed(r audit.CriticalResult) disableSpec { return disableSpec{outcome: r} }

func TestGlobalKillSwitchDisableIsBoundToTrustedAuditOrganization(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	global := func(t *testing.T) autonomy.KillSwitchScope { return ctlScopes(t)[ctlGlobalIndex] }

	t.Run("trusted organization with confirmed outcome is allowed", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		applyDisable(t, s, global(t), ctlAuditOrg, confirmed(audit.CriticalSucceeded))
		if _, err := guardTx(context.Background(), s, f, nil); err != nil {
			t.Fatalf("confirmed disable in the trusted audit organization must not block dispatch: %v", err)
		}
	})

	denied := []struct {
		name string
		spec disableSpec
	}{
		{"intent from another organization", disableSpec{intentOrg: ctlForeignOrg, outcome: audit.CriticalSucceeded}},
		{"intent from the operator organization", disableSpec{intentOrg: f.Organization, outcome: audit.CriticalSucceeded}},
		{"wrong action", disableSpec{action: ctlEnableAct, outcome: audit.CriticalSucceeded}},
		{"mismatched resource revision (newer)", disableSpec{outcome: audit.CriticalSucceeded, outcomeRevOff: 1}},
		{"missing intent", disableSpec{skipIntent: true}},
		{"missing outcome", disableSpec{}},
		{"unknown outcome", confirmed(audit.CriticalUnknown)},
		{"failed outcome", confirmed(audit.CriticalFailed)},
	}
	for _, tc := range denied {
		t.Run(tc.name+" is denied", func(t *testing.T) {
			s := newControlsStore(t)
			setCanary(t, s, f, 0)
			applyDisable(t, s, global(t), ctlAuditOrg, tc.spec)
			if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrControlsUnproven) {
				t.Fatalf("unconfirmed Global disable must fail closed with ErrControlsUnproven, got %v", err)
			}
		})
	}

	t.Run("outcome of another organization does not confirm the disable", func(t *testing.T) {
		s := newControlsStore(t)
		ctx := context.Background()
		setCanary(t, s, f, 0)
		// Disable ссылается на intent доверенной Organization БЕЗ outcome.
		rec := applyDisable(t, s, global(t), ctlAuditOrg, disableSpec{})
		// Чужая Organization имеет завершённое событие с той же ревизией и тем же исходом succeeded.
		foreign := ctlEvent()
		if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
			EventID: foreign, MutationID: foreign, RequestDigest: testAuditDigest(global(t).Key(), "false", "1", "test"),
			ActorKind: ctlActor.Kind, ActorID: ctlActor.ID, OrgID: ctlForeignOrg, Action: ctlDisableAct,
			ResourceType: "autonomy_kill_switch", ResourceID: "ks-" + testScopeDigest(global(t).Key())[:32], ExpectedRevision: 1,
			OccurredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{EventID: foreign, Result: audit.CriticalSucceeded,
			ResourceRevision: rec.Revision, CompletedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		// У critical_outcomes нет собственной Organization: она определяется intent по event_id. Из доверенной Organization
		// чужой outcome не виден, а outcome доверенного события отсутствует.
		if _, err := s.CriticalRecorder().GetOutcome(ctx, ctlAuditOrg, foreign); !errors.Is(err, audit.ErrCriticalNotFound) {
			t.Fatalf("outcome of a foreign event must not be visible through the trusted organization: %v", err)
		}
		if _, err := s.CriticalRecorder().GetOutcome(ctx, ctlAuditOrg, rec.AuditEventID); !errors.Is(err, audit.ErrCriticalNotFound) {
			t.Fatalf("the disable event must have no outcome: %v", err)
		}
		if _, err := guardTx(ctx, s, f, nil); !errors.Is(err, autonomy.ErrControlsUnproven) {
			t.Fatalf("a foreign organization outcome must not confirm the disable: %v", err)
		}
	})

	t.Run("not configured trusted organization denies even a correctly audited disable", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		applyDisable(t, s, global(t), ctlAuditOrg, confirmed(audit.CriticalSucceeded))
		tx, err := s.pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := GuardDispatchTx(context.Background(), tx, f, nil, DispatchAuditTrust{}); !errors.Is(err, autonomy.ErrControlsUnproven) {
			t.Fatalf("an empty trusted audit organization must not mean any organization: %v", err)
		}
	})

	t.Run("a different trusted organization denies; no fallback to the operator organization", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		// Disable записан под доверенной org-ops; сервер сконфигурирован на другую Organization (и на Organization оператора).
		applyDisable(t, s, global(t), ctlAuditOrg, confirmed(audit.CriticalSucceeded))
		for _, org := range []string{ctlForeignOrg, f.Organization} {
			tx, err := s.pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			_, gerr := GuardDispatchTx(context.Background(), tx, f, nil, DispatchAuditTrust{DeploymentOrganizationID: org})
			_ = tx.Rollback(context.Background())
			if !errors.Is(gerr, autonomy.ErrControlsUnproven) {
				t.Fatalf("trusted org %q: disable audited under %q must be denied, got %v", org, ctlAuditOrg, gerr)
			}
		}
	})

	t.Run("audit read error is denied", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		applyDisable(t, s, global(t), ctlAuditOrg, confirmed(audit.CriticalSucceeded))
		if _, err := s.pool.Exec(context.Background(), `ALTER TABLE critical_outcomes RENAME TO critical_outcomes_unreadable`); err != nil {
			t.Fatal(err)
		}
		_, err := guardTx(context.Background(), s, f, nil)
		if !errors.Is(err, autonomy.ErrUnavailable) {
			t.Fatalf("an unreadable Critical Audit must deny with ErrUnavailable, got %v", err)
		}
	})

	t.Run("active Global switch still denies and needs no audit organization", func(t *testing.T) {
		s := newControlsStore(t)
		setCanary(t, s, f, 0)
		setSwitch(t, s, global(t), true, 0)
		if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrKillSwitchActive) {
			t.Fatalf("an active Global Kill Switch must deny dispatch for every organization: %v", err)
		}
	})
}

// Global, созданный и выключенный через ControlsService, проходит dispatch boundary только при той же доверенной
// Organization, что и в ControlsDeps.
func TestGlobalDisableThroughServiceMatchesDispatchTrust(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	f := ctlFacts()
	setCanary(t, s, f, 0)
	svc := controlsService(t, s) // DeploymentAuditOrganizationID == ctlAuditOrg
	gs := ctlScopes(t)[ctlGlobalIndex]
	on, err := svc.SetKillSwitch(ctx, ctlActor, gs, true, 0, "incident")
	if err != nil {
		t.Fatal(err)
	}
	off, err := svc.SetKillSwitch(ctx, ctlActor, gs, false, on.Revision, "resolved")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CriticalRecorder().GetOutcome(ctx, ctlAuditOrg, off.AuditEventID); err != nil {
		t.Fatalf("service must record the Global disable outcome under the trusted organization: %v", err)
	}
	if _, err := guardTx(ctx, s, f, nil); err != nil {
		t.Fatalf("a Global disable confirmed through the service must open the boundary: %v", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := GuardDispatchTx(ctx, tx, f, nil, DispatchAuditTrust{DeploymentOrganizationID: ctlForeignOrg}); !errors.Is(err, autonomy.ErrControlsUnproven) {
		t.Fatalf("a misconfigured boundary trust must deny: %v", err)
	}
}

// Серверный Action (без Organization) имеет ту же привязку, что и Global.
func TestServerActionKillSwitchDisableIsBoundToTrustedAuditOrganization(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	for _, tc := range []struct {
		name  string
		spec  disableSpec
		allow bool
	}{
		{"trusted organization", confirmed(audit.CriticalSucceeded), true},
		{"foreign organization intent", disableSpec{intentOrg: ctlForeignOrg, outcome: audit.CriticalSucceeded}, false},
		{"unknown outcome", confirmed(audit.CriticalUnknown), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newControlsStore(t)
			setCanary(t, s, f, 0)
			sc := ctlScopes(t)[ctlActionIndex]
			if sc.OrganizationID != "" {
				t.Fatalf("fixture must use a server-owned Action: %+v", sc)
			}
			applyDisable(t, s, sc, ctlAuditOrg, tc.spec)
			_, err := guardTx(context.Background(), s, f, nil)
			if tc.allow && err != nil {
				t.Fatalf("%v", err)
			}
			if !tc.allow && !errors.Is(err, autonomy.ErrControlsUnproven) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// Organization и Cluster scope продолжают работать по собственным правилам: Organization scope, а не доверенная
// Organization deployment.
func TestOrganizationScopedKillSwitchDisableKeepsOwnAuditRule(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	for _, idx := range []int{ctlOrgIndex, ctlClustIndex} {
		name := map[int]string{ctlOrgIndex: "organization", ctlClustIndex: "cluster"}[idx]
		t.Run(name+" scope with its own organization is allowed without a deployment trust", func(t *testing.T) {
			s := newControlsStore(t)
			setCanary(t, s, f, 0)
			sc := ctlScopes(t)[idx]
			applyDisable(t, s, sc, sc.OrganizationID, confirmed(audit.CriticalSucceeded))
			tx, err := s.pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := GuardDispatchTx(context.Background(), tx, f, nil, DispatchAuditTrust{}); err != nil {
				t.Fatalf("an organization-scoped disable must not depend on the deployment audit organization: %v", err)
			}
		})
		t.Run(name+" scope audited under the deployment organization is denied", func(t *testing.T) {
			s := newControlsStore(t)
			setCanary(t, s, f, 0)
			applyDisable(t, s, ctlScopes(t)[idx], ctlAuditOrg, disableSpec{intentOrg: ctlAuditOrg, outcome: audit.CriticalSucceeded})
			if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrControlsUnproven) {
				t.Fatalf("%v", err)
			}
		})
		t.Run(name+" scope audited under a foreign organization is denied", func(t *testing.T) {
			s := newControlsStore(t)
			setCanary(t, s, f, 0)
			applyDisable(t, s, ctlScopes(t)[idx], ctlAuditOrg, disableSpec{intentOrg: ctlForeignOrg, outcome: audit.CriticalSucceeded})
			if _, err := guardTx(context.Background(), s, f, nil); !errors.Is(err, autonomy.ErrControlsUnproven) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// Ожидаемая Organization определяется только scope и серверной конфигурацией (без БД).
func TestAuditOrganizationForScope(t *testing.T) {
	t.Parallel()
	f := ctlFacts()
	sc, err := f.KillScopes()
	if err != nil {
		t.Fatal(err)
	}
	trust := DispatchAuditTrust{DeploymentOrganizationID: "org-ops"}
	for i, want := range []string{"org-ops", f.Organization, f.Organization, "org-ops"} {
		got, err := trust.auditOrganizationFor(sc[i])
		if err != nil || got != want {
			t.Fatalf("scope %d (%s): got %q, %v; want %q", i, sc[i].Kind, got, err, want)
		}
	}
	for _, i := range []int{ctlGlobalIndex, ctlActionIndex} {
		if _, err := (DispatchAuditTrust{}).auditOrganizationFor(sc[i]); !errors.Is(err, autonomy.ErrControlsUnproven) {
			t.Fatalf("scope %d without a trusted organization must be unproven: %v", i, err)
		}
	}
	// Tenant-owned Action использует Organization владельца, а не доверенную Organization deployment.
	tenant := autonomy.KillSwitchScope{Kind: autonomy.KillScopeAction, DeploymentID: ctlDep, OrganizationID: "org-owner",
		ActionID: "x.y", ActionVersion: 1}
	if got, err := trust.auditOrganizationFor(tenant); err != nil || got != "org-owner" {
		t.Fatalf("%q %v", got, err)
	}
}
