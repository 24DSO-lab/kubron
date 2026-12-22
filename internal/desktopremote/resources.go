// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// Маршруты Lane E (internal/webphase6). DeploymentID клиент не передаёт: он принадлежит серверу.
const (
	pathSources  = "/api/triggers/sources"
	pathSwitches = "/api/autonomy/kill-switches"
	pathRollouts = "/api/autonomy/rollouts"
)

func timestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// SourceView — Trigger Source без ключевого материала и служебных ссылок аудита.
type SourceView struct {
	ID             string   `json:"id"`
	KeyID          string   `json:"keyId"`
	OrganizationID string   `json:"organizationId"`
	SourceType     string   `json:"sourceType"`
	PrincipalID    string   `json:"principalId"`
	State          string   `json:"state"`
	Revision       uint64   `json:"revision"`
	UpdatedAt      string   `json:"updatedAt"`
	Events         []string `json:"events"`
	Actions        []string `json:"actions"`
}

func sourceView(s trigger.Source) SourceView {
	v := SourceView{ID: s.ID, KeyID: s.KeyID, OrganizationID: s.OrganizationID, SourceType: s.SourceType, PrincipalID: s.Principal.ID,
		State: string(s.State), Revision: s.Revision, UpdatedAt: timestamp(s.UpdatedAt), Events: []string{}, Actions: []string{}}
	for _, e := range s.AllowedEvents {
		v.Events = append(v.Events, e.Type+"@"+e.Version)
	}
	for _, candidates := range s.Mappings {
		for _, c := range candidates {
			v.Actions = append(v.Actions, c.CatalogID+"@"+strconv.FormatUint(c.Version, 10))
		}
	}
	slices.Sort(v.Actions)
	v.Actions = slices.Compact(v.Actions)
	return v
}

// SourcesResult — список Trigger Source текущей Organization сервера (не более 100).
type SourcesResult struct {
	Result  string       `json:"result"`
	Sources []SourceView `json:"sources"`
}

// ListTriggerSources читает список; запись неизвестной формы делает весь ответ непригодным.
func (b *Bridge) ListTriggerSources() (SourcesResult, error) {
	var records []trigger.Source
	result, err := b.call(http.MethodGet, pathSources, url.Values{"limit": {"100"}}, nil, &records)
	out := SourcesResult{Result: result, Sources: []SourceView{}}
	if err != nil || result != ResultOK {
		return out, err
	}
	for _, r := range records {
		if r.Validate() != nil {
			return SourcesResult{Result: ResultUnavailable, Sources: []SourceView{}}, nil
		}
		out.Sources = append(out.Sources, sourceView(r))
	}
	return out, nil
}

// SourceResult — исход изменения. Observed заполняется readback после неизвестного исхода.
type SourceResult struct {
	Result   string      `json:"result"`
	Source   *SourceView `json:"source,omitempty"`
	Observed bool        `json:"observed"`
}

func (b *Bridge) readSource(keyID, idempotencyKey string) (trigger.Source, string, error) {
	var record trigger.Source
	result, err := b.callWithKey(http.MethodGet, pathSources+"/"+url.PathEscape(keyID), nil, nil, &record, idempotencyKey)
	if err == nil && result == ResultOK && (record.Validate() != nil || record.KeyID != keyID) {
		result = ResultUnavailable
	}
	return record, result, err
}

