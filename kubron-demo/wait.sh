#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail

WORK=/tmp/kubron-demo
while [ ! -f "$WORK/done" ]; do
  sleep 2
done

status="$(cat "$WORK/exit-code")"
if [ "$status" != "0" ]; then
  echo
  echo "Kubron and Argo CD demo setup failed. Recent setup output:"
  tail -n 160 "$WORK/setup.log" 2>/dev/null || true
  exit 1
fi

echo
echo "============================================================"
echo "Kubron and Argo CD are ready."
echo "Open both web interfaces using the links in the scenario."
echo "All demo login credentials are listed in the scenario intro."
echo "============================================================"
echo
echo "Useful checks:"
echo "  kubectl get pods -n kubron"
echo "  kubectl get pods -n argocd"
echo "  kubectl get pods -n argocd-demo"
echo "  kubectl get nodes"
