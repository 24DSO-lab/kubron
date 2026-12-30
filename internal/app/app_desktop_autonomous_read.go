// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/base64"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// DesktopTriggerReceiptView — безопасная проекция Trigger receipt для Desktop UI.
type DesktopTriggerReceiptView struct {
	ID             string    `json:"id"`
	SourceID       string    `json:"sourceId"`
	TriggerID      string    `json:"triggerId"`
	State          string    `json:"state"`
	EventType      string    `json:"eventType"`
	EventVersion   string    `json:"eventVersion"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	PlanID         string    `json:"planId,omitempty"`
	RunID          string    `json:"runId,omitempty"`
	ReasonCode     string    `json:"reasonCode,omitempty"`
	FencingEpoch   uint64    `json:"fencingEpoch"`
	Replay         bool      `json:"replay"`
	SourceRevision uint64    `json:"sourceRevision"`
}

// DesktopTriggerReceiptPage — страница receipts одного Trigger источника.
type DesktopTriggerReceiptPage struct {
	Items     []DesktopTriggerReceiptView `json:"items"`
	Truncated bool                        `json:"truncated"`
}

// desktopTriggerReceiptView переводит trigger.Receipt в Desktop-проекцию.
func desktopTriggerReceiptView(r trigger.Receipt) DesktopTriggerReceiptView {
	return DesktopTriggerReceiptView{
		ID:             string(r.ID),
		SourceID:       r.SourceID,
		TriggerID:      r.TriggerID,
		State:          string(r.State),
		EventType:      r.EventType,
		EventVersion:   r.EventVersion,
		CreatedAt:      r.CreatedAt,
		UpdatedAt:      r.UpdatedAt,
		PlanID:         string(r.PlanID),
		RunID:          string(r.RunID),
		ReasonCode:     string(r.ReasonCode),
		FencingEpoch:   r.FencingEpoch,
		Replay:         r.Replay,
		SourceRevision: r.SourceRevision,
	}
}

// ListDesktopTriggerReceipts возвращает receipts одного Trigger источника из локального File-хранилища.
func (a *App) ListDesktopTriggerReceipts(sourceID string, limit int) (DesktopTriggerReceiptPage, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopTriggerReceiptPage{}, err
	}
	if sourceID == "" {
		return DesktopTriggerReceiptPage{}, trigger.ErrInvalid
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || graphStore.Phase3Graph().Triggers == nil {
		return DesktopTriggerReceiptPage{}, trigger.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	items, err := graph.Triggers.ListReceiptsBySource(ctx, target.LocalOrgID, sourceID, limit)
	if err != nil {
		return DesktopTriggerReceiptPage{}, err
	}
	out := DesktopTriggerReceiptPage{Items: make([]DesktopTriggerReceiptView, 0, len(items))}
	for _, r := range items {
		out.Items = append(out.Items, desktopTriggerReceiptView(r))
	}
	out.Truncated = len(items) == limit
	return out, nil
}

// DesktopCriticalAuditEntry — безопасная проекция одной записи критического аудита.
type DesktopCriticalAuditEntry struct {
	EventID          string     `json:"eventId"`
	MutationID       string     `json:"mutationId"`
	RequestDigest    string     `json:"requestDigest"`
	ActorKind        string     `json:"actorKind"`
	ActorID          string     `json:"actorId"`
	PrincipalKind    string     `json:"principalKind,omitempty"`
	PrincipalID      string     `json:"principalId,omitempty"`
	TeamID           string     `json:"teamId,omitempty"`
	ClusterID        string     `json:"clusterId,omitempty"`
	Action           string     `json:"action"`
	ResourceType     string     `json:"resourceType"`
	ResourceID       string     `json:"resourceId"`
	ExpectedRevision uint64     `json:"expectedRevision"`
	OccurredAt       time.Time  `json:"occurredAt"`
	Result           string     `json:"result"`
	ResourceRevision *uint64    `json:"resourceRevision,omitempty"`
	ReasonCode       string     `json:"reasonCode,omitempty"`
	CompletedAt      *time.Time `json:"completedAt,omitempty"`
}

// DesktopCriticalAuditPage — страница записей критического аудита.
type DesktopCriticalAuditPage struct {
	Items      []DesktopCriticalAuditEntry `json:"items"`
	NextCursor string                      `json:"nextCursor,omitempty"`
	HasMore    bool                        `json:"hasMore"`
}

// desktopCriticalAuditEntry переводит CriticalHistoryRecord в Desktop-проекцию.
func desktopCriticalAuditEntry(rec audit.CriticalHistoryRecord) DesktopCriticalAuditEntry {
	in := rec.Intent
	item := DesktopCriticalAuditEntry{
		EventID:          in.EventID,
		MutationID:       in.MutationID,
		RequestDigest:    in.RequestDigest,
		ActorKind:        in.ActorKind,
		ActorID:          in.ActorID,
		PrincipalKind:    in.PrincipalKind,
		PrincipalID:      in.PrincipalID,
		TeamID:           in.TeamID,
		ClusterID:        in.ClusterID,
		Action:           in.Action,
		ResourceType:     in.ResourceType,
		ResourceID:       in.ResourceID,
		ExpectedRevision: in.ExpectedRevision,
		OccurredAt:       in.OccurredAt,
		Result:           "pending",
	}
	if rec.Outcome != nil {
		outcome := rec.Outcome
		revision, completed := outcome.ResourceRevision, outcome.CompletedAt
		item.Result = string(outcome.Result)
		item.ResourceRevision = &revision
		item.ReasonCode = outcome.ReasonCode
		item.CompletedAt = &completed
	}
	return item
}

// ListDesktopCriticalAudit читает неизменяемую историю критического аудита для owner scope из File-хранилища.
func (a *App) ListDesktopCriticalAudit(owner autonomy.OwnerScope, limit int) (DesktopCriticalAuditPage, error) {
	if err := a.authz(auth.PermAuditRead); err != nil {
		if owner.Kind != autonomy.OwnerTeam || a.auth.AuthorizeTeam(auth.PermClusterManage, owner.TeamID) != nil {
			return DesktopCriticalAuditPage{}, auth.ErrForbidden
		}
	}
	recorder, err := a.desktopCriticalRecorder()
	if err != nil {
		return DesktopCriticalAuditPage{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	orgID, teamID := ownerScopeStrings(owner)
	records, err := recorder.ListHistory(ctx, orgID, teamID, limit)
	if err != nil {
		return DesktopCriticalAuditPage{}, err
	}
	truncated := len(records) == limit
	if truncated {
		records = records[:len(records)-1]
	}
	page := DesktopCriticalAuditPage{Items: make([]DesktopCriticalAuditEntry, 0, len(records))}
	for _, rec := range records {
		page.Items = append(page.Items, desktopCriticalAuditEntry(rec))
	}
	if truncated && len(records) > 0 {
		page.NextCursor = strconv.FormatUint(records[len(records)-1].Sequence, 10)
		page.HasMore = true
	}
	return page, nil
}

// ListDesktopCriticalAuditPage читает страницу критического аудита с keyset-курсором.
func (a *App) ListDesktopCriticalAuditPage(owner autonomy.OwnerScope, query audit.CriticalHistoryQuery, cursor string, limit int) (DesktopCriticalAuditPage, error) {
	if err := a.authz(auth.PermAuditRead); err != nil {
		if owner.Kind != autonomy.OwnerTeam || a.auth.AuthorizeTeam(auth.PermClusterManage, owner.TeamID) != nil {
			return DesktopCriticalAuditPage{}, auth.ErrForbidden
		}
	}
	recorder, err := a.desktopCriticalRecorder()
	if err != nil {
		return DesktopCriticalAuditPage{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	orgID, teamID := ownerScopeStrings(owner)
	var before uint64
	if cursor != "" {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(cursor)
		if decodeErr != nil {
			return DesktopCriticalAuditPage{}, audit.ErrCriticalInvalid
		}
		before, err = strconv.ParseUint(string(raw), 10, 64)
		if err != nil || before == 0 {
			return DesktopCriticalAuditPage{}, audit.ErrCriticalInvalid
		}
	}
	records, err := recorder.ListHistoryPage(ctx, orgID, teamID, query, before, limit+1)
	if err != nil {
		return DesktopCriticalAuditPage{}, err
	}
	page := DesktopCriticalAuditPage{Items: make([]DesktopCriticalAuditEntry, 0, len(records))}
	hasMore := len(records) > limit
	if hasMore {
		records = records[:limit]
	}
	for _, rec := range records {
		page.Items = append(page.Items, desktopCriticalAuditEntry(rec))
	}
	if hasMore && len(records) > 0 {
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatUint(records[len(records)-1].Sequence, 10)))
		page.HasMore = true
	}
	return page, nil
}

// desktopCriticalRecorder возвращает File-based Critical Audit recorder для Desktop.
func (a *App) desktopCriticalRecorder() (interface {
	audit.CriticalHistoryReader
	audit.CriticalHistoryPageReader
}, error) {
	if a == nil || a.store == nil {
		return nil, audit.ErrCriticalDurability
	}
	recorder := a.criticalAudit
	if recorder == nil {
		var err error
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			return nil, err
		}
		a.criticalAudit = recorder
	}
	hr, ok := recorder.(audit.CriticalHistoryReader)
	if !ok {
		return nil, audit.ErrCriticalDurability
	}
	hpr, ok := recorder.(audit.CriticalHistoryPageReader)
	if !ok {
		return nil, audit.ErrCriticalDurability
	}
	return struct {
		audit.CriticalHistoryReader
		audit.CriticalHistoryPageReader
	}{hr, hpr}, nil
}

// ownerScopeStrings возвращает orgID и teamID для owner scope.
func ownerScopeStrings(owner autonomy.OwnerScope) (string, string) {
	if owner.Kind == autonomy.OwnerOrganization {
		return owner.OrganizationID, ""
	}
	return owner.OrganizationID, owner.TeamID
}

// DesktopAutonomousRunView — безопасная проекция Run для Desktop.
type DesktopAutonomousRunView struct {
	RunID         string    `json:"runId"`
	PlanID        string    `json:"planId"`
	PlanDigest    string    `json:"planDigest"`
	State         string    `json:"state"`
	Version       uint64    `json:"version"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	StartedAt     time.Time `json:"startedAt,omitempty"`
	FinishedAt    time.Time `json:"finishedAt,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Succeeded     int       `json:"succeeded"`
	Failed        int       `json:"failed"`
	Blocked       int       `json:"blocked"`
	Unknown       int       `json:"unknown"`
	StepCount     int       `json:"stepCount"`
	LastErrorCode string    `json:"lastErrorCode,omitempty"`
}

// DesktopAutonomousRunPage — страница Runs.
type DesktopAutonomousRunPage struct {
	Items      []DesktopAutonomousRunView `json:"items"`
	NextCursor DesktopPageCursor          `json:"nextCursor"`
}

// DesktopPageCursor — не transparent для клиента курсор страницы.
type DesktopPageCursor struct {
	CreatedAt string `json:"createdAt,omitempty"`
	ID        string `json:"id,omitempty"`
}

// desktopAutonomousRunView переводит run.Run в Desktop-проекцию.
func desktopAutonomousRunView(value runDomain.Run) DesktopAutonomousRunView {
	s := value.Snapshot()
	return DesktopAutonomousRunView{
		RunID:         string(s.ID),
		PlanID:        s.PlanID,
		PlanDigest:    string(s.PlanDigest),
		State:         string(s.State),
		Version:       s.Version,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
		StartedAt:     s.StartedAt,
		FinishedAt:    s.FinishedAt,
		ExpiresAt:     s.ExpiresAt,
		Succeeded:     s.Succeeded,
		Failed:        s.Failed,
		Blocked:       s.Blocked,
		Unknown:       s.Unknown,
		StepCount:     len(s.StepIDs),
		LastErrorCode: s.LastErrorCode,
	}
}

// DesktopAutonomousRunFilter — фильтр для Runs.
type DesktopAutonomousRunFilter struct {
	PlanID string   `json:"planId,omitempty"`
	States []string `json:"states,omitempty"`
}

// ListDesktopAutonomousRuns возвращает страницу Runs для owner scope из File-хранилища.
func (a *App) ListDesktopAutonomousRuns(owner autonomy.OwnerScope, filter DesktopAutonomousRunFilter, cursor DesktopPageCursor, limit int) (DesktopAutonomousRunPage, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return DesktopAutonomousRunPage{}, err
	}
	repo, ctx, cancel, err := a.desktopRunRepo(owner)
	if err != nil {
		return DesktopAutonomousRunPage{}, err
	}
	defer cancel()
	if limit < 1 || limit > 100 {
		return DesktopAutonomousRunPage{}, runDomain.ErrInvalid
	}
	pageCursor, err := parseDesktopPageCursor(cursor)
	if err != nil {
		return DesktopAutonomousRunPage{}, err
	}
	states := make([]runDomain.RunState, 0, len(filter.States))
	for _, state := range filter.States {
		states = append(states, runDomain.RunState(state))
	}
	items, next, err := repo.ListRuns(ctx, runDomain.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID},
		runDomain.RunFilter{States: states, PlanID: filter.PlanID}, pageCursor, limit)
	if err != nil {
		return DesktopAutonomousRunPage{}, err
	}
	out := DesktopAutonomousRunPage{Items: make([]DesktopAutonomousRunView, 0, len(items))}
	for _, item := range items {
		out.Items = append(out.Items, desktopAutonomousRunView(item))
	}
	out.NextCursor = desktopPageCursorView(next)
	return out, nil
}

// GetDesktopAutonomousRun возвращает один Run по ID.
func (a *App) GetDesktopAutonomousRun(owner autonomy.OwnerScope, runID string) (DesktopAutonomousRunView, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return DesktopAutonomousRunView{}, err
	}
	repo, ctx, cancel, err := a.desktopRunRepo(owner)
	if err != nil {
		return DesktopAutonomousRunView{}, err
	}
	defer cancel()
	value, err := repo.GetRun(ctx, runDomain.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}, runDomain.RunID(runID))
	if err != nil {
		return DesktopAutonomousRunView{}, err
	}
	return desktopAutonomousRunView(value), nil
}

// parseDesktopPageCursor парсит не transparent курсор страницы.
func parseDesktopPageCursor(cursor DesktopPageCursor) (runDomain.PageCursor, error) {
	if cursor.CreatedAt == "" && cursor.ID == "" {
		return runDomain.PageCursor{}, nil
	}
	if cursor.CreatedAt == "" || cursor.ID == "" {
		return runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	createdAt, err := time.Parse(time.RFC3339Nano, cursor.CreatedAt)
	if err != nil {
		return runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	return runDomain.PageCursor{CreatedAt: createdAt, ID: cursor.ID}, nil
}

// desktopPageCursorView переводит PageCursor в Desktop-курсор.
func desktopPageCursorView(cursor runDomain.PageCursor) DesktopPageCursor {
	if cursor.ID == "" {
		return DesktopPageCursor{}
	}
	return DesktopPageCursor{CreatedAt: cursor.CreatedAt.UTC().Format(time.RFC3339Nano), ID: cursor.ID}
}

// DesktopAutonomousStepView — безопасная проекция шага Run.
type DesktopAutonomousStepView struct {
	StepID            string    `json:"stepId"`
	RunID             string    `json:"runId"`
	Ordinal           uint32    `json:"ordinal"`
	ActionID          string    `json:"actionId"`
	ActionVersion     uint64    `json:"actionVersion"`
	State             string    `json:"state"`
	Version           uint64    `json:"version"`
	Attempt           uint32    `json:"attempt"`
	LastAttemptID     string    `json:"lastAttemptId,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	StartedAt         time.Time `json:"startedAt,omitempty"`
	FinishedAt        time.Time `json:"finishedAt,omitempty"`
	ResultCode        string    `json:"resultCode,omitempty"`
	DispatchCommitted bool      `json:"dispatchCommitted"`
}

