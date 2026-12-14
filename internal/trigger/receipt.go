// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/binary"
	"bytes"
)

// ReceiptID is deterministic for the exact tenant-scoped inbox key.
func ReceiptID(organizationID, sourceID, triggerID string) string {
	var b bytes.Buffer
	b.WriteString("kubron/trigger/receipt/v1\x00")
	for _, value := range []string{organizationID, sourceID, triggerID} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(value)))
		b.Write(n[:])
		b.WriteString(value)
	}
	sum := sha256.Sum256(b.Bytes())
	return "trg_" + hex.EncodeToString(sum[:16])
}
