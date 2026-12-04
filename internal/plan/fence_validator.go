// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

// SharedFenceRevisionValidator validates a Desktop/File RevisionVector against the
// single Phase 3 coordinator. Every participating repository must use this exact
// coordinator and advance it before a security-relevant mutation. Resolution and
// commit therefore observe one immutable source snapshot while the fence is held.
type SharedFenceRevisionValidator struct {
	Coordinator *revisioncoord.Coordinator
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
	return nil
}
