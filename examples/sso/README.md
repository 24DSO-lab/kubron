# OIDC SSO deployment examples

These examples configure **Kubron user sign-in** through an OpenID Connect provider. They are separate from OIDC sign-in to Kubernetes clusters.

## Docker Compose

1. Copy `.env.example` to `.env`.
2. Generate a persistent encryption key and random passwords/tokens; replace every `REPLACE_ME` value.
3. Set `KUBRON_PUBLIC_URL` to the public HTTPS origin served by your reverse proxy. Register `<KUBRON_PUBLIC_URL>/auth/sso/callback` in the IdP.
4. Configure the confidential OIDC client and copy its issuer, client ID and secret into `.env`.
5. Protect the file and start the stack:

   ```sh
   chmod 600 .env
   docker compose up -d
   ```

The example binds the HTTP server to loopback so a TLS-terminating reverse proxy can reach it on the same host. Do not expose port 8080 directly to the Internet. Use a managed secret store for production deployments where possible. Do not commit `.env`.

Generate a key in the required `id:base64` format:

```sh
printf 'k1:%s\\n' "$(openssl rand -base64 32)"
```

## Kubernetes / Helm

Create a Secret in the same namespace as the release; never put the client secret into a values file:

```sh
kubectl -n kubron create secret generic kubron-oidc \\
  --from-literal=client-secret='REPLACE_WITH_CLIENT_SECRET'
```

Apply [helm-values.yaml](helm-values.yaml) with the chart. The chart injects `KUBRON_OIDC_CLIENT_SECRET` from that Secret using `secretKeyRef`; the secret value is not rendered into the ConfigMap or chart values.

The release also needs the existing `secrets.existingSecret` containing `KUBRON_SECRET_KEY` and `KUBRON_DATABASE_URL`, as described in [the deployment guide](../../docs/deploy.md). All replicas must share the same master key.

## Provider

For provider-specific instructions, claim mapping, role policy, security and troubleshooting, see [docs/sso.md](../../docs/sso.md).
