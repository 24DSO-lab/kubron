# What is Kubron

Kubron is a fast, private, open-source **Kubernetes Operations Workspace** for desktop and web. It puts the everyday work of a Kubernetes operator in one place: see what is wrong with a cluster, understand what changed, and act on it, without juggling `kubectl`, a Helm CLI, a GitOps UI and a pile of terminals.

It is written in **Go** and uses [Wails](https://wails.io) with a **Vue 3** interface. The Desktop edition is a compact native application on top of the webview that is already part of your operating system (WebView2 on Windows, WebKit on macOS and Linux). It connects to your clusters directly from your machine with the kubeconfig you already have. There is no Kubron cloud in between.

![Kubron cluster overview](https://raw.githubusercontent.com/24DSO-lab/kubron/master/docs/images/screenshots/overview.png)

## Two editions

| | **Desktop** | **Web** (self-hosted) |
|---|---|---|
| What it is | A native app for Windows, Linux and macOS | The same interface served over HTTP for a team |
| Who uses it | One person on their own machine | Several people through a browser |
| Accounts | Local administrator and optional OIDC identities | Local users, roles and teams stored in PostgreSQL; OIDC identities can sign in too |
| Where kubeconfigs live | On your machine, readable only by you | In PostgreSQL, encrypted with your key |
| Who runs it | You, nothing to deploy | Your team operates the server. Kubron is not a hosted SaaS |
| Needs | Nothing besides the app | PostgreSQL 14+, a TLS reverse proxy, an encryption key |
| Guide | [Desktop edition](/guide/desktop) | [Web edition](/guide/web) · [Local quick start](/server/quick-start) · [Production deployment](/server/deploy) |

Most people should start with Desktop. Web is for teams that want one shared, access-controlled entry point to their clusters.

## Who it is for

- **Platform and DevOps engineers** who work with several clusters and environments every day.
- **Developers** who need to read logs, check a rollout or open a shell without learning every `kubectl` flag.
- **Teams on restricted RBAC**, where cluster-wide `list` is not allowed and many tools stop working.
- **Organizations** that care where credentials go and want to verify what they install.

## Why Kubron

### Lightweight and native
The Desktop edition is a single Go binary that uses the system webview, not a bundled browser engine; the Web edition is a separate server binary, `kubron-server`. Both start quickly and stay out of the way of the tools they manage.

### Private by default
Kubron does not collect product telemetry and does not send information about your clusters to third-party analytics services. There is no mandatory account, and in desktop mode your kubeconfig never leaves your machine. The update check goes to GitHub once a day and can be turned off ([details](/features/updates)); a problem report is sent only when you ask for it ([details](/features/bug-reports)). Kubron's data directory is private to your user account.

### Built to avoid mistakes
Name, colour and tag every cluster (`dev`, `test`, `stage`, `prod`) so production never looks like staging. Edit YAML with a diff you must review before saving. Run bulk actions where one failure does not stop the rest, and see partial permission errors instead of an empty list.

### Works with restricted access
Namespace scoping does not require cluster-wide `list`. If you can only see two namespaces, Kubron shows those two and tells you what it could not read.

### Cluster sign-in built in
Kubron recognizes the credential type in your kubeconfig and guides you through sign-in: tokens and certificates, OIDC (password, browser and device code), Azure AKS, AWS EKS and Google GKE. On the Web edition the server never runs commands from an uploaded kubeconfig. See [Connecting to Kubernetes](/features/cluster-auth).

### Helm and GitOps built in
Install, upgrade, diff and roll back Helm releases, and work with Argo CD and Flux CD, all without installing plugins or extra components in the cluster for the UI.

### Live, not stale
Shared informers keep lists and the dashboard current without hammering the API server with polling.

### Verifiable supply chain
Release files ship with checksums and build provenance. Server images and the Helm chart are signed with cosign and carry provenance and SBOM attestations, so you can check what you run before you run it. See [Verify your download](/guide/installation#verify-your-download).

### Open source, in your language
Apache-2.0 licensed, with a public `pkg/ext` API for extensions. The interface is available in English, Русский and 中文 and follows your system language by default.

## What you can do

| Area | Highlights |
|---|---|
| [Clusters](/features/multi-cluster) | Many clusters in one window, namespace scoping, environment tags |
| [Dashboard](/features/dashboard) | Health, problem pods, hot pods, recent changes, expiring certificates |
| [Resources & YAML](/features/resources) | Built-in types and CRDs, detail panels, YAML editor with diff, bulk actions |
| Operations | Live logs, pod terminals, port forwarding, scale, restart, rollback, cordon and drain |
| [Helm](/features/helm) | Releases, history and diff, chart catalog with OCI, dry-run install and upgrade |
| [GitOps](/features/gitops) | Argo CD applications, sync and refresh, live-vs-desired diff, resource graph; Flux CD Kustomizations and HelmReleases, reconcile, suspend and resume |
| [Cluster authentication](/features/cluster-auth) | OIDC, AKS, EKS, GKE, exec plugins, personal or shared team sign-in |
| [Teams](/features/teams) | Web edition: team-owned clusters and per-team roles |
| [Security](/features/security) | Local users and roles, audit log, lockout, auto-logout |

## What to expect today

Kubron is honest about where it is:

- **Builds are not code-signed yet.** Windows SmartScreen and macOS Gatekeeper will ask you to confirm the first launch. The [Desktop guide](/guide/desktop) shows exactly how, and how to verify the files instead.
- **Kubron supports OIDC single sign-on.** Web and Desktop can authenticate users through an OpenID Connect provider such as Keycloak, Authentik or Microsoft Entra ID. Local password sign-in can remain enabled as a fallback. See [Single sign-on (OIDC)](/features/sso) for setup and usage.
- **GitOps covers Argo CD and Flux CD.** Flux has no diff or rollback in Kubron: roll back through Git. More tools and code-signed builds are on the roadmap.
- **Desktop builds target 64-bit systems:** Windows x64, Linux x64 and macOS (universal, Apple Silicon and Intel).
- **Web is self-hosted.** Read the [production requirements](/server/) before exposing it to users.

## Next steps

1. [Choose and install an edition](/guide/getting-started)
2. [Add your first cluster](/guide/first-cluster)
3. [Explore the features](/features/)
