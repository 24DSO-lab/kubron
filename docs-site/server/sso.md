# OpenID Connect single sign-on

Kubron supports standard OpenID Connect Authorization Code with PKCE for the Web server and Desktop app. Keycloak, Authentik, Microsoft Entra ID and other standards-compliant providers can be used without a vendor-specific integration.

## Web server setup

Register a **confidential / web** OIDC client with Authorization Code enabled. Set the exact redirect URI:

```text
<KUBRON_PUBLIC_URL>/auth/sso/callback
```

For example, `https://kubron.example.com/auth/sso/callback`. `KUBRON_PUBLIC_URL` must be the public HTTPS origin of Kubron, with no path, query, fragment or credentials. Do not use the internal Service or Pod address.

Configure these server variables:

| Variable | Default | Description |
|---|---|---|
| `KUBRON_PUBLIC_URL` | — | Public HTTPS origin; required when SSO is enabled. |
| `KUBRON_OIDC_ISSUER` | — | Exact issuer URL from OIDC discovery. |
| `KUBRON_OIDC_CLIENT_ID` | — | Web client ID. |
| `KUBRON_OIDC_CLIENT_SECRET` | — | Confidential client secret; provide through a Kubernetes Secret or secret manager. |
| `KUBRON_OIDC_SCOPES` | `openid profile email` | Space-separated OIDC scopes. |
| `KUBRON_OIDC_USERNAME_CLAIM` | `preferred_username` | ID-token claim used as the Kubron username. |
| `KUBRON_OIDC_GROUPS_CLAIM` | `groups` | ID-token claim containing group names. |
| `KUBRON_OIDC_ADMIN_GROUPS` | — | Comma-separated groups mapped to `admin`. |
| `KUBRON_OIDC_OPERATOR_GROUPS` | — | Comma-separated groups mapped to `operator`. |
| `KUBRON_OIDC_DEFAULT_ROLE` | `user` | Fallback role: `admin`, `operator` or `user`. |
| `KUBRON_OIDC_AUTO_CREATE` | `true` | Automatically create passwordless users for new identities. |
| `KUBRON_OIDC_LINK_EXISTING` | `false` | Link an identity to a local account with the same username. |
| `KUBRON_OIDC_DISABLE_LOCAL_LOGIN` | `false` | Disable password login in the Web UI. |
| `KUBRON_OIDC_BUTTON_LABEL` | — | Optional sign-in button label. |
| `KUBRON_OIDC_CA_FILE` | — | Path to an additional PEM CA bundle for a private IdP. |

The full environment reference is in [server configuration](/server/configuration). For Helm, use the `sso.*` values and reference an existing Secret:

```yaml
sso:
  enabled: true
  publicURL: https://kubron.example.com
  issuer: https://id.example.com/realms/kubron
  clientId: kubron-web
  clientSecret:
    existingSecret: kubron-oidc
    key: client-secret
  adminGroups: [kubron-admins]
  operatorGroups: [kubron-operators]
  defaultRole: user
  autoCreate: true
```

Create the Secret separately, in the release namespace. The chart injects it through `secretKeyRef`; the value is never rendered into ConfigMap or Helm values:

```sh
kubectl -n kubron create secret generic kubron-oidc \
  --from-literal=client-secret='YOUR_CLIENT_SECRET'
```

## Provider-specific notes

### Keycloak

- Create an OpenID Connect client with Client authentication enabled (confidential client) and Standard Flow enabled.
- Add the exact Kubron callback URI to Valid redirect URIs.
- Add a **Group Membership** protocol mapper with token claim name `groups`, include it in the ID token and disable **Full group path** if role mappings use short group names.
- Use `preferred_username` for the username claim.

### Authentik

- Create a confidential OAuth2/OpenID Provider with Authorization Code Flow and the exact callback URI.
- Create an Application for the provider and store its Client ID and Client Secret in the server configuration.
- Add a scope mapping that returns group names as a `groups` array in the ID token. If you choose another claim name, set `KUBRON_OIDC_GROUPS_CLAIM`.
- Use `preferred_username`, or configure the actual username claim explicitly.