// DesktopAutonomousStepPage — страница шагов.
type DesktopAutonomousStepPage struct {
	Items      []DesktopAutonomousStepView `json:"items"`
	NextCursor DesktopPageCursor           `json:"nextCursor"`
}

// desktopAutonomousStepView переводит run.Step в Desktop-проекцию.
func desktopAutonomousStepView(value runDomain.Step) DesktopAutonomousStepView {
	s := value.Snapshot()
	return DesktopAutonomousStepView{
		StepID:            string(s.ID),
		RunID:             string(s.RunID),
		Ordinal:           s.Ordinal,
		ActionID:          s.ActionID,
		ActionVersion:     s.ActionVersion,
		State:             string(s.State),
		Version:           s.Version,
		Attempt:           s.Attempt,
		LastAttemptID:     string(s.LastAttemptID),
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
		StartedAt:         s.StartedAt,
		FinishedAt:        s.FinishedAt,
		ResultCode:        s.ResultCode,
		DispatchCommitted: s.DispatchCommitted,
	}
}

// ListDesktopAutonomousRunSteps возвращает страницу шагов Run.
func (a *App) ListDesktopAutonomousRunSteps(owner autonomy.OwnerScope, runID string, cursor DesktopPageCursor, limit int) (DesktopAutonomousStepPage, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return DesktopAutonomousStepPage{}, err
	}
	_, stepRepo, ctx, cancel, err := a.desktopRunRepos(owner)
	if err != nil {
		return DesktopAutonomousStepPage{}, err
	}
	defer cancel()
	if limit < 1 || limit > 100 || runID == "" {
		return DesktopAutonomousStepPage{}, runDomain.ErrInvalid
	}
	pageCursor, err := parseDesktopPageCursor(cursor)
	if err != nil {
		return DesktopAutonomousStepPage{}, err
	}
	items, next, err := stepRepo.ListSteps(ctx, runDomain.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID},
		runDomain.RunID(runID), pageCursor, limit)
	if err != nil {
		return DesktopAutonomousStepPage{}, err
	}
	out := DesktopAutonomousStepPage{Items: make([]DesktopAutonomousStepView, 0, len(items))}
	for _, item := range items {
		out.Items = append(out.Items, desktopAutonomousStepView(item))
	}
	out.NextCursor = desktopPageCursorView(next)
	return out, nil
}

