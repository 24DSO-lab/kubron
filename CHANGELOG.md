# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

- **Web Autonomous Critical Audit:** add server-side text/resource/outcome/type/actor filters and opaque keyset pagination within the exact authorized Organization/Team scope; the UI can now inspect older records without broadening the read scope.

- **Web Autonomous authorization diagnostics:** expose read-only, current-owner-scoped LocalPermissionGrant expiry metadata for Organization-owned ServicePrincipals on Organization- and Team-owned clusters. Team views query only grants for the selected current cluster-owner scope and do not enumerate unrelated ServicePrincipals. This remains metadata only; credentials, Kubernetes RBAC and live dispatch availability are not inferred.

- **Web Autonomous Plan Editor:** author Plans from the server-owned Action Catalog, configure every Action input against its trusted schema, inspect mutable Draft previews and commit explicitly with revision fencing and stable idempotency keys.

- Add audited, revision-checked Desktop editing for Organization-owned Autonomy policies, profiles and bindings.

### Added


- **Desktop: connection to Kubron Server (Phase 6, ADR-0075).** A native HTTPS client with browser sign-in (OIDC with PKCE), the refresh credential in the OS keyring only, and views for Trigger Sources, the Kill Switch and Rollout. The server accepts Desktop Bearer access tokens when its OIDC API audience, token mode, client allowlist and scopes are configured; mutations use required Idempotency-Key headers and revision fencing. The Server view reads Organization-owned Policies, Profiles, Bindings, Budget rules and Time Window rules, and supports audited create/update/deactivate operations for Policies, Profiles and Bindings with revision checks; no local policy evaluation or configuration copy is introduced.

- **Team-owned Runs and configuration visibility (ADR-0079).** Active Team members can list and inspect Runs/Steps and read Team-owned Autonomy policy configuration; the server resolves owner scopes from live membership and binds pagination cursors to the caller's current scope set. Organization Admin does not inherit Team visibility. Team members can inspect Team-owned Cluster KillSwitch/Rollout state, while Team Admin is required to change it; Organization-owned behavior remains unchanged. Desktop shows the persisted owner scope. Technical-principal Grants and Cross-Team Delegation remain independently enforced by the execution authorization pipeline.


### Security

- **Helm proxy trust default:** the chart now defaults `kubron.trustProxy` to `true`, so TLS-terminating external proxies work without a per-install override. This trusts `X-Forwarded-Proto`; deployments must restrict direct access to the Pod/Service to the trusted proxy (for example with `networkPolicy.ingress.from`). Set `kubron.trustProxy: false` when that network boundary is not in place (ADR-0078).
- **Immutable evidence is protected against TRUNCATE and silent edits (PostgreSQL, migrations 0032 and 0033):** `TRUNCATE` bypassed the row-level triggers that guard the Organization revision fence and the immutable evidence tables. Migration 0032 adds a statement-level fence that advances every Organization revision (and rejects `TRUNCATE` of the fence table), and migration 0033 rejects `TRUNCATE` on 14 evidence tables (Plans, approvals, idempotency keys, TargetSnapshots, Critical Audit, autonomy revisions, the audit log and the durable Run Engine tables), makes `autonomy_revisions`, `plan_idempotency`, `plan_approval_idempotency` and `durable_run_commands` append-only, and freezes the identity of Runs, Steps, Attempts and reservations (a row can then disappear only through a referential cascade). Roll back in the order proposal 0035 → active 0034 → 0033 → 0032. The table owner can still disable triggers; this is outside the protected threat model.
- **Rollout Binding is checked over every Step of a Run:** a Run whose binding was removed from the selected Step but remained on a sibling Step is no longer treated as an ordinary Run; `TransitionStep` and `ReconcileInterrupted` re-validate the whole Step set under Run → Steps locks.
- **Durable Rollout Binding is immutable at the PostgreSQL boundary (migration 0034):** Run `rollout_scope`, `rollout_revision` and the creation-time `rollout_binding_required` marker, plus the complete Step `rollout_binding` and its marker, cannot be changed or removed by raw SQL UPDATE. State/CAS, lease, fencing, cancellation, Attempt and reconciliation snapshot updates remain permitted. New PostgreSQL replay regressions prove damaged `ReconcileInterrupted` and `UpdateOutcomeSummary` replays fail closed.
- **Stricter browser Origin check:** the web server now compares the scheme, host and port of `Origin` with the request (default ports are normalised) for RPC, `/api/session`, `/api/ws` and terminals. The request scheme comes from TLS or, only with `KUBRON_TRUST_PROXY=1` (and a listed peer when `KUBRON_TRUSTED_PROXIES` is set), from `X-Forwarded-Proto`; untrusted proxy headers are ignored. If TLS ends on a proxy, enable `KUBRON_TRUST_PROXY`, otherwise browser requests are rejected with `forbidden_origin` (ADR-0069).
- **Web session views no longer inherit root-only state:** a session view is now built from an explicit set of process-level dependencies instead of a copy of the whole core, so Desktop SSO state, the Run Engine, the file-root lock and the plan context are never shared with the root or other sessions. If a view cannot be created, sign-in over RPC answers `503 unavailable` instead of running on the shared instance (ADR-0070).

