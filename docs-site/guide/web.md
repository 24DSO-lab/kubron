# Web edition

The Web edition runs Kubron as a self-hosted server and makes the interface available in a browser. It is intended for teams and shared environments that need multiple user accounts, roles, permissions and an audit log.

**Hosting model:** Kubron does not provide a hosted SaaS service. Your team deploys and operates the server in its own infrastructure.

## Two modes {#modes}

`kubron-server` runs in one of two modes. Not every server is a team server.

| | Personal mode | Service mode |
|---|---|---|
| Storage | Files (`~/.kubron` or `KUBRON_DATA_DIR`) | PostgreSQL |
| Typical use | One person, an evaluation, listening on loopback | A team or a shared environment |
| Accounts | Local users and roles | Local users, roles and **teams** |
| Several replicas (high availability) | No | Yes |
| Encryption key `KUBRON_SECRET_KEY` | Not required | Required whenever a database is used |
| Setup token for the first administrator | Not needed on loopback | Required over the network |
| How it starts | `kubron-server --listen 127.0.0.1:8080` | With `KUBRON_DATABASE_URL`, or on a non-loopback address |

::: warning PostgreSQL is required for team work
Teams, team isolation and several replicas need PostgreSQL (service mode). File storage is meant for one person and for trying Kubron out.
:::

## Choose how to run it

### Try it locally

For a local evaluation, the server can use file-based storage and listen only on loopback:

[Follow the local Web quick start](/server/quick-start). It covers a single-user run from source and a multi-user trial with Docker Compose and PostgreSQL.

This path is for evaluation, not production deployment.

### Deploy for a team

For a shared environment, deploy the published container image or Helm chart. A production deployment requires PostgreSQL, a persistent encryption key, TLS termination at a trusted reverse proxy or ingress, and appropriate network restrictions.

[Follow the Docker and Kubernetes deployment guide](/server/deploy).

## What is different from Desktop?

- Users access Kubron through a browser instead of launching a local desktop application.
- The server manages user accounts, roles, permissions, sessions and audit history.
- PostgreSQL stores shared application state; kubeconfigs and GitOps credentials are encrypted at rest.
- The server can run multiple replicas when PostgreSQL is configured.

Review the [Web edition overview](/server/) and [security requirements](/features/security) before exposing the service to a network.

## Connect a cluster

After signing in, add a cluster through the Kubron interface. The server cannot read files from your computer and never runs commands from a kubeconfig; see [Connecting to Kubernetes](/features/cluster-auth#web) for the credential types it supports. The available operations are governed by the permissions assigned to the user and the server's Kubernetes RBAC configuration.

## Continue exploring

- [Product capabilities](/features/)
- [Configuration reference](/server/configuration)
- [Choose another edition](/guide/getting-started)


## Autonomous workspace

The Web edition exposes an organization-scoped Autonomous workspace in the navigation. It reads and changes Policies through the session-owned Application Core and its audited Policy/Profile/Binding service. Every request is checked against the exact Organization or Team owner; policy writes use revision-checked updates and Critical Audit. A child scope can only restrict its parent. A Policy mode ceiling is not an execution permission.

The workspace also links to the existing Technical identities screen for organizational ServicePrincipals and Action Grants. Desktop-local Processor provisioning, processing grants and LocalPermissionGrant are not exposed through Web RPC.

Committed Plans can be looked up by ID, reviewed and approved/rejected through the existing immutable Plan/approval services. Creating a Plan still requires a trusted target snapshot and typed catalog inputs; the current Web UI does not synthesize those facts. Run creation is submitted to the existing Run Engine path and does not bypass reviewer separation, SecurityGate, Kubernetes RBAC or the atomic dispatch boundary.

Trigger source registration and Action mapping administration are not yet exposed as Web application methods. The Web UI reports this explicitly; it does not fall back to the Desktop bridge or local Processor APIs. This is a known functional gap, not an enabled capability.


The Web Autonomous workspace also provides tenant-scoped Run history with paginated Runs, Steps and the latest Attempt. The response projection intentionally omits credential material, input references, worker identifiers and fencing tokens.
