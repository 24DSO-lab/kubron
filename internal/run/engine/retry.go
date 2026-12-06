// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

// RetryEvidence is assembled from durable attempt history and fresh observations.
// A timestamp, timeout, lease expiry, or transport error alone is never retry evidence.
type RetryEvidence struct {
	Dispatched             bool
	DefinitelyNotApplied   bool
	PriorAttemptReconciled bool
	FreshPreconditions     bool
	FreshPostconditions    bool
	SecurityRevalidated    bool
	FencingValid           bool
}

func RetryPermitted(class RetryClass, evidence RetryEvidence) bool {
	if !evidence.FencingValid || !evidence.SecurityRevalidated || !evidence.FreshPreconditions {
		return false
	}
	switch class {
	case RetryNever:
		return false
	case RetryOnlyIfNotDispatched:
		return !evidence.Dispatched && evidence.DefinitelyNotApplied
	case RetryIdempotentAfterReconciliation:
		return evidence.PriorAttemptReconciled && evidence.FreshPostconditions &&
			(!evidence.Dispatched || evidence.DefinitelyNotApplied)
	default:
		return false
	}
}