### Microsoft Entra ID

- Create an App registration and add the **Web** platform with the exact callback URI.
- Create a client secret and store it in a Kubernetes Secret or secret manager.
- Add group claims to the ID token. In the app manifest, `groupMembershipClaims` can be set to `ApplicationGroup` (recommended for a limited assigned set), `SecurityGroup` or `All`.
- Entra ID limits group claims in JWTs to 200 groups. When it is exceeded, the token contains overage metadata instead of the `groups` array. Kubron does not query Microsoft Graph to resolve overage, so assign a limited set of groups and verify that the ID token contains `groups`.
- The default username claim is `preferred_username`. If you map app roles rather than groups, set `KUBRON_OIDC_GROUPS_CLAIM=roles` and map the exact role values.

## Identity, roles and account linking

The stable external identity key is `(issuer, sub)`. Username and email are attributes, not identity keys. By default, Kubron does not merge an external identity with an existing local user.

- With `KUBRON_OIDC_AUTO_CREATE=true`, a new external identity gets a passwordless Kubron account.
- `KUBRON_OIDC_LINK_EXISTING=true` permits linking by matching username. This is risky if users can choose or change their IdP username. Enable it only when the IdP is trusted and usernames are unique and administrator-controlled.
- Group matching is exact. Administrator groups take precedence over operator groups; otherwise the configured default role applies.
- When role groups are configured, the IdP is the source of truth for role changes at every sign-in. Kubron protects the last active administrator from demotion.
- Create the first local administrator before enabling SSO.

## Security and operations

- Authorization Code + PKCE S256, state, nonce, issuer, audience, expiry and ID-token signature are validated.
- The short-lived sign-in state is encrypted in an HttpOnly, SameSite=Lax cookie. HTTPS requests use Secure cookies.
- Server-side IdP discovery, token and JWKS requests use Kubron's SSRF-aware network client. Web mode requires HTTPS and validates discovered endpoints and redirects. Environment proxy settings are not used.
- All replicas must share the same stable `KUBRON_SECRET_KEY`, which derives the flow-cookie encryption key. Without it, a process-local random key is used; that mode is single-replica only and in-flight flows are lost on restart.
- Never put the client secret in Git, Helm values, ConfigMaps, command-line arguments or support tickets.
- To recover local password access, set `KUBRON_OIDC_DISABLE_LOCAL_LOGIN=0` (or remove it) and restart the server.

For private IdP deployments, ensure egress NetworkPolicy allows the issuer and the authorization, token and JWKS hosts returned by discovery. If `kubron.clusterAddrPolicy: strict` is used, explicitly allow the IdP address.

## Troubleshooting

| Symptom | Check |
|---|---|
| Issuer mismatch | The configured issuer, discovery issuer and ID-token `iss` must match exactly. |
| Redirect URI rejected | Check the external HTTPS origin and exact callback URI registered in the IdP. |
| Provider unavailable | Check DNS, TLS/CA, egress policy and access to discovery/token/JWKS endpoints from the Pod. |
| Username missing | Check the configured username claim or a valid email local-part; Kubron usernames must satisfy its 3–32 character policy. |
| Empty groups / wrong role | Check the claim name, ID-token contents and exact group IDs/names; for Entra, check group overage. |
| User not provisioned | Check auto-create, initial administrator setup, username conflicts and account-link policy. |

Inspect structured `kubron-server` logs and the IdP's sign-in events. Kubron must not log authorization codes, tokens, client secrets or full callback URLs. Never share a callback URL containing a one-time `code`.

## Desktop

Desktop uses a separate public OIDC client with no client secret. Configure issuer, client ID, claims and role mapping in Kubron's administrator settings. Register the loopback redirect shown by the app: `http://127.0.0.1:<port>/callback`. Authentik may require a regular-expression redirect such as `^http://127\\.0\\.0\\.1:[0-9]+/callback$`.

Desktop uses the system browser and PKCE; its settings are local to the machine. Web server environment variables do not configure Desktop sign-in.
