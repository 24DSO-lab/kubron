// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

func TestSharedFenceRevisionValidatorRequiresHeldCurrentFence(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	validator := SharedFenceRevisionValidator{Coordinator: coord}
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}
	var expected RevisionVector
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		current, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		expected = RevisionVector{
			FenceDomain: "local", FenceRevision: current,
			Items: []Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}},
		}
		if err := validator.ValidateRevisionVector(ctx, owner, expected); err != nil {
			return err
		}
		if _, err := coord.Advance(ctx); err != nil {
			return err
		}
		if err := validator.ValidateRevisionVector(ctx, owner, expected); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale fence error = %v, want ErrConflict", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := validator.ValidateRevisionVector(context.Background(), owner, expected); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unheld fence error = %v, want ErrUnavailable", err)
	}
}

func TestSharedFenceRevisionValidatorRejectsNonLocalOwner(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	validator := SharedFenceRevisionValidator{Coordinator: coord}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		current, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		expected := RevisionVector{
			FenceDomain: "local", FenceRevision: current,
			Items: []Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}},
		}
		owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "other"}
		if got := validator.ValidateRevisionVector(ctx, owner, expected); !errors.Is(got, ErrUnavailable) {
			t.Fatalf("non-local owner error = %v, want ErrUnavailable", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedFenceRevisionValidatorRechecksLocalUserAndCatalog(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	user := &auth.UserInfo{ID: "user-1", Role: auth.Role("admin"), Permissions: []auth.Permission{auth.PermRead}}
	catalogVersion := "sha256:" + strings.Repeat("a", 64)
	validator := SharedFenceRevisionValidator{
		Coordinator: coord, RequireLocalUser: true,
		CurrentUser:    func() (*auth.UserInfo, error) { return user, nil },
		CatalogVersion: func() (string, error) { return catalogVersion, nil },
	}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		fence, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		expected := RevisionVector{
			FenceDomain: "local", FenceRevision: fence,
			Items: []Revision{
				{Domain: "phase3-fence", Ref: "local", Value: fence},
				{Domain: "local-user", Ref: user.ID, Value: 1},
				{Domain: "local-user-rbac", Ref: LocalUserRBACDigest(user), Value: 1},
				{Domain: "action-catalog", Ref: catalogVersion, Value: 1},
			},
		}
		if err := validator.ValidateRevisionVector(ctx, OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}, expected); err != nil {
			t.Fatalf("current local user/catalog rejected: %v", err)
		}
		user.Permissions = []auth.Permission{auth.PermOperate}
		if err := validator.ValidateRevisionVector(ctx, OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}, expected); !errors.Is(err, ErrForbidden) {
			t.Fatalf("changed local RBAC error = %v, want ErrForbidden", err)
		}
		user.Permissions = []auth.Permission{auth.PermRead}
		catalogVersion = "sha256:" + strings.Repeat("b", 64)
		if err := validator.ValidateRevisionVector(ctx, OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}, expected); !errors.Is(err, ErrConflict) {
			t.Fatalf("changed catalog error = %v, want ErrConflict", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedFenceRevisionValidatorAllowsVerifiedProcessorPrincipalWithoutLocalUser(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	validator := SharedFenceRevisionValidator{
		Coordinator: coord, RequireLocalUser: true,
		CatalogVersion: func() (string, error) { return "catalog-v1", nil },
	}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		fence, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		expected := RevisionVector{
			FenceDomain: "local", FenceRevision: fence,
			Items: []Revision{
				{Domain: "phase3-fence", Ref: "local", Value: fence},
				{Domain: "processor-principal", Ref: "desktop-processor", Value: 1},
				{Domain: "action-catalog", Ref: "catalog-v1", Value: 1},
			},
		}
		if err := validator.ValidateRevisionVector(ctx, OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}, expected); err != nil {
			t.Fatalf("verified processor principal revision rejected: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedFenceRevisionValidatorRequiresLocalUserFactWhenConfigured(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	validator := SharedFenceRevisionValidator{Coordinator: coord, RequireLocalUser: true}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		fence, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		expected := RevisionVector{
			FenceDomain: "local", FenceRevision: fence,
			Items: []Revision{{Domain: "phase3-fence", Ref: "local", Value: fence}},
		}
		if err := validator.ValidateRevisionVector(ctx, OwnerScope{Kind: OwnerOrganization, OrganizationID: "local"}, expected); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("missing local user revision error = %v, want ErrUnavailable", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
