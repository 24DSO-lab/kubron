// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/base64"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestCheckAccessTokenFailsClosedForMalformedJWT(t *testing.T) {
	connection := Connection{Issuer: "https://idp.example", Audience: "kubron-api"}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	jwt := func(payload string) string {
		return header + "." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".signature"
	}
	valid := jwt(`{"iss":"https://idp.example","aud":"kubron-api"}`)

	tests := []struct {
		name  string
		token string
		want  bool
	}{
		{name: "valid JWT", token: valid, want: true},
		{name: "opaque access token", token: "opaque-access-token", want: true},
		{name: "invalid JWT header encoding", token: "%%%.e30.signature"},
		{name: "invalid JWT header JSON", token: base64.RawURLEncoding.EncodeToString([]byte("{")) + ".e30.signature"},
		{name: "invalid JWT payload encoding", token: header + ".%%%.signature"},
		{name: "invalid JWT payload JSON", token: jwt("{")},
		{name: "unsigned JWT", token: base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://idp.example","aud":"kubron-api"}`)) + ".signature"},
		{name: "missing issuer", token: jwt(`{"aud":"kubron-api"}`)},
		{name: "wrong issuer", token: jwt(`{"iss":"https://other.example","aud":"kubron-api"}`)},
		{name: "wrong audience", token: jwt(`{"iss":"https://idp.example","aud":"other-api"}`)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := checkAccessToken(connection, &oauth2.Token{
				AccessToken: tt.token,
				TokenType:   "Bearer",
				Expiry:      time.Now().Add(time.Hour),
			})
			if got := err == nil; got != tt.want {
				t.Fatalf("accepted = %v, want %v (err: %v)", got, tt.want, err)
			}
		})
	}
}
