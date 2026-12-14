#!/usr/bin/env bash
set -u

project_name='nala-trace'
target_count=0
health_port=''
while IFS=$'\t' read -r candidate_project candidate_service candidate_port; do
  [[ -n "$candidate_project" ]] || continue
  candidate_project_lower=$(printf '%s' "$candidate_project" | tr '[:upper:]' '[:lower:]')
  candidate_service_lower=$(printf '%s' "$candidate_service" | tr '[:upper:]' '[:lower:]')
  if [[ "$candidate_project_lower" == "$project_name" && "$candidate_service_lower" == backend && "$candidate_port" =~ ^[0-9]{1,5}$ ]] && ((10#$candidate_port >= 1 && 10#$candidate_port <= 65535)); then
    target_count=$((target_count + 1))
    health_port=$candidate_port
  fi
done <<< "${NALA_JOB_WORKSPACE_SERVICES:-}"
if (( target_count != 1 )) || [[ -z "$health_port" ]]; then
  printf 'The loaded backend service for %s is missing or ambiguous.\n' "$project_name"
  exit 2
fi
health_url="http://127.0.0.1:$health_port"

if ! command -v curl >/dev/null 2>&1; then
  printf 'curl is required to check the loaded backend service.\n'
  exit 2
fi

status=$(curl --noproxy '*' --connect-timeout 2 --max-time 5 --silent --show-error --output /dev/null --write-out '%{http_code}' "$health_url/healthz" 2>/dev/null)
curl_status=$?
if (( curl_status != 0 )); then
  printf 'GET /healthz could not connect or timed out for %s.\n' "$project_name"
  exit 1
fi

if [[ "$status" =~ ^2[0-9][0-9]$ ]]; then
  printf 'GET /healthz returned HTTP %s for %s.\n' "$status" "$project_name"
  exit 0
fi

printf 'GET /healthz returned HTTP %s for %s.\n' "$status" "$project_name"
exit 1
