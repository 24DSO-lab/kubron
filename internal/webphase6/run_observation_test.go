// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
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

func TestRunObservationDTOsExcludeInternalReferences(t *testing.T) {
	runRaw, err := json.Marshal(runStatus{
		RunID: "run-1", PlanID: "plan-1", State: runDomain.RunRunning,
		Version: 3, CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	stepRaw, err := json.Marshal(stepStatus{
		StepID: "step-1", RunID: "run-1", ActionID: "kubernetes.deployment.scale",
		ActionVersion: 1, State: runDomain.StepPending, Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{runRaw, stepRaw} {
		for _, forbidden := range []string{
			"inputRef", "inputDigest", "targetBinding", "identityBinding", "clusterId",
			"lease", "fencing", "auditEvent", "idempotencyKey", "requestDigest",
			"trigger", "credential", "payload",
		} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("observation DTO leaked %q: %s", forbidden, raw)
			}
		}
	}
}

func TestRunObservationCursorValidation(t *testing.T) {
	validRun, err := encodeRunPageCursor(runPageCursor{ID: "run-1", CreatedAt: time.Unix(10, 0).UTC(), ScopeDigest: runOwnerScopeDigest([]runDomain.OwnerScope{{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRunPageCursor(validRun, true); err != nil {
		t.Fatalf("valid Run cursor: %v", err)
	}
	if _, err := decodeRunPageCursor(validRun, false); err == nil {
		t.Fatal("Run cursor accepted as Step cursor")
	}
	validStep, err := encodeRunPageCursor(runPageCursor{ID: "step-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeRunPageCursor(validStep, false); err != nil {
		t.Fatalf("valid Step cursor: %v", err)
	}
	if _, err := decodeRunPageCursor(validStep, true); err == nil {
		t.Fatal("Step cursor accepted as Run cursor")
	}
	if _, err := decodeRunPageCursor("not-base64", true); err == nil {
		t.Fatal("malformed cursor accepted")
	}
}

func TestRunObservationAuthorizationIsTenantAdminAndOrganizationBound(t *testing.T) {
	access := controlsAccessFixture(t)
	ctx := context.Background()
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, "org-1", auth.PermUsersManage); err != nil {
		t.Fatalf("organization administrator denied read access: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-user"}, "org-1", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("ordinary tenant user gained Run observation: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, "org-other", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("administrator crossed organization boundary: %v", err)
	}
	if err := access.tenantAdmin(ctx, autonomy.Actor{Kind: "service_principal", ID: "processor"}, "org-1", auth.PermUsersManage); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("non-interactive principal gained interactive Run observation: %v", err)
	}
}

type teamDirectoryStub struct {
	teams   []auth.Team
	members map[string][]auth.Member
	err     error
}

func (d *teamDirectoryStub) DefaultTeam() string { return "" }
func (d *teamDirectoryStub) Teams() ([]auth.Team, error) {
	if d.err != nil {
		return nil, d.err
	}
	return append([]auth.Team(nil), d.teams...), nil
}
func (d *teamDirectoryStub) CreateTeam(string) (*auth.Team, error) {
	return nil, errors.New("not implemented")
}
func (d *teamDirectoryStub) RenameTeam(string, string) error { return errors.New("not implemented") }
func (d *teamDirectoryStub) DeleteTeam(string) error         { return errors.New("not implemented") }
func (d *teamDirectoryStub) Members(teamID string) ([]auth.Member, error) {
	if d.err != nil {
		return nil, d.err
	}
	for _, team := range d.teams {
		if team.ID == teamID {
			return append([]auth.Member(nil), d.members[teamID]...), nil
		}
	}
	return nil, auth.ErrTeamNotFound
}
func (d *teamDirectoryStub) SetMember(string, string, auth.Role) error {
	return errors.New("not implemented")
}
func (d *teamDirectoryStub) RemoveMember(string, string) error { return errors.New("not implemented") }
func (d *teamDirectoryStub) MoveCluster(string, string) error  { return errors.New("not implemented") }

func teamVisibilityAccess(t *testing.T, directory *teamDirectoryStub) *webControlsAccess {
	t.Helper()
	now := time.Now().UTC()
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{
		{ID: "team-user", Role: string(auth.RoleUser), CreatedAt: now, UpdatedAt: now},
		{ID: "team-admin", Role: string(auth.RoleUser), CreatedAt: now, UpdatedAt: now},
		{ID: "org-admin", Role: string(auth.RoleAdmin), CreatedAt: now, UpdatedAt: now},
		{ID: "other-user", Role: string(auth.RoleUser), CreatedAt: now, UpdatedAt: now},
	}}}
	access, err := newWebControlsAccessWithDirectory(users, "org-1", controlsOwners{owner: target.ClusterOwner{OrgID: "org-1"}}, nil, directory)
	if err != nil {
		t.Fatal(err)
	}
	return access
}

func TestTeamRunOwnerResolutionUsesCurrentMembershipAndDoesNotInheritOrgAdmin(t *testing.T) {
	directory := &teamDirectoryStub{
		teams: []auth.Team{{ID: "team-a"}, {ID: "team-b"}},
		members: map[string][]auth.Member{
			"team-a": {{UserID: "team-user", Role: auth.RoleUser}, {UserID: "team-admin", Role: auth.RoleAdmin}},
			"team-b": {{UserID: "other-user", Role: auth.RoleUser}},
		},
	}
	access := teamVisibilityAccess(t, directory)
	ctx := context.Background()
	teamA := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
	teamB := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-b"}
	org := runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}

	for _, actorID := range []string{"team-user", "team-admin"} {
		owners, err := access.visibleRunOwners(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actorID})
		if err != nil || len(owners) != 1 || owners[0] != teamA {
			t.Fatalf("%s visible scopes = %+v, %v; want only team-a", actorID, owners, err)
		}
		if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actorID}, teamA); err != nil {
			t.Fatalf("%s denied its Team scope: %v", actorID, err)
		}
		if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actorID}, teamB); !errors.Is(err, autonomy.ErrForbidden) {
			t.Fatalf("%s accessed another Team: %v", actorID, err)
		}
		if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actorID}, org); !errors.Is(err, autonomy.ErrForbidden) {
			t.Fatalf("%s inherited Organization scope: %v", actorID, err)
		}
	}

	owners, err := access.visibleRunOwners(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "org-admin"})
	if err != nil || len(owners) != 1 || owners[0] != org {
		t.Fatalf("Organization Admin scopes = %+v, %v; want Organization only", owners, err)
	}
	if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "org-admin"}, teamA); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("Organization Admin inherited Team visibility: %v", err)
	}
	if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "team-user"}, runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-other", TeamID: "team-a"}); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("spoofed Organization ID accepted: %v", err)
	}
	if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "team-user"}, runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-unknown"}); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("guessed Team ID accepted: %v", err)
	}
	if _, err := access.visibleRunOwners(ctx, autonomy.Actor{Kind: "service_principal", ID: "service-1"}); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("ServicePrincipal received interactive Run scopes: %v", err)
	}

	// Membership is read again for each resource operation; a revoked member loses access
	// without waiting for the general-purpose cached cluster access snapshot.
	directory.members["team-a"] = []auth.Member{{UserID: "team-admin", Role: auth.RoleAdmin}}
	if err := access.authorizeRunOwner(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "team-user"}, teamA); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("revoked membership retained access: %v", err)
	}
}

