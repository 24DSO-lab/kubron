// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"testing"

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
