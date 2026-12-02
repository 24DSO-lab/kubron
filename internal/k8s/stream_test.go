// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import "testing"

func TestSplitComplete(t *testing.T) {
	cases := []struct{ in, send, rest string }{
		{"", "", ""},
		{"abc", "", "abc"},
		{"a\nb", "a\n", "b"},
		{"a\nb\n", "a\nb\n", ""},
		{"привет\nпо", "привет\n", "по"},
	}
	for _, c := range cases {
		s, r := splitComplete([]byte(c.in))
		if string(s) != c.send || string(r) != c.rest {
			t.Errorf("%q: got (%q,%q), want (%q,%q)", c.in, s, r, c.send, c.rest)
		}
	}
}

func TestLogStreamsAreScopedToOwner(t *testing.T) {
	var aliceStopped, bobStopped bool
	streams := logStreams{}

	alice := &logEntry{cancel: func() { aliceStopped = true }}
	bob := &logEntry{cancel: func() { bobStopped = true }}
	aliceKey := logStreamKey("alice-session", "shared-id")
	bobKey := logStreamKey("bob-session", "shared-id")

	if !streams.add(aliceKey, alice, 10) || !streams.add(bobKey, bob, 10) {
		t.Fatal("different owners must be able to use the same public stream ID")
	}

	streams.stop(bobKey)
	if bobStopped != true {
		t.Fatal("stopping Bob's stream must cancel Bob's stream")
	}
	if aliceStopped {
		t.Fatal("stopping Bob's stream must not cancel Alice's stream")
	}

	streams.stop(aliceKey)
	if !aliceStopped {
		t.Fatal("Alice must be able to stop her own stream")
	}
}
