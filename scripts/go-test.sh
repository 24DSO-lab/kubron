#!/usr/bin/env bash
# go test с аннотацией GitHub Actions при падении: имена тестов и сообщения видны на странице запуска
# и через API без скачивания лога. Аргументы передаются в go test.
# Использование: scripts/go-test.sh -race ./internal/...
set -uo pipefail

log=$(mktemp)
trap 'rm -f "$log"' EXIT

go test "$@" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}

if [ "$status" -ne 0 ] && [ -n "${GITHUB_ACTIONS:-}" ]; then
  summary=$(grep -E -A8 -e '^ *--- FAIL' -e '^panic:' -e '^FAIL' -e 'WARNING: DATA RACE' -e '_test\.go:[0-9]+:' "$log" |
    head -c 30000)
  # Переводы строк и % в командах workflow экранируются.
  summary=${summary//'%'/'%25'}
  summary=${summary//$'\r'/'%0D'}
  summary=${summary//$'\n'/'%0A'}
  echo "::error title=go test failed::${summary}"
fi
exit "$status"