// SetTriggerSourceState executes one logical command. An unresolved command is read back with
// its original key; the mutation is never repeated automatically.
func (b *Bridge) SetTriggerSourceState(keyID, state string, expectedRevision uint64) (SourceResult, error) {
	next := trigger.SourceState(state)
	if !identity.ValidID(keyID) || strings.Contains(keyID, "/") || expectedRevision == 0 ||
		(next != trigger.SourceEnabled && next != trigger.SourceDisabled && next != trigger.SourceRevoked) {
		return SourceResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return SourceResult{}, err
	}
	scope := "trigger-source:" + keyID
	fingerprint := commandFingerprint(struct {
		State            trigger.SourceState
		ExpectedRevision uint64
	}{next, expectedRevision})
	key, pending, blocked := b.beginCommand(s, scope, fingerprint)
	if blocked != "" {
		return SourceResult{Result: blocked}, nil
	}
	if pending {
		return b.readbackSource(s, scope, key, keyID, next, expectedRevision)
	}
	current, result, err := b.readSource(keyID, "")
	if err != nil || result != ResultOK {
		b.resolveCommand(s, scope, key)
		return SourceResult{Result: result}, err
	}
	if current.Revision != expectedRevision {
		b.resolveCommand(s, scope, key)
		v := sourceView(current)
		return SourceResult{Result: ResultConflict, Source: &v, Observed: true}, nil
	}
	body := current
	body.OrganizationID, body.Principal.OrgID, body.MutationID, body.LastAuditEventID = "", "", "", ""
	body.Revision, body.CreatedAt, body.UpdatedAt, body.MaxEventAge, body.State = 0, time.Time{}, time.Time{}, 0, next
	request := struct {
		Source             trigger.Source `json:"source"`
		ExpectedRevision   uint64         `json:"expectedRevision"`
		MaxEventAgeSeconds int64          `json:"maxEventAgeSeconds"`
	}{body, expectedRevision, int64(current.MaxEventAge / time.Second)}
	var updated trigger.Source
	result, err = b.callWithKey(http.MethodPost, pathSources, nil, request, &updated, key)
	if err != nil {
		return SourceResult{Result: result}, err
	}
	if result == ResultOK && (updated.Validate() != nil || updated.KeyID != keyID || updated.State != next || updated.Revision <= expectedRevision) {
		result = ResultUnknown
	}
	if result == ResultOK {
		b.resolveCommand(s, scope, key)
		v := sourceView(updated)
		return SourceResult{Result: ResultOK, Source: &v}, nil
	}
	if result != ResultUnknown {
		b.resolveCommand(s, scope, key)
		return SourceResult{Result: result}, nil
	}
	return b.readbackSource(s, scope, key, keyID, next, expectedRevision)
}

func (b *Bridge) readbackSource(s *session, scope, key, keyID string, next trigger.SourceState, expectedRevision uint64) (SourceResult, error) {
	seen, result, err := b.readSource(keyID, key)
	if err != nil {
		return SourceResult{Result: ResultUnknown}, err
	}
	if result == ResultOK {
		if seen.State != next || seen.Revision <= expectedRevision {
			return SourceResult{Result: ResultUnknown}, nil
		}
		b.resolveCommand(s, scope, key)
		v := sourceView(seen)
		return SourceResult{Result: ResultOK, Source: &v, Observed: true}, nil
	}
	if result == ResultConflict {
		b.resolveCommand(s, scope, key)
		return SourceResult{Result: ResultConflict}, nil
	}
	return SourceResult{Result: ResultUnknown}, nil
}

// ResolveTriggerSourceState performs readback only. It never creates a key or sends a mutation.
func (b *Bridge) ResolveTriggerSourceState(keyID, state string, expectedRevision uint64) (SourceResult, error) {
	next := trigger.SourceState(state)
	if !identity.ValidID(keyID) || strings.Contains(keyID, "/") || expectedRevision == 0 ||
		(next != trigger.SourceEnabled && next != trigger.SourceDisabled && next != trigger.SourceRevoked) {
		return SourceResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return SourceResult{}, err
	}
	scope := "trigger-source:" + keyID
	fingerprint := commandFingerprint(struct {
		State            trigger.SourceState
		ExpectedRevision uint64
	}{next, expectedRevision})
	key, ok := b.pendingCommandKey(s, scope, fingerprint)
	if !ok {
		return SourceResult{Result: ResultUnknown}, nil
	}
	return b.readbackSource(s, scope, key, keyID, next, expectedRevision)
}

// SwitchScope — селектор Kill Switch. Права на него проверяет сервер.
type SwitchScope struct {
	Kind           string `json:"kind"`
	OrganizationID string `json:"organizationId"`
	ClusterID      string `json:"clusterId"`
	ActionID       string `json:"actionId"`
	ActionVersion  uint64 `json:"actionVersion"`
}

