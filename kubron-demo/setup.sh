#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail
umask 077

WORK=/tmp/kubron-demo
mkdir -p "$WORK"
exec >> "$WORK/setup.log" 2>&1

stage() {
  printf '%s\n' "$1" > "$WORK/status"
}

stage "Preparing Kubernetes cluster"

finish() {
  local status=$?
  printf '%s\n' "$status" > "$WORK/exit-code"
  touch "$WORK/done"
}
trap finish EXIT

fail() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

for command in kubectl curl openssl python3 tar install date; do
  command -v "$command" >/dev/null 2>&1 || fail "Required command not found: $command"
done

for asset in postgres.yaml values.yaml workloads.yaml bootstrap.py argocd-application.yaml; do
  [ -s "$WORK/$asset" ] || fail "Killercoda asset is missing: $asset"
done

stage "Preparing Kubernetes cluster"
echo "Checking the Kubernetes playground..."
kubectl wait --for=condition=Ready nodes --all --timeout=180s
kubectl get nodes -o wide

stage "Preparing Helm"
if ! command -v helm >/dev/null 2>&1; then
  echo "Installing Helm..."
  HELM_VERSION=v3.17.3
  curl --connect-timeout 15 --max-time 180 -fsSLo "$WORK/helm.tar.gz" "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz"
  tar -xzf "$WORK/helm.tar.gz" -C "$WORK"
  install "$WORK/linux-amd64/helm" /usr/local/bin/helm
fi
helm version --short

stage "Preparing secure configuration"
echo "Preparing temporary PostgreSQL and Kubron encryption secrets..."
kubectl create namespace kubron --dry-run=client -o yaml | kubectl apply -f -

# Internal database and encryption secrets remain random and are not demo login credentials.
PG_PASSWORD="$(openssl rand -hex 24)"
SECRET_KEY="k1:$(openssl rand -base64 32 | tr -d '\n')"
printf '%s' "$PG_PASSWORD" > "$WORK/postgres-password"
printf '%s' "$SECRET_KEY" > "$WORK/secret-key"
printf 'postgres://kubron:%s@postgres.kubron.svc.cluster.local:5432/kubron?sslmode=disable' "$PG_PASSWORD" > "$WORK/database-url"
unset PG_PASSWORD SECRET_KEY

kubectl -n kubron create secret generic kubron-secrets \
  --from-file=KUBRON_SECRET_KEY="$WORK/secret-key" \
  --from-file=KUBRON_DATABASE_URL="$WORK/database-url" \
  --from-file=POSTGRES_PASSWORD="$WORK/postgres-password" \
  --dry-run=client -o yaml | kubectl apply -f -

stage "Starting PostgreSQL"
echo "Starting PostgreSQL..."
kubectl apply -f "$WORK/postgres.yaml"
kubectl rollout status deployment/postgres -n kubron --timeout=180s

stage "Installing Kubron"
echo "Installing Kubron Web..."
helm upgrade --install kubron oci://ghcr.io/24dso-lab/charts/kubron \
  --version 1.3.0 --namespace kubron --values "$WORK/values.yaml" \
  --wait --timeout 5m

# Full permissions are intentional in this disposable public playground: visitors
# should be able to install and manage Kubron resource stacks, including monitoring.
KUBRON_SA=system:serviceaccount:kubron:kubron
kubectl create clusterrolebinding kubron-demo-cluster-admin \
  --clusterrole=cluster-admin \
  --serviceaccount=kubron:kubron \
  --dry-run=client -o yaml | kubectl apply -f -

for permission in \
  "create namespaces" \
  "create clusterroles.rbac.authorization.k8s.io" \
  "create clusterrolebindings.rbac.authorization.k8s.io" \
  "create deployments.apps" \
  "get secrets"; do
  if ! kubectl auth can-i $permission --as="$KUBRON_SA" | grep -qx yes; then
    fail "Kubron ServiceAccount is missing expected demo permission: $permission"
  fi
done
if ! kubectl auth can-i delete deployments.apps --as="$KUBRON_SA" -n demo | grep -qx yes; then
  fail "Kubron ServiceAccount cannot manage demo Deployments"
fi

stage "Configuring Kubron"
echo "Creating the demo administrator..."
printf '%s' 'KubronDemoAdmin2026!' > "$WORK/admin-password"
kubectl exec -i -n kubron deployment/kubron -- \
  /kubron-server create-admin --username demo-admin < "$WORK/admin-password"

