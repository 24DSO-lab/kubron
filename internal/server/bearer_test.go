// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/sso"
)

type testAccessTokenVerifier struct {
	identity sso.AccessTokenIdentity
	err      error
	token    string
	calls    int
}

func (v *testAccessTokenVerifier) VerifyAccessToken(_ context.Context, token string) (sso.AccessTokenIdentity, error) {
	v.calls++
	if token != v.token {
		return sso.AccessTokenIdentity{}, sso.ErrAccessToken
	}
	return v.identity, v.err
}

type testExternalUserResolver struct {
	userID string
	err    error
	issuer string
	sub    string
}

func (r *testExternalUserResolver) ResolveExternalUser(_ context.Context, issuer, subject string) (string, error) {
	r.issuer, r.sub = issuer, subject
	return r.userID, r.err
}

type testAPIAuthenticator struct {
	userID string
	err    error
	token  string
}

func (a testAPIAuthenticator) Authenticate(_ context.Context, token string) (string, error) {
	if token != a.token {
		return "", auth.ErrNotAuthenticated
	}
	return a.userID, a.err
}

func TestBearerAuthenticatorResolvesOnlyExistingIssuerSubject(t *testing.T) {
	verifier := &testAccessTokenVerifier{
		token: "signed-access-token",
		identity: sso.AccessTokenIdentity{
			Issuer: "https://id.example.test", Subject: "subject-1",
			ClientID: "kubron-desktop", Scopes: []string{"kubron.read"},
			IssuedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Minute),
		},
	}
	users := &testExternalUserResolver{userID: "user-1"}
	authenticator := NewBearerAuthenticator(verifier, users)
	userID, err := authenticator.Authenticate(context.Background(), "signed-access-token")
	if err != nil || userID != "user-1" || users.issuer != verifier.identity.Issuer || users.sub != verifier.identity.Subject {
		t.Fatalf("Authenticate = (%q, %v), resolved (%q, %q)", userID, err, users.issuer, users.sub)
	}

	users.userID = "" // Unknown external subjects are never auto-provisioned or linked.
	if _, err := authenticator.Authenticate(context.Background(), "signed-access-token"); !errors.Is(err, auth.ErrNotAuthenticated) {
		t.Fatalf("unmapped external subject error = %v", err)
	}
	verifier.err = sso.ErrAccessToken
	if _, err := authenticator.Authenticate(context.Background(), "signed-access-token"); !errors.Is(err, auth.ErrNotAuthenticated) {
		t.Fatalf("invalid access token error = %v", err)
	}
	verifier.err = sso.ErrProvider
	if _, err := authenticator.Authenticate(context.Background(), "signed-access-token"); !errors.Is(err, ErrBearerUnavailable) {
		t.Fatalf("IdP outage error = %v", err)
	}
	users.err = errors.New("database detail")
	verifier.err = nil
	if _, err := authenticator.Authenticate(context.Background(), "signed-access-token"); !errors.Is(err, ErrBearerUnavailable) {
		t.Fatalf("principal store outage error = %v", err)
	}
}

func TestGuardAcceptsBearerForProtectedAPIWithoutCookieOrCSRF(t *testing.T) {
	guard := &Guard{
		Sessions: NewSessions(time.Hour, false),
		Bearer:   testAPIAuthenticator{token: "opaque-test", userID: "user-1"},
	}
	req := httptest.NewRequest(http.MethodPost, "https://kubron.example.test/api/autonomy/rollouts", nil)
	req.Header.Set("Authorization", "Bearer opaque-test")
	rec := httptest.NewRecorder()
	session, err := guard.AuthenticateAPIRequest(rec, req, true)
	if err != nil || session.UserID != "user-1" || session.CSRF != "" {
		t.Fatalf("Bearer request = (%+v, %v)", session, err)
	}
}

func TestGuardRejectsBearerOverInsecureTransport(t *testing.T) {
	guard := &Guard{
		Sessions: NewSessions(time.Hour, false),
		Bearer:   testAPIAuthenticator{token: "opaque-test", userID: "user-1"},
	}
	req := httptest.NewRequest(http.MethodGet, "http://kubron.example.test/api/triggers/receipts/receipt-1", nil)
	req.Header.Set("Authorization", "Bearer opaque-test")
	if _, err := guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, false); !errors.Is(err, ErrBearerInsecureTransport) {
		t.Fatalf("insecure Bearer request error = %v", err)
	}
}

func TestGuardDoesNotFallBackToCookieForMalformedBearerHeader(t *testing.T) {
	guard := &Guard{
		Sessions: NewSessions(time.Hour, false),
		Bearer:   testAPIAuthenticator{token: "valid", userID: "user-1"},
	}
	for _, header := range []string{"Basic valid", "Bearer", "Bearer one two"} {
		req := httptest.NewRequest(http.MethodGet, "https://kubron.example.test/api/triggers/receipts/receipt-1", nil)
		req.Header.Set("Authorization", header)
		if _, err := guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, false); !errors.Is(err, auth.ErrNotAuthenticated) {
			t.Errorf("malformed Authorization %q returned %v", header, err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "https://kubron.example.test/api/test", nil)
	req.Header.Add("Authorization", "Bearer valid")
	req.Header.Add("Authorization", "Bearer valid")
	if _, err := guard.AuthenticateAPIRequest(httptest.NewRecorder(), req, false); !errors.Is(err, auth.ErrNotAuthenticated) {
		t.Fatalf("duplicate Authorization headers returned %v", err)
	}
}
