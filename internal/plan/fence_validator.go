// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

// SharedFenceRevisionValidator validates a Desktop/File RevisionVector against the
// single Phase 3 coordinator and rechecks authorization facts not owned by that fence.
type SharedFenceRevisionValidator struct {
	Coordinator      *revisioncoord.Coordinator
	CurrentUser      func() (*auth.UserInfo, error)
	RequireLocalUser bool
	CatalogVersion   func() (string, error)
}

func (v SharedFenceRevisionValidator) ValidateRevisionVector(ctx context.Context, owner OwnerScope, expected RevisionVector) error {
	if v.Coordinator == nil || owner.Validate() != nil ||
		owner != (OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}) ||
		expected.Validate() != nil || expected.FenceDomain != "local" ||
		v.Coordinator.RequireHeld(ctx) != nil {
		return ErrUnavailable
	}
	current, err := v.Coordinator.Current(ctx)
	if err != nil {
		return ErrUnavailable
	}
	if current != expected.FenceRevision {
		return ErrConflict
	}

	var userRevision, catalogRevision uint64
	for _, item := range expected.Items {
		switch item.Domain {
		case "local-user-rbac":
			if userRevision != 0 {
				return ErrUnavailable
			}
			userRevision = item.Value
			if v.CurrentUser == nil {
				return ErrUnavailable
			}
			user, err := v.CurrentUser()
			if err != nil || user == nil || user.Disabled || user.MustChangePassword ||
				user.ID != item.Ref || LocalUserRBACRevision(user) != item.Value {
				return ErrForbidden
			}
		case "action-catalog":
			if item.Ref != "builtin" || catalogRevision != 0 {
				return ErrUnavailable
			}
			catalogRevision = item.Value
			if v.CatalogVersion == nil {
				return ErrUnavailable
			}
			version, err := v.CatalogVersion()
			if err != nil {
				return ErrUnavailable
			}
			revision, err := catalogDigestRevision(version)
			if err != nil || revision != item.Value {
				return ErrConflict
			}
		}
	}
	if v.RequireLocalUser && userRevision == 0 {
		return ErrUnavailable
	}
	if v.CatalogVersion != nil && catalogRevision == 0 {
		return ErrUnavailable
	}
	return nil
}
