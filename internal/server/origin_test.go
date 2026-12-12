// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// originReq собирает запрос к handler: host — заголовок Host, tlsConn — соединение пришло по TLS,
// origins — значения заголовка Origin (nil — заголовка нет), xfp — значения X-Forwarded-Proto.
func originReq(host string, tlsConn bool, origins []string, xfp []string, remote string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/rpc/Add", nil)
	req.Host = host
	req.RemoteAddr = remote
	if tlsConn {
		req.TLS = &tls.ConnectionState{}
	}
	for _, o := range origins {
		req.Header.Add("Origin", o)
	}
	for _, v := range xfp {
		req.Header.Add("X-Forwarded-Proto", v)
	}
	return req
}

func TestSameOrigin(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	trusted := ProxyTrust{Enabled: true}
	trustedHops2 := ProxyTrust{Enabled: true, Hops: 2}
	trustedCIDR := ProxyTrust{Enabled: true, CIDRs: proxies}

	for _, c := range []struct {
		name    string
		trust   ProxyTrust
		host    string
		tls     bool
		origins []string
		xfp     []string
		remote  string
		fetch   string // Sec-Fetch-Site
		want    bool
	}{
		// прямое соединение: схема берётся из TLS-состояния запроса
		{name: "http to http, same host and port", host: "kubron.example.com:8080", origins: []string{"http://kubron.example.com:8080"}, want: true},
		{name: "https to https, same host and port", host: "kubron.example.com:8443", tls: true, origins: []string{"https://kubron.example.com:8443"}, want: true},
		{name: "http origin to https request", host: "kubron.example.com", tls: true, origins: []string{"http://kubron.example.com"}, want: false},
		{name: "https origin to http request", host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, want: false},
		{name: "same host, different port", host: "kubron.example.com:8080", origins: []string{"http://kubron.example.com:9090"}, want: false},
		{name: "same host, origin without port to non-default", host: "kubron.example.com:8080", origins: []string{"http://kubron.example.com"}, want: false},
		{name: "different host", host: "kubron.example.com", origins: []string{"http://evil.example.com"}, want: false},
		{name: "host as a suffix of another", host: "kubron.example.com", origins: []string{"http://evilkubron.example.com"}, want: false},
		{name: "host with trailing userinfo trick", host: "kubron.example.com", origins: []string{"http://kubron.example.com@evil.example.com"}, want: false},

		// стандартные порты равны отсутствующему порту
		{name: "http default port in origin only", host: "kubron.example.com", origins: []string{"http://kubron.example.com:80"}, want: true},
		{name: "http default port in host only", host: "kubron.example.com:80", origins: []string{"http://kubron.example.com"}, want: true},
		{name: "https default port in origin only", host: "kubron.example.com", tls: true, origins: []string{"https://kubron.example.com:443"}, want: true},
		{name: "https default port in host only", host: "kubron.example.com:443", tls: true, origins: []string{"https://kubron.example.com"}, want: true},
		{name: "port 443 is not default for http", host: "kubron.example.com", origins: []string{"http://kubron.example.com:443"}, want: false},
		{name: "port 80 is not default for https", host: "kubron.example.com", tls: true, origins: []string{"https://kubron.example.com:80"}, want: false},
		{name: "leading zeros in port", host: "kubron.example.com:8080", origins: []string{"http://kubron.example.com:08080"}, want: true},
		{name: "case-insensitive scheme and host", host: "kubron.example.com", origins: []string{"HTTP://KubRon.Example.COM"}, want: true},
		{name: "ipv6 literal with port", host: "[::1]:8080", origins: []string{"http://[::1]:8080"}, want: true},
		{name: "ipv6 literal, different port", host: "[::1]:8080", origins: []string{"http://[::1]:8081"}, want: false},
		{name: "ipv4 literal", host: "127.0.0.1:8080", origins: []string{"http://127.0.0.1:8080"}, want: true},

		// некорректный Origin отклоняется
		{name: "origin null", host: "kubron.example.com", origins: []string{"null"}, want: false},
		{name: "origin garbage", host: "kubron.example.com", origins: []string{"://bad"}, want: false},
		{name: "origin with unsupported scheme", host: "kubron.example.com", origins: []string{"ftp://kubron.example.com"}, want: false},
		{name: "origin extension scheme", host: "kubron.example.com", origins: []string{"chrome-extension://kubron.example.com"}, want: false},
		{name: "origin opaque", host: "kubron.example.com", origins: []string{"javascript:alert(1)"}, want: false},
		{name: "origin without host", host: "kubron.example.com", origins: []string{"http://"}, want: false},
		{name: "origin with userinfo", host: "kubron.example.com", origins: []string{"http://user@kubron.example.com"}, want: false},
		{name: "origin with path", host: "kubron.example.com", origins: []string{"http://kubron.example.com/x"}, want: false},
		{name: "origin with trailing slash", host: "kubron.example.com", origins: []string{"http://kubron.example.com/"}, want: false},
		{name: "origin with query", host: "kubron.example.com", origins: []string{"http://kubron.example.com?x=1"}, want: false},
		{name: "origin with fragment", host: "kubron.example.com", origins: []string{"http://kubron.example.com#x"}, want: false},
		{name: "origin with space", host: "kubron.example.com", origins: []string{"http://kubron .example.com"}, want: false},
		{name: "origin with non-numeric port", host: "kubron.example.com", origins: []string{"http://kubron.example.com:http"}, want: false},
		{name: "origin with out-of-range port", host: "kubron.example.com", origins: []string{"http://kubron.example.com:70000"}, want: false},
		{name: "two origin headers", host: "kubron.example.com", origins: []string{"http://kubron.example.com", "http://kubron.example.com"}, want: false},
		{name: "malformed host header", host: "kubron.example.com/x", origins: []string{"http://kubron.example.com"}, want: false},

		// отсутствующий Origin: как раньше, пропускается (curl, не браузерный клиент)
		{name: "no origin", host: "kubron.example.com", want: true},
		{name: "empty origin value", host: "kubron.example.com", origins: []string{""}, want: true},
		{name: "no origin, cross-site fetch metadata", host: "kubron.example.com", fetch: "cross-site", want: false},
		{name: "no origin, same-site fetch metadata", host: "kubron.example.com", fetch: "same-site", want: false},
		{name: "no origin, none fetch metadata", host: "kubron.example.com", fetch: "none", want: true},
		{name: "matching origin, cross-site fetch metadata", host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, fetch: "cross-site", want: false},
		{name: "matching origin, same-origin fetch metadata", host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, fetch: "same-origin", want: true},

		// недоверенный клиент подделывает X-Forwarded-Proto: доверие по умолчанию выключено
		{name: "spoofed XFP, trust off: https origin refused", host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, want: false},
		{name: "spoofed XFP, trust off: header does not change a matching http origin", host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, xfp: []string{"https"}, want: true},
		{name: "spoofed XFP http over TLS, trust off", host: "kubron.example.com", tls: true, origins: []string{"https://kubron.example.com"}, xfp: []string{"http"}, want: true},
		{name: "spoofed XFP, trust off, zero ProxyTrust with CIDRs but disabled", trust: ProxyTrust{CIDRs: proxies}, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, remote: "10.1.2.3:5555", want: false},

		// доверенный reverse proxy (KUBRON_TRUST_PROXY)
		{name: "trusted proxy: https origin, XFP https", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, want: true},
		{name: "trusted proxy: https origin with default port", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com:443"}, xfp: []string{"https"}, want: true},
		{name: "trusted proxy: http origin, XFP https", trust: trusted, host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, xfp: []string{"https"}, want: false},
		{name: "trusted proxy: https origin, XFP http", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"http"}, want: false},
		{name: "trusted proxy: http origin, XFP http", trust: trusted, host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, xfp: []string{"http"}, want: true},
		{name: "trusted proxy: https origin, no XFP", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, want: false},
		{name: "trusted proxy: XFP garbage", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"gopher"}, want: false},
		{name: "trusted proxy: XFP in upper case", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"HTTPS"}, want: true},
		{name: "trusted proxy: different host", trust: trusted, host: "kubron.example.com", origins: []string{"https://evil.example.com"}, xfp: []string{"https"}, want: false},
		{name: "trusted proxy: client prepends https, proxy appends http", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https, http"}, want: false},
		{name: "trusted proxy: client prepends http, proxy sets https", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"http, https"}, want: true},
		{name: "trusted proxy: header split over lines", trust: trusted, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"http", "https"}, want: true},
		{name: "trusted proxy chain of two, client-facing element", trust: trustedHops2, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"http, https, http"}, want: true},
		{name: "trusted proxy chain of two, client-injected leftmost is ignored", trust: trustedHops2, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https, http, http"}, want: false},
		{name: "trusted proxy chain of two, single overwritten value", trust: trustedHops2, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, want: true},
		{name: "trusted proxy does not override real TLS", trust: trusted, host: "kubron.example.com", tls: true, origins: []string{"https://kubron.example.com"}, xfp: []string{"http"}, want: true},

		// доверие по списку адресов (KUBRON_TRUSTED_PROXIES)
		{name: "listed proxy: XFP https honoured", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, remote: "10.1.2.3:5555", want: true},
		{name: "listed proxy: http origin refused", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, xfp: []string{"https"}, remote: "10.1.2.3:5555", want: false},
		{name: "unlisted peer: XFP ignored, https origin refused", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, remote: "203.0.113.9:5555", want: false},
		{name: "unlisted peer: XFP ignored, http origin accepted", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"http://kubron.example.com"}, xfp: []string{"https"}, remote: "203.0.113.9:5555", want: true},
		{name: "listed proxy: ipv4-mapped peer", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, remote: "[::ffff:10.1.2.3]:5555", want: true},
		{name: "unparsable peer: XFP ignored", trust: trustedCIDR, host: "kubron.example.com", origins: []string{"https://kubron.example.com"}, xfp: []string{"https"}, remote: "pipe", want: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			remote := c.remote
			if remote == "" {
				remote = "192.0.2.10:4000"
			}
			req := originReq(c.host, c.tls, c.origins, c.xfp, remote)
			if c.fetch != "" {
				req.Header.Set("Sec-Fetch-Site", c.fetch)
			}
			if got := sameOrigin(req, c.trust); got != c.want {
				t.Errorf("sameOrigin = %v, want %v", got, c.want)
			}
		})
	}
}

