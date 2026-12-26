// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// LocalPermissionGrant is a short lived, cluster-scoped Kubron permission for an
// Organization-owned ServicePrincipal. It is independent of Action Grants.
type LocalPermissionGrant struct {
	ID                string
	Revision          uint64
	Principal         identity.PrincipalRef
	PrincipalRevision uint64
	Permission        auth.Permission
	ClusterID         string
	TeamID            string
	State             LocalPermissionGrantState
	ExpiresAt         time.Time
	CreatedBy         identity.ActorRef
	LastMutationID    string
	LastAuditEventID  string
}

type LocalPermissionGrantState string

const (
	LocalPermissionActive  LocalPermissionGrantState = "active"
	LocalPermissionRevoked LocalPermissionGrantState = "revoked"
)

func (g LocalPermissionGrant) Canonical() LocalPermissionGrant {
	if !g.ExpiresAt.IsZero() {
		g.ExpiresAt = canon(g.ExpiresAt)
	}
	return g
}

func normalizedLocalPermissionGrant(g LocalPermissionGrant) LocalPermissionGrant {
	g.Revision = 0
	g.LastMutationID = ""
	g.LastAuditEventID = ""
	return g.Canonical()
}

func (g LocalPermissionGrant) validate(stored bool) error {
	if !validID(g.ID) || g.Principal.Validate() != nil || g.Principal.Kind != identity.PrincipalService ||
		g.Principal.OrgID == "" || g.Principal.TeamID != "" || g.PrincipalRevision == 0 ||
		g.Permission != auth.PermOperate || !validID(g.ClusterID) || g.ExpiresAt.IsZero() ||
		g.CreatedBy.Validate() != nil || !validID(g.LastMutationID) || !validID(g.LastAuditEventID) {
		return invalid("LocalPermissionGrant")
	}
	if g.TeamID != "" && !validID(g.TeamID) {
		return invalid("LocalPermissionGrant.TeamID")
	}
	if stored {
		if g.Revision == 0 || (g.State != LocalPermissionActive && g.State != LocalPermissionRevoked) {
			return invalid("LocalPermissionGrant.State")
		}
	} else if g.Revision != 0 || g.State != LocalPermissionActive {
		return invalid("LocalPermissionGrant.State")
	}
	return nil
}

// Validate reports whether the grant is a structurally valid durable record.
func (g LocalPermissionGrant) Validate() error { return g.validate(true) }

// ValidateNew reports whether the grant is valid before its backend assigns revision 1.
func (g LocalPermissionGrant) ValidateNew() error { return g.validate(false) }
