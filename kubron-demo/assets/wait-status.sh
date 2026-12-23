#!/usr/bin/env bash
# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

set -Eeuo pipefail

WORK=/tmp/kubron-demo
frames='|/-\\'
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

  printf '\r  %s  %s...' "${frames:frame:1}" "$last_stage"
  frame=$(( (frame + 1) % 4 ))
  sleep 0.15
done

printf '\r\033[2K'

# The setup trap writes exit-code before creating done. Wait briefly for the
# status file as a safeguard against observing the completion marker first.
for _ in {1..20}; do
  [ -f "$WORK/exit-code" ] && break
  sleep 0.05
done

if [ ! -f "$WORK/exit-code" ]; then
  printf '\n%s\n' "The demo setup finished without an exit status."
  printf '%s\n' "Setup diagnostics are available in $WORK/setup.log."
  exit 1
fi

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
