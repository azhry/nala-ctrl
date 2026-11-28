#!/usr/bin/env bash
set -u

project_name='nala-trace'
target_count=0
health_url=''

while IFS=$'\t' read -r candidate candidate_url; do
  [[ -n "$candidate" ]] || continue
  if [[ "${candidate,,}" == "$project_name" ]]; then
    target_count=$((target_count + 1))
    health_url=$candidate_url
  fi
done <<< "${NALA_JOB_HEALTH_TARGETS:-}"

if (( target_count != 1 )) || [[ -z "$health_url" ]]; then
  printf 'The loaded backend service for %s is missing or ambiguous.\n' "$project_name"
  exit 2
fi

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
