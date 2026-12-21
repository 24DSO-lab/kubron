# Kubron live demo

This scenario automatically deploys the real Kubron Web application into an isolated Kubernetes playground.

**[Open Kubron Web]({{TRAFFIC_HOST1_8080}})**

Wait until the setup script finishes in the terminal. It prints unique credentials for the organization administrator and two sample team members. The sample members must change their password on first login.

## What is running

- A real two-node Kubernetes cluster.
- Kubron Web with PostgreSQL-backed storage.
- Two sample teams: Platform and Development.
- Sample members with admin, operator, and read-only team roles.
- The Killercoda cluster registered in the Platform team using Kubron's in-cluster ServiceAccount.
- A small two-replica Nginx workload in the demo namespace for exploring deployments, pods, and services.

The Kubron ServiceAccount is readonly: the demo can inspect cluster resources, but cannot read Kubernetes Secrets or change workloads. Exec, node shell, debug containers, and Kubron port-forward are disabled.

## Important security notice

This is a disposable public demo. Killercoda traffic URLs are not password-protected, and anyone who obtains the URL can access the environment's terminal as root. Never enter real credentials or production data.

The free session lasts up to one hour. The cluster, database, accounts, and all demo data are deleted when the session ends.
