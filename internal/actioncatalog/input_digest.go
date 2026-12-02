// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// InputCanonicalizationVersion versions the canonical input encoding independently from the catalog encoding.
const InputCanonicalizationVersion uint32 = 1

// NormalizeAndDigest applies schema defaults and strict validation before hashing. The schema version and
// canonicalization version are included in the digest envelope, so incompatible normalizers cannot collide.
func NormalizeAndDigest(schema Schema, input map[string]any) (map[string]any, string, error) {
	normalized, err := Normalize(schema, input)
	if err != nil {
		return nil, "", err
	}
	payload := struct {
		CanonicalizationVersion uint32         `json:"canonicalizationVersion"`
		SchemaVersion           uint32         `json:"schemaVersion"`
		Input                   map[string]any `json:"input"`
	}{InputCanonicalizationVersion, schema.Version, normalized}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("actioncatalog: canonicalize input: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return normalized, "sha256:" + hex.EncodeToString(sum[:]), nil
}