// domain проверяет форму scope; DeploymentID подставляется только для локальной проверки.
func (s SwitchScope) domain() (autonomy.KillSwitchScope, bool) {
	d := autonomy.KillSwitchScope{Kind: autonomy.KillScopeKind(s.Kind), DeploymentID: "server-owned", OrganizationID: s.OrganizationID,
		ClusterID: s.ClusterID, ActionID: s.ActionID, ActionVersion: s.ActionVersion}
	if d.Validate() != nil {
		return d, false
	}
	d.DeploymentID = ""
	return d, true
}

// SwitchView — подтверждённое сервером состояние Kill Switch.
type SwitchView struct {
	Active     bool   `json:"active"`
	Revision   uint64 `json:"revision"`
	ReasonCode string `json:"reasonCode"`
	At         string `json:"at"`
}

// SwitchResult — исход чтения или изменения Kill Switch.
type SwitchResult struct {
	Result   string      `json:"result"`
	Switch   *SwitchView `json:"switch,omitempty"`
	Observed bool        `json:"observed"`
}

func checkSwitch(record autonomy.KillSwitchRecord, want autonomy.KillSwitchScope) (*SwitchView, bool) {
	got := record.Scope
	got.DeploymentID = ""
	if record.Validate() != nil || got != want {
		return nil, false
	}
	return &SwitchView{Active: record.Active, Revision: record.Revision, ReasonCode: record.ReasonCode, At: timestamp(record.At)}, true
}

// GetKillSwitch reads one scope. key is supplied only for same-command readback.
func (b *Bridge) GetKillSwitch(scope SwitchScope) (SwitchResult, error) {
	return b.getKillSwitch(scope, "")
}

func (b *Bridge) getKillSwitch(scope SwitchScope, key string) (SwitchResult, error) {
	want, ok := scope.domain()
	if !ok {
		return SwitchResult{Result: ResultInvalid}, nil
	}
	q := url.Values{"kind": {scope.Kind}}
	for k, value := range map[string]string{"organizationId": scope.OrganizationID, "clusterId": scope.ClusterID, "actionId": scope.ActionID} {
		if value != "" {
			q.Set(k, value)
		}
	}
	if scope.ActionVersion != 0 {
		q.Set("actionVersion", strconv.FormatUint(scope.ActionVersion, 10))
	}
	var record autonomy.KillSwitchRecord
	result, err := b.callWithKey(http.MethodGet, pathSwitches, q, nil, &record, key)
	out := SwitchResult{Result: result}
	if err == nil && result == ResultOK {
		if out.Switch, ok = checkSwitch(record, want); !ok {
			out.Result = ResultUnavailable
		}
	}
	return out, err
}

// SetKillSwitch preserves one idempotency key until the server proves a definitive result.
func (b *Bridge) SetKillSwitch(scope SwitchScope, active bool, expectedRevision uint64, reasonCode string) (SwitchResult, error) {
	want, ok := scope.domain()
	if !ok {
		return SwitchResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return SwitchResult{}, err
	}
	scopeKey := "kill-switch:" + string(want.Kind) + ":" + want.OrganizationID + ":" + want.ClusterID + ":" + want.ActionID + ":" + strconv.FormatUint(want.ActionVersion, 10)
	fingerprint := commandFingerprint(struct {
		Active           bool
		ExpectedRevision uint64
		ReasonCode       string
	}{active, expectedRevision, reasonCode})
	key, pending, blocked := b.beginCommand(s, scopeKey, fingerprint)
	if blocked != "" {
		return SwitchResult{Result: blocked}, nil
	}
	if pending {
		return b.readbackKillSwitch(s, scopeKey, key, scope, active)
	}
	request := struct {
		Scope            autonomy.KillSwitchScope `json:"scope"`
		Active           bool                     `json:"active"`
		ExpectedRevision uint64                   `json:"expectedRevision"`
		ReasonCode       string                   `json:"reasonCode"`
	}{want, active, expectedRevision, reasonCode}
	var record autonomy.KillSwitchRecord
	result, err := b.callWithKey(http.MethodPost, pathSwitches, nil, request, &record, key)
	if err != nil {
		return SwitchResult{Result: result}, err
	}
	out := SwitchResult{Result: result}
	if result == ResultOK {
		if out.Switch, ok = checkSwitch(record, want); !ok || out.Switch.Active != active || out.Switch.Revision <= expectedRevision {
			result, out.Switch = ResultUnknown, nil
		}
	}
	if result == ResultOK {
		b.resolveCommand(s, scopeKey, key)
		return out, nil
	}
	if result != ResultUnknown {
		b.resolveCommand(s, scopeKey, key)
		out.Result = result
		return out, nil
	}
	return b.readbackKillSwitch(s, scopeKey, key, scope, active)
}

