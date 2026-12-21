// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Способы передать провайдеру требуемый API audience.
const (
	AudienceViaScope    = "scope"    // audience задаётся scope-ом, отдельный параметр не нужен
	AudienceViaAudience = "audience" // параметр audience
	AudienceViaResource = "resource" // RFC 8707
)

const maxConnectionFile = 16 << 10

// Connection — несекретные настройки одного подключения к серверу.
type Connection struct {
	ServerURL         string   `json:"serverUrl"`
	Issuer            string   `json:"issuer"`
	ClientID          string   `json:"clientId"`
	Audience          string   `json:"audience"`
	AudienceParameter string   `json:"audienceParameter"`
	Scopes            []string `json:"scopes"`
}

// canonicalOrigin принимает только https-origin без пути, query и учётных данных.
func canonicalOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", ErrInvalidConnection
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if host == "" || strings.HasSuffix(u.Host, ":") || strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII || unicode.IsSpace(r) }) {
		return "", ErrInvalidConnection
	}
	if port == "443" {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host, nil
}

func (c Connection) normalized() (Connection, error) {
	origin, err := canonicalOrigin(c.ServerURL)
	if err != nil {
		return Connection{}, err
	}
	c.ServerURL = origin
	c.Issuer = strings.TrimSpace(c.Issuer)
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.Audience = strings.TrimSpace(c.Audience)
	if c.AudienceParameter == "" {
		c.AudienceParameter = AudienceViaScope
	}
	issuer, err := url.Parse(c.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" || issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" {
		return Connection{}, ErrInvalidConnection
	}
	bad := func(s string) bool {
		return s == "" || len(s) > 512 || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	}
	// Audience, равный client ID, не позволил бы отличить ID token от access token.
	if bad(c.Issuer) || bad(c.ClientID) || bad(c.Audience) || c.Audience == c.ClientID || len(c.Scopes) > 32 ||
		!slices.Contains([]string{AudienceViaScope, AudienceViaAudience, AudienceViaResource}, c.AudienceParameter) {
		return Connection{}, ErrInvalidConnection
	}
	scopes := make([]string, 0, len(c.Scopes))
	for _, s := range c.Scopes {
		if s = strings.TrimSpace(s); s == "" || slices.Contains(scopes, s) {
			continue
		}
		if bad(s) {
			return Connection{}, ErrInvalidConnection
		}
		scopes = append(scopes, s)
	}
	c.Scopes = scopes
	return c, nil
}

// bindingKey привязывает секрет к локальному пользователю, origin, issuer, клиенту и audience.
func (c Connection) bindingKey(owner string) string {
	return digest(owner, c.ServerURL, c.Issuer, c.ClientID, c.Audience)
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func connectionPath(dir, owner string) string {
	return filepath.Join(dir, "server-connection-"+digest(owner)[:32]+".json")
}

func loadConnection(dir, owner string) (Connection, bool, error) {
	data, err := os.ReadFile(connectionPath(dir, owner))
	if errors.Is(err, fs.ErrNotExist) {
		return Connection{}, false, nil
	}
	if err != nil || len(data) > maxConnectionFile {
		return Connection{}, false, ErrInvalidConnection
	}
	var c Connection
	if json.Unmarshal(data, &c) != nil {
		return Connection{}, false, ErrInvalidConnection
	}
	c, err = c.normalized()
	return c, err == nil, err
}

func saveConnection(dir, owner string, c Connection) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil || len(data) > maxConnectionFile {
		return ErrInvalidConnection
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".server-connection-*.tmp") // создаётся с правами 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), connectionPath(dir, owner))
}
