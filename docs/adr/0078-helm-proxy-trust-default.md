# ADR-0078: Helm trusts the external proxy by default

- Status: Implemented (2026-12-26; Helm chart proxy-trust defaults and explicit override)
- Date: 2026-12-24
- Scope: Helm chart defaults for the web server proxy boundary
- Related: ADR-0069

## Context

ADR-0069 made the server fail closed when `KUBRON_TRUST_PROXY` is unset or disabled. The Helm chart previously enabled proxy trust automatically only when its own Ingress had TLS configured. Deployments that terminate TLS at an external load balancer or platform proxy, without a Kubernetes Ingress, therefore rejected browser requests whose HTTPS Origin reached the server over HTTP.

## Decision

1. The Helm chart defaults `kubron.trustProxy` to `true`, rendering `KUBRON_TRUST_PROXY=1`.
2. Operators can explicitly set `kubron.trustProxy: false` to disable proxy trust. Explicit `null` retains the previous automatic behavior (enabled only for Ingress with TLS).
3. Enabling proxy trust is safe only when the Pod/Service is reachable exclusively through the trusted proxy. Operators must enforce this with `networkPolicy.ingress.from` or an equivalent network boundary. The chart cannot infer the source addresses of an external proxy.
4. The server's own default remains fail-closed; this decision changes only the Helm chart default.

## Consequences

- TLS termination outside Kubernetes Ingress works with the chart defaults, including platform-managed proxies.
- A chart installation that exposes the Pod/Service directly to untrusted clients must set `kubron.trustProxy: false` or enforce a network boundary first. Otherwise clients can forge `X-Forwarded-Proto` and influence proxy-derived client address handling.
- This is an intentional compatibility/security trade-off at the chart layer; the Origin scheme comparison from ADR-0069 remains strict.