### Improved

- **Helm installation progress:** group created resources by kind, summarize readiness waits and repeated resource statuses, collect Pod/container states and related Kubernetes Warning Events after a readiness timeout, explain image-pull failures, and keep raw Helm output available on demand.

### Fixed

- **Helm installation diagnostics:** repeated readiness timeout messages are summarized instead of flooding the operation panel; the install dialog can expand the live log, scroll its content independently while keeping controls visible, and operation history separates the concise error summary from the raw error and Helm output.

### Added

- **Durable Run Engine runtime (Phase 4):** the web server (with PostgreSQL) and the desktop application now start background workers that drive existing Runs through the shared Engine with durable leases, fencing, Critical Audit before any dispatch and restart recovery. Workers belong to the process, not to a request, window or session, and replicas share leases in PostgreSQL. The execution allowlist is empty in this phase, so the workers stay idle and no Action can run; Kubernetes write Actions are not part of it.
- **Helm OCI index URLs:** Chart Catalog can now download chart packages from `oci://` URLs published in a traditional Helm `index.yaml`, including README and values, while reusing the existing OCI registry client and its network protections.

- **Single sign-on:** sign-in through standard OpenID Connect (Keycloak, Authentik, Microsoft Entra ID and any compatible IdP) in Web and Desktop, using Authorization Code + PKCE.
- **OIDC web sign-in:** the web server now supports browser OIDC login and callback, creates standard Kubron sessions, exposes SSO capabilities in `AuthStatus`, and can disable local password login.
- **SSO sign-in screen:** the web login page now offers the configured identity provider, supports SSO-only deployments, and displays localized, sanitized sign-in errors.
- **Desktop SSO:** the Wails app can sign in through the system browser with Authorization Code + PKCE and a one-time loopback callback; administrators configure the public OIDC client and group-to-role mapping in local settings.
- **SSO deployment:** added the OIDC setup guide for Keycloak, Authentik and Microsoft Entra ID, Helm `sso.*` values with Secret-backed client credentials, and Compose examples.

### Fixed

- **Log search highlighting:** searching container logs for text such as `lt`, `gt`, `amp` or `quot` damaged the displayed text: where the log contained `<`, `>` or `&`, the page showed the literal `&lt;`, `&gt;` or `&amp;` instead. Highlighting now works on the original text, so the log is shown exactly as it was written.
- **Slow request bodies:** the server waited without a time limit for the body of an RPC request, so a client that sent it a byte at a time could hold a connection indefinitely. The body must now arrive within 60 seconds, otherwise the server answers 408 and closes the connection. Running a method is not limited by this.
- **Requests stop when the session ends:** resource lists, the Helm chart catalog and the previews of Helm install and upgrade that a web session had started kept running after the session was closed, working on behalf of a user who had already signed out. They are now interrupted together with the session. Operations that change the cluster (install, upgrade, drain) are unchanged.
- **Auto-refresh interval is personal (ADR-0061):** in Web mode the interval was stored in one file shared by all users, and any signed-in user, even with the read-only role, could change it, for example to one second for everyone. The interval is now stored in your browser, like the theme and the language. Setting it to 0 now really turns auto-refresh off (it used to return to 10 seconds after a reload). The interval you saved before is reset to the default (10 seconds) once.
- **Session no longer drops on unrelated errors:** the interface used to treat any error whose text contained "authentication required" as a lost session, so a container registry or git error with the same words (for example, a wrong OCI registry password) could sign the user out. Lost sessions, rejected credentials and a missing Argo CD token are now recognized by a stable error code instead of the message text.

### Changed

- **Desktop settings file:** `config.json` now keeps only the last connected cluster and is written atomically, so a crash or two writes at once can no longer leave a damaged file. The `GetAppSettings` and `SaveAppSettings` API methods are removed.
- **Error codes for client decisions (ADR-0059):** backend errors that the interface reacts to carry a machine-readable code in both Web and Desktop. Error messages and their translations are unchanged.


## [1.3.0] - 2026-11-26

### Added

