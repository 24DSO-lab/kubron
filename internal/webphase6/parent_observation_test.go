// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
    "context"
    "encoding/json"
    "net/http"
    "sort"
    "strings"
    "testing"
    "time"

    "github.com/24DSO-lab/kubron/internal/auth"
    "github.com/24DSO-lab/kubron/internal/orchestration"
    "github.com/24DSO-lab/kubron/internal/plan"
    "github.com/24DSO-lab/kubron/internal/run"
    "github.com/24DSO-lab/kubron/pkg/ext"
)

type parentObservationFixture struct { values []orchestration.ParentSnapshot }
type emptyParentEvidence struct{}
func (emptyParentEvidence) GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error) { return plan.Plan{}, run.ErrNotFound }
func (emptyParentEvidence) ListApprovals(context.Context, plan.OwnerScope, string) ([]plan.ApprovalEvent, error) { return nil, nil }
func (f *parentObservationFixture) Get(_ context.Context, owner run.OwnerScope, id orchestration.ParentID) (orchestration.ParentSnapshot, error) {
    for _, p := range f.values { if p.Owner == owner && p.ID == id { return p, nil } }
    return orchestration.ParentSnapshot{}, run.ErrNotFound
}
func (f *parentObservationFixture) ListParents(_ context.Context, owner run.OwnerScope, after orchestration.ParentID, limit int) ([]orchestration.ParentSnapshot, error) {
    var out []orchestration.ParentSnapshot
    for _, p := range f.values { if p.Owner == owner && p.ID > after { out = append(out, p) } }
    sort.Slice(out, func(i,j int) bool { return out[i].ID < out[j].ID })
    if len(out) > limit { out = out[:limit] }
    return out, nil
}

func TestParentObservationFiltersChildrenAndAggregateByCurrentOwnership(t *testing.T) {
    a := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-a"}
    b := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-b"}
    now := time.Now().UTC()
    m := orchestration.Manifest{Version: 1, MaxConcurrency: 2, MaxConcurrentPerTeam: 2,
        FailurePolicy: orchestration.ContinueIndependent, Slots: []orchestration.Slot{
            {ID:"slot-a", Owner:a, ClusterID:"cluster-a", Wave:1},
            {ID:"slot-b", Owner:b, ClusterID:"cluster-secret", Wave:1},
        }}
    p, err := orchestration.NewParent("parent-a", a, "key", m, now)
    if err != nil { t.Fatal(err) }
    runs := &scopedObservationRuns{byOwner: map[run.OwnerScope][]run.Run{}}
    for i, slot := range m.Slots {
        key, err := orchestration.ChildIdempotencyKey(a, p.ID, p.ManifestDigest, slot.ID)
        if err != nil { t.Fatal(err) }
        id := []string{"run-a", "run-secret"}[i]
        snapshot := observationRun(t, id, slot.Owner).Snapshot()
        snapshot.IdempotencyKey = run.IdempotencyKey(key)
        snapshot.State = run.RunFailed
        snapshot.FinishedAt = snapshot.UpdatedAt
        snapshot.Failed = 1
        state := orchestration.Failed
        if i == 0 {
            snapshot.State = run.RunSucceeded
            snapshot.Failed = 0
            snapshot.Succeeded = 1
            state = orchestration.Succeeded
        }
        child, err := run.RestoreRun(snapshot)
        if err != nil { t.Fatal(err) }
        runs.byOwner[slot.Owner] = append(runs.byOwner[slot.Owner], child)
        p.Intents = append(p.Intents, orchestration.ChildIntent{SlotID:slot.ID, Key:key, ReservedAt:now})
        p.Links = append(p.Links, orchestration.ChildLink{SlotID:slot.ID, RunID:run.RunID(id), State:state, UpdatedAt:now})
    }
    if err := orchestration.RecomputeAggregateState(&p); err != nil { t.Fatal(err) }
    directory := &teamDirectoryStub{teams: []auth.Team{{ID:"team-a"},{ID:"team-b"}}, members: map[string][]auth.Member{
        "team-a": {{UserID:"team-user", Role:auth.RoleUser}},
        "team-b": {{UserID:"other-user", Role:auth.RoleUser}},
    }}
    users := controlsUsers{data:&ext.UserData{Users: []ext.UserRecord{{ID:"team-user", Role:string(auth.RoleUser)}}}}
    h := teamObservationHandler(t, directory, users, runs, &observationConfiguration{}, observationAuthenticator{users:map[string]string{"user":"team-user"}})
    h.parents = &parentObservationFixture{values:[]orchestration.ParentSnapshot{p}}
    h.plans = emptyParentEvidence{}
    for _, path := range []string{"/api/parents", "/api/parents/parent-a", "/api/parents/parent-a/children?limit=1"} {
        rec := observationRequest(h, http.MethodGet, path, "user")
        if rec.Code != 200 { t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String()) }
        for _, secret := range []string{"team-b", "cluster-secret", "slot-b", "run-secret", "nextCursor", "partially_succeeded"} {
            if strings.Contains(rec.Body.String(), secret) { t.Fatalf("%s leaked %s: %s", path, secret, rec.Body.String()) }
        }
    }
    if len(runs.getCalls) != 1 || runs.getCalls[0] != a { t.Fatalf("unauthorized child read: %+v", runs.getCalls) }
    if rec := observationRequest(h, http.MethodGet, "/api/parents/parent-a/evidence?slot=slot-b", "user"); rec.Code != 404 {
        t.Fatalf("unexpected evidence status %d", rec.Code)
    }
    directory.members["team-b"] = []auth.Member{{UserID:"team-user", Role:auth.RoleUser}}
    if rec := observationRequest(h, http.MethodGet, "/api/parents/parent-a", "user"); rec.Code != 200 || !strings.Contains(rec.Body.String(), "partially_succeeded") {
        t.Fatalf("partial outcome: %d %s", rec.Code, rec.Body.String())
    }
    rec := observationRequest(h, http.MethodGet, "/api/parents/parent-a/children?limit=1", "user")
    var page struct { Items []childView `json:"items"`; Next string `json:"nextCursor"` }
    if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Next == "" {
        t.Fatalf("first page: %d %s", rec.Code, rec.Body.String())
    }
    rec = observationRequest(h, http.MethodGet, "/api/parents/parent-a/children?limit=1&cursor="+page.Next, "user")
    if rec.Code != 200 || !strings.Contains(rec.Body.String(), "cluster-secret") { t.Fatalf("second page: %d %s", rec.Code, rec.Body.String()) }
    delete(runs.byOwner, b)
    rec = observationRequest(h, http.MethodGet, "/api/parents/parent-a/children?limit=1&cursor="+page.Next, "user")
    if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"unknown"`) || strings.Contains(rec.Body.String(), "run-secret") {
        t.Fatalf("unavailable child: %d %s", rec.Code, rec.Body.String())
    }
    directory.members["team-b"] = nil
    rec = observationRequest(h, http.MethodGet, "/api/parents/parent-a/children?limit=1&cursor="+page.Next, "user")
    if rec.Code != 200 || strings.Contains(rec.Body.String(), "cluster-secret") { t.Fatalf("revoked page: %d %s", rec.Code, rec.Body.String()) }
}
