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

	var userID, userRBACDigest string
	var catalogRevision uint64
	for _, item := range expected.Items {
		switch item.Domain {
		case "local-user":
			if userID != "" || item.Value != 1 {
				return ErrUnavailable
			}
			userID = item.Ref
		case "local-user-rbac":
			if userRBACDigest != "" || item.Value != 1 {
				return ErrUnavailable
			}
			userRBACDigest = item.Ref
		case "action-catalog":
			if catalogRevision != 0 || item.Value != 1 || v.CatalogVersion == nil {
				return ErrUnavailable
			}
			catalogRevision = item.Value
			version, err := v.CatalogVersion()
			if err != nil {
				return ErrUnavailable
			}
			if version != item.Ref {
				return ErrConflict
			}
		}
	}
	if userID != "" || userRBACDigest != "" {
		if userID == "" || userRBACDigest == "" || v.CurrentUser == nil {
			return ErrUnavailable
		}
		user, err := v.CurrentUser()
		if err != nil || user == nil || user.Disabled || user.MustChangePassword ||
			user.ID != userID || LocalUserRBACDigest(user) != userRBACDigest {
			return ErrForbidden
		}
	}
	if v.RequireLocalUser && (userID == "" || userRBACDigest == "") {
		return ErrUnavailable
	}
	if v.CatalogVersion != nil && catalogRevision == 0 {
		return ErrUnavailable
	}
	return nil
}
