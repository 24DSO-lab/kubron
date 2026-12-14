// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func testActor() Actor { return Actor{Kind: ActorUser, ID: "user-1"} }

func TestKillSwitchStateAndGuard(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeGlobal}

	// Начальное состояние: переключатель выключен, Guard пропускает.
	allowed, revision, err := ks.Guard(scope)
	if err != nil || !allowed || revision != 0 {
		t.Fatalf("initial Guard: allowed=%v revision=%d err=%v", allowed, revision, err)
	}

	at := time.Now()
	rev, err := ks.SetKillSwitch(context.Background(), scope, true, testActor(), at, "incident response")
	if err != nil {
		t.Fatalf("SetKillSwitch: %v", err)
	}
	if rev != 1 {
		t.Fatalf("expected revision 1, got %d", rev)
	}

	allowed, revision, err = ks.Guard(scope)
	if err != ErrKillSwitchActive || allowed || revision != 1 {
		t.Fatalf("active Guard: allowed=%v revision=%d err=%v", allowed, revision, err)
	}

	rev, err = ks.SetKillSwitch(context.Background(), scope, false, testActor(), at, "resolved")
	if err != nil || rev != 2 {
		t.Fatalf("SetKillSwitch off: rev=%d err=%v", rev, err)
	}

	allowed, revision, err = ks.Guard(scope)
	if err != nil || !allowed || revision != 2 {
		t.Fatalf("inactive Guard: allowed=%v revision=%d err=%v", allowed, revision, err)
	}

	// История не удаляется (§4 §3).
	trans, err := ks.Transitions(scope)
	if err != nil || len(trans) != 2 || trans[0].Revision != 1 || trans[1].Revision != 2 {
		t.Fatalf("transitions: %+v err=%v", trans, err)
	}
	if !trans[0].Active || trans[1].Active {
		t.Fatalf("transition active flags: %+v", trans)
	}
	if trans[0].Reason != "incident response" || trans[1].Actor.ID != "user-1" {
		t.Fatalf("transition metadata: %+v", trans)
	}

	// State отражает актуальное состояние.
	st, rev, err := ks.State(scope)
	if err != nil || rev != 2 || st.Active || st.Reason != "resolved" {
		t.Fatalf("State: %+v rev=%d err=%v", st, rev, err)
	}
}

func TestKillSwitchScopeValidation(t *testing.T) {
	ks := NewKillSwitch()
	at := time.Now()
	actor := testActor()

	table := []struct {
		name  string
		scope KillSwitchScope
	}{
		{"bad kind", KillSwitchScope{Kind: KillScopeKind("")}},
		{"organization without id", KillSwitchScope{Kind: KillScopeOrganization}},
		{"cluster without id", KillSwitchScope{Kind: KillScopeCluster}},
		{"action without id", KillSwitchScope{Kind: KillScopeAction, ActionVersion: 1}},
		{"action with zero version", KillSwitchScope{Kind: KillScopeAction, ActionID: "deploy.production"}},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.scope.Validate(); err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate: expected ErrInvalid, got %v", err)
			}
			if _, _, err := ks.Guard(tc.scope); err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Guard: expected ErrInvalid, got %v", err)
			}
			if _, err := ks.SetKillSwitch(context.Background(), tc.scope, true, actor, at, "reason"); err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("SetKillSwitch: expected ErrInvalid, got %v", err)
			}
		})
	}

	// Глобальный и валидные скопы проходят валидацию.
	for _, s := range []KillSwitchScope{
		{Kind: KillScopeGlobal},
		{Kind: KillScopeOrganization, OrganizationID: "org-1"},
		{Kind: KillScopeCluster, ClusterID: "cluster-1"},
		{Kind: KillScopeAction, ActionID: "deploy.production", ActionVersion: 3},
	} {
		if err := s.Validate(); err != nil {
			t.Fatalf("Validate %+v: %v", s, err)
		}
	}
}