// Схема для Origin, пометка cookie Secure и HSTS обязаны следовать одному правилу.
func TestProxyTrustSchemeMatchesIsSecure(t *testing.T) {
	for _, trust := range []ProxyTrust{
		{},
		{Enabled: true},
		{Enabled: true, Hops: 3},
		{Enabled: true, CIDRs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}},
	} {
		for _, tlsConn := range []bool{false, true} {
			for _, xfp := range [][]string{nil, {"https"}, {"http"}, {"https, http"}, {"x"}} {
				for _, remote := range []string{"10.1.2.3:1", "203.0.113.9:1"} {
					req := originReq("kubron.example.com", tlsConn, nil, xfp, remote)
					if (trust.Scheme(req) == "https") != isSecure(req, trust) {
						t.Errorf("trust=%+v tls=%v xfp=%q remote=%s: Scheme and isSecure disagree", trust, tlsConn, xfp, remote)
					}
					if s := trust.Scheme(req); s != "http" && s != "https" {
						t.Errorf("Scheme = %q", s)
					}
				}
			}
		}
	}
}

// Без явно настроенной границы доверия заголовки прокси на схему не влияют.
func TestSchemeIgnoresProxyHeadersByDefault(t *testing.T) {
	var g *Guard
	if got := g.proxyTrust(); got.Enabled {
		t.Fatalf("nil Guard trusts the proxy: %+v", got)
	}
	if got := (&Guard{}).proxyTrust(); got.Enabled {
		t.Fatalf("zero Guard trusts the proxy: %+v", got)
	}
	req := originReq("kubron.example.com", false, nil, []string{"https"}, "10.1.2.3:1")
	if s := g.proxyTrust().Scheme(req); s != "http" {
		t.Errorf("Scheme = %q, want http", s)
	}
}