func TestTeamRunOwnerResolutionFailsClosedOnDirectoryOutage(t *testing.T) {
	directory := &teamDirectoryStub{err: errors.New("directory unavailable")}
	access := teamVisibilityAccess(t, directory)
	if _, err := access.visibleRunOwners(context.Background(), autonomy.Actor{Kind: autonomy.ActorUser, ID: "team-user"}); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("directory outage did not fail closed: %v", err)
	}
}

type scopedObservationRuns struct {
	byOwner   map[runDomain.OwnerScope][]runDomain.Run
	listCalls []runDomain.OwnerScope
	getCalls  []runDomain.OwnerScope
	cursors   []runDomain.PageCursor
}

func (r *scopedObservationRuns) GetRun(_ context.Context, owner runDomain.OwnerScope, id runDomain.RunID) (runDomain.Run, error) {
	r.getCalls = append(r.getCalls, owner)
	for _, value := range r.byOwner[owner] {
		if value.ID() == id {
			return value, nil
		}
	}
	return runDomain.Run{}, runDomain.ErrNotFound
}
func (r *scopedObservationRuns) ListRuns(_ context.Context, owner runDomain.OwnerScope, _ runDomain.RunFilter, cursor runDomain.PageCursor, limit int) ([]runDomain.Run, runDomain.PageCursor, error) {
	r.listCalls = append(r.listCalls, owner)
	r.cursors = append(r.cursors, cursor)
	values := append([]runDomain.Run(nil), r.byOwner[owner]...)
	sort.Slice(values, func(i, j int) bool {
		if values[i].CreatedAt().Equal(values[j].CreatedAt()) {
			return values[i].ID() > values[j].ID()
		}
		return values[i].CreatedAt().After(values[j].CreatedAt())
	})
	if !cursor.CreatedAt.IsZero() {
		filtered := values[:0]
		for _, value := range values {
			if value.CreatedAt().Before(cursor.CreatedAt) || (value.CreatedAt().Equal(cursor.CreatedAt) && string(value.ID()) < cursor.ID) {
				filtered = append(filtered, value)
			}
		}
		values = filtered
	}
	if len(values) <= limit {
		return values, runDomain.PageCursor{}, nil
	}
	page := values[:limit]
	last := page[len(page)-1]
	return page, runDomain.PageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID())}, nil
}
func (r *scopedObservationRuns) ListSteps(_ context.Context, owner runDomain.OwnerScope, runID runDomain.RunID, _ runDomain.PageCursor, _ int) ([]runDomain.Step, runDomain.PageCursor, error) {
	for _, value := range r.byOwner[owner] {
		if value.ID() == runID {
			return []runDomain.Step{}, runDomain.PageCursor{}, nil
		}
	}
	return nil, runDomain.PageCursor{}, runDomain.ErrNotFound
}

