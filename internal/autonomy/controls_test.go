// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
)

const testDep = "dep-1"

func testTarget() TargetRef {
	return TargetRef{ClusterID: "cl-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "prod", Name: "web", UID: "uid-1"}
}

func testFacts() DispatchFacts {
	return DispatchFacts{DeploymentID: testDep, Organization: "org-1", Cluster: "cl-1", ActionID: "kubernetes.deployment.scale",
		ActionVersion: 1, Target: testTarget(), ProfileID: "prof-1", ProfileRevision: 3}
}

func canaryFor(f DispatchFacts) RolloutRecord {
	cfg := RolloutConfig{
		Scope: RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster},
		Stage: RolloutCanary, Actions: []ActionRef{{ID: f.ActionID, Version: f.ActionVersion}}, Targets: []TargetRef{f.Target},
		Stop: StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 600},
	}
	return RolloutRecord{Config: cfg, Revision: 2, Actor: Actor{Kind: ActorUser, ID: "u1"}, At: time.Unix(100, 0).UTC(),
		ReasonCode: "canary", AuditEventID: "ro-evt"}
}

// snapshot строит согласованный снимок: active[i] — активность i-го применимого scope.
func snapshot(t *testing.T, f DispatchFacts, active [4]bool, ro RolloutRecord) ControlsSnapshot {
	t.Helper()
	scopes, err := f.KillScopes()
	if err != nil {
		t.Fatal(err)
	}
	snap := ControlsSnapshot{Rollout: ro}
	for i, sc := range scopes {
		rec := KillSwitchRecord{Scope: sc}
		if active[i] {
			rec = KillSwitchRecord{Scope: sc, Active: true, Revision: uint64(i + 1), Actor: Actor{Kind: ActorUser, ID: "u1"},
				At: time.Unix(50, 0).UTC(), ReasonCode: "incident", AuditEventID: fmt.Sprintf("evt-%d", i)}
		}
		snap.Switches = append(snap.Switches, rec)
	}
	return snap
}

func TestScopesAreCompleteAndOrdered(t *testing.T) {
	scopes, err := testFacts().KillScopes()
	if err != nil {
		t.Fatal(err)
	}
	kinds := []KillScopeKind{KillScopeGlobal, KillScopeOrganization, KillScopeCluster, KillScopeAction}
	for i, sc := range scopes {
		if sc.Kind != kinds[i] || sc.LockRank() != i || sc.Validate() != nil {
			t.Fatalf("scope %d: %+v", i, sc)
		}
	}
	// Tenant-owned Action: scope Action несёт владельца.
	f := testFacts()
	f.ActionOwnerOrganization = "org-9"
	sc, _ := f.KillScopes()
	if sc[3].OrganizationID != "org-9" || sc[3].Key() == scopes[3].Key() {
		t.Fatalf("tenant-owned action scope: %+v", sc[3])
	}
}

func TestScopeValidationAndExactKeys(t *testing.T) {
	bad := []KillSwitchScope{
		{},
		{Kind: KillScopeGlobal, DeploymentID: testDep, OrganizationID: "o"},
		{Kind: KillScopeOrganization, DeploymentID: testDep},
		{Kind: KillScopeCluster, DeploymentID: testDep, OrganizationID: "o"},
		{Kind: KillScopeCluster, DeploymentID: testDep, ClusterID: "c"},
		{Kind: KillScopeAction, DeploymentID: testDep, ActionID: "a"},
		{Kind: KillScopeAction, DeploymentID: testDep, ActionID: "a", ActionVersion: 1, ClusterID: "c"},
		{Kind: "wildcard", DeploymentID: testDep},
		{Kind: KillScopeOrganization, DeploymentID: testDep, OrganizationID: "org*"},
		{Kind: KillScopeGlobal},
	}
	for i, sc := range bad {
		if sc.Validate() == nil {
			t.Errorf("scope %d accepted: %+v", i, sc)
		}
	}
	// Точное совпадение: префикс и соседний идентификатор — другой ключ.
	a := KillSwitchScope{Kind: KillScopeOrganization, DeploymentID: testDep, OrganizationID: "org-1"}
	b := KillSwitchScope{Kind: KillScopeOrganization, DeploymentID: testDep, OrganizationID: "org-10"}
	c := KillSwitchScope{Kind: KillScopeCluster, DeploymentID: testDep, OrganizationID: "org-1", ClusterID: "x"}
	d := KillSwitchScope{Kind: KillScopeCluster, DeploymentID: testDep, OrganizationID: "org-2", ClusterID: "x"}
	if a.Key() == b.Key() || c.Key() == d.Key() {
		t.Fatal("scope keys are not exact")
	}
}

