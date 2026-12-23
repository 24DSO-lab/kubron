// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func setNativeVaultForTest(t *testing.T, vault osVault, account, value string) {
	t.Helper()
	t.Cleanup(func() { vault.Delete(account) })
	if vault.Set(account, value) {
		return
	}
	if err := keyring.Set(vaultService, account, value); err != nil {
		detail := strings.NewReplacer(account, "[redacted-account]", value, "[redacted-secret]").Replace(err.Error())
		t.Fatalf("native OS vault refused a test write: %s", detail)
	}
	t.Fatal("osVault rejected a write accepted by the native keyring")
}

// TestOSCredentialVaultIntegration exercises the native keyring backend. It is opt-in so a
// headless developer machine does not turn an unavailable OS service into a product fallback.
func TestOSCredentialVaultIntegration(t *testing.T) {
	if os.Getenv("KUBRON_TEST_OS_VAULT") != "1" {
		t.Skip("set KUBRON_TEST_OS_VAULT=1 in a logged-in OS vault session to test the native backend")
	}
	nonce, err := newIdempotencyKey()
	if err != nil {
		t.Fatal("generate test account key")
	}
	vault := osVault{}
	secretKey := "integration-secret:" + nonce
	secret := "refresh-integration-secret-" + nonce
	setNativeVaultForTest(t, vault, secretKey, secret)
	if got, ok := vault.Get(secretKey); !ok || got != secret {
		t.Fatal("native OS vault did not return the written value")
	}
	vault.Delete(secretKey)
	if got, ok := vault.Get(secretKey); ok || got != "" {
		t.Fatal("native OS vault did not delete the test value")
	}

	owner := "vault-integration-user"
	conn, err := (Connection{
		ServerURL: "https://kubron.example.test", Issuer: "https://id.example.test", ClientID: "kubron-desktop",
		Audience: "kubron-api", AudienceParameter: AudienceViaAudience, Scopes: []string{"openid"},
	}).normalized()
	if err != nil {
		t.Fatal("normalize integration connection")
	}
	dir := t.TempDir()
	if err := saveConnection(dir, owner, conn); err != nil {
		t.Fatal("save non-secret integration connection")
	}
	options := Options{Dir: func() string { return dir }, CurrentUser: func() (string, bool) { return owner, true }}
	first := New(options)
	first.vault = vault
	session, err := first.current()
	if err != nil {
		t.Fatal("create first Bridge session")
	}
	defer Shutdown(first)
	const scope = "rollout:integration"
	bodySentinel, accessSentinel := "mutation-body-secret", "access-token-secret"
	refreshSentinel := "refresh-token-secret"
	fingerprint := commandFingerprint(map[string]string{"body": bodySentinel, "access": accessSentinel, "refresh": refreshSentinel})
	key, pending, blocked := first.beginCommand(session, scope, fingerprint)
	if key == "" || pending || blocked != "" {
		t.Fatalf("first mutation reservation failed: pending=%t blocked=%q", pending, blocked)
	}
	pendingKey := pendingVaultKey(session, scope)
	t.Cleanup(func() { _ = vault.DeletePending(pendingKey) })
	raw, err := keyring.Get(vaultService, pendingKey)
	if err != nil {
		t.Fatal("read native pending record")
	}
	for _, forbidden := range []string{bodySentinel, accessSentinel, refreshSentinel} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("pending record persisted forbidden material %q", forbidden)
		}
	}
	Shutdown(first)

	second := New(options)
	second.vault = vault
	secondSession, err := second.current()
	if err != nil {
		t.Fatal("recreate Bridge session")
	}
	defer Shutdown(second)
	recovered, pending, blocked := second.beginCommand(secondSession, scope, fingerprint)
	if recovered != key || !pending || blocked != "" {
		t.Fatalf("pending command recovery failed: pending=%t blocked=%q", pending, blocked)
	}
	if _, pending, blocked := second.beginCommand(secondSession, scope, commandFingerprint(map[string]string{"different": "command"})); !pending || blocked != ResultUnknown {
		t.Fatalf("conflicting pending mutation was not blocked: pending=%t blocked=%q", pending, blocked)
	}
}

func TestOSCredentialVaultIntegrationUsesNoFilesystemFallback(t *testing.T) {
	if os.Getenv("KUBRON_TEST_OS_VAULT") != "1" {
		t.Skip("set KUBRON_TEST_OS_VAULT=1 in a logged-in OS vault session to test the native backend")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal("create empty settings directory")
	}
	key, err := newIdempotencyKey()
	if err != nil {
		t.Fatal("generate filesystem check account")
	}
	vault := osVault{}
	setNativeVaultForTest(t, vault, "filesystem-check:"+key, "must-remain-in-native-vault")
	owner := "vault-filesystem-check"
	bridge := New(Options{Dir: func() string { return dir }, CurrentUser: func() (string, bool) { return owner, true }})
	bridge.vault = vault
	defer Shutdown(bridge)
	if _, err := bridge.current(); err != nil {
		t.Fatal("load empty bridge connection")
	}
	entries, err := os.ReadDir(filepath.Clean(dir))
	if err != nil {
		t.Fatal("read test settings directory")
	}
	if len(entries) != 0 {
		t.Fatalf("OS vault access created filesystem entries: %v", entries)
	}
}
