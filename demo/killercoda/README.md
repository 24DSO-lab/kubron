# Kubron Killercoda demo

This directory contains a self-provisioning Killercoda scenario for the real Kubron Web service.

## Creator configuration

Connect the Kubron GitHub repository to a Killercoda Creator profile and select:

- Repository: 24DSO-lab/kubron
- Branch for testing: demo/killercoda-kubron
- Scenario path: demo/killercoda/kubron-demo

After the scenario is tested and this branch is merged, switch the Creator configuration to the target branch containing the merged files.

## What the scenario starts

- The real two-node kubeadm Kubernetes playground supplied by Killercoda.
- PostgreSQL 16, with an ephemeral emptyDir data directory.
- Kubron Web 1.3.0, using the published Helm chart.
- The in-cluster Kubron ServiceAccount with the chart's readonly RBAC profile.
- A PostgreSQL-backed organization with two teams and sample members with different team roles.
- The current Killercoda cluster registered in the Platform team.
- A small two-replica Nginx workload for exploring Kubernetes resources.
- A port-forward on port 8080, exposed by Killercoda's Traffic Port Accessor.

The demo deliberately uses one Kubron replica and small resource requests. PostgreSQL and all application data are temporary and disappear when the Killercoda environment is destroyed.

## Security model

This is a public, disposable demonstration, not a production deployment.

Killercoda warns that anyone who obtains the scenario's traffic URL can access the environment with root-level terminal access. Do not put production credentials, personal data, or reusable secrets in this environment.

The Kubron Kubernetes identity is restricted to readonly RBAC. It cannot read Kubernetes Secrets or mutate cluster resources. Kubron exec, node shell, debug containers, and its own port-forward feature are disabled. The Kubernetes API credentials are mounted only into the Kubron pod.

The generated administrator and sample member passwords are unique per session and printed in the foreground terminal. Sample member accounts must change their password at first login.

## Limits

Free Killercoda sessions last up to one hour. The scenario requires a free Killercoda account for each visitor. Image pulls and database migrations happen during startup, so the first page load is not instantaneous.
