// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/server"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

type observationAuthenticator struct {
	users       map[string]string
	denied      map[string]bool
	unavailable bool
}

func (a observationAuthenticator) Authenticate(_ context.Context, token string) (string, error) {
	if a.unavailable {
		return "", server.ErrBearerUnavailable
	}
	if a.denied[token] {
		return "", auth.ErrNotAuthenticated
	}
	user := a.users[token]
	if user == "" {
		return "", auth.ErrNotAuthenticated
	}
	return user, nil
}

type observationRuns struct {
	run       runDomain.Run
	step      runDomain.Step
	getErr    error
	listErr   error
	stepsErr  error
	owner     runDomain.OwnerScope
	filter    runDomain.RunFilter
	cursor    runDomain.PageCursor
	limit     int
	runCalls  int
	stepCalls int
}

func (r *observationRuns) GetRun(_ context.Context, owner runDomain.OwnerScope, id runDomain.RunID) (runDomain.Run, error) {
	r.owner = owner
	r.runCalls++
	if r.getErr != nil {
		return runDomain.Run{}, r.getErr
	}
	if r.run.ID() == "" {
		return runDomain.Run{}, runDomain.ErrNotFound
	}
	if id != r.run.ID() || owner != r.run.Owner() {
		return runDomain.Run{}, runDomain.ErrNotFound
	}
	return r.run, nil
}

func (r *observationRuns) ListRuns(_ context.Context, owner runDomain.OwnerScope, filter runDomain.RunFilter, cursor runDomain.PageCursor, limit int) ([]runDomain.Run, runDomain.PageCursor, error) {
	r.owner, r.filter, r.cursor, r.limit = owner, filter, cursor, limit
	r.runCalls++
	if r.listErr != nil {
		return nil, runDomain.PageCursor{}, r.listErr
	}
	return []runDomain.Run{r.run}, runDomain.PageCursor{}, nil
}

func (r *observationRuns) ListSteps(_ context.Context, owner runDomain.OwnerScope, runID runDomain.RunID, cursor runDomain.PageCursor, limit int) ([]runDomain.Step, runDomain.PageCursor, error) {
	r.owner, r.cursor, r.limit = owner, cursor, limit
	r.stepCalls++
	if r.stepsErr != nil {
		return nil, runDomain.PageCursor{}, r.stepsErr
	}
	if r.run.ID() == "" || runID != r.run.ID() || owner != r.run.Owner() {
		return nil, runDomain.PageCursor{}, runDomain.ErrNotFound
	}
	return []runDomain.Step{r.step}, runDomain.PageCursor{ID: "next-step"}, nil
}

type observationConfiguration struct {
	policies   []autonomy.Policy
	profiles   []autonomy.Profile
	bindings   []autonomy.Binding
	policyErr  error
	profileErr error
	bindingErr error
	owner      autonomy.OwnerScope
	calls      int
}

func (c *observationConfiguration) ListPoliciesBounded(_ context.Context, owner autonomy.OwnerScope, _ bool, _ int) ([]autonomy.Policy, bool, error) {
	c.owner, c.calls = owner, c.calls+1
	return c.policies, false, c.policyErr
}
func (c *observationConfiguration) ListProfilesBounded(_ context.Context, owner autonomy.OwnerScope, _ bool, _ int) ([]autonomy.Profile, bool, error) {
	c.owner, c.calls = owner, c.calls+1
	return c.profiles, false, c.profileErr
}
func (c *observationConfiguration) ListBindingsBounded(_ context.Context, owner autonomy.OwnerScope, _ bool, _ int) ([]autonomy.Binding, bool, error) {
	c.owner, c.calls = owner, c.calls+1
	return c.bindings, false, c.bindingErr
}

func observationHandler(t *testing.T, runs *observationRuns, config *observationConfiguration, users ext.UserBackend, bearer server.APIAuthenticator) *HTTPHandler {
	t.Helper()
	access, err := newWebControlsAccess(users, "org-1", controlsOwners{owner: target.ClusterOwner{OrgID: "org-1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &HTTPHandler{
		guard:  &server.Guard{Sessions: server.NewSessions(time.Hour, false), Bearer: bearer},
		access: access, organizationID: "org-1", runs: runs, autonomyService: config,
	}
}

func observationUsers() ext.UserBackend {
	now := time.Now().UTC()
	return controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{
		{ID: "admin-1", Username: "admin", Role: string(auth.RoleAdmin), CreatedAt: now, UpdatedAt: now},
		{ID: "user-1", Username: "user", Role: string(auth.RoleUser), CreatedAt: now, UpdatedAt: now},
		{ID: "disabled-1", Username: "disabled", Role: string(auth.RoleAdmin), Disabled: true, CreatedAt: now, UpdatedAt: now},
	}}}
}

