// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

// CheckIdempotency compares a previously committed tenant-scoped command digest with
// an incoming digest. Repositories use it after loading the winning receipt: identical
// commands replay the original receipt; a reused key/command ID with different content conflicts.
func CheckIdempotency(existing, incoming Digest) (replayed bool, err error) {
	if !validDigest(existing) || !validDigest(incoming) {
		return false, ErrInvalid
	}
	if existing != incoming {
		return false, ErrIdempotencyConflict
	}
	return true, nil
}
