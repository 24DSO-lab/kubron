// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/app"
)

// Каждый экспортируемый метод app.App обязан быть либо в allowlist, либо явно в списке запрещённых:
// так новый метод не попадает в веб незамеченным, а решение принимается осознанно.
func TestEveryAppMethodIsClassified(t *testing.T) {
	allowed := map[string]bool{}
	for _, n := range allowedMethods {
		if allowed[n] {
			t.Errorf("method %s is in the allowlist twice", n)
		}
		allowed[n] = true
	}
	for n := range deniedMethods {
		if allowed[n] {
			t.Errorf("method %s is in both the allowlist and the denied list", n)
		}
	}

	typ := reflect.TypeOf(&app.App{})
	var unclassified []string
	exists := map[string]bool{}
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		exists[name] = true
		if _, denied := deniedMethods[name]; !allowed[name] && !denied {
			unclassified = append(unclassified, name)
		}
	}
	sort.Strings(unclassified)
	if len(unclassified) > 0 {
		t.Errorf("App methods without a decision (add to allowedMethods or deniedMethods in methods.go): %v", unclassified)
	}
	for n := range allowed {
		if !exists[n] {
			t.Errorf("the allowlist has method %s which App does not have (stale entry)", n)
		}
	}
	for n := range deniedMethods {
		if !exists[n] {
			t.Errorf("the denied list has method %s which App does not have (stale entry)", n)
		}
	}
}

// Сигнатуры всех разрешённых методов поддерживаются диспетчером (не variadic, ≤ 2 результатов).
func TestAppDispatcherBuilds(t *testing.T) {
	d, err := NewAppDispatcher(app.NewApp(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(d.Methods()); got != len(allowedMethods) {
		t.Errorf("the dispatcher has %d methods, the allowlist has %d", got, len(allowedMethods))
	}
}

// До входа публичные методы работают через RPC, остальные отказывают — без паники.
func TestAppRPCWithoutLogin(t *testing.T) {
	d, err := NewAppDispatcher(app.NewApp(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Call("GetClusterStatuses", nil); err != nil {
		t.Fatalf("GetClusterStatuses without login returns an empty list, not an error: %v", err)
	}
	if _, err := d.Call("GetNamespaces", nil); err == nil {
		t.Fatal("GetNamespaces without login must return an access error")
	}
	caps, err := d.Call("GetCapabilities", nil)
	if err != nil || caps == nil {
		t.Fatalf("GetCapabilities is public: %v %v", caps, err)
	}
}

// TestLegacyScaleRPCMethodsAreDenied proves Web cannot reach the interactive-connection
// scaling methods. These methods remain bound for Desktop compatibility, but fail closed.
// Keep the methods explicitly denied even if the RPC allowlist is refactored later.
func TestLegacyScaleRPCMethodsAreDenied(t *testing.T) {
	dispatcher, err := NewAppDispatcher(app.NewApp(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"ScaleDeployment", "ScaleReplicaSet", "ScaleStatefulSet"} {
		t.Run(method, func(t *testing.T) {
			if _, denied := deniedMethods[method]; !denied {
				t.Fatalf("%s must be explicitly denied in Web mode", method)
			}
			if _, err := dispatcher.Call(method, nil); err == nil {
				t.Fatalf("%s unexpectedly dispatched through Web RPC", method)
			}
		})
	}
}

// Прямого пути к Kill Switch/rollout через App или серверный RPC нет: ни в allowlist, ни в denylist, ни как метод App.
func TestNoRPCOrAppPathToAutonomyControls(t *testing.T) {
	typ := reflect.TypeOf(&app.App{})
	bad := func(name string) bool {
		n := strings.ToLower(name)
		return strings.Contains(n, "killswitch") || strings.Contains(n, "rollout")
	}
	for i := 0; i < typ.NumMethod(); i++ {
		if bad(typ.Method(i).Name) {
			t.Errorf("App method %s must not exist", typ.Method(i).Name)
		}
	}
	for _, n := range allowedMethods {
		if bad(n) {
			t.Errorf("allowlist contains %s", n)
		}
	}
	for n := range deniedMethods {
		if bad(n) {
			t.Errorf("denied list contains the stale entry %s", n)
		}
	}
	d, err := NewAppDispatcher(app.NewApp(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"KillSwitch", "SetKillSwitch", "EnableRollout", "DisableRollout", "SetRollout"} {
		if _, err := d.Call(m, nil); err == nil {
			t.Errorf("dispatcher executed %s", m)
		}
	}
}

// Desktop Autonomous provisioning is native Wails-only. These methods must remain
// explicitly denied by the Web RPC dispatcher even though they are exported on App.
func TestDesktopAutonomousProvisioningMethodsAreDeniedByWebRPC(t *testing.T) {
	dispatcher, err := NewAppDispatcher(app.NewApp(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{
		"GetDesktopAutonomousProvisioning",
		"CreateDesktopTriggerProcessorPrincipal",
		"RevokeDesktopTriggerProcessorPrincipal",
		"CreateDesktopTriggerProcessingGrant",
		"RevokeDesktopTriggerProcessingGrant",
		"SetDesktopTriggerProcessorPrincipal",
		"CreateDesktopLocalPermissionGrant",
		"RevokeDesktopLocalPermissionGrant",
		"ListDesktopLocalPermissionGrants",
		"CreateDesktopSourceScaleGrant",
		"BeginDesktopPrincipalCredentialProvisioning",
		"AnswerDesktopPrincipalCredentialProvisioning",
		"PollDesktopPrincipalCredentialProvisioning",
		"CancelDesktopPrincipalCredentialProvisioning",
	} {
		t.Run(method, func(t *testing.T) {
			if _, ok := deniedMethods[method]; !ok {
				t.Fatalf("%s must be explicitly denied in Web RPC", method)
			}
			if _, err := dispatcher.Call(method, nil); err == nil {
				t.Fatalf("%s unexpectedly dispatched through Web RPC", method)
			}
		})
	}
}
