#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail

WORK=/tmp/kubron-demo

printf '\n%s\n' "Preparing your Kubron demo environment..."
printf '%s\n' "This usually takes a few minutes. The web link will be ready when setup is complete."

while [ ! -f "$WORK/done" ]; do
  sleep 2
done

status="$(cat "$WORK/exit-code")"
if [ "$status" != "0" ]; then
  printf '\n%s\n' "The demo environment could not be prepared."
  printf '%s\n' "Please restart the scenario and try again."
  printf '%s\n' "Setup diagnostics are available in $WORK/setup.log."
  exit 1
fi

printf '\n%s\n' "============================================================"
printf '%s\n' "Your Kubron demo is ready!"
printf '%s\n' "You can now open the Kubron link."
printf '%s\n' "Login details are available in the scenario introduction."
printf '%s\n' "============================================================"
