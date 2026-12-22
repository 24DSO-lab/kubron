// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/identity"
)

// ExactTarget is the identity returned by a trusted owner/catalog resolver after a
// fresh Kubernetes read. UID is mandatory: names are never a fallback identity.
type ExactTarget struct {
	SnapshotRef string
	ClusterID   string
	APIGroup    string
	APIVersion  string
	Kind        string
	Resource    string
	Namespace   string
	Name        string
	UID         string
}

func (t ExactTarget) Validate() error {
	if !identity.ValidID(t.SnapshotRef) || !identity.ValidID(t.ClusterID) || !validToken(t.APIVersion, 32) ||
		!validToken(t.Kind, 128) || !validToken(t.Resource, 128) ||
		!validToken(t.Name, 253) || !validToken(t.UID, 128) ||
		(t.APIGroup != "" && !validToken(t.APIGroup, 253)) ||
		(t.Namespace != "" && !validToken(t.Namespace, 63)) {
		return ErrInvalid
	}
	return nil
}

// TargetResolver implementations must resolve Organization and Cluster ownership,
// perform a fresh Kubernetes read, and return the exact UID-bound object identity.
// They must not fall back to a same-name object or accept event-provided scope.
type TargetResolver interface {
	// ResolveFresh resolves the accepted Source-scoped opaque reference, loads its immutable
	// TargetSnapshot, requires exactly one target, and performs a fresh Kubernetes GET.
	ResolveFresh(context.Context, ProcessingContext) (ExactTarget, error)
}

func ActionCandidates(source Source, eventType, eventVersion string) ([]ActionCandidate, error) {
	if source.Validate() != nil || source.State != SourceEnabled ||
		!validToken(eventType, 96) || !validToken(eventVersion, 32) {
		return nil, ErrInvalid
	}
	allowed := false
	for _, event := range source.AllowedEvents {
		if event.Type == eventType && event.Version == eventVersion {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, ErrNotFound
	}
	candidates := source.Mappings[mappingKey(eventType, eventVersion)]
	if len(candidates) == 0 || len(candidates) > MaxActionCandidates {
		return nil, ErrNotFound
	}
	out := append([]ActionCandidate(nil), candidates...)
	for _, candidate := range out {
		if !validToken(candidate.CatalogID, 128) || candidate.Version == 0 {
			return nil, ErrInvalid
		}
	}
	return out, nil
}
