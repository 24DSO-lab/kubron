// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Scheme возвращает effective scheme запроса: "https" или "http".
//
// Источник схемы — только то, что сервер знает сам: непустой r.TLS означает https. X-Forwarded-Proto
// учитывается лишь за явно настроенной границей доверия (KUBRON_TRUST_PROXY, при заданном
// KUBRON_TRUSTED_PROXIES — ещё и прямой собеседник из списка). Недоверенный клиент, выключенное
// доверие, пустой или непонятный заголовок дают "http": ошибиться можно только в строгую сторону.
//
// Тот же ответ используют проверка Origin, пометка cookie Secure и HSTS, поэтому они не расходятся.
func (p ProxyTrust) Scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if !p.Enabled {
		return "http"
	}
	hops := max(p.Hops, 1)
	if len(p.CIDRs) > 0 {
		peer, err := netip.ParseAddr(remoteHost(r))
		if err != nil || !p.trusted(peer.WithZone("")) {
			return "http" // заголовок прислал не наш прокси
		}
		hops = 1 // список адресов заменяет счётчик: протокол сообщает ближайший (проверенный) прокси
	}
	if forwardedProto(r.Header.Values("X-Forwarded-Proto"), hops) == "https" {
		return "https"
	}
	return "http"
}

// forwardedProto выбирает протокол из X-Forwarded-Proto: «https», «http» или пусто, если значение
// отсутствует или некорректно. Левые элементы списка мог дописать клиент, поэтому, как и в
// X-Forwarded-For, берётся элемент с индексом len-hops (при короткой цепочке — первый: прокси
// перезаписал заголовок целиком).
func forwardedProto(values []string, hops int) string {
	var chain []string
	for _, line := range values {
		for _, part := range strings.Split(line, ",") {
			if part = strings.ToLower(strings.TrimSpace(part)); part != "" {
				chain = append(chain, part)
			}
		}
	}
	if len(chain) == 0 {
		return ""
	}
	switch v := chain[max(len(chain)-hops, 0)]; v {
	case "http", "https":
		return v
	}
	return ""
}

// sameOrigin: запрос без Origin (не браузерный клиент, curl) пропускается; с Origin — только если он
// совпадает с источником самого запроса по трём компонентам: effective scheme (ProxyTrust.Scheme),
// хост и порт (стандартный порт схемы равен отсутствующему). Некорректный Origin, повторный
// заголовок и Origin с лишними частями (userinfo, путь, запрос) отклоняются. Если браузер сообщает
// Sec-Fetch-Site, допустимы только same-origin и none.
func sameOrigin(r *http.Request, trust ProxyTrust) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	origins := r.Header.Values("Origin")
	switch len(origins) {
	case 0:
		return true
	case 1:
		if origins[0] == "" {
			return true
		}
		return originMatches(origins[0], r.Host, trust.Scheme(r))
	default:
		return false // два Origin: какой из них увидит браузер, неизвестно
	}
}

// originMatches сообщает, что значение заголовка Origin описывает тот же источник, что и запрос
// со схемой reqScheme и заголовком Host reqHost.
func originMatches(origin, reqHost, reqScheme string) bool {
	o, ok := parseAuthority(origin)
	if !ok || o.scheme != reqScheme {
		return false
	}
	h, ok := parseAuthority(reqScheme + "://" + reqHost)
	return ok && o == h
}

// authority — нормализованный источник: схема, хост в нижнем регистре и порт ("" — стандартный для схемы).
type authority struct{ scheme, host, port string }

// parseAuthority разбирает «схема://хост[:порт]» и отклоняет всё, что не является чистым источником.
func parseAuthority(s string) (authority, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return authority{}, false
	}
	var defPort string
	switch u.Scheme { // url.Parse приводит схему к нижнему регистру
	case "http":
		defPort = "80"
	case "https":
		defPort = "443"
	default:
		return authority{}, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return authority{}, false
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return authority{}, false
		}
		port = strconv.FormatUint(n, 10) // «0080» и «80» — один порт
	}
	if port == defPort {
		port = ""
	}
	return authority{scheme: u.Scheme, host: host, port: port}, true
}