func teamObservationHandler(t *testing.T, directory *teamDirectoryStub, users ext.UserBackend, runs runObservationReader, config autonomyConfigurationReader, bearer server.APIAuthenticator) *HTTPHandler {
	t.Helper()
	access, err := newWebControlsAccessWithDirectory(users, "org-1", controlsOwners{owner: target.ClusterOwner{OrgID: "org-1"}}, nil, directory)
	if err != nil {
		t.Fatal(err)
	}
	return &HTTPHandler{
		guard:  &server.Guard{Sessions: server.NewSessions(time.Hour, false), Bearer: bearer},
		access: access, organizationID: "org-1", runs: runs, autonomyService: config,
	}
}

func TestRunListMergesOnlyCurrentTeamScopesAndUsesIsolatedGlobalCursor(t *testing.T) {
	directory := &teamDirectoryStub{
		teams: []auth.Team{{ID: "team-a"}, {ID: "team-b"}, {ID: "team-secret"}},
		members: map[string][]auth.Member{
			"team-a":      {{UserID: "team-user", Role: auth.RoleUser}},
			"team-b":      {{UserID: "team-user", Role: auth.RoleAdmin}},
			"team-secret": {{UserID: "other-user", Role: auth.RoleUser}},
		},
	}
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{{ID: "team-user", Role: string(auth.RoleUser)}}}}
	teamA := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
	teamB := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-b"}
	secret := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-secret"}
	runs := &scopedObservationRuns{byOwner: map[runDomain.OwnerScope][]runDomain.Run{
		teamA:  {observationRun(t, "run-a", teamA)},
		teamB:  {observationRun(t, "run-b", teamB)},
		secret: {observationRun(t, "run-secret", secret)},
	}}
	h := teamObservationHandler(t, directory, users, runs, &observationConfiguration{}, observationAuthenticator{users: map[string]string{"user": "team-user"}})

	first := observationRequest(h, http.MethodGet, "/api/runs?limit=1&teamId=team-secret&organizationId=org-other", "user")
	if first.Code != http.StatusOK {
		t.Fatalf("first page status=%d body=%s", first.Code, first.Body.String())
	}
	var page struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].RunID != "run-b" || page.Items[0].Owner.TeamID != "team-b" || page.NextCursor == "" {
		t.Fatalf("first merged page = %+v", page)
	}
	if len(runs.listCalls) != 2 || runs.listCalls[0] != teamA || runs.listCalls[1] != teamB {
		t.Fatalf("list touched unauthorized or wrong scopes: %+v", runs.listCalls)
	}

	callCount := len(runs.listCalls)
	directory.members["team-b"] = []auth.Member{{UserID: "other-user", Role: auth.RoleUser}}
	staleCursor := observationRequest(h, http.MethodGet, "/api/runs?limit=1&cursor="+page.NextCursor, "user")
	if staleCursor.Code != http.StatusBadRequest || len(runs.listCalls) != callCount {
		t.Fatalf("cursor from revoked Team scope was not invalidated: status=%d calls=%d", staleCursor.Code, len(runs.listCalls))
	}
	directory.members["team-b"] = []auth.Member{{UserID: "team-user", Role: auth.RoleAdmin}}
	second := observationRequest(h, http.MethodGet, "/api/runs?limit=1&cursor="+page.NextCursor, "user")
	if second.Code != http.StatusOK {
		t.Fatalf("second page status=%d body=%s", second.Code, second.Body.String())
	}
	var next struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &next); err != nil {
		t.Fatal(err)
	}
	if len(next.Items) != 1 || next.Items[0].RunID != "run-a" || next.Items[0].Owner.TeamID != "team-a" || next.NextCursor != "" {
		t.Fatalf("second merged page = %+v", next)
	}
	for _, cursor := range runs.cursors[2:] {
		if cursor.ID != page.Items[0].RunID {
			t.Fatalf("global cursor was not applied to each authorized scope: %+v", runs.cursors)
		}
	}
	for _, owner := range runs.listCalls {
		if owner == secret {
			t.Fatal("unauthorized Team was queried")
		}
	}
}