- **Incident investigation (Intelligence):** a new **Incidents** section answers "why is this Pod or Deployment not working" without changing the cluster. Open an investigation for a Pod, Deployment, ReplicaSet, StatefulSet, Job, CronJob, Ingress, HPA, Service, PVC or Node. Kubron reads the cluster read-only (Secrets are never read) and builds a structured report that separates **facts** (with source and time), **hypotheses** (with confidence and supporting/contradicting data), **recommendations** and **diagnostic steps**. The first rule set covers Pod Pending, CrashLoopBackOff, OOMKilled, container start errors, Deployment/ReplicaSet rollout problems, Ingress and HPA issues, and missing ConfigMap references. A hypothesis is never marked as the established cause on its own — only a person confirms it when marking the investigation outcome.
- **Dependency graph and map:** each investigation builds a dependency graph (Pod → ReplicaSet/Deployment, Service → Endpoints, Ingress → Service, Pod → PVC/PV/StorageClass/Node, HPA → workload, ConfigMap references) and shows it in the report as a compact chain from the affected resource to the root-cause candidate and as an interactive dependency map. Missing and unreadable objects are shown explicitly, so "not found" is never confused with "could not read".
- **Investigation history:** investigations are stored in Desktop and Web (server) with status and outcome. Kubernetes Events are snapshotted into the investigation (up to 200) and can be refreshed while it is open. Log evidence is stored as limited, redacted fragments (up to 200 lines / 32 KiB each, 10 fragments / 256 KiB per investigation) — only fragments referenced by a finding are saved automatically, the rest via **Save as evidence**. Fragments are redacted before storage (fail-closed), encrypted in the server storage, kept at most 15 days (default, configurable down to 1), and visible only with the new `diagnostics.logs` permission (administrators and operators by default). Settings: `KUBRON_INCIDENT_LOG_EVIDENCE` (off to disable), `KUBRON_INCIDENT_FRAGMENT_RETENTION_DAYS`, `KUBRON_INCIDENT_RETENTION_DAYS` (90 days default, up to 365), `KUBRON_INCIDENT_EXCLUDED_NAMESPACES`.
- **Metrics as evidence:** when the built-in Kubron metrics stack is installed and the user has access to it, investigations include metric signals (CPU throttling, memory against limits, restarts, node pressure; PVC usage, HPA at max replicas, unavailable Deployment replicas, Ingress 5xx ratio and latency) as additional evidence. Metrics are optional: without them the report is unchanged, and a hint appears only where metrics would make the diagnosis more precise.
- **Correlation and problems:** when an investigation is opened, Kubron checks the live cluster for a common cause of several failing workloads (shared node under pressure, shared storage class, shared missing dependency, shared root cause, shared symptom) and shows a "possible common source" block with confidence and the affected workloads. Investigations with a medium-or-higher confidence candidate are automatically attached to a **problem** — a group of investigations with the same common source. Problems can be attached to, detached from, merged and created manually (requires `operate`), and the correlation can be recomputed.
- **Feedback on rule quality:** the outcome dialog now lets you mark which hypotheses were rejected, which recommendations helped or did not help, and when the problem was resolved. Kubron computes deterministic statistics per rule from the last 200 closed investigations of the cluster (accuracy, median time to resolution, recurrence) and uses them to order recommendations and add "previously helped / did not help" marks. Nothing is sent anywhere automatically; administrators can manually export an anonymous aggregate file (rule codes, counters, medians — no resource names, namespaces or comments).
- **Upgrade Readiness (Lifecycle):** a new **Upgrade Readiness** section assesses whether a cluster is ready for a Kubernetes upgrade (read-only, no upgrade is ever started). The report covers deprecated/removed API versions in live objects, versions and state of key components, the upgrade path to the target version, and preparatory steps. Everything that could not be checked is explicitly marked "not checked" (with the reason) in the mandatory `coverage` section. Reports can be compared with previous ones, viewed in history (up to 50 per cluster, 180 days by default; `KUBRON_READINESS_KEEP_PER_CLUSTER`, `KUBRON_READINESS_MAX_AGE`) and exported as JSON or Markdown.
- **Configuration baseline and drift detection:** a new **Baselines** section lets you fix the normalized state of selected resources (Deployment, StatefulSet, DaemonSet, Service, Ingress, NetworkPolicy, ConfigMap) as an immutable version — always an explicit user action with a preview and a comment. A drift check (on demand, read-only) compares the live cluster with the active version and reports per resource: in sync, changed (with changed paths), missing, or not checked. Fields that change automatically (status, managedFields, HPA-managed replicas, controller annotations) are normalized out; sensitive values (ConfigMap data, literal env values) are stored only as keyed hashes, never in plain text. Exceptions with a comment and optional expiry can be added per path, type or namespace. Creating versions, switching the active version and editing exceptions require the new `baseline.manage` permission (administrators by default); viewing and running checks require `read`. Versions are immutable and kept (at least the latest 20); check results are kept 90 days by default (`KUBRON_BASELINE_RESULTS_RETENTION_DAYS`, `KUBRON_BASELINE_MIN_VERSIONS`).
- **New permissions:** `diagnostics.logs` (view saved log fragments in investigation history; administrators and operators by default) and `baseline.manage` (create and manage configuration baselines; administrators by default).

