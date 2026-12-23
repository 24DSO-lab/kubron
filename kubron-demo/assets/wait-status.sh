#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail

WORK=/tmp/kubron-demo
frames='|/-\'
frame=0
last_stage="Preparing demo environment"

printf '\n%s\n' "Preparing your Kubron demo environment..."
printf '%s\n\n' "Please wait. This usually takes a few minutes."

while [ ! -f "$WORK/done" ]; do
  if [ -s "$WORK/status" ]; then
    current_stage="$(cat "$WORK/status")"
    if [ "$current_stage" != "$last_stage" ]; then
      last_stage="$current_stage"
      frame=0
    fi
  fi

  printf '\r  %s  %s...' "\${frames:frame:1}" "$last_stage"
  frame=$(( (frame + 1) % \${#frames} ))
  sleep 0.15
done

printf '\r\033[2K'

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