func TestRunDetailAndStepsDoNotInheritParentOrOrganizationAdminOwnership(t *testing.T) {
	teamA := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
	teamB := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-b"}
	directory := &teamDirectoryStub{teams: []auth.Team{{ID: "team-a"}, {ID: "team-b"}}, members: map[string][]auth.Member{
		"team-a": {{UserID: "team-user", Role: auth.RoleAdmin}}, "team-b": {{UserID: "other-user", Role: auth.RoleUser}},
	}}
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{
		{ID: "team-user", Role: string(auth.RoleUser)}, {ID: "org-admin", Role: string(auth.RoleAdmin)},
	}}}
	runs := &scopedObservationRuns{byOwner: map[runDomain.OwnerScope][]runDomain.Run{
		teamA: {observationRun(t, "parent-run", teamA)},
		teamB: {observationRun(t, "child-run", teamB)},
	}}
	h := teamObservationHandler(t, directory, users, runs, &observationConfiguration{}, observationAuthenticator{users: map[string]string{"team": "team-user", "org": "org-admin"}})
	for _, path := range []string{"/api/runs/child-run", "/api/runs/child-run/steps"} {
		if got := observationRequest(h, http.MethodGet, path, "team").Code; got != http.StatusNotFound {
			t.Errorf("Team A member accessed Team B resource %s: %d", path, got)
		}
		if got := observationRequest(h, http.MethodGet, path, "org").Code; got != http.StatusNotFound {
			t.Errorf("Organization Admin accessed Team B resource %s without membership: %d", path, got)
		}
	}
	if got := observationRequest(h, http.MethodGet, "/api/runs/parent-run", "team").Code; got != http.StatusOK {
		t.Fatalf("Team A parent Run unavailable to its owner: %d", got)
	}
}

func TestTeamAutonomyConfigurationReadUsesOnlyAuthorizedOwner(t *testing.T) {
	teamA := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
	directory := &teamDirectoryStub{teams: []auth.Team{{ID: "team-a"}, {ID: "team-b"}}, members: map[string][]auth.Member{
		"team-a": {{UserID: "team-user", Role: auth.RoleAdmin}}, "team-b": {{UserID: "other-user", Role: auth.RoleUser}},
	}}
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{{ID: "team-user", Role: string(auth.RoleUser)}}}}
	config := &observationConfiguration{}
	h := teamObservationHandler(t, directory, users, &scopedObservationRuns{byOwner: map[runDomain.OwnerScope][]runDomain.Run{}}, config,
		observationAuthenticator{users: map[string]string{"user": "team-user"}})
	rec := observationRequest(h, http.MethodGet, "/api/autonomy/configuration?teamId=team-b", "user")
	if rec.Code != http.StatusOK || config.calls != 3 || config.owner != (autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: teamA.TeamID}) {
		t.Fatalf("Team configuration was not scoped to current membership: status=%d calls=%d owner=%+v body=%s", rec.Code, config.calls, config.owner, rec.Body.String())
	}
}

