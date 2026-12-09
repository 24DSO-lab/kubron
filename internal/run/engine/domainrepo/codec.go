// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

const provisionalPrefix = "po1"

// encodeProvisional stores the complete verified result inside the immutable Attempt
// outcome reference (ADR-0047): recovery must be able to re-append the idempotent Critical
// Audit outcome for an already verified result without invoking the Action again, so the
// reference carries every field that the audit outcome is compared on.
//
// Layout: po1:<result>:<resourceRevision>:<verifiedAtUnixNano>:<reasonCode|->
func encodeProvisional(o engine.VerifiedOutcome) (string, error) {
	if o.Result != audit.CriticalSucceeded && o.Result != audit.CriticalFailed {
		return "", engine.ErrIntegrity
	}
	if o.VerifiedAt.IsZero() {
		return "", engine.ErrIntegrity
	}
	reason := o.ReasonCode
	if reason == "" {
		reason = "-"
	}
	ref := fmt.Sprintf("%s:%s:%d:%d:%s", provisionalPrefix, o.Result, o.ResourceRevision, o.VerifiedAt.UTC().UnixNano(), reason)
	if len(ref) > 128 {
		return "", engine.ErrIntegrity
	}
	return ref, nil
}

// decodeProvisional parses an Attempt outcome reference. ok is false for references that
// were not produced by encodeProvisional; a malformed po1 reference is an integrity error.
func decodeProvisional(ref string) (engine.VerifiedOutcome, bool, error) {
	if !strings.HasPrefix(ref, provisionalPrefix+":") {
		return engine.VerifiedOutcome{}, false, nil
	}
	parts := strings.SplitN(ref, ":", 5)
	if len(parts) != 5 {
		return engine.VerifiedOutcome{}, false, engine.ErrIntegrity
	}
	result := audit.CriticalResult(parts[1])
	if result != audit.CriticalSucceeded && result != audit.CriticalFailed {
		return engine.VerifiedOutcome{}, false, engine.ErrIntegrity
	}
	rev, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return engine.VerifiedOutcome{}, false, engine.ErrIntegrity
	}
	nano, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || nano <= 0 {
		return engine.VerifiedOutcome{}, false, engine.ErrIntegrity
	}
	reason := parts[4]
	if reason == "-" {
		reason = ""
	}
	return engine.VerifiedOutcome{Result: result, ReasonCode: reason, ResourceRevision: rev, VerifiedAt: time.Unix(0, nano).UTC()}, true, nil
}

// commandID derives a deterministic, valid opaque command identifier. Identical logical
// commands therefore replay their original receipt instead of being applied twice.
func commandID(kind string, parts ...string) run.CommandID {
	h := sha256.New()
	h.Write([]byte("kubron.run.domainrepo.v1:" + kind))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return run.CommandID("cmd." + kind + "." + hex.EncodeToString(h.Sum(nil))[:40])
}

func opaque(kind string, parts ...string) string { return string(commandID(kind, parts...)) }

func notBefore(t time.Time, floors ...time.Time) time.Time {
	t = t.UTC()
	for _, f := range floors {
		if f.After(t) {
			t = f.UTC()
		}
	}
	return t
}
