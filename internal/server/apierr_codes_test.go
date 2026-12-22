// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/24DSO-lab/kubron/internal/apierr"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/run"
)

// ADR-0059: каждая ошибка, по которой клиент принимает решение, имеет стабильный код, и веб (MapError) и десктоп
// (apierr.Envelope) отдают для неё один и тот же код. Тест также закрывает список apierr.Codes: новый код без
// сентинела (или сентинел без кода) краснит CI.
func TestClientDecisionErrorsHaveStableCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"auth.ErrNotAuthenticated", auth.ErrNotAuthenticated, apierr.Unauthenticated},
		{"credential.ErrAnswerRejected", credential.ErrAnswerRejected, apierr.CredentialRejected},
		{"credential.ErrChallengeExpired", credential.ErrChallengeExpired, apierr.ChallengeExpired},
		{"credential.ErrInvalidGrant", credential.ErrInvalidGrant, apierr.GrantInvalid},
		{"credential.ErrInvalidAnswer", credential.ErrInvalidAnswer, apierr.AnswerInvalid},
		{"credential.ErrServiceUnavailable", credential.ErrServiceUnavailable, apierr.AuthServiceUnavailable},
		{"k8s.ErrArgoTokenNotSet", k8s.ErrArgoTokenNotSet, apierr.ArgoTokenNotSet},
		{"run.ErrOutcomeUnknown", run.ErrOutcomeUnknown, apierr.AutonomyUnknownOutcome},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("call failed: %w", tc.err)
			if _, code := MapError(wrapped); code != tc.code {
				t.Fatalf("web code = %q, want %q", code, tc.code)
			}
			if got := apierr.CodeOf(wrapped); got != tc.code {
				t.Fatalf("CodeOf = %q, want %q", got, tc.code)
			}
		})
		covered[tc.code] = true
	}
	for _, c := range apierr.Codes {
		if !covered[c] {
			t.Errorf("code %q has no sentinel in this table", c)
		}
	}
	if len(covered) != len(apierr.Codes) {
		t.Errorf("table covers %d codes, apierr.Codes has %d", len(covered), len(apierr.Codes))
	}
}

// Статус кодированных ошибок не меняется: «вход не удался» по-прежнему внутренняя ошибка (500), кроме нет-сессии (401).
func TestMapErrorStatusForCodedErrorsIsUnchanged(t *testing.T) {
	if st, _ := MapError(auth.ErrNotAuthenticated); st != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", st)
	}
	for _, err := range []error{credential.ErrAnswerRejected, credential.ErrChallengeExpired, credential.ErrInvalidGrant,
		credential.ErrInvalidAnswer, credential.ErrServiceUnavailable, k8s.ErrArgoTokenNotSet} {
		if st, _ := MapError(err); st != http.StatusInternalServerError {
			t.Fatalf("%v: status = %d, want 500", err, st)
		}
	}
	if st, code := MapError(run.ErrOutcomeUnknown); st != http.StatusServiceUnavailable || code != apierr.AutonomyUnknownOutcome {
		t.Fatalf("unknown Run outcome = (%d, %q), want (503, %q)", st, code, apierr.AutonomyUnknownOutcome)
	}
}

// Посторонняя ошибка с той же подстрокой, что и у нашей, кода не получает (регрессия: реестр контейнеров и git
// отвечают «authentication required»).
func TestForeignAuthenticationRequiredTextHasNoCode(t *testing.T) {
	foreign := errors.New("login to registry ghcr.io failed: unauthorized: authentication required")
	if _, code := MapError(foreign); code != "error" {
		t.Fatalf("foreign error code = %q, want generic \"error\"", code)
	}
}
