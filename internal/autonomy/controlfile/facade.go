// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package controlfile

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// Facade is a session-scoped application surface over the shared File controls authority.
// It holds no independent state: every read and mutation returns to the same coordinator,
// Critical Audit recorder and durable control document.
type Facade struct {
	store        *Store
	service      *autonomy.ControlsService
	access       autonomy.ControlsAccess
	deploymentID string
}

// NewFacade binds the current caller's access policy to the shared controls store.
func (s *Store) NewFacade(access autonomy.ControlsAccess, recorder audit.CriticalRecorder,
	deploymentID, auditOrganizationID string) (*Facade, error) {
	if s == nil || access == nil || recorder == nil || deploymentID == "" {
		return nil, autonomy.ErrUnavailable
	}
	service, err := s.Service(access, recorder, deploymentID, auditOrganizationID)
	if err != nil {
		return nil, err
	}
	return &Facade{store: s, service: service, access: access, deploymentID: deploymentID}, nil
}

func (f *Facade) SetSafetySwitch(ctx context.Context, actor autonomy.Actor, scope autonomy.KillSwitchScope,
	active bool, expectedRevision uint64, reasonCode string) (autonomy.KillSwitchRecord, error) {
	if f == nil || f.service == nil {
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	return f.service.SetKillSwitch(ctx, actor, scope, active, expectedRevision, reasonCode)
}

func (f *Facade) SetReleaseGuard(ctx context.Context, actor autonomy.Actor, config autonomy.RolloutConfig,
	expectedRevision uint64, reasonCode string) (autonomy.RolloutRecord, error) {
	if f == nil || f.service == nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	return f.service.SetRollout(ctx, actor, config, expectedRevision, reasonCode)
}

func (f *Facade) ReadSafetySwitch(ctx context.Context, actor autonomy.Actor,
	scope autonomy.KillSwitchScope) (out autonomy.KillSwitchRecord, err error) {
	if f == nil || f.store == nil || f.access == nil || scope.Validate() != nil ||
		scope.DeploymentID != f.deploymentID {
		return out, autonomy.ErrForbidden
	}
	if err := f.access.AuthorizeKillSwitch(ctx, actor, scope, false); err != nil {
		return out, autonomy.ErrForbidden
	}
	err = f.store.with(ctx, func(locked context.Context) error {
		out = autonomy.KillSwitchRecord{Scope: scope}
		for _, record := range f.store.doc.KillSwitches {
			if record.Scope == scope {
				out = record
				break
			}
		}
		if out.Revision == 0 {
			return nil
		}
		auditOrg := scope.OrganizationID
		if auditOrg == "" {
			auditOrg = f.store.fallbackAuditOrg
		}
		if f.store.outcomes == nil {
			return autonomy.ErrUnavailable
		}
		outcome, auditErr := f.store.outcomes.GetOutcome(locked, auditOrg, out.AuditEventID)
		if auditErr != nil || outcome.Result != audit.CriticalSucceeded ||
			outcome.ResourceRevision != out.Revision || outcome.EventID != out.AuditEventID {
			return autonomy.ErrUnavailable
		}
		return nil
	})
	return out, err
}

func (f *Facade) ReadReleaseGuard(ctx context.Context, actor autonomy.Actor,
	scope autonomy.RolloutScope) (out autonomy.RolloutRecord, err error) {
	if f == nil || f.store == nil || f.access == nil || scope.Validate() != nil ||
		scope.DeploymentID != f.deploymentID {
		return out, autonomy.ErrForbidden
	}
	if err := f.access.AuthorizeRollout(ctx, actor, scope); err != nil {
		return out, autonomy.ErrForbidden
	}
	err = f.store.with(ctx, func(locked context.Context) error {
		out = autonomy.RolloutRecord{Config: autonomy.RolloutConfig{Scope: scope}}
		for _, record := range f.store.doc.Rollouts {
			if record.Config.Scope == scope {
				out = record
				break
			}
		}
		if out.Revision == 0 {
			return nil
		}
		if f.store.outcomes == nil {
			return autonomy.ErrUnavailable
		}
		outcome, auditErr := f.store.outcomes.GetOutcome(locked, scope.OrganizationID, out.AuditEventID)
		if auditErr != nil || outcome.Result != audit.CriticalSucceeded ||
			outcome.ResourceRevision != out.Revision || outcome.EventID != out.AuditEventID {
			return autonomy.ErrUnavailable
		}
		return nil
	})
	return out, err
}