func (b *Bridge) readbackKillSwitch(s *session, scopeKey, key string, scope SwitchScope, active bool) (SwitchResult, error) {
	seen, err := b.getKillSwitch(scope, key)
	if err != nil {
		return SwitchResult{Result: ResultUnknown}, err
	}
	if seen.Result == ResultOK && seen.Switch != nil && seen.Switch.Active == active {
		b.resolveCommand(s, scopeKey, key)
		seen.Observed = true
		return seen, nil
	}
	if seen.Result == ResultConflict {
		b.resolveCommand(s, scopeKey, key)
		return seen, nil
	}
	return SwitchResult{Result: ResultUnknown}, nil
}

// ResolveKillSwitch performs readback only. It never creates a key or sends a mutation.
func (b *Bridge) ResolveKillSwitch(scope SwitchScope, active bool, expectedRevision uint64, reasonCode string) (SwitchResult, error) {
	want, ok := scope.domain()
	if !ok {
		return SwitchResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return SwitchResult{}, err
	}
	scopeKey := "kill-switch:" + string(want.Kind) + ":" + want.OrganizationID + ":" + want.ClusterID + ":" + want.ActionID + ":" + strconv.FormatUint(want.ActionVersion, 10)
	fingerprint := commandFingerprint(struct {
		Active           bool
		ExpectedRevision uint64
		ReasonCode       string
	}{active, expectedRevision, reasonCode})
	key, exists := b.pendingCommandKey(s, scopeKey, fingerprint)
	if !exists {
		return SwitchResult{Result: ResultUnknown}, nil
	}
	return b.readbackKillSwitch(s, scopeKey, key, scope, active)
}

// RolloutView — подтверждённое сервером состояние Rollout. Стадия ревизии 0 — observe_only по умолчанию.
type RolloutView struct {
	Stage      string   `json:"stage"`
	Revision   uint64   `json:"revision"`
	ReasonCode string   `json:"reasonCode"`
	At         string   `json:"at"`
	Actions    []string `json:"actions"`
	Targets    []string `json:"targets"`
}

// RolloutResult — исход чтения или изменения Rollout.
type RolloutResult struct {
	Result   string       `json:"result"`
	Rollout  *RolloutView `json:"rollout,omitempty"`
	Observed bool         `json:"observed"`
}

func checkRollout(record autonomy.RolloutRecord, organizationID, clusterID string) (*RolloutView, bool) {
	s := record.Config.Scope
	if record.Validate() != nil || s.OrganizationID != organizationID || s.ClusterID != clusterID {
		return nil, false
	}
	v := &RolloutView{Stage: string(record.Config.Stage), Revision: record.Revision, ReasonCode: record.ReasonCode,
		At: timestamp(record.At), Actions: []string{}, Targets: []string{}}
	if record.Revision == 0 {
		v.Stage = string(autonomy.RolloutObserveOnly)
	}
	for _, a := range record.Config.Actions {
		v.Actions = append(v.Actions, a.ID+"@"+strconv.FormatUint(a.Version, 10))
	}
	for _, t := range record.Config.Targets {
		v.Targets = append(v.Targets, strings.Join([]string{t.Kind, t.Namespace, t.Name, t.UID}, "/"))
	}
	return v, true
}

// GetRollout reads one cluster; key is reserved for same-command readback.
func (b *Bridge) GetRollout(organizationID, clusterID string) (RolloutResult, error) {
	return b.getRollout(organizationID, clusterID, "")
}

func (b *Bridge) getRollout(organizationID, clusterID, key string) (RolloutResult, error) {
	if !identity.ValidID(organizationID) || !identity.ValidID(clusterID) {
		return RolloutResult{Result: ResultInvalid}, nil
	}
	var record autonomy.RolloutRecord
	result, err := b.callWithKey(http.MethodGet, pathRollouts, url.Values{"organizationId": {organizationID}, "clusterId": {clusterID}}, nil, &record, key)
	out := RolloutResult{Result: result}
	if err == nil && result == ResultOK {
		var ok bool
		if out.Rollout, ok = checkRollout(record, organizationID, clusterID); !ok {
			out.Result = ResultUnavailable
		}
	}
	return out, err
}

