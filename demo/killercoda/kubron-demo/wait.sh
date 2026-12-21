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
  echo "Kubron demo setup failed. Recent setup output:"
  tail -n 120 "$WORK/setup.log" 2>/dev/null || true
  exit 1
fi

echo
echo "============================================================"
echo "Kubron is ready. Open the Kubron Web link in the scenario."
echo "============================================================"
echo
cat "$WORK/credentials"
echo
echo "Login with the credentials above. The password is unique to this session."
echo "The demo contains the Platform and Development teams and sample members."
echo
echo "Useful checks:"
echo "  kubectl get pods -n kubron"
echo "  kubectl get nodes"
