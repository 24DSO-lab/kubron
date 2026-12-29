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
	// SkipFenceRevision is for EXECUTION-time revalidation only. The store-wide fence advances on every
	// write to the File graph (Run state, step claims, credential refreshes), so a committed Plan can never
	// match it once anything else has been written. At execution each security domain is proven
	// individually against its own source (internal/app.DesktopFactRevalidator) and that replaces the
	// global comparison. Plan Commit and every other caller leave this false. The sign-in binding,
	// RBAC digest and catalog checks below are not affected.
	SkipFenceRevision bool
}

func (v SharedFenceRevisionValidator) ValidateRevisionVector(ctx context.Context, owner OwnerScope, expected RevisionVector) error {
	if v.Coordinator == nil || owner.Validate() != nil ||
		owner != (OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}) ||
		expected.Validate() != nil || expected.FenceDomain != "local" ||
		v.Coordinator.RequireHeld(ctx) != nil {
		return ErrUnavailable
	}
	if !v.SkipFenceRevision {
		current, err := v.Coordinator.Current(ctx)
		if err != nil {
			return ErrUnavailable
		}
		if current != expected.FenceRevision {
			return ErrConflict
		}
	}

	var userID, userRBACDigest string
	var catalogRevision uint64
	var processorPrincipal bool
	for _, item := range expected.Items {
		switch item.Domain {
		case "processor-principal":
			// Autonomous Plans are authorized by the verified technical processor
			// principal rather than an interactive local user. Their service and
			// commit validator bind this revision to the Trigger processing receipt.
			processorPrincipal = true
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
	if v.RequireLocalUser && !processorPrincipal && (userID == "" || userRBACDigest == "") {
		return ErrUnavailable
	}
	if v.CatalogVersion != nil && catalogRevision == 0 {
		return ErrUnavailable
	}
	return nil
}