// Положительные и отрицательные тесты для ВСЕХ 16 комбинаций активности родительских и дочерних переключателей,
// при каждом состоянии rollout (разрешает/не разрешает). Активный switch блокирует всегда.
func TestEveryScopeCombinationAndRolloutState(t *testing.T) {
	f := testFacts()
	rollouts := map[string]RolloutRecord{
		"canary-admits":     canaryFor(f),
		"observe-only":      {Config: RolloutConfig{Scope: RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster}}},
		"no-config-default": {Config: RolloutConfig{Scope: RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster}}},
		"canary-other-target": func() RolloutRecord {
			r := canaryFor(f)
			r.Config.Targets = []TargetRef{{ClusterID: "cl-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "prod", Name: "api", UID: "uid-2"}}
			return r
		}(),
	}
	for rname, ro := range rollouts {
		for mask := 0; mask < 16; mask++ {
			var active [4]bool
			anyActive := false
			for i := range active {
				active[i] = mask&(1<<i) != 0
				anyActive = anyActive || active[i]
			}
			_, err := EvaluateDispatchControls(f, snapshot(t, f, active, ro), nil)
			switch {
			case anyActive:
				if !errors.Is(err, ErrKillSwitchActive) {
					t.Errorf("%s mask=%04b: active switch did not block dispatch: %v", rname, mask, err)
				}
			case rname == "canary-admits":
				if err != nil {
					t.Errorf("%s mask=%04b: unexpected denial: %v", rname, mask, err)
				}
			default:
				if !errors.Is(err, ErrRolloutDenied) {
					t.Errorf("%s mask=%04b: rollout must restrict: %v", rname, mask, err)
				}
			}
		}
	}
}

func TestRolloutNeverOverridesActiveKillSwitch(t *testing.T) {
	f := testFacts()
	// Самая «разрешающая» конфигурация: canary с точной целью и Action, плюс свежая ревизия.
	for i := 0; i < 4; i++ {
		var active [4]bool
		active[i] = true
		if _, err := EvaluateDispatchControls(f, snapshot(t, f, active, canaryFor(f)), nil); !errors.Is(err, ErrKillSwitchActive) {
			t.Fatalf("scope %d: %v", i, err)
		}
	}
	// Отсутствие запрета — не разрешение: тип результата не содержит права, только ревизии.
	proof, err := EvaluateDispatchControls(f, snapshot(t, f, [4]bool{}, canaryFor(f)), nil)
	if err != nil || len(proof.Switches) != 4 || proof.RolloutRevision != 2 {
		t.Fatalf("proof %+v err %v", proof, err)
	}
	for _, field := range reflect.VisibleFields(reflect.TypeOf(proof)) {
		if strings.Contains(strings.ToLower(field.Name), "allow") || strings.Contains(strings.ToLower(field.Name), "grant") {
			t.Fatalf("proof must not carry authority: %s", field.Name)
		}
	}
}

