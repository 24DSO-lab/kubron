# ADR-0069: Origin check compares scheme and authority behind an explicit proxy trust boundary

- Status: Implemented (2026-12-26)
- Date: 2026-12-12
- Scope: Web server — HTTP/WebSocket request origin check
- Related: ADR-0020, ADR-0016

## Context

`sameOrigin()` (RPC, `/api/session`) and the WebSocket upgrader compared only `url.Host` of the `Origin` header with `r.Host`. The scheme was ignored, so `https://host` was accepted for a plain-HTTP request to `host` and the other way round, and port normalisation was ad hoc. The server already has an explicit proxy trust boundary (`KUBRON_TRUST_PROXY`, `KUBRON_TRUSTED_PROXY_HOPS`, `KUBRON_TRUSTED_PROXIES`, `ProxyTrust`) used for the client address, the `Secure` cookie and HSTS, but each place read `X-Forwarded-Proto` on its own.

## Decision

1. An `Origin` matches the request only if the effective scheme, the lower-cased host and the port are equal. The default port of the scheme (80 for `http`, 443 for `https`) equals a missing port.
2. The effective scheme of the request comes from `ProxyTrust.Scheme`: `https` if the connection has TLS; otherwise `X-Forwarded-Proto` only when the trust boundary is enabled (and, if `KUBRON_TRUSTED_PROXIES` is set, only when the direct peer is in the list); otherwise `http`. Trust stays off by default. An invalid or missing header means `http` (fail closed).
3. For a header chain the element at `len-hops` is used (the nearest trusted proxy when a list of addresses is configured), exactly like `X-Forwarded-For`, so elements prepended by the client are ignored.
4. The same function decides the `Secure` cookie flag and HSTS, so these three can no longer disagree. With `KUBRON_TRUSTED_PROXIES` set, `X-Forwarded-Proto` from a peer outside the list no longer marks the cookie `Secure`.
5. An `Origin` must be a bare `http`/`https` origin: userinfo, path, query, fragment, an unsupported scheme, `null` and a repeated header are rejected. A request without `Origin` is still accepted by RPC and `/api/session` (non-browser clients; CSRF token and cookie still apply); the WebSocket still requires `Origin`. `Sec-Fetch-Site` handling is unchanged.
6. The WebSocket upgrader uses the same comparison.

## Rejected

- Trusting `X-Forwarded-Proto` or `Forwarded` whenever present: any client can send it.
- Deriving the expected origin from `KUBRON_PUBLIC_URL`: it is optional and exists for OIDC, so it cannot be the only boundary; it can be added later on top of this rule.
- Parsing `Forwarded` (RFC 7239): not used by the supported ingress setups, would add a second parser to keep in sync.

## Consequences

- A deployment where TLS ends on a proxy but `KUBRON_TRUST_PROXY` is not set now gets `forbidden_origin` for browser requests (the browser sends `https://…`, the server sees `http`). Such a setup already had no `Secure` cookie and no HSTS; the fix is to enable the trust boundary (the Helm chart does it automatically when ingress TLS is on).
- A misconfigured chain length (`KUBRON_TRUSTED_PROXY_HOPS`) fails closed.