func observationRequest(h *HTTPHandler, method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://kubron.example.test"+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRunsRouterRegistrationThroughServerNewHandler(t *testing.T) {
	runs := &observationRuns{run: observationRun(t, "run-1", runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"})}
	phase6 := observationHandler(t, runs, &observationConfiguration{}, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	dispatcher, err := server.NewDispatcher(struct{}{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := server.NewHandler(dispatcher, nil, nil, server.WithPhase6Handler(phase6))
	request := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://kubron.example.test"+path, nil)
		req.TLS = &tls.ConnectionState{}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{"/api/runs", "/api/runs/run-1", "/api/runs/run-1/steps"} {
		rec := request(http.MethodGet, path, "admin")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s through NewHandler returned %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	if runs.runCalls != 3 || runs.stepCalls != 1 {
		t.Fatalf("router did not reach run readers: list/get calls=%d, step calls=%d", runs.runCalls, runs.stepCalls)
	}

	before := runs.runCalls + runs.stepCalls
	if rec := request(http.MethodGet, "/api/runs", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET returned %d, want 401", rec.Code)
	}
	if got := runs.runCalls + runs.stepCalls; got != before {
		t.Fatalf("unauthenticated request reached data reader: calls changed from %d to %d", before, got)
	}
	for _, path := range []string{"/api/runs", "/api/runs/run-1", "/api/runs/run-1/steps"} {
		if rec := request(http.MethodPost, path, "admin"); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s returned %d, want 405", path, rec.Code)
		}
	}
	if rec := request(http.MethodGet, "/api/unknown-endpoint", "admin"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown API route returned %d, want 404", rec.Code)
	}
	withoutPhase6 := server.NewHandler(dispatcher, nil, nil)
	for _, path := range []string{"/api/runs", "/api/runs/"} {
		req := httptest.NewRequest(http.MethodGet, "https://kubron.example.test"+path, nil)
		rec := httptest.NewRecorder()
		withoutPhase6.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without phase6 handler returned %d, want 404", path, rec.Code)
		}
	}
}

func observationRun(t *testing.T, id string, owner runDomain.OwnerScope) runDomain.Run {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	digest := runDomain.Digest("sha256:" + strings.Repeat("a", 64))
	actor := plan.ActorRef{Kind: "user", ID: "fixture-actor"}
	value, err := runDomain.RestoreRun(runDomain.RunSnapshot{
		ID: runDomain.RunID(id), Owner: owner, PlanID: "plan-1", PlanDigest: digest, PlanSchemaVersion: 1,
		Initiator: actor, Trigger: plan.Provenance{Initiator: actor, TriggerKind: "manual", CreatedAt: now}, RequestedBy: actor,
		IdempotencyKey: "fixture-idempotency", RequestDigest: digest, RequestCanonicalizationVersion: 1,
		RequestDigestAlgorithm: runDomain.DigestAlgorithm, State: runDomain.RunQueued, Version: 1,
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), StepIDs: []runDomain.StepID{"step-1"}, ManifestDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestObservationRoutesUseProductionAuthenticationAndAuthorizationChain(t *testing.T) {
	runs, config := &observationRuns{}, &observationConfiguration{}
	authenticator := observationAuthenticator{
		users:  map[string]string{"admin": "admin-1", "user": "user-1", "disabled": "disabled-1", "service": "processor-1"},
		denied: map[string]bool{"revoked": true},
	}
	h := observationHandler(t, runs, config, observationUsers(), authenticator)
	paths := []string{"/api/runs", "/api/runs/run-1", "/api/runs/run-1/steps", "/api/autonomy/configuration"}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			adminStatus := http.StatusOK
			if path == "/api/runs/run-1" || path == "/api/runs/run-1/steps" {
				// The fixture has no persisted Run.  A 404 after authorization is
				// expected and proves the request reached the tenant-scoped lookup.
				adminStatus = http.StatusNotFound
			}
			for _, tc := range []struct {
				name   string
				token  string
				status int
			}{
				{name: "missing bearer", status: http.StatusUnauthorized},
				{name: "revoked token", token: "revoked", status: http.StatusUnauthorized},
				{name: "service principal", token: "service", status: http.StatusForbidden},
				{name: "ordinary user", token: "user", status: http.StatusForbidden},
				{name: "inactive admin", token: "disabled", status: http.StatusForbidden},
				{name: "active organization admin", token: "admin", status: adminStatus},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if got := observationRequest(h, http.MethodGet, path, tc.token).Code; got != tc.status {
						t.Fatalf("GET %s status = %d, want %d", path, got, tc.status)
					}
				})
			}
		})
	}

	failed := observationHandler(t, runs, config, controlsUsers{err: errors.New("authorization store detail")}, authenticator)
	if got := observationRequest(failed, http.MethodGet, "/api/runs", "admin").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("authorization backend failure status = %d, want 503", got)
	}
	unavailable := observationHandler(t, runs, config, observationUsers(), observationAuthenticator{unavailable: true})
	if got := observationRequest(unavailable, http.MethodGet, "/api/runs", "admin").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("bearer verifier failure status = %d, want 503", got)
	}
}

