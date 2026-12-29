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

The Web navigation includes an organization-scoped Autonomous workspace. It uses existing Application Core services and PostgreSQL-backed stores; it does not introduce a parallel Policy, Identity, Target, Plan, Approval or Run engine.

- **Plan authoring:** the Plans & runs section loads the server-owned immutable Operation/Action catalog, renders each Action input schema, creates and updates revision-fenced Drafts, and commits only after an explicit review. Catalog metadata is for editing only; the server re-resolves all trusted facts and enforces authorization at every mutation.
- **Overview and Policies:** view the persisted Policies/Profiles/Bindings snapshot and create, update or deactivate Policies, Profiles and Bindings. Focused controls cover mode/risk/evidence requirements; an advanced JSON editor exposes the complete constraints schema. Mutations use existing audited application services and revision checks. Child scopes can only restrict their parent. A mode ceiling is not an execution grant.
- **Identities and grants:** the workspace links to the existing Technical identities screen for organizational ServicePrincipals, Action Grants and credential bindings. Source execution identities remain distinct. Desktop-local Processor provisioning and LocalPermissionGrant management are not exposed through Web RPC.
- **Targets:** list, create, update and deactivate Target Groups using explicit Members or bounded declarative Queries. Run read-only previews and publish immutable Target Snapshots only after complete resolution. Snapshot publication is fenced by the Target Group revision.
- **Plans and Runs:** create a Plan draft from a trusted snapshot and exact catalog Action input, commit it through the existing Plan service, load immutable Plans, record reviewer decisions and create Runs through the existing Run Engine. Backend checks enforce reviewer separation, revision revalidation, SecurityGate, independent Kubernetes RBAC and the atomic dispatch boundary.
- **Triggers:** register and revise Organization-owned signed Trigger sources, enable/disable or revoke them, and inspect durable receipt state and associated Plan/Run identifiers. The source ServicePrincipal, its Action Grant and credential binding are configured separately in Technical identities. Desktop Processor methods are not exposed.

**Trigger processing:** the Web server includes its own PostgreSQL-backed, fenced receipt Processor and periodic inbox job. It is intentionally fail-closed and starts only when the server is configured with an explicit `KUBRON_PHASE6_PROCESSOR_PRINCIPALS` mapping (`organization-id=service-principal-id`) and the complete trusted dispatch/evidence composition is available. Without that configuration, Web Trigger ingress and inbox processing remain disabled; receipts must not be interpreted as processed. This server-owned Processor is separate from Desktop-local Processor provisioning. Deployment acceptance must verify the configured receipt → Plan → Run handoff, retries and restart recovery.

Run history is tenant-scoped and paginated across Runs and Steps, with the latest Attempt projection. Credential material, lease owners and fencing tokens are not returned. The Autonomous Critical Audit view applies text, resource, outcome, resource-type and actor filters on the server and uses cursor pagination within the selected owner scope. The general Audit screen retains its own authorization and filtering rules.

Desktop and Web share domain and security services, but the Desktop Processor remains a local Desktop-only identity. Web cannot create, revoke or reconfigure it and does not depend on a Desktop or local Web Server process.