## [1.2.1] - 2026-11-10

### Added


- **Version and updates:** the current version is shown in the header. Kubron checks GitHub once a day for a newer release and, for administrators, shows a banner and a "Version and updates" dialog. It detects how it was installed and shows the matching steps: `helm upgrade` for the Helm chart, the new image tag for Kubernetes manifests, `docker pull` for containers, and a download link or `apt install` command for the desktop `.deb`, archive or macOS app. Kubron does not install updates itself.
- **Update check policy:** set `KUBRON_UPDATE_CHECK=off` (`kubron.updateCheck: false` in the Helm chart) to stop all update requests, for example in air-gapped networks. On Desktop, users can also turn the daily check off in the update dialog.

- **Debug containers:** the **Debug container** action on a Pod adds an ephemeral container to the running Pod and attaches a terminal to it, for images without a shell or debugging tools. Choose an image, a `general` or `restricted` profile and a target container. It needs the new `debug` permission (administrators by default) and `exec`, and the cluster account needs `patch` on `pods/ephemeralcontainers`. Debug containers are marked in the container list; Kubernetes cannot remove them, so each one stays in the Pod spec until the Pod is deleted.
- **Debug container settings:** `KUBRON_DISABLE_DEBUG` (`kubron.disableDebug` in the Helm chart) turns the feature off, and `KUBRON_DEBUG_IMAGES` (`kubron.debugImages`) limits the images that can be used. Turning off `KUBRON_DISABLE_EXEC` turns it off as well.
- **Report a problem (Desktop and Web):** a button in the header takes a screenshot of the window, lets you review it, describe the problem and send both by e-mail. On the desktop it works at once through the user's mail app (the screenshot is copied to the clipboard and saved as a file), or the mail server can be set in the dialog (the password is stored encrypted) or with `KUBRON_BUGREPORT_SMTP_*`; on the web server the administrator sets `KUBRON_BUGREPORT_SMTP_*` and the button appears once it is valid. Per-user and hourly limits apply, and each report is audited. See `docs/bug-report.md`.

### Fixed

- **Pod containers:** in the Environment tab, a variable that comes from a ConfigMap now shows its value, below the `ConfigMap → key` reference. If the ConfigMap can't be read, only the reference is shown, as before.

## [1.2.0] - 2026-11-08

### Added

- **Flux CD:** a GitOps section for clusters running Flux 2.3 or newer, next to Argo CD. See Kustomizations and HelmReleases with their state, revision, dependencies, managed resources and release history, plus sources, notifications and image automation (read-only), a dashboard and a source-to-resources chain. Reconcile, suspend, resume and delete (with a confirmation that shows the consequences) are available according to your permissions. There is no diff or rollback: roll back through Git.
- **Flux CD access:** the in-cluster ServiceAccount profiles do not include Flux rules; the deployment guide has a ready-made `rbac.extraRules` fragment for read, reconcile, suspend, resume and delete.

## [1.1.0] - 2026-11-07

### Added

- **Cloud cluster sign-in:** connect to AWS EKS with IAM access keys, temporary credentials or IAM Identity Center; to Azure AKS with device code, service-principal credentials or username/password; and to Google GKE with a service-account key or a Google account.
- **Google sign-in on Desktop:** configure a Google OAuth client in Settings and sign in to GKE through your browser.
- **Shared team sign-in:** team administrators can configure one identity-provider sign-in for a team cluster so that team members can use it without entering separate credentials.

### Changed

- **Cluster sign-in:** sign-in is handled through Kubron's sign-in flow. On Desktop, supported local Kubernetes credential plugins can be reviewed and approved before they run. In Web mode, unsupported plugins are not run on the server; Kubron explains how to obtain and provide a token manually.
- **Cluster dialogs:** identity-provider credentials are entered in the sign-in flow rather than in the cluster's connection settings.

### Fixed

- **Web sessions:** the last active cluster is now kept separately for each signed-in user, so activity in one session no longer changes the active cluster in another.
- **Kubernetes connections:** improved connection shutdown and reuse when clusters are switched, removed or signed out, avoiding delays and stale connections.
- **Code editor:** fixed loading of the editor and its workers in supported browser builds.

## [1.0.0] - 2026-11-03