stage "Deploying sample workload"
echo "Deploying a sample workload for the cluster browser..."
kubectl apply -f "$WORK/workloads.yaml"
kubectl rollout status deployment/web -n demo --timeout=120s

stage "Installing Argo CD"
echo "Installing Argo CD..."
ARGOCD_VERSION=v3.5.12
kubectl create namespace argocd --dry-run=client -o yaml | kubectl apply -f -
kubectl apply --server-side --force-conflicts -n argocd \
  -f "https://raw.githubusercontent.com/argoproj/argo-cd/${ARGOCD_VERSION}/manifests/install.yaml"
kubectl wait --for=condition=Available deployments --all -n argocd --timeout=360s
kubectl rollout status statefulset/argocd-application-controller -n argocd --timeout=360s

stage "Configuring Argo CD"
echo "Configuring Argo CD for Kubron..."
curl --connect-timeout 15 --max-time 180 -fsSLo "$WORK/argocd" \
  "https://github.com/argoproj/argo-cd/releases/download/${ARGOCD_VERSION}/argocd-linux-amd64"
chmod 0755 "$WORK/argocd"

# The demo password is used only when a visitor creates an Argo CD API token
# from Kubron. Pass it as a flag: the CLI's interactive prompt can fail with
# EOF in Killercoda's non-interactive setup process.
ARGOCD_ADMIN_PASSWORD='KubronArgoCD2026!'
ARGOCD_HASH="$("$WORK/argocd" account bcrypt --password "$ARGOCD_ADMIN_PASSWORD")"
[ -n "$ARGOCD_HASH" ] || fail "Argo CD did not generate an admin password hash"
kubectl -n argocd patch configmap argocd-cmd-params-cm --type merge \
  -p '{"data":{"server.insecure":"true"}}'
kubectl -n argocd patch secret argocd-secret --type merge \
  -p "{\"stringData\":{\"admin.password\":\"$ARGOCD_HASH\",\"admin.passwordMtime\":\"$(date -u +%FT%T%Z)\"}}"
unset ARGOCD_HASH ARGOCD_ADMIN_PASSWORD
kubectl -n argocd delete secret argocd-initial-admin-secret --ignore-not-found
kubectl -n argocd rollout restart deployment/argocd-server
kubectl rollout status deployment/argocd-server -n argocd --timeout=180s

# Kubron discovers argocd-server and opens its own authenticated Kubernetes
# port-forward/proxy. Do not expose Argo CD on a separate Killercoda host port.
ARGOCD_ENDPOINTS="$(kubectl -n argocd get endpoints argocd-server \
  -o jsonpath='{.subsets[*].addresses[*].ip}')"
[ -n "$ARGOCD_ENDPOINTS" ] || fail "Argo CD service has no ready endpoints"
for permission in "get services" "list services" "get pods" "list pods" "create pods/portforward" "get configmaps"; do
  if ! kubectl auth can-i $permission --as="$KUBRON_SA" -n argocd | grep -qx yes; then
    fail "Kubron ServiceAccount cannot $permission in namespace argocd"
  fi
done

stage "Preparing GitOps example"
echo "Registering the GitOps guestbook example..."
kubectl apply -f "$WORK/argocd-application.yaml"
for attempt in $(seq 1 90); do
  if kubectl get deployment guestbook-ui -n argocd-demo >/dev/null 2>&1; then
    break
  fi
  sleep 2
done
kubectl rollout status deployment/guestbook-ui -n argocd-demo --timeout=240s

stage "Starting Kubron web access"
echo "Opening the Killercoda traffic ports..."
nohup kubectl port-forward --address 0.0.0.0 -n kubron service/kubron 8080:80 \
  > "$WORK/kubron-port-forward.log" 2>&1 < /dev/null &
echo "$!" > "$WORK/kubron-port-forward.pid"
kubron_ready=false
for attempt in $(seq 1 60); do
  if curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
    kubron_ready=true
    break
  fi
  sleep 2
done
[ "$kubron_ready" = true ] || { cat "$WORK/kubron-port-forward.log" >&2; fail "Kubron HTTP endpoint did not become ready"; }

stage "Finishing Kubron configuration"
echo "Creating sample teams, users, and registering the live cluster..."
python3 "$WORK/bootstrap.py" "$WORK/admin-password"
echo "Kubron and Argo CD demo are ready."
