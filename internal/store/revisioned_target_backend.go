// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

// revisionedTargetBackend closes the final ownership TOCTOU window without holding
// the global coordinator during Kubernetes reads. Target Service performs its normal
// pre-publication checks; this adapter repeats the trusted ownership check while the
// shared fence is held through the durable snapshot publication.
type revisionedTargetBackend struct {
	target.Backend
	coord  *revisioncoord.Coordinator
	owners target.OwnershipResolver
}

// GroupOwner preserves the backend capability required by the Critical Audit wrapper.
// target.Backend does not include this read-only capability in its public interface, so
// embedding the interface alone would otherwise hide the concrete File backend method.
func (b *revisionedTargetBackend) GroupOwner(ctx context.Context, id string) (target.OwnerScope, error) {
	if b == nil || b.Backend == nil {
		return target.OwnerScope{}, target.ErrUnavailable
	}
	lookup, ok := b.Backend.(interface {
		GroupOwner(context.Context, string) (target.OwnerScope, error)
	})
	if !ok {
		return target.OwnerScope{}, target.ErrUnavailable
	}
	return lookup.GroupOwner(ctx, id)
}

func (b *revisionedTargetBackend) PublishSnapshot(ctx context.Context, snapshot target.TargetSnapshot) (target.TargetSnapshot, error) {
	if b == nil || b.Backend == nil || b.coord == nil || b.owners == nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}

	var published target.TargetSnapshot
	publish := func(locked context.Context) error {
		for _, observed := range snapshot.Owners {
			current, err := b.owners.ResolveClusterOwner(locked, observed.ClusterID)
			if err != nil {
				if errors.Is(err, target.ErrNotFound) {
					return target.ErrConflict
				}
				return target.ErrUnavailable
			}
			scope, err := current.Scope()
			if err != nil {
				return target.ErrUnavailable
			}
			if scope != observed.Owner || scope != snapshot.Owner {
				return target.ErrConflict
			}
		}

		var err error
		published, err = b.Backend.PublishSnapshot(locked, snapshot)
		return err
	}

	var err error
	if b.coord.Held(ctx) {
		err = publish(ctx)
	} else {
		err = b.coord.WithExclusive(ctx, publish)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	return published, nil
}

var _ target.Backend = (*revisionedTargetBackend)(nil)