### Security

- **Password hashing:** new passwords use Argon2id (v=19, 19 MiB, 2 iterations, 1 lane). Existing PBKDF2-HMAC-SHA256 hashes remain verifiable and are upgraded after a successful login; no forced password reset is required.
- **Roles:** the `user` role no longer has `secrets.read`. It could read Secret values, Helm release values/manifests
  and certificate expiry, which contradicts a read-only role. `operator` and `admin` keep the permission. The UI shows
  “no access” instead of hidden controls. **Behavior change:** grant the `operator` role to users who need these values.
- **Helm:** managing Helm repositories, OCI registries and the operation journal is now checked against the team
  of the **active cluster**. Before, `clusters.manage` was accepted from an admin of *any* team, so an admin of
  one team with a read-only role in another could change that team's repositories while its cluster was active.
  No new permission was introduced.
- **Port-forward proxy and terminals:** with `KUBRON_CLUSTER_ADDR_POLICY` enabled, the HTTP port-forward proxy
  (ADR-0017) and terminals open their connection to the API server through the address policy as well; a test
  forbids calling the stock SPDY/WebSocket dialers directly.
- **First-run setup:** the first administrator can no longer be created by whoever reaches the server first. In the
  service mode (PostgreSQL or a non-loopback listener) `SetupAdmin` requires a **setup token** (`KUBRON_SETUP_TOKEN`)
  while there are no users. **Upgrade:** a new mandatory step for new installations. The Helm chart creates the token in
  a Secret (or reads `setup.existingSecret`), and its `NOTES.txt` shows how to read it; the administrator can also be
  created with `kubectl exec -i deploy/<name> -- /kubron-server create-admin --username <name>` (the password goes on stdin or in
  `KUBRON_ADMIN_PASSWORD`, never as an argument).
  Installations that already have users are not affected. See `docs/deploy.md`.
- **Cluster addresses:** `KUBRON_CLUSTER_ADDR_POLICY` now defaults to `permissive` (it was `off`): API-server addresses
  in loopback, link-local and cloud-metadata ranges are rejected. **Upgrade:** a cluster whose API server is on such
  an address (for example kind on `127.0.0.1`) needs `KUBRON_CLUSTER_ADDR_ALLOW_CIDRS` (chart:
  `kubron.clusterAddrAllowCidrs`) or `KUBRON_CLUSTER_ADDR_POLICY=off`.
- **Cluster settings:** secrets inside a kubeconfig (tokens, client keys, passwords) are masked when a cluster is
  opened for editing; a secret is replaced only when a new value is entered.
- **Chart:** the egress NetworkPolicy to cluster API servers and identity providers excludes link-local and
  cloud-metadata addresses (`169.254.0.0/16`, `fd00:ec2::254/128`) by default; the setup token and the Host allowlist
  (`KUBRON_ALLOWED_HOSTS`, taken from `ingress.hosts` and `*.pf.<baseDomain>`) are set by the chart.
- **Supply chain:** the server image and the chart are signed with cosign (keyless) and carry GitHub attestations of
  provenance and SBOM; Trivy blocks publishing an image with a fixable HIGH/CRITICAL vulnerability. How to verify:
  `docs/deploy.md`, "Image and chart verification".

### Fixed

- **Web mode:** `OpenArgoUI` was still on the denied-method list, so Argo CD could not be opened from the browser; it is now
  allowed and returns the proxy stream address (or the published Argo CD address from the cluster settings).
- **Helm with several replicas:** the repository index and OCI tag caches live in each replica's `emptyDir`; a
  repository added on one replica is now fetched on first use on the others (the list and update checks fill the cache
  in the background). Cache file names include a hash of the URL, so a repository re-added under the same name with
  another address does not pick up a stale cache.

### Added

- **Release:** SBOMs for the image (SPDX), the chart and the desktop build (CycloneDX) are attached to the GitHub Release
  and listed in `SHA256SUMS.txt`; `docs/releasing.md` now covers the server side (image, chart, signatures), the
  pre-tag checklist, the single version number and rollback (`helm rollback`, migration policy).
- **CI:** `deps-audit` job (`npm audit --omit=dev --audit-level=high`, osv-scanner), Trivy reports for the image and the
  rendered chart, a weekly scan of the latest published image (issue with the `security` label), exceptions only in
  `.trivyignore` / `osv-scanner.toml` with a reason and an expiry (checked by `scripts/check-ignores.py`); Dependabot
  also covers `pkg/ext`, `docs-site`, Docker and weekly GitHub Actions updates.
