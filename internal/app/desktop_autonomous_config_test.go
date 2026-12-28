// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import "testing"

func TestParseDesktopTriggerProcessorConfiguration(t *testing.T) {
	got, err := parseDesktopTriggerProcessorConfiguration([]byte(`{"version":1,"processorPrincipalId":"processor-valid-1"}`))
	if err != nil || got != "processor-valid-1" {
		t.Fatalf("valid config: id=%q err=%v", got, err)
	}
	for _, raw := range []string{
		`{"version":2,"processorPrincipalId":"processor-valid-1"}`,
		`{"version":1,"processorPrincipalId":"not valid"}`,
		`{"version":1,"processorPrincipalId":"processor-valid-1","unknown":true}`,
		`{"version":1,"processorPrincipalId":"processor-valid-1"} {}`,
	} {
		if id, err := parseDesktopTriggerProcessorConfiguration([]byte(raw)); err == nil || id != "" {
			t.Fatalf("invalid config accepted: %s id=%q err=%v", raw, id, err)
		}
	}
	if id, err := parseDesktopTriggerProcessorConfiguration([]byte(`{"version":1,"processorPrincipalId":""}`)); err != nil || id != "" {
		t.Fatalf("empty configuration should be valid: id=%q err=%v", id, err)
	}
}
