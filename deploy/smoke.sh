#!/usr/bin/env bash
# Builds and starts the full stack, waits for the demo login journey to pass in
# the Chrome container, then removes everything it created.
set -euo pipefail
cd "$(dirname "$0")"

compose() {
  docker compose -p synthusers-smoke -f docker-compose.yml -f docker-compose.smoke.yml "$@"
}

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    compose ps -a || true
    compose logs --tail 50 synthusersd chrome || true
  fi
  compose down --volumes --rmi local >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT

compose up -d --build --wait
url="http://$(compose port synthusersd 8080)/api/browser"

deadline=$((SECONDS + 180))
while [ "$SECONDS" -lt "$deadline" ]; do
  # Empty until the first visit finishes, then "passed" or why it failed.
  result=$(curl -fsS --max-time 5 "$url" | jq -r '
    [.journeys.recent[]? | select(.name == "login-logout")][0] // empty
    | if .failed then .summary else "passed" end') || result=""
  if [ "$result" = passed ]; then
    echo "smoke: login-logout passed in Chrome"
    exit 0
  elif [ -n "$result" ]; then
    echo "smoke: $result" >&2
    exit 1
  fi
  sleep 3
done
echo "smoke: login-logout did not finish within 3 minutes" >&2
exit 1