- **Chart:** `setup.existingSecret` / `setup.tokenKey` (generated and kept across upgrades when not set),
  `kubron.allowedHosts`, `kubron.clusterAddrPolicy`, `kubron.clusterAddrAllowCidrs`, `rbac.profile`
  (`readonly` | `operator` | `custom`) and `networkPolicy.egress.{clusterApi,idp}` with configurable CIDRs and ports.
- **Chart:** `portForward` values (`baseDomain`, `scheme`, `idleTimeout`, `maxDuration`) set the `KUBRON_PF_*` variables and add the
  `*.pf.<baseDomain>` rule to the Ingress; without a domain port-forward stays off in the service mode.
- **High availability:** the Helm chart now defaults to two replicas (PodDisruptionBudget, spreading across nodes,
  `kubron.drainDelay`, optional `secrets.keys.dbListenUrl`, `kubron.auditRetention`); the "several replicas are not
  supported" warning is gone. New CI job `e2e-ha` runs two replicas on one PostgreSQL: login on one replica and a request
  on the other, session end and login lockouts across replicas, 50 sessions, and killing a replica during a session.
- **Network policy:** the `oidc-password` identity provider address (issuer and the `token_endpoint` from its answer)
  follows `KUBRON_CLUSTER_ADDR_POLICY` as well.
- **Decision log:** `docs/decisions/` records the decisions taken without a separate discussion, who took them and
  how to revert.
- **Tests:** Helm through the PostgreSQL store end to end, and `kubron-server rekey` re-encrypting the Helm secrets.
- **Operations:** structured JSON logging (`log/slog`) in `kubron-server` with a secret redactor (passwords,
  tokens, `Authorization` headers, URL credentials, encryption key, database passwords), a per-request
  `request_id` (`X-Request-Id` header), `KUBRON_LOG_LEVEL` and `KUBRON_LOG_FORMAT`. `KUBRON_AUDIT_STDOUT=1`
  mirrors every audit record to stdout as a JSON line (`"type":"audit"`) for an external collector. See
  `docs/logging.md`.
- **Operations:** `docs/backup.md` (order of backup, restore, key rotation and `rekey`) and a CI job
  `restore-check` (`scripts/restore-check.sh`: data → `pg_dump` → empty database → same key reads the secret;
  a wrong key gives a clear error). The server now checks at startup that `KUBRON_SECRET_KEY` reads the
  encrypted data in the database and refuses to start otherwise; `KUBRON_ALLOW_KEY_MISMATCH=1` starts it
  without access to cluster secrets.
- **Port-forward:** with several replicas a stream carries its owner in the id (one DNS label); a request to a stream of
  another replica gets `421` before the one-time ticket is spent, and `GetPortForwardURL`/`StopPortForward` answer
  `409 stream_elsewhere` (the UI retries). See ADR-0017, section 7.

### Changed

- **Docs:** README, the roadmap and `docs/archive/tickets/stage-1.md` no longer describe the image as unpublished, the server as
  single-replica or `SetupAdmin` as open; stale "PR n" and branch notes were removed from `docs/ha.md` and
  `docs/ha-sessions.md`; `docs/archive/tickets/stage-4-5.md` records the status of stages 4-6 and what is still open.
- **Release:** `publish.yml` is called by `release.yml` after CI instead of reacting to the tag on its own, so SBOMs reach the
  immutable GitHub Release and the image is never published from an untested commit. A published image or chart version is
  never overwritten. `Chart.yaml` holds `0.0.0-dev` placeholders; the version comes from the tag.

## [0.6.0] - 2026-11-01

### Added

- **Argo CD:** published address in cluster settings (`argoUrl`, migration `0007`). If set, `OpenArgoUI` opens it
  (`mode=external`) and does not create a port-forward or a proxy stream; works even with
  `KUBRON_DISABLE_PORT_FORWARD`. Only `http(s)` addresses without credentials, query or fragment are accepted.
- **Terminals:** separate `nodeshell` permission for the node shell (admin only by default), flags
  `KUBRON_DISABLE_EXEC`, `KUBRON_DISABLE_NODE_SHELL`, `KUBRON_DISABLE_PORT_FORWARD` (reflected in
  `GetCapabilities`), `KUBRON_TERMINAL_MAX_DURATION` / `KUBRON_TERMINAL_IDLE_TIMEOUT`, audit of terminal
  start and end, and a per-frame owner check on the terminal WebSocket.
- **Operations:** `/readyz` checks the database (when PostgreSQL is used) and answers `503` while the replica
  is draining; the Helm chart uses it for `readinessProbe` (`/healthz` stays for liveness and startup).

