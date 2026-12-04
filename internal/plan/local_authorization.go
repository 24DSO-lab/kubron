// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"sort"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
)

// AuthorizeLocalAction checks a local human session against the trusted Action Catalog requirements.
// It is deliberately separate from technical Grant/Delegation evaluation: local RBAC never grants
// technical principals access and cannot be used as a fallback for a missing technical grant.
func AuthorizeLocalAction(actor ActorRef, current *auth.UserInfo, facts actioncatalog.ActionFacts) error {
	if actor.Kind != "user" || !validID(actor.ID) || current == nil ||
		current.ID != actor.ID || current.Disabled || current.MustChangePassword {
		return ErrForbidden
	}
	if facts.Historical || !validID(facts.Operation.ID) || facts.Operation.Version == 0 ||
		!validID(facts.Action.ID) || facts.Action.Version == 0 || len(facts.RequiredCapabilities) != 0 {
		return ErrUnavailable
	}
	if len(facts.RequiredLocalPermissions) == 0 {
		return ErrUnavailable
	}

	granted := make(map[auth.Permission]struct{}, len(current.Permissions))
	for _, permission := range current.Permissions {
		if !auth.KnownPermission(permission) {
			return ErrUnavailable
		}
		granted[permission] = struct{}{}
	}
	for _, required := range facts.RequiredLocalPermissions {
		permission := auth.Permission(required)
		if !auth.KnownPermission(permission) {
			return ErrUnavailable
		}
		if _, ok := granted[permission]; !ok {
			return ErrForbidden
		}
	}
	return nil
}

// IsLocalAuthorizationFailure reports a deterministic local RBAC denial without inspecting error text.
func IsLocalAuthorizationFailure(err error) bool {
	return errors.Is(err, ErrForbidden)
}

 
// LocalUserRBACRevision fingerprints only authorization-relevant local user state.
// It is stored in the Plan revision vector and re-read at commit so role/permission
// changes outside the Phase 3 coordinator cannot leave a stale local authorization.
func LocalUserRBACRevision(user *auth.UserInfo) uint64 {
	if user == nil {
		return 0
	}
	permissions := append([]auth.Permission(nil), user.Permissions...)
	sort.Slice(permissions, func(i, j int) bool { return permissions[i] < permissions[j] })
	payload, err := json.Marshal(struct {
		ID                 string
		Role               auth.Role
		Permissions        []auth.Permission
		Disabled           bool
		MustChangePassword bool
	}{user.ID, user.Role, permissions, user.Disabled, user.MustChangePassword})
	if err != nil {
		return 0
	}
	sum := sha256.Sum256(payload)
	revision := binary.BigEndian.Uint64(sum[:8])
	if revision == 0 {
		return 1
	}
	return revision
}