func TestUnprovenSnapshotsDeny(t *testing.T) {
	f := testFacts()
	ok := snapshot(t, f, [4]bool{}, canaryFor(f))
	missing := ok
	missing.Switches = ok.Switches[:3]
	dup := ok
	dup.Switches = append([]KillSwitchRecord{ok.Switches[0]}, ok.Switches[0], ok.Switches[2], ok.Switches[3])
	foreign := ok
	foreign.Switches = append([]KillSwitchRecord(nil), ok.Switches...)
	foreign.Switches[1] = KillSwitchRecord{Scope: KillSwitchScope{Kind: KillScopeOrganization, DeploymentID: testDep, OrganizationID: "other"}}
	wrongRollout := ok
	wrongRollout.Rollout = canaryFor(f)
	wrongRollout.Rollout.Config.Scope.ClusterID = "other"
	broken := ok
	broken.Switches = append([]KillSwitchRecord(nil), ok.Switches...)
	broken.Switches[0] = KillSwitchRecord{Scope: ok.Switches[0].Scope, Active: true} // active при revision 0
	for name, s := range map[string]ControlsSnapshot{"missing": missing, "duplicate": dup, "foreign": foreign, "rollout-scope": wrongRollout, "invalid-record": broken} {
		if _, err := EvaluateDispatchControls(f, s, nil); !errors.Is(err, ErrControlsUnproven) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, mut := range map[string]func(*DispatchFacts){
		"no-deployment": func(x *DispatchFacts) { x.DeploymentID = "" },
		"no-cluster":    func(x *DispatchFacts) { x.Cluster = "" },
		"no-action-ver": func(x *DispatchFacts) { x.ActionVersion = 0 },
		"wildcard-org":  func(x *DispatchFacts) { x.Organization = "*" },
		"name-with-sep": func(x *DispatchFacts) { x.Cluster = "a/b" },
		"no-target-uid": func(x *DispatchFacts) { x.Target.UID = "" },
		"no-profile":    func(x *DispatchFacts) { x.ProfileRevision = 0 },
	} {
		g := testFacts()
		mut(&g)
		if _, err := EvaluateDispatchControls(g, ok, nil); !errors.Is(err, ErrControlsUnproven) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStaleRevisionDeniesEvenWhenInactive(t *testing.T) {
	f := testFacts()
	ro := canaryFor(f)
	first, err := EvaluateDispatchControls(f, snapshot(t, f, [4]bool{}, ro), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Тот же снимок — ревизии совпали.
	if _, err := EvaluateDispatchControls(f, snapshot(t, f, [4]bool{}, ro), &first); err != nil {
		t.Fatal(err)
	}
	// Switch включили и выключили (ревизия выросла), состояние снова «неактивно», но решение устарело.
	after := snapshot(t, f, [4]bool{}, ro)
	after.Switches[2].Revision = 2
	after.Switches[2].Actor = Actor{Kind: ActorUser, ID: "u2"}
	after.Switches[2].At = time.Unix(60, 0).UTC()
	after.Switches[2].ReasonCode = "cleared"
	after.Switches[2].AuditEventID = "evt-x"
	if _, err := EvaluateDispatchControls(f, after, &first); !errors.Is(err, ErrKillSwitchStale) {
		t.Fatalf("stale kill revision: %v", err)
	}
	// Изменение rollout тоже делает прежнее решение устаревшим.
	ro2 := ro
	ro2.Revision = 3
	if _, err := EvaluateDispatchControls(f, snapshot(t, f, [4]bool{}, ro2), &first); !errors.Is(err, ErrKillSwitchStale) {
		t.Fatalf("stale rollout revision: %v", err)
	}
}

func TestRolloutStagesAreRestrictOnly(t *testing.T) {
	f := testFacts()
	scope := RolloutScope{DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster}
	if err := (RolloutRecord{Config: RolloutConfig{Scope: scope}}).Admits(f); !errors.Is(err, ErrRolloutDenied) {
		t.Fatalf("no config must be observe-only: %v", err)
	}
	obs := RolloutRecord{Config: RolloutConfig{Scope: scope, Stage: RolloutObserveOnly}, Revision: 1, Actor: Actor{Kind: ActorUser, ID: "u"},
		At: time.Unix(1, 0), ReasonCode: "observe", AuditEventID: "e"}
	if err := obs.Admits(f); !errors.Is(err, ErrRolloutDenied) {
		t.Fatalf("observe_only: %v", err)
	}
	c := canaryFor(f)
	if err := c.Admits(f); err != nil {
		t.Fatalf("canary exact: %v", err)
	}
	for name, mut := range map[string]func(*DispatchFacts){
		"other-uid":     func(x *DispatchFacts) { x.Target.UID = "uid-2" },
		"other-name":    func(x *DispatchFacts) { x.Target.Name = "api" },
		"other-ns":      func(x *DispatchFacts) { x.Target.Namespace = "stage" },
		"other-version": func(x *DispatchFacts) { x.ActionVersion = 2 },
		"other-action":  func(x *DispatchFacts) { x.ActionID = "kubernetes.pod.restart" },
		"other-cluster": func(x *DispatchFacts) { x.Cluster = "cl-2" },
	} {
		g := f
		mut(&g)
		if err := c.Admits(g); !errors.Is(err, ErrRolloutDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Controlled expansion требует явную ревизию Profile.
	e := canaryFor(f)
	e.Config.Stage = RolloutControlledExpansion
	e.Config.Basis = Basis{ProfileID: "prof-1", ProfileRevision: 3}
	if err := e.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := e.Admits(f); err != nil {
		t.Fatalf("expansion: %v", err)
	}
	g := f
	g.ProfileRevision = 4
	if err := e.Admits(g); !errors.Is(err, ErrRolloutDenied) {
		t.Fatalf("expansion with another Profile revision: %v", err)
	}
	e.Config.Basis = Basis{}
	if e.Config.Validate() == nil {
		t.Fatal("expansion without a Profile revision must be invalid")
	}
}

func TestTargetRefRequiresFullKubernetesIdentity(t *testing.T) {
	valid := testTarget()
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	mutations := map[string]func(*TargetRef){
		"cluster":      func(t *TargetRef) { t.ClusterID = "" },
		"api-version":  func(t *TargetRef) { t.APIVersion = "" },
		"api-resource": func(t *TargetRef) { t.APIResource = "" },
		"kind":         func(t *TargetRef) { t.Kind = "" },
		"name":         func(t *TargetRef) { t.Name = "" },
		"uid":          func(t *TargetRef) { t.UID = "" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			got := valid
			mutate(&got)
			if err := got.Validate(); err == nil {
				t.Fatal("incomplete target identity was accepted")
			}
		})
	}
	f := testFacts()
	f.Target.ClusterID = "another-cluster"
	if err := f.Validate(); !errors.Is(err, ErrControlsUnproven) {
		t.Fatalf("target from another cluster must be rejected, got %v", err)
	}
}

func TestRolloutConfigValidationAndNoPercentRollout(t *testing.T) {
	f := testFacts()
	good := canaryFor(f).Config
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(*RolloutConfig){
		"no-targets": func(c *RolloutConfig) { c.Targets = nil },
		"no-actions": func(c *RolloutConfig) { c.Actions = nil },
		"no-stop":    func(c *RolloutConfig) { c.Stop = StopCriteria{} },
		"target-no-uid": func(c *RolloutConfig) {
			c.Targets = []TargetRef{{ClusterID: "cl-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Name: "web"}}
		},
		"unsorted": func(c *RolloutConfig) {
			c.Targets = []TargetRef{{ClusterID: "cl-1", APIVersion: "v1", Kind: "D", APIResource: "ds", Name: "b", UID: "u2"}, {ClusterID: "cl-1", APIVersion: "v1", Kind: "D", APIResource: "ds", Name: "a", UID: "u1"}}
		},
		"duplicate":       func(c *RolloutConfig) { c.Actions = []ActionRef{{ID: "a", Version: 1}, {ID: "a", Version: 1}} },
		"unknown-stage":   func(c *RolloutConfig) { c.Stage = "percent" },
		"observe-targets": func(c *RolloutConfig) { c.Stage = RolloutObserveOnly },
		"too-many":        func(c *RolloutConfig) { c.Targets = make([]TargetRef, maxRolloutTargets+1) },
	}
	for n, m := range mut {
		c := good
		m(&c)
		if c.Validate() == nil {
			t.Errorf("%s accepted", n)
		}
	}
	// Типа, способного выразить процент или случайный выбор, не существует.
	for _, typ := range []reflect.Type{reflect.TypeOf(RolloutConfig{}), reflect.TypeOf(StopCriteria{}), reflect.TypeOf(RolloutCommand{})} {
		for _, fld := range reflect.VisibleFields(typ) {
			n := strings.ToLower(fld.Name)
			if strings.Contains(n, "percent") || strings.Contains(n, "random") || strings.Contains(n, "ratio") || strings.Contains(n, "sample") {
				t.Fatalf("%s.%s: percentage/random rollout is forbidden in v1", typ.Name(), fld.Name)
			}
		}
	}
	// Canonical сортирует, и результат валиден.
	c := good
	c.Targets = []TargetRef{{ClusterID: "cl-1", APIVersion: "v1", Kind: "D", APIResource: "ds", Name: "b", UID: "u2"}, {ClusterID: "cl-1", APIVersion: "v1", Kind: "D", APIResource: "ds", Name: "a", UID: "u1"}}
	if err := c.Canonical().Validate(); err != nil {
		t.Fatal(err)
	}
}

// ---- Guard ---------------------------------------------------------------------------------------------------

type fakeReader struct {
	mu   sync.Mutex
	snap ControlsSnapshot
	err  error
	n    int
}

func (r *fakeReader) Observe(ctx context.Context, scopes []KillSwitchScope, ro RolloutScope) (ControlsSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	return r.snap, r.err
}

func trusted(f DispatchFacts) TrustedDispatch {
	return TrustedDispatch{Organization: f.Organization, Cluster: f.Cluster, ActionID: f.ActionID, ActionVersion: f.ActionVersion,
		Target: f.Target, ProfileID: f.ProfileID, ProfileRevision: f.ProfileRevision}
}

func TestDispatchGuardFailsClosed(t *testing.T) {
	f := testFacts()
	rd := &fakeReader{snap: snapshot(t, f, [4]bool{}, canaryFor(f))}
	g, err := NewDispatchGuard(testDep, rd)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := g.Check(context.Background(), trusted(f))
	if err != nil {
		t.Fatal(err)
	}
	// Каждый вызов читает хранилище заново: кэша нет.
	if _, err := g.Check(context.Background(), trusted(f)); err != nil || rd.n != 2 {
		t.Fatalf("reads=%d err=%v", rd.n, err)
	}
	// Storage unavailable / timeout / неоднозначный ответ → deny.
	rd.err = errors.New("driver: connection reset by peer secret=hunter2")
	if _, err := g.Check(context.Background(), trusted(f)); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("storage error must become ErrUnavailable without driver text: %v", err)
	}
	rd.err = context.DeadlineExceeded
	if _, err := g.Check(context.Background(), trusted(f)); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	rd.err = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Check(ctx, trusted(f)); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	// Неполный снимок — deny.
	rd.snap.Switches = rd.snap.Switches[:2]
	if _, err := g.Check(context.Background(), trusted(f)); !errors.Is(err, ErrControlsUnproven) {
		t.Fatal(err)
	}
	// Устаревшая ревизия на границе.
	rd.snap = snapshot(t, f, [4]bool{}, canaryFor(f))
	rd.snap.Switches[0].Revision = 7
	rd.snap.Switches[0].Actor, rd.snap.Switches[0].At = Actor{Kind: ActorUser, ID: "u"}, time.Unix(9, 0)
	rd.snap.Switches[0].ReasonCode, rd.snap.Switches[0].AuditEventID = "cleared", "evt-z"
	if _, err := g.VerifyAtBoundary(context.Background(), trusted(f), proof); !errors.Is(err, ErrKillSwitchStale) {
		t.Fatal(err)
	}
	// Неполный доверенный контекст — deny до обращения к хранилищу.
	rd.n = 0
	bad := trusted(f)
	bad.Cluster = ""
	if _, err := g.Check(context.Background(), bad); !errors.Is(err, ErrControlsUnproven) || rd.n != 0 {
		t.Fatalf("untrusted context: %v reads=%d", err, rd.n)
	}
	if _, err := NewDispatchGuard("", rd); err == nil {
		t.Fatal("guard without a deployment id")
	}
}

// ---- Сервис --------------------------------------------------------------------------------------------------

type fakeAudit struct {
	mu          sync.Mutex
	intents     []audit.CriticalIntent
	outcomes    []audit.CriticalOutcome
	failIntent  bool
	failOutcome bool
}

func (a *fakeAudit) AppendIntent(_ context.Context, in audit.CriticalIntent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failIntent {
		return audit.ErrCriticalDurability
	}
	if err := in.Validate(); err != nil {
		return err
	}
	a.intents = append(a.intents, in)
	return nil
}

func (a *fakeAudit) AppendOutcome(_ context.Context, out audit.CriticalOutcome) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failOutcome {
		return audit.ErrCriticalDurability
	}
	a.outcomes = append(a.outcomes, out)
	return nil
}
func (a *fakeAudit) GetOutcome(_ context.Context, _ string, eventID string) (audit.CriticalOutcome, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, out := range a.outcomes {
		if out.EventID == eventID {
			return out, nil
		}
	}
	return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
}
func (a *fakeAudit) GetIntent(_ context.Context, _ string, eventID string) (audit.CriticalIntent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, in := range a.intents {
		if in.EventID == eventID {
			return in, nil
		}
	}
	return audit.CriticalIntent{}, audit.ErrCriticalNotFound
}
func (a *fakeAudit) ListPending(_ context.Context, org string, limit int) ([]audit.CriticalIntent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]audit.CriticalIntent, 0, limit)
	for _, in := range a.intents {
		if in.OrgID != org {
			continue
		}
		found := false
		for _, outcome := range a.outcomes {
			if outcome.EventID == in.EventID {
				found = true
				break
			}
		}
		if !found {
			out = append(out, in)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

type fakeAccess struct {
	err   error
	calls int
}

func (a *fakeAccess) AuthorizeKillSwitch(context.Context, Actor, KillSwitchScope, bool) error {
	a.calls++
	return a.err
}
func (a *fakeAccess) AuthorizeRollout(context.Context, Actor, RolloutScope) error {
	a.calls++
	return a.err
}

// memSwitches — тестовый KillSwitchStore с управляемыми сбоями.
type memSwitches struct {
	mu       sync.Mutex
	recs     map[string]KillSwitchRecord
	byEvent  map[string]KillSwitchRecord
	applyErr error // возвращается ПОСЛЕ применения (неоднозначный результат)
	failPre  error // возвращается ДО применения
	readErr  error
	applied  int
}

func newMem() *memSwitches {
	return &memSwitches{recs: map[string]KillSwitchRecord{}, byEvent: map[string]KillSwitchRecord{}}
}

func (m *memSwitches) Apply(_ context.Context, c KillSwitchCommand) (KillSwitchRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPre != nil {
		return KillSwitchRecord{}, m.failPre
	}
	cur := m.recs[c.Scope.Key()]
	if cur.Revision != c.ExpectedRevision || cur.Active == c.Active {
		return KillSwitchRecord{}, ErrConflict
	}
	rec := KillSwitchRecord{Scope: c.Scope, Active: c.Active, Revision: cur.Revision + 1, Actor: c.Actor, At: time.Unix(5, 0).UTC(),
		ReasonCode: c.ReasonCode, AuditEventID: c.EventID}
	m.recs[c.Scope.Key()], m.byEvent[c.EventID] = rec, rec
	m.applied++
	if m.applyErr != nil {
		return KillSwitchRecord{}, m.applyErr
	}
	return rec, nil
}
func (m *memSwitches) Read(_ context.Context, s KillSwitchScope) (KillSwitchRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return KillSwitchRecord{}, m.readErr
	}
	if r, ok := m.recs[s.Key()]; ok {
		return r, nil
	}
	return KillSwitchRecord{Scope: s}, nil
}
func (m *memSwitches) ByEvent(_ context.Context, _ KillSwitchScope, id string) (KillSwitchRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return KillSwitchRecord{}, m.readErr
	}
	if r, ok := m.byEvent[id]; ok {
		return r, nil
	}
	return KillSwitchRecord{}, ErrNotFound
}
func (m *memSwitches) History(context.Context, KillSwitchScope, uint64, int) ([]KillSwitchRecord, error) {
	return nil, nil
}
func (m *memSwitches) ScopeByAuditEvent(_ context.Context, eventID string) (KillSwitchScope, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec, ok := m.byEvent[eventID]; ok {
		return rec.Scope, nil
	}
	return KillSwitchScope{}, ErrNotFound
}

type noRollouts struct{}

func (noRollouts) Apply(context.Context, RolloutCommand) (RolloutRecord, error) {
	return RolloutRecord{}, ErrUnavailable
}
func (noRollouts) Read(context.Context, RolloutScope) (RolloutRecord, error) {
	return RolloutRecord{}, ErrUnavailable
}
func (noRollouts) ByEvent(context.Context, RolloutScope, string) (RolloutRecord, error) {
	return RolloutRecord{}, ErrNotFound
}
func (noRollouts) History(context.Context, RolloutScope, uint64, int) ([]RolloutRecord, error) {
	return nil, nil
}

func newTestService(t *testing.T) (*ControlsService, *memSwitches, *fakeAudit, *fakeAccess) {
	t.Helper()
	st, au, ac := newMem(), &fakeAudit{}, &fakeAccess{}
	s, err := NewControlsService(ControlsDeps{KillSwitches: st, Rollouts: noRollouts{}, Access: ac, Audit: au, DeploymentID: testDep,
		DeploymentAuditOrganizationID: "org-ops", Clock: func() time.Time { return time.Unix(1000, 0) }})
	if err != nil {
		t.Fatal(err)
	}
	return s, st, au, ac
}

var (
	opUser   = Actor{Kind: ActorUser, ID: "alice"}
	orgScope = KillSwitchScope{Kind: KillScopeOrganization, DeploymentID: testDep, OrganizationID: "org-1"}
)

func TestDisableOutcomeUnknownCanBeReconciledWithoutRepeatingMutation(t *testing.T) {
	s, st, au, _ := newTestService(t)
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	au.failOutcome = true
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, false, 1, "resolved"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("disable with lost audit outcome = %v", err)
	}
	rec, err := st.Read(context.Background(), orgScope)
	if err != nil || rec.Active || rec.Revision != 2 {
		t.Fatalf("disable state was not durably applied: %+v %v", rec, err)
	}
	if err := s.ReconcileKillSwitchDisable(context.Background(), orgScope); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("reconciliation must not claim success while audit remains unavailable: %v", err)
	}
	au.mu.Lock()
	au.failOutcome = false
	au.mu.Unlock()
	if err := s.ReconcileKillSwitchDisable(context.Background(), orgScope); err != nil {
		t.Fatalf("reconcile confirmed disable: %v", err)
	}
	out, err := au.GetOutcome(context.Background(), orgScope.OrganizationID, rec.AuditEventID)
	if err != nil || out.Result != audit.CriticalSucceeded || out.ResourceRevision != rec.Revision {
		t.Fatalf("reconciled outcome: %+v %v", out, err)
	}
	if err := s.ReconcileKillSwitchDisable(context.Background(), orgScope); err != nil {
		t.Fatalf("repeated reconciliation must be idempotent: %v", err)
	}
	if st.applied != 2 {
		t.Fatalf("reconciliation repeated the Kill Switch mutation: applied=%d", st.applied)
	}
}

func TestPendingKillSwitchDisableAuditIsReconciledByEvent(t *testing.T) {
	s, st, au, _ := newTestService(t)
	globalScope := KillSwitchScope{Kind: KillScopeGlobal, DeploymentID: testDep}
	if _, err := s.SetKillSwitch(context.Background(), opUser, globalScope, true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	au.failOutcome = true
	if _, err := s.SetKillSwitch(context.Background(), opUser, globalScope, false, 1, "resolved"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("disable with unknown audit result = %v", err)
	}
	if count, err := s.ReconcilePendingKillSwitchDisables(context.Background(), 100); count != 0 || !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("reconcile while audit unavailable = (%d, %v)", count, err)
	}
	au.mu.Lock()
	au.failOutcome = false
	au.mu.Unlock()
	count, err := s.ReconcilePendingKillSwitchDisables(context.Background(), 100)
	if err != nil || count != 1 {
		t.Fatalf("reconcile pending disable = (%d, %v)", count, err)
	}
	rec, _ := st.Read(context.Background(), globalScope)
	out, err := au.GetOutcome(context.Background(), "org-ops", rec.AuditEventID)
	if err != nil || out.Result != audit.CriticalSucceeded || out.ResourceRevision != rec.Revision {
		t.Fatalf("reconciled outcome: %+v %v", out, err)
	}
}

func TestServiceHappyPathAndAuditProtocol(t *testing.T) {
	s, st, au, _ := newTestService(t)
	rec, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident")
	if err != nil || rec.Revision != 1 || !rec.Active {
		t.Fatalf("%+v %v", rec, err)
	}
	if len(au.intents) != 1 || len(au.outcomes) != 1 || au.outcomes[0].Result != audit.CriticalSucceeded ||
		au.outcomes[0].EventID != au.intents[0].EventID || rec.AuditEventID != au.intents[0].EventID {
		t.Fatalf("audit protocol: %+v %+v", au.intents, au.outcomes)
	}
	if au.intents[0].OrgID != "org-1" || au.intents[0].Action != "autonomy.killswitch.enable" || au.intents[0].ExpectedRevision != 0 {
		t.Fatalf("intent: %+v", au.intents[0])
	}
	// Disable — отдельное авторизованное действие и новая ревизия.
	rec2, err := s.SetKillSwitch(context.Background(), opUser, orgScope, false, 1, "resolved")
	if err != nil || rec2.Revision != 2 || rec2.Active || st.applied != 2 {
		t.Fatalf("%+v %v", rec2, err)
	}
	// Глобальный scope пишется под Organization оператора.
	if _, err := s.SetKillSwitch(context.Background(), opUser, KillSwitchScope{Kind: KillScopeGlobal, DeploymentID: testDep}, true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	if au.intents[2].OrgID != "org-ops" {
		t.Fatalf("global audit org: %+v", au.intents[2])
	}
}

func TestServiceDeniesBeforeAnySideEffect(t *testing.T) {
	s, st, au, ac := newTestService(t)
	ctx := context.Background()
	check := func(name string, err error, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
		if st.applied != 0 || len(au.intents) != 0 {
			t.Errorf("%s: side effects before denial: applied=%d intents=%d", name, st.applied, len(au.intents))
		}
	}
	_, err := s.SetKillSwitch(ctx, Actor{Kind: "service", ID: "svc"}, orgScope, true, 0, "x")
	check("service actor", err, ErrForbidden)
	_, err = s.SetKillSwitch(ctx, Actor{}, orgScope, true, 0, "x")
	check("empty actor", err, ErrForbidden)
	_, err = s.SetKillSwitch(ctx, opUser, KillSwitchScope{Kind: KillScopeOrganization, DeploymentID: "other-dep", OrganizationID: "org-1"}, true, 0, "x")
	check("foreign deployment", err, ErrForbidden)
	_, err = s.SetKillSwitch(ctx, opUser, orgScope, true, 0, "Free text with spaces")
	check("free-text reason", err, ErrForbidden)
	_, err = s.SetKillSwitch(ctx, opUser, KillSwitchScope{Kind: KillScopeCluster}, true, 0, "x")
	check("invalid scope", err, ErrInvalid)
	ac.err = ErrForbidden
	_, err = s.SetKillSwitch(ctx, opUser, orgScope, true, 0, "incident")
	check("access forbidden", err, ErrForbidden)
	ac.err = errors.New("rbac backend: dial tcp 10.0.0.1: refused")
	_, err = s.SetKillSwitch(ctx, opUser, orgScope, true, 0, "incident")
	check("access error", err, ErrForbidden)
	ac.err = ErrUnavailable
	_, err = s.SetKillSwitch(ctx, opUser, orgScope, true, 0, "incident")
	check("access unavailable", err, ErrUnavailable)
	ac.err = nil
	s2, _ := NewControlsService(ControlsDeps{KillSwitches: newMem(), Rollouts: noRollouts{}, Access: ac, Audit: au, DeploymentID: testDep})
	_, err = s2.SetKillSwitch(ctx, opUser, KillSwitchScope{Kind: KillScopeGlobal, DeploymentID: testDep}, true, 0, "incident")
	check("global without audit organization", err, ErrForbidden)
}

func TestServiceAuditIntentFailureLeavesStateUntouched(t *testing.T) {
	s, st, au, _ := newTestService(t)
	au.failIntent = true
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if st.applied != 0 || len(st.recs) != 0 {
		t.Fatal("state changed although the audit intent was not durable")
	}
}

func TestServiceAuditOutcomeFailureIsUnknownNotSuccess(t *testing.T) {
	s, st, au, _ := newTestService(t)
	au.failOutcome = true
	_, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident")
	if !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("must be reported as unknown outcome: %v", err)
	}
	// Включение уже действует (безопасное направление), повторять вслепую нельзя: CAS не пропустит.
	if rec, _ := st.Read(context.Background(), orgScope); !rec.Active || rec.Revision != 1 {
		t.Fatalf("%+v", rec)
	}
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident"); !errors.Is(err, audit.ErrOutcomeUnknown) && !errors.Is(err, ErrConflict) {
		t.Fatalf("blind retry must not succeed: %v", err)
	}
}

func TestServiceAmbiguousWriteIsResolvedByReadback(t *testing.T) {
	s, st, au, _ := newTestService(t)
	// Запись применена, но ответ потерян: readback по EventID доказывает исход.
	st.applyErr = ErrUnavailable
	rec, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident")
	if err != nil || rec.Revision != 1 || au.outcomes[len(au.outcomes)-1].Result != audit.CriticalSucceeded {
		t.Fatalf("%+v %v %+v", rec, err, au.outcomes)
	}
	// Запись неизвестна и прочитать нельзя: unknown, а не failed и не success.
	s2, st2, au2, _ := newTestService(t)
	st2.applyErr, st2.readErr = context.DeadlineExceeded, ErrUnavailable
	_, err = s2.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident")
	if !errors.Is(err, audit.ErrOutcomeUnknown) || au2.outcomes[0].Result != audit.CriticalUnknown {
		t.Fatalf("%v %+v", err, au2.outcomes)
	}
	// Определённый отказ до применения (хранилище недоступно, строки нет) — тоже unknown: «нет записи» не доказывает отсутствие commit.
	s3, st3, au3, _ := newTestService(t)
	st3.failPre = ErrUnavailable
	_, err = s3.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident")
	if !errors.Is(err, audit.ErrOutcomeUnknown) || au3.outcomes[0].Result != audit.CriticalUnknown {
		t.Fatalf("%v %+v", err, au3.outcomes)
	}
}

func TestServiceConflictIsDefiniteFailure(t *testing.T) {
	s, _, au, _ := newTestService(t)
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	_, err := s.SetKillSwitch(context.Background(), opUser, orgScope, false, 0, "stale-view") // устаревший expected
	if !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	last := au.outcomes[len(au.outcomes)-1]
	if last.Result != audit.CriticalFailed || last.ReasonCode != "revision_conflict" {
		t.Fatalf("%+v", last)
	}
}

func TestAuditMetadataCarriesNoSecretsOrFreeText(t *testing.T) {
	s, _, au, _ := newTestService(t)
	if _, err := s.SetKillSwitch(context.Background(), opUser, orgScope, true, 0, "incident"); err != nil {
		t.Fatal(err)
	}
	in := au.intents[0]
	if !strings.HasPrefix(in.ResourceID, "ks-") || strings.Contains(in.ResourceID, "org-1") || len(in.RequestDigest) != 64 {
		t.Fatalf("intent identifiers must be opaque: %+v", in)
	}
	if !ValidReasonCode("incident") || ValidReasonCode("Token abc123") || ValidReasonCode("") || ValidReasonCode(strings.Repeat("a", 65)) || ValidReasonCode("-x") {
		t.Fatal("reason code charset")
	}
}

func TestKillSwitchOnlyProofDoesNotRequireRollout(t *testing.T) {
	f := testFacts()
	snap := snapshot(t, f, [4]bool{}, RolloutRecord{})
	proof, err := EvaluateKillSwitchControls(f, snap, nil)
	if err != nil {
		t.Fatalf("manual dispatch must be allowed when all switches are inactive and no Rollout exists: %v", err)
	}
	if proof.RolloutRevision != 0 || len(proof.Switches) != 4 {
		t.Fatalf("Kill Switch-only proof must contain every scope and no Rollout revision: %+v", proof)
	}
	if _, err := EvaluateKillSwitchControls(f, snapshot(t, f, [4]bool{false, true}, RolloutRecord{}), nil); !errors.Is(err, ErrKillSwitchActive) {
		t.Fatalf("an active parent switch must block manual dispatch: %v", err)
	}
	stale := proof
	stale.Switches = append([]ObservedRevision(nil), proof.Switches...)
	stale.Switches[0].Revision++
	if _, err := EvaluateKillSwitchControls(f, snap, &stale); !errors.Is(err, ErrKillSwitchStale) {
		t.Fatalf("a stale Kill Switch proof must block dispatch: %v", err)
	}
}