// DesktopAutonomousAttemptView — безопасная проекция попытки шага.
type DesktopAutonomousAttemptView struct {
	AttemptID           string    `json:"attemptId"`
	StepID              string    `json:"stepId"`
	Number              uint32    `json:"number"`
	ActionID            string    `json:"actionId"`
	ActionVersion       uint64    `json:"actionVersion"`
	IntentAt            time.Time `json:"intentAt,omitempty"`
	DispatchCommittedAt time.Time `json:"dispatchCommittedAt,omitempty"`
	ResultCode          string    `json:"resultCode,omitempty"`
}

// GetDesktopAutonomousRunAttempt возвращает одну попытку шага.
func (a *App) GetDesktopAutonomousRunAttempt(owner autonomy.OwnerScope, stepID, attemptID string) (DesktopAutonomousAttemptView, error) {
	if err := a.authz(auth.PermRead); err != nil {
		return DesktopAutonomousAttemptView{}, err
	}
	_, stepRepo, ctx, cancel, err := a.desktopRunRepos(owner)
	if err != nil {
		return DesktopAutonomousAttemptView{}, err
	}
	defer cancel()
	if stepID == "" || attemptID == "" {
		return DesktopAutonomousAttemptView{}, runDomain.ErrInvalid
	}
	value, err := stepRepo.GetAttempt(ctx, runDomain.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID},
		runDomain.StepID(stepID), runDomain.AttemptID(attemptID))
	if err != nil {
		return DesktopAutonomousAttemptView{}, err
	}
	s := value.Snapshot()
	return DesktopAutonomousAttemptView{
		AttemptID:           string(s.ID),
		StepID:              string(s.StepID),
		Number:              s.Number,
		ActionID:            s.ActionID,
		ActionVersion:       s.ActionVersion,
		IntentAt:            s.IntentAt,
		DispatchCommittedAt: s.DispatchCommittedAt,
		ResultCode:          s.ResultCode,
	}, nil
}

// desktopRunRepos возвращает File RunRepository, StepRepository и контекст для owner scope.
func (a *App) desktopRunRepos(owner autonomy.OwnerScope) (runDomain.RunRepository, runDomain.StepRepository, context.Context, context.CancelFunc, error) {
	if a == nil || a.store == nil || owner.Validate() != nil {
		return nil, nil, nil, nil, runDomain.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || graphStore.Phase3Graph().Runs == nil {
		return nil, nil, nil, nil, runDomain.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	return graph.Runs, graph.Runs, ctx, cancel, nil
}

// desktopRunRepo возвращает File RunRepository и контекст для owner scope.
func (a *App) desktopRunRepo(owner autonomy.OwnerScope) (runDomain.RunRepository, context.Context, context.CancelFunc, error) {
	repo, _, ctx, cancel, err := a.desktopRunRepos(owner)
	return repo, ctx, cancel, err
}
