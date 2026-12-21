#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail
umask 077

WORK=/tmp/kubron-demo
mkdir -p "$WORK"
exec > >(tee -a "$WORK/setup.log") 2>&1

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

for command in kubectl curl openssl python3 tar install; do
  command -v "$command" >/dev/null 2>&1 || fail "Required command not found: $command"
done

for asset in postgres.yaml values.yaml workloads.yaml bootstrap.py; do
  [ -s "$WORK/$asset" ] || fail "Killercoda asset is missing: $WORK/$asset"
done

echo "Checking the Kubernetes playground..."
kubectl wait --for=condition=Ready nodes --all --timeout=180s
kubectl get nodes -o wide

if ! command -v helm >/dev/null 2>&1; then
  echo "Installing Helm..."
  HELM_VERSION=v3.17.3
  curl --connect-timeout 15 --max-time 180 -fsSLo "$WORK/helm.tar.gz" "https://get.helm.sh/helm-${HELM_VERSION}-linux-amd64.tar.gz"
  tar -xzf "$WORK/helm.tar.gz" -C "$WORK"
  install "$WORK/linux-amd64/helm" /usr/local/bin/helm
fi
helm version --short

echo "Preparing the temporary PostgreSQL credentials..."
kubectl create namespace kubron --dry-run=client -o yaml | kubectl apply -f -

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

echo "Starting PostgreSQL..."
kubectl apply -f "$WORK/postgres.yaml"
kubectl rollout status deployment/postgres -n kubron --timeout=180s

echo "Installing Kubron Web and its readonly in-cluster identity..."
helm upgrade --install kubron oci://ghcr.io/24dso-lab/charts/kubron \
  --version 1.3.0 \
  --namespace kubron \
  --values "$WORK/values.yaml" \
  --wait \
  --timeout 5m

KUBRON_SA=system:serviceaccount:kubron:kubron
if kubectl auth can-i get secrets --as="$KUBRON_SA" -n kubron | grep -qx yes; then
  fail "Kubron ServiceAccount unexpectedly has permission to read Secrets"
fi
if kubectl auth can-i delete deployments --as="$KUBRON_SA" -n demo | grep -qx yes; then
  fail "Kubron ServiceAccount unexpectedly has permission to mutate Deployments"
fi

echo "Creating the per-session demo administrator..."
ADMIN_PASSWORD="$(openssl rand -hex 16)"
printf '%s' "$ADMIN_PASSWORD" > "$WORK/admin-password"
unset ADMIN_PASSWORD
kubectl exec -i -n kubron deployment/kubron -- \
  /kubron-server create-admin --username demo-admin < "$WORK/admin-password"
printf 'Username: demo-admin\nPassword: %s\n' "$(cat "$WORK/admin-password")" > "$WORK/credentials"

echo "Deploying a small sample workload for the cluster browser..."
kubectl apply -f "$WORK/workloads.yaml"
kubectl rollout status deployment/web -n demo --timeout=120s

echo "Opening the Killercoda traffic port..."
nohup kubectl port-forward --address 0.0.0.0 -n kubron service/kubron 8080:80 \
  > "$WORK/port-forward.log" 2>&1 < /dev/null &
echo "$!" > "$WORK/port-forward.pid"

ready=false
for attempt in $(seq 1 60); do
  if curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
    ready=true
    break
  fi
  if ! kill -0 "$(cat "$WORK/port-forward.pid")" 2>/dev/null; then
    cat "$WORK/port-forward.log" >&2
    fail "kubectl port-forward stopped unexpectedly"
  fi
  sleep 2
done
[ "$ready" = true ] || fail "Kubron HTTP endpoint did not become ready"

echo "Creating sample teams, users, and registering the live cluster..."
python3 "$WORK/bootstrap.py" "$WORK/admin-password" "$WORK/member-credentials"

echo "Kubron demo is ready."
