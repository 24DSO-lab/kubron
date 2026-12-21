// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

// closeCriticalRecordersForTesting releases every process-wide cached critical
// audit recorder. The cache intentionally keeps journal handles open for the
// whole process lifetime; on Windows that blocks t.TempDir cleanup, so tests
// that exercised the cache must close it before their temporary data roots
// are removed.
func closeCriticalRecordersForTesting() {
	fileMu.Lock()
	defer fileMu.Unlock()
	for dir, recorder := range fileCritical {
		_ = recorder.Close()
		delete(fileCritical, dir)
	}
}