func TestPostgresTeamRunVisibilityReadsMembershipLiveAndKeepsOrganizationAdminScoped(t *testing.T) {
	pg, _ := autonomousCompositionPostgres(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := pg.Users().Save(&ext.UserData{Users: []ext.UserRecord{
		{ID: "visibility-team-user", Username: "visibility-team-user", Role: string(auth.RoleUser), PasswordHash: "test-hash", CreatedAt: now, UpdatedAt: now},
		{ID: "visibility-org-admin", Username: "visibility-org-admin", Role: string(auth.RoleAdmin), PasswordHash: "test-hash", CreatedAt: now, UpdatedAt: now},
		{ID: "visibility-other", Username: "visibility-other", Role: string(auth.RoleUser), PasswordHash: "test-hash", CreatedAt: now, UpdatedAt: now},
	}}); err != nil {
		t.Fatalf("save test users: %v", err)
	}
	directory := pg.Directory()
	// UserStore.Save also places a new user in the legacy Default Team. Remove
	// that transitional membership so this test isolates its explicit Team A scope.
	for _, userID := range []string{"visibility-team-user", "visibility-org-admin"} {
		if err := directory.RemoveMember(directory.DefaultTeam(), userID); err != nil {
			t.Fatalf("remove transitional Default Team membership for %s: %v", userID, err)
		}
	}
	teamA, err := directory.CreateTeam("Visibility A")
	if err != nil {
		t.Fatal(err)
	}
	teamB, err := directory.CreateTeam("Visibility B")
	if err != nil {
		t.Fatal(err)
	}
	if err := directory.SetMember(teamA.ID, "visibility-team-user", auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	if err := directory.SetMember(teamB.ID, "visibility-other", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	access, err := newWebControlsAccessWithDirectory(pg.Users(), pg.OrgID(), controlsOwners{owner: target.ClusterOwner{OrgID: pg.OrgID()}}, nil, directory)
	if err != nil {
		t.Fatal(err)
	}
	actor := autonomy.Actor{Kind: autonomy.ActorUser, ID: "visibility-team-user"}
	owners, err := access.visibleRunOwners(context.Background(), actor)
	teamOwner := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamA.ID}
	if err != nil || len(owners) != 1 || owners[0] != teamOwner {
		t.Fatalf("PostgreSQL membership scope = %+v, %v; want only Team A", owners, err)
	}
	if err := access.authorizeRunOwner(context.Background(), actor, runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamB.ID}); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("Team A member accessed Team B: %v", err)
	}
	orgOwners, err := access.visibleRunOwners(context.Background(), autonomy.Actor{Kind: autonomy.ActorUser, ID: "visibility-org-admin"})
	orgOwner := runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	if err != nil || len(orgOwners) != 1 || orgOwners[0] != orgOwner {
		t.Fatalf("Organization Admin scopes = %+v, %v; want Organization only", orgOwners, err)
	}
	if err := directory.RemoveMember(teamA.ID, "visibility-team-user"); err != nil {
		t.Fatal(err)
	}
	if err := access.authorizeRunOwner(context.Background(), actor, teamOwner); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("revoked PostgreSQL membership retained access: %v", err)
	}
}

func TestRunListUsesRepositoryContinuationWhenOneOwnerFillsThePage(t *testing.T) {
	teamA := runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
	directory := &teamDirectoryStub{teams: []auth.Team{{ID: "team-a"}}, members: map[string][]auth.Member{
		"team-a": {{UserID: "team-user", Role: auth.RoleUser}},
	}}
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{{ID: "team-user", Role: string(auth.RoleUser)}}}}
	newer := observationRun(t, "run-newer", teamA)
	older := observationRun(t, "run-older", teamA)
	// Make the ordering deterministic regardless of test execution speed.
	newer, err := runDomain.RestoreRun(newer.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	_ = older
	runs := &scopedObservationRuns{byOwner: map[runDomain.OwnerScope][]runDomain.Run{teamA: {newer, older}}}
	h := teamObservationHandler(t, directory, users, runs, &observationConfiguration{}, observationAuthenticator{users: map[string]string{"user": "team-user"}})
	first := observationRequest(h, http.MethodGet, "/api/runs?limit=1", "user")
	if first.Code != http.StatusOK {
		t.Fatalf("first page status=%d body=%s", first.Code, first.Body.String())
	}
	var page struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("continuation missing for full owner page: %+v", page)
	}
	second := observationRequest(h, http.MethodGet, "/api/runs?limit=1&cursor="+page.NextCursor, "user")
	if second.Code != http.StatusOK {
		t.Fatalf("second page status=%d body=%s", second.Code, second.Body.String())
	}
	var next struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &next); err != nil {
		t.Fatal(err)
	}
	if len(next.Items) != 1 || next.Items[0].RunID == page.Items[0].RunID || next.NextCursor != "" {
		t.Fatalf("single-owner continuation page = %+v after %+v", next, page)
	}
}
