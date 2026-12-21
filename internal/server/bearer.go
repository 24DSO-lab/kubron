// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/sso"
)

// ErrBearerUnavailable means token verification or authoritative principal lookup
// could not be completed. Callers must return 503 rather than treating it as invalid.
var ErrBearerUnavailable = errors.New("bearer authentication is unavailable")

type accessTokenVerifier interface {
	VerifyAccessToken(context.Context, string) (sso.AccessTokenIdentity, error)
}

type externalUserResolver interface {
	ResolveExternalUser(context.Context, string, string) (string, error)
}

// BearerAuthenticator validates an API access token and resolves only an already
// provisioned (issuer, subject) user. It never creates or links local accounts.
type BearerAuthenticator struct {
	verifier accessTokenVerifier
	users    externalUserResolver
}

func NewBearerAuthenticator(verifier accessTokenVerifier, users externalUserResolver) *BearerAuthenticator {
	if verifier == nil || users == nil {
		return nil
	}
	return &BearerAuthenticator{verifier: verifier, users: users}
}

func (a *BearerAuthenticator) Authenticate(ctx context.Context, raw string) (string, error) {
	if a == nil || a.verifier == nil || a.users == nil || ctx == nil || raw == "" {
		return "", auth.ErrNotAuthenticated
	}
	identity, err := a.verifier.VerifyAccessToken(ctx, raw)
	if err != nil {
		if errors.Is(err, sso.ErrAccessToken) || errors.Is(err, sso.ErrDisabled) {
			return "", auth.ErrNotAuthenticated
		}
		if ctx.Err() != nil {
			return "", ErrBearerUnavailable
		}
		return "", ErrBearerUnavailable
	}
	userID, err := a.users.ResolveExternalUser(ctx, identity.Issuer, identity.Subject)
	if err != nil {
		if ctx.Err() != nil {
			return "", ErrBearerUnavailable
		}
		return "", ErrBearerUnavailable
	}
	if userID == "" {
		return "", auth.ErrNotAuthenticated
	}
	return userID, nil
}