func TestRolloutWindowCountsAndBlocks(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeGlobal}
	at := time.Now()

	// Окно без ограничений недопустимо.
	if _, err := ks.EnableRollout(context.Background(), scope, testActor(), at, time.Time{}, 0, "reason"); err == nil {
		t.Fatal("expected error for unbounded rollout window")
	}

	// Окно на 3 запуска, switch включён: Guard пропускает 3, затем блокирует.
	if _, err := ks.EnableRollout(context.Background(), scope, testActor(), at, at.Add(time.Hour), 3, "canary"); err != nil {
		t.Fatalf("EnableRollout: %v", err)
	}
	if _, err := ks.SetKillSwitch(context.Background(), scope, true, testActor(), at, "incident"); err != nil {
		t.Fatalf("SetKillSwitch: %v", err)
	}
	for i := 1; i <= 3; i++ {
		allowed, _, err := ks.Guard(scope)
		if err != nil || !allowed {
			t.Fatalf("Guard attempt %d: allowed=%v err=%v", i, allowed, err)
		}
	}
	allowed, _, err := ks.Guard(scope)
	if err != ErrRolloutLimitExceeded || allowed {
		t.Fatalf("Guard after limit: allowed=%v err=%v", allowed, err)
	}

	// Выключение окна возвращает Guard к поведению переключателя.
	if _, err := ks.DisableRollout(context.Background(), scope, testActor(), at, "done"); err != nil {
		t.Fatalf("DisableRollout: %v", err)
	}
	allowed, _, err = ks.Guard(scope)
	if err != ErrKillSwitchActive || allowed {
		t.Fatalf("Guard without rollout: allowed=%v err=%v", allowed, err)
	}

	// Повторное выключение закрытого окна — ошибка.
	if _, err := ks.DisableRollout(context.Background(), scope, testActor(), at, "again"); err != ErrRolloutNotActive {
		t.Fatalf("double DisableRollout: expected ErrRolloutNotActive, got %v", err)
	}
}

func TestRolloutExpired(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeOrganization, OrganizationID: "org-1"}
	at := time.Now().Add(-2 * time.Minute)
	expiresAt := time.Now().Add(-time.Minute)

	if _, err := ks.EnableRollout(context.Background(), scope, testActor(), at, expiresAt, 5, "expired window"); err != nil {
		t.Fatalf("EnableRollout: %v", err)
	}
	if _, err := ks.SetKillSwitch(context.Background(), scope, true, testActor(), at, "incident"); err != nil {
		t.Fatalf("SetKillSwitch: %v", err)
	}

	allowed, _, err := ks.Guard(scope)
	if err != ErrRolloutExpired || allowed {
		t.Fatalf("Guard expired: allowed=%v err=%v", allowed, err)
	}
	// Окно само закрылось: следующий Guard смотрит только на переключатель.
	allowed, _, err = ks.Guard(scope)
	if err != ErrKillSwitchActive || allowed {
		t.Fatalf("Guard after expiry: allowed=%v err=%v", allowed, err)
	}
}

func TestRolloutWithoutSwitchIsIrrelevant(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeCluster, ClusterID: "cluster-1"}
	at := time.Now()

	if _, err := ks.EnableRollout(context.Background(), scope, testActor(), at, at.Add(time.Hour), 2, "prepared"); err != nil {
		t.Fatalf("EnableRollout: %v", err)
	}
	// Переключатель выключен: rollout не мешает.
	allowed, _, err := ks.Guard(scope)
	if err != nil || !allowed {
		t.Fatalf("switch off: allowed=%v err=%v", allowed, err)
	}
}

func TestKillSwitchActorAndTimeValidation(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeGlobal}

	table := []struct {
		name   string
		actor  Actor
		at     time.Time
		reason string
	}{
		{"empty actor", Actor{}, time.Now(), "r"},
		{"empty id", Actor{Kind: ActorUser, ID: ""}, time.Now(), "r"},
		{"zero time", testActor(), time.Time{}, "r"},
		{"empty reason", testActor(), time.Now(), ""},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ks.SetKillSwitch(context.Background(), scope, true, tc.actor, tc.at, tc.reason); err == nil {
				t.Fatalf("expected error, got nil")
			}
		})
	}
}

func TestKillSwitchConcurrentGuard(t *testing.T) {
	ks := NewKillSwitch()
	scope := KillSwitchScope{Kind: KillScopeGlobal}
	at := time.Now()

	if _, err := ks.SetKillSwitch(context.Background(), scope, true, testActor(), at, "incident"); err != nil {
		t.Fatalf("SetKillSwitch: %v", err)
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			allowed, _, err := ks.Guard(scope)
			errs <- err
			_ = allowed
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != ErrKillSwitchActive {
			t.Fatalf("concurrent Guard: expected ErrKillSwitchActive, got %v", err)
		}
	}
}