// Те же правила действуют на всех трёх входах: RPC, /api/session и WebSocket.
func TestOriginSchemeEnforcedByEveryEntryPoint(t *testing.T) {
	static := hardeningStatic()
	for _, c := range []struct {
		name       string
		trustProxy bool
		origin     string
		xfp        string
		want       bool
	}{
		{"matching http", false, "http://kubron.example.com", "", true},
		{"https origin on plain http", false, "https://kubron.example.com", "", false},
		{"spoofed XFP, no trust", false, "https://kubron.example.com", "https", false},
		{"trusted proxy, https", true, "https://kubron.example.com", "https", true},
		{"trusted proxy, http origin", true, "http://kubron.example.com", "https", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &Guard{Sessions: NewSessions(time.Hour, false), TrustProxy: c.trustProxy}
			h := NewHandler(hardeningDispatcher(t), static, g)

			rpc := httptest.NewRequest(http.MethodPost, "/api/rpc/Add", strings.NewReader("[1,2]"))
			rpc.Header.Set("Content-Type", "application/json")
			sess := httptest.NewRequest(http.MethodGet, "/api/session", nil)
			for _, req := range []*http.Request{rpc, sess} {
				req.Host = "kubron.example.com"
				req.RemoteAddr = "192.0.2.10:4000"
				req.Header.Set("Origin", c.origin)
				if c.xfp != "" {
					req.Header.Set("X-Forwarded-Proto", c.xfp)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				refused := rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "forbidden_origin")
				if refused == c.want {
					t.Errorf("%s %s: status %d body %q, origin accepted=%v want %v", req.Method, req.URL.Path, rec.Code, rec.Body.String(), !refused, c.want)
				}
			}

			ws := httptest.NewRequest(http.MethodGet, "/api/ws", nil)
			ws.Host = "kubron.example.com"
			ws.RemoteAddr = "192.0.2.10:4000"
			ws.Header.Set("Origin", c.origin)
			if c.xfp != "" {
				ws.Header.Set("X-Forwarded-Proto", c.xfp)
			}
			if got := newUpgrader(g).CheckOrigin(ws); got != c.want {
				t.Errorf("WebSocket CheckOrigin = %v, want %v", got, c.want)
			}
		})
	}
}