func TestRunObservationRoutesKeepServerTenantAndValidatePagination(t *testing.T) {
	runs := &observationRuns{run: observationRun(t, "run-1", runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"})}
	h := observationHandler(t, runs, &observationConfiguration{}, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	cursor, err := encodeRunPageCursor(runPageCursor{CreatedAt: time.Now().UTC().Truncate(time.Microsecond), ID: "cursor-run", ScopeDigest: runOwnerScopeDigest([]runDomain.OwnerScope{{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}})})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/runs?limit=100&state=queued,running&cursor=" + cursor + "&organizationId=org-other"
	req := httptest.NewRequest(http.MethodGet, "https://kubron.example.test"+path, nil)
	req.Header.Set("Authorization", "Bearer admin")
	req.Header.Set("X-Organization-ID", "org-other")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || runs.owner != (runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}) ||
		runs.limit != 100 || len(runs.filter.States) != 2 || runs.cursor.ID != "cursor-run" || strings.Contains(rec.Body.String(), "nextCursor") {
		t.Fatalf("run route did not apply bounded tenant-scoped pagination: status=%d owner=%+v limit=%d filter=%+v cursor=%+v body=%s", rec.Code, runs.owner, runs.limit, runs.filter, runs.cursor, rec.Body.String())
	}
	for _, bad := range []string{"?cursor=not-base64", "?state=not-a-run-state"} {
		if got := observationRequest(h, http.MethodGet, "/api/runs"+bad, "admin").Code; got != http.StatusBadRequest {
			t.Errorf("invalid query %q status = %d", bad, got)
		}
	}
	for _, tc := range []struct {
		query string
		want  int
	}{{"?limit=0", http.StatusBadRequest}, {"?limit=101", http.StatusBadRequest}} {
		if got := observationRequest(h, http.MethodGet, "/api/runs"+tc.query, "admin").Code; got != tc.want {
			t.Errorf("run query %q status = %d, want %d", tc.query, got, tc.want)
		}
	}

	stepCursor, err := encodeRunPageCursor(runPageCursor{ID: "step-cursor"})
	if err != nil {
		t.Fatal(err)
	}
	stepReq := observationRequest(h, http.MethodGet, "/api/runs/run-1/steps?limit=200&cursor="+stepCursor+"&organizationId=org-other", "admin")
	if stepReq.Code != http.StatusOK || runs.owner.OrganizationID != "org-1" || runs.limit != 200 || runs.cursor.ID != "step-cursor" {
		t.Fatalf("Step route pagination/tenant = status %d owner %+v limit %d cursor %+v", stepReq.Code, runs.owner, runs.limit, runs.cursor)
	}
	foreign := observationRuns{run: observationRun(t, "run-foreign", runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-other"})}
	foreignHandler := observationHandler(t, &foreign, &observationConfiguration{}, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	if got := observationRequest(foreignHandler, http.MethodGet, "/api/runs/run-foreign", "admin").Code; got != http.StatusNotFound {
		t.Fatalf("foreign/unknown Run status = %d, want indistinguishable 404", got)
	}
}

func TestObservationRoutesProjectOnlyAllowlistedDTOFields(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	digest := runDomain.Digest("sha256:" + strings.Repeat("a", 64))
	actor := plan.ActorRef{Kind: "user", ID: "private-actor-id"}
	provenance := plan.Provenance{Initiator: actor, TriggerKind: "manual", TriggerRef: "private-trigger-ref", CreatedAt: now}
	runValue, err := runDomain.RestoreRun(runDomain.RunSnapshot{
		ID: "run-1", Owner: runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}, PlanID: "plan-1",
		PlanDigest: digest, PlanSchemaVersion: 1, Initiator: actor, Trigger: provenance, RequestedBy: actor,
		CorrelationRef: "private-correlation", IdempotencyKey: "private-idempotency-key", RequestDigest: digest,
		RequestCanonicalizationVersion: 1, RequestDigestAlgorithm: runDomain.DigestAlgorithm, State: runDomain.RunQueued,
		Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), StepIDs: []runDomain.StepID{"step-1"}, ManifestDigest: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	stepValue, err := runDomain.RestoreStep(runDomain.StepSnapshot{
		ID: "step-1", Owner: runValue.Owner(), RunID: runValue.ID(), ActionID: "test.action", ActionVersion: 1,
		InputDigest: digest, TargetBindingRef: "private-target-reference", TargetBindingDigest: digest, ClusterID: "private-cluster-id",
		IdentityBindingRef: "private-credential-reference", IdentityBindingDigest: digest, State: runDomain.StepPending,
		Version: 1, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	runs := &observationRuns{run: runValue, step: stepValue}
	config := &observationConfiguration{
		policies: []autonomy.Policy{{ID: "policy-1", Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
			Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "private-actor-id", UpdatedByKind: "user", UpdatedByID: "private-actor-id"}}},
	}
	h := observationHandler(t, runs, config, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	for _, path := range []string{"/api/runs/run-1", "/api/runs/run-1/steps", "/api/autonomy/configuration"} {
		rec := observationRequest(h, http.MethodGet, path, "admin")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		for _, forbidden := range []string{"private-actor-id", "private-trigger-ref", "private-correlation", "private-idempotency-key", "private-target-reference", "private-cluster-id", "private-credential-reference", "manifestDigest", "requestDigest", "fencingToken", "auditEventId"} {
			if strings.Contains(rec.Body.String(), forbidden) {
				t.Errorf("GET %s exposed %q: %s", path, forbidden, rec.Body.String())
			}
		}
	}
	if config.calls != 3 || config.owner != (autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}) {
		t.Fatalf("configuration route made unexpected reads/scoped wrong tenant: calls=%d owner=%+v", config.calls, config.owner)
	}
	if got := observationRequest(h, http.MethodPost, "/api/autonomy/configuration", "admin").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("configuration mutation fails closed without write dependencies: POST returned %d", got)
	}
}

func TestAutonomyConfigurationRouteFailsClosedForEveryReadError(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*observationConfiguration)
	}{
		{name: "policy", set: func(c *observationConfiguration) { c.policyErr = autonomy.ErrUnavailable }},
		{name: "profile", set: func(c *observationConfiguration) { c.profileErr = autonomy.ErrUnavailable }},
		{name: "binding", set: func(c *observationConfiguration) { c.bindingErr = autonomy.ErrUnavailable }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := &observationConfiguration{}
			tc.set(config)
			h := observationHandler(t, &observationRuns{}, config, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
			if got := observationRequest(h, http.MethodGet, "/api/autonomy/configuration", "admin").Code; got != http.StatusServiceUnavailable {
				t.Fatalf("configuration read failure status = %d, want 503", got)
			}
		})
	}
}

func TestAutonomyConfigurationRouteRejectsOversizedCollectionsWithoutPartialJSON(t *testing.T) {
	config := &observationConfiguration{policies: make([]autonomy.Policy, maxAutonomyConfigurationObjects+1)}
	h := observationHandler(t, &observationRuns{}, config, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	rec := observationRequest(h, http.MethodGet, "/api/autonomy/configuration", "admin")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), `"policies"`) {
		t.Fatalf("over-limit configuration was partially returned: status=%d body=%s", rec.Code, rec.Body.String())
	}

	config = &observationConfiguration{policies: []autonomy.Policy{{ID: strings.Repeat("x", maxAutonomyConfigurationBytes)}}}
	h = observationHandler(t, &observationRuns{}, config, observationUsers(), observationAuthenticator{users: map[string]string{"admin": "admin-1"}})
	rec = observationRequest(h, http.MethodGet, "/api/autonomy/configuration", "admin")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), `"policies"`) {
		t.Fatalf("over-byte-limit configuration was partially returned: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
