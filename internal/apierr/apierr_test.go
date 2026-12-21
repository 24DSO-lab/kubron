// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type typed struct{}

func (typed) Error() string     { return "typed failure" }
func (typed) ErrorCode() string { return ArgoTokenNotSet }

func TestWithCodeKeepsTextAndIdentity(t *testing.T) {
	base := errors.New("authentication required")
	err := WithCode(Unauthenticated, base)
	if err.Error() != "authentication required" {
		t.Fatalf("text changed: %q", err.Error())
	}
	if !errors.Is(err, base) {
		t.Fatal("errors.Is must still see the wrapped sentinel")
	}
	if got := CodeOf(err); got != Unauthenticated {
		t.Fatalf("code = %q", got)
	}
	if WithCode(Unauthenticated, nil) != nil {
		t.Fatal("WithCode(nil) must be nil")
	}
}

func TestCodeOfThroughWrappingAndTypedErrors(t *testing.T) {
	err := fmt.Errorf("connect: %w", WithCode(CredentialRejected, errors.New("the credentials were rejected")))
	if got := CodeOf(err); got != CredentialRejected {
		t.Fatalf("wrapped code = %q", got)
	}
	if got := CodeOf(fmt.Errorf("x: %w", typed{})); got != ArgoTokenNotSet {
		t.Fatalf("typed code = %q", got)
	}
	if got := CodeOf(errors.New("anything")); got != "" {
		t.Fatalf("plain error must have no code, got %q", got)
	}
	if got := CodeOf(nil); got != "" {
		t.Fatalf("nil must have no code, got %q", got)
	}
}

// Посторонний текст с той же фразой не получает код: решение принимается по коду, а не по подстроке.
func TestForeignTextDoesNotCarryCode(t *testing.T) {
	foreign := errors.New("login to registry ghcr.io failed: unauthorized: authentication required")
	if got := CodeOf(foreign); got != "" {
		t.Fatalf("foreign error got code %q", got)
	}
}

func TestEnvelope(t *testing.T) {
	var got envelope
	if err := json.Unmarshal([]byte(Envelope(WithCode(Unauthenticated, errors.New("authentication required")))), &got); err != nil {
		t.Fatal(err)
	}
	if got != (envelope{V: 1, Code: Unauthenticated, Message: "authentication required"}) {
		t.Fatalf("envelope = %+v", got)
	}
	if err := json.Unmarshal([]byte(Envelope(errors.New(`bad "quote" and <tag> é`))), &got); err != nil {
		t.Fatal(err)
	}
	if got.Code != "error" || got.Message != `bad "quote" and <tag> é` {
		t.Fatalf("plain envelope = %+v", got)
	}
	if Envelope(nil) != "" {
		t.Fatal("Envelope(nil) must be empty")
	}
}

func TestCodesAreUniqueSnakeCase(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Codes {
		if seen[c] {
			t.Fatalf("duplicate code %q", c)
		}
		seen[c] = true
		if c == "" || c != strings.ToLower(c) || strings.ContainsAny(c, " -") {
			t.Fatalf("code %q must be lower snake_case", c)
		}
	}
	if len(Codes) != 7 {
		t.Fatalf("expected 7 codes, got %d", len(Codes))
	}
}