func TestWebSocketOriginIsRequired(t *testing.T) {
	up := newUpgrader(nil)
	req := httptest.NewRequest(http.MethodGet, "/api/ws", nil)
	req.Host = "kubron.example.com"
	if up.CheckOrigin(req) {
		t.Error("WebSocket without Origin accepted")
	}
	req.Header.Add("Origin", "http://kubron.example.com")
	req.Header.Add("Origin", "http://kubron.example.com")
	if up.CheckOrigin(req) {
		t.Error("WebSocket with two Origin headers accepted")
	}
}

func FuzzSameOrigin(f *testing.F) {
	for _, s := range []string{"http://a.example", "https://a.example:443", "null", "http://[::1]:80", "http://a@b", ""} {
		f.Add(s, "a.example", "https")
	}
	f.Fuzz(func(t *testing.T, origin, host, xfp string) {
		req := originReq(host, false, []string{origin}, []string{xfp}, "192.0.2.10:4000")
		// Без доверия к прокси результат не зависит от X-Forwarded-Proto.
		a := sameOrigin(req, ProxyTrust{})
		req.Header.Del("X-Forwarded-Proto")
		if b := sameOrigin(req, ProxyTrust{}); a != b {
			t.Fatalf("X-Forwarded-Proto changed the result without trust: origin=%q host=%q", origin, host)
		}
		// Принятый Origin обязан быть корректным и той же схемы, что и запрос.
		if a && origin != "" {
			if _, ok := parseAuthority(origin); !ok {
				t.Fatalf("accepted a malformed origin %q", origin)
			}
		}
	})
}