- **Operations:** Prometheus metrics on a separate port (`KUBRON_METRICS_LISTEN`, off by default): RPC
  requests, errors and latency by method, sessions, WebSocket connections, terminals, log streams,
  port-forwards, cluster health states, health-check leader, login lockouts and `429`, DB pool, build info.
  No user, team or cluster names in labels. The chart adds a separate metrics Service (not reachable through
  the Ingress), an optional `ServiceMonitor` and a NetworkPolicy rule for the monitoring namespace.
  See `docs/metrics.md`.

## [0.5.0] - 2026-11-01

### Added

- **Repository:** OpenSSF Scorecard workflow (`scorecard.yml`, results in Code scanning) and
  `.github/CODEOWNERS`.
- **Release:** `publish.yml` publishes the kubron-server image (`ghcr.io/24dso-lab/kubron`) and the Helm
  chart (`oci://ghcr.io/24dso-lab/charts/kubron`) for `vX.Y.Z` tags, with build provenance for the image.
  A manual run is a dry run unless `push` is ticked.
- **HA:** with `KUBRON_DATABASE_URL` web sessions and users live in PostgreSQL and are shared by all
  `kubron-server` replicas: a cookie issued by one replica works on any other, a user created or changed on
  one replica is visible on the rest within ~2 s, and a DB outage of up to 30 s is served from cache without
  logging anyone out (then `503` with `Retry-After`). See `docs/ha-sessions.md`.
- **HA:** replica identity (`KUBRON_REPLICA_ID` / `--replica-id`) and graceful shutdown: on SIGTERM the replica
  drains (`/readyz` reports not ready, `503` for new WebSocket and terminal connections, `KUBRON_DRAIN_DELAY`
  pause), then closes event and terminal sockets with code `1012` (Service Restart); the web client reconnects
  quickly and restores its subscriptions. See `docs/ha.md`.
- **HA:** changes propagate between replicas over PostgreSQL `LISTEN/NOTIFY` (logout, password change, access
  changes, cluster health); a direct connection for the listener can be set with `KUBRON_DB_LISTEN_URL`
  (pgbouncer in transaction mode does not support `LISTEN`). Missed messages are repaired by a full resync.
- **Web mode:** HTTP port-forward proxy (ADR-0017, `docs/adr/0017-http-port-forward-web.md`): each stream gets
  its own origin `{id}.pf.<base-domain>` (`KUBRON_PF_BASE_DOMAIN`; needs a DNS wildcard and certificate), a
  one-time ticket, a host-only cookie and idle/max duration limits; `portforward.start/stop` are audited. The
  UI opens the URL returned by the backend (`portForwardMode`: `local` / `proxy` / `off`); in proxy mode the
  local-port field is hidden. Port-forward can be disabled with `KUBRON_DISABLE_PORT_FORWARD`.
- **Helm:** repositories, OCI registries and the operations journal are stored in PostgreSQL per team in
  service mode (desktop and single-user mode keep the files) with registry passwords encrypted (secretbox,
  AAD) and covered by `kubron-server rekey`; Helm now also works for clusters stored in the database (no
  kubeconfig file is written). See `docs/deploy.md`, section "Helm: состояние и доступ к сети".

### Changed

- **Docs:** refreshed README (logo, badges, `.deb` download, links to the user guides, server mode section,
  roadmap with statuses, screenshots of the overview, pods, YAML editor and GitOps); fixed the local
  web-server build steps. Added a social preview image (`docs/images/kubron-banner.png`).
- **Docs:** README no longer names third-party products or describes paid features; the GitOps wording is
  tool-neutral and the comparison table was replaced with a short "Why Kubron" list.
- **Deploy:** the Helm chart now defaults to `image.repository: ghcr.io/24dso-lab/kubron` (it still pointed
  to the previous account).
- **Deploy:** the chart still defaults to `replicaCount: 1` and warns above it; the server itself now
  supports several replicas (see the HA entries above).

### Security

- **Helm (SSRF):** Helm HTTP and OCI traffic goes through an address policy (`KUBRON_HELM_ADDR_POLICY`,
  `strict` by default; exceptions via `KUBRON_HELM_ALLOW_CIDRS`): loopback, link-local and cloud metadata
  addresses are always blocked, redirects are re-checked, and a blocked address looks to the user like a
  connection refused. OCI registry passwords are passed to the registry host from memory and are no longer
  written to `registry-config.json` in service mode.
- **Clusters:** optional address policy for the cluster API server taken from a user kubeconfig
  (`KUBRON_CLUSTER_ADDR_POLICY`, off by default; `KUBRON_CLUSTER_ADDR_ALLOW_CIDRS`): the address is checked on
  add and on every connect, and all REST, discovery, informer, Helm, terminal and port-forward connections go
  through the policy dialer; `proxy-url` is rejected while the policy is on.

## [0.4.0] - 2026-10-31

