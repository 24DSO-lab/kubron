# Kubron live demo

This scenario deploys the real Kubron Web application, PostgreSQL, and Argo CD into an isolated Kubernetes playground.

Wait until setup completes in the terminal, then open the interfaces:

- **[Open Kubron Web]({{TRAFFIC_HOST1_8080}})**


## Demo login credentials

These credentials are fixed public demo credentials. They work only inside this disposable scenario. Do not use them anywhere else.

| Service | Username | Password |
| --- | --- | --- |
| Kubron organization administrator | `demo-admin` | `KubronDemoAdmin2026!` |
| Kubron Platform operator | `demo-operator` | `KubronDemoOperator2026!` |
| Kubron read-only team member | `demo-viewer` | `KubronDemoViewer2026!` |
| Argo CD administrator | `admin` | `KubronArgoCD2026!` |

The sample Kubron users may be asked to change their password on first login. The table above contains their initial passwords.

## What is running

- A real two-node Kubernetes cluster.
- Kubron Web with PostgreSQL-backed storage.
- Two sample teams: Platform and Development.
- Sample members with admin, operator, and read-only team roles.
- The Killercoda cluster registered in the Platform team using Kubron's in-cluster ServiceAccount.
- A small two-replica Nginx workload in the demo namespace for exploring deployments, pods, and services.
- Argo CD with the `guestbook` example application synced from the public `argoproj/argocd-example-apps` Git repository into the `argocd-demo` namespace.

Kubron's in-cluster ServiceAccount has cluster-admin permissions in this disposable playground. This is intentional: visitors can use Kubron to install and manage resource stacks, including its built-in Prometheus monitoring stack, and explore real cluster operations. Argo CD also has cluster-admin permissions so it can deploy the GitOps example. Pod Exec, node shell, and debug containers are enabled in this disposable playground so visitors can try Kubron's interactive diagnostics. Node shell runs a privileged helper Pod and provides host-level access; debug containers remain in the Pod spec until that Pod is deleted. Port-forward remains disabled in this scenario because Kubron Web requires wildcard DNS and TLS configuration (`KUBRON_PF_BASE_DOMAIN`) for its multi-user proxy mode; the Killercoda host port only exposes the Kubron UI. Never install this demo configuration or reuse its elevated service-account setup in a real or production cluster.

## Important security notice

This is a disposable public demo. The credentials above are intentionally public and must never be reused. Killercoda traffic URLs are not password-protected, and anyone who obtains the URL can access the environment's terminal as root. Never enter real credentials or production data.

The free session lasts up to one hour. The cluster, database, accounts, and all demo data are deleted when the session ends.