// SetRolloutObserveOnly is a logical mutation command with same-key reconciliation.
func (b *Bridge) SetRolloutObserveOnly(organizationID, clusterID string, expectedRevision uint64, reasonCode string) (RolloutResult, error) {
	if !identity.ValidID(organizationID) || !identity.ValidID(clusterID) {
		return RolloutResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return RolloutResult{}, err
	}
	scopeKey := "rollout:" + organizationID + ":" + clusterID
	fingerprint := commandFingerprint(struct {
		Stage            string
		ExpectedRevision uint64
		ReasonCode       string
	}{string(autonomy.RolloutObserveOnly), expectedRevision, reasonCode})
	key, pending, blocked := b.beginCommand(s, scopeKey, fingerprint)
	if blocked != "" {
		return RolloutResult{Result: blocked}, nil
	}
	if pending {
		return b.readbackRollout(s, scopeKey, key, organizationID, clusterID)
	}
	request := struct {
		Config           autonomy.RolloutConfig `json:"config"`
		ExpectedRevision uint64                 `json:"expectedRevision"`
		ReasonCode       string                 `json:"reasonCode"`
	}{autonomy.RolloutConfig{Scope: autonomy.RolloutScope{OrganizationID: organizationID, ClusterID: clusterID}, Stage: autonomy.RolloutObserveOnly}, expectedRevision, reasonCode}
	var record autonomy.RolloutRecord
	result, err := b.callWithKey(http.MethodPost, pathRollouts, nil, request, &record, key)
	if err != nil {
		return RolloutResult{Result: result}, err
	}
	out := RolloutResult{Result: result}
	if result == ResultOK {
		var ok bool
		if out.Rollout, ok = checkRollout(record, organizationID, clusterID); !ok || out.Rollout.Stage != string(autonomy.RolloutObserveOnly) || out.Rollout.Revision <= expectedRevision {
			result, out.Rollout = ResultUnknown, nil
		}
	}
	if result == ResultOK {
		b.resolveCommand(s, scopeKey, key)
		return out, nil
	}
	if result != ResultUnknown {
		b.resolveCommand(s, scopeKey, key)
		out.Result = result
		return out, nil
	}
	return b.readbackRollout(s, scopeKey, key, organizationID, clusterID)
}

func (b *Bridge) readbackRollout(s *session, scopeKey, key, organizationID, clusterID string) (RolloutResult, error) {
	seen, err := b.getRollout(organizationID, clusterID, key)
	if err != nil {
		return RolloutResult{Result: ResultUnknown}, err
	}
	if seen.Result == ResultOK && seen.Rollout != nil && seen.Rollout.Stage == string(autonomy.RolloutObserveOnly) {
		b.resolveCommand(s, scopeKey, key)
		seen.Observed = true
		return seen, nil
	}
	if seen.Result == ResultConflict {
		b.resolveCommand(s, scopeKey, key)
		return seen, nil
	}
	return RolloutResult{Result: ResultUnknown}, nil
}

 
// ResolveRolloutObserveOnly performs readback only. It never creates a key or sends a mutation.
func (b *Bridge) ResolveRolloutObserveOnly(organizationID, clusterID string, expectedRevision uint64, reasonCode string) (RolloutResult, error) {
	if !identity.ValidID(organizationID) || !identity.ValidID(clusterID) {
		return RolloutResult{Result: ResultInvalid}, nil
	}
	s, err := b.current()
	if err != nil {
		return RolloutResult{}, err
	}
	scopeKey := "rollout:" + organizationID + ":" + clusterID
	fingerprint := commandFingerprint(struct {
		Stage            string
		ExpectedRevision uint64
		ReasonCode       string
	}{string(autonomy.RolloutObserveOnly), expectedRevision, reasonCode})
	key, exists := b.pendingCommandKey(s, scopeKey, fingerprint)
	if !exists {
		return RolloutResult{Result: ResultUnknown}, nil
	}
	return b.readbackRollout(s, scopeKey, key, organizationID, clusterID)
}