### Added

- **Deploy:** `Dockerfile` for kubron-server (distroless, non-root, read-only rootfs) and the Helm chart
  `deploy/helm/kubron` (Deployment, Service, Ingress, NetworkPolicy, PodDisruptionBudget, optional
  read-only RBAC for in-cluster mode). Guide: `docs/deploy.md`. Single replica only until HA.

### Security

- **HTTP:** `kubron-server` now sends `Content-Security-Policy` (scripts `'self'`, no `unsafe-inline`/`unsafe-eval`),
  `Strict-Transport-Security` (secure non-loopback requests only), `Permissions-Policy`, COOP and CORP.
  `KUBRON_CSP_REPORT_ONLY=1` switches the policy to report-only. See `docs/http-security.md`.
- **Rate limit:** the client address behind a proxy is read from the right of `X-Forwarded-For`
  (`KUBRON_TRUSTED_PROXY_HOPS`, `KUBRON_TRUSTED_PROXIES`); IPv6 is keyed by /64; a flood of unique logins or
  addresses no longer wipes active lockouts; `ChangePassword` guessing is limited; anonymous RPC calls get a
  per-address token bucket (`429` with `Retry-After`).
## [0.3.0] - 2026-10-29

### Added

- **Helm:** Chart upgrade preview now includes the new chart's notes and a diff of old vs new chart default values.

### Fixed

- Helm: fixed issues #37 and #38.

## [0.2.0] - 2026-10-29

### Added

- Helm: upgrade a release to another chart version ("Chart version" tab). Choose the repository
  and version, keep or edit the current values, preview the manifest diff, then apply with live
  progress and cancel. Downgrades and deprecated versions are flagged. The preview also shows the
  new chart's notes and a diff of the old and new chart default values.
- Helm: audit-log labels for install, upgrade, rollback, uninstall and preview actions.
- Multilingual UI (English base + Russian) on vue-i18n v11: language switcher


### Fixed

- Helm: the "Edit values" tab showed a raw translation key instead of its title.
- Helm: the "Add" button on the repositories page showed a stray "≥" instead of "+".
- Helm: repository badges (`oci`, `auth`, `no TLS verify`) and `deprecated` in the catalog are now translated.
- Helm: the "release changed" warning and the empty operations list showed literal `{{ ... }}`
  placeholders; untranslated Russian strings in the Helm section.
- Helm: OCI chart versions with build metadata (`1.0.0+build`) were listed with `_` and could not
  be selected.
- Docs: the 0.1.0 notes said cancel is available for rollback and uninstall; it is available for
  install and upgrade only (the Helm SDK takes no context for the other two).
- Web mode: idle sessions are now cleaned up in the background; per-user resource limits are
  configurable in the server config; a Helm operation is bound to its owner session (only the
  owner can cancel it).

## [0.1.0] - 2026-10-28

First public release.

### Added

- Desktop app (Wails + Go + Vue) with multi-cluster management and namespace scoping.
- Cluster dashboard: health, capacity, problem pods, recent changes, expiring certificates.
- Resource browser for built-in Kubernetes types and CRDs, with a Monaco YAML editor.
- Pod tools: logs, exec, port forwarding. Deployment scale, restart and rollback.
  Node cordon, drain and shell.
- Optional metrics stack (Prometheus, kube-state-metrics, node-exporter) with charts.
- Helm: releases, history and diff, rollback, chart catalog (including OCI registries),
  install with dry-run, upgrade, update indicator. Live progress with cancel for install,
  upgrade, rollback and uninstall, an operations journal view, Secret and ConfigMap
  release storage.
- Argo CD: applications, ApplicationSets, projects, sync and other actions, diff, graph.
- Local users with `admin` / `operator` / `user` roles, audit log with rotation and client
  address, auto-logout on inactivity.
- Public extension API (`pkg/ext`) for external modules.
- Web mode (`cmd/kubron-server`): several concurrent sessions, per-session
  cluster managers with per-user resource limits, idle informers released after a TTL.

[Unreleased]: https://github.com/24DSO-lab/kubron/compare/v1.3.0...HEAD
[1.3.0]: https://github.com/24DSO-lab/kubron/compare/v1.2.1...v1.3.0
[1.2.1]: https://github.com/24DSO-lab/kubron/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/24DSO-lab/kubron/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/24DSO-lab/kubron/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/24DSO-lab/kubron/compare/v0.6.0...v1.0.0
[0.6.0]: https://github.com/24DSO-lab/kubron/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/24DSO-lab/kubron/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/24DSO-lab/kubron/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/24DSO-lab/kubron/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/24DSO-lab/kubron/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/24DSO-lab/kubron/releases/tag/v0.1.0
