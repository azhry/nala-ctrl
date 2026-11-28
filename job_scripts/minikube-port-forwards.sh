#!/usr/bin/env bash
set -u

if ! command -v jq >/dev/null 2>&1; then
  printf 'jq is required to inspect saved kubectl port-forward definitions.\n'
  exit 2
fi
if [[ -z "${NALA_JOB_EXECUTABLE:-}" ]]; then
  printf 'Nala Ctrl process-safety helpers are unavailable.\n'
  exit 2
fi

job_executable=$NALA_JOB_EXECUTABLE
if command -v cygpath >/dev/null 2>&1; then
  job_executable=$(cygpath -u "$job_executable")
fi
if [[ -n "${NALA_JOB_FORWARD_DISCOVERY_ERRORS:-}" ]]; then
  while IFS= read -r issue; do
    [[ -n "$issue" ]] && printf '%s\n' "$issue"
  done <<< "$NALA_JOB_FORWARD_DISCOVERY_ERRORS"
  exit 2
fi

helper() {
  "$job_executable" internal job "$@"
}

saved_specs=${NALA_JOB_SAVED_FORWARD_SPECS:-[]}
live_forwards=${NALA_JOB_LIVE_FORWARD_RECORDS:-[]}
if ! jq -e 'type == "array"' >/dev/null 2>&1 <<< "$saved_specs" || ! jq -e 'type == "array"' >/dev/null 2>&1 <<< "$live_forwards"; then
  printf 'Saved port-forward state could not be read.\n'
  exit 2
fi

specs=$(jq -cn --argjson saved "$saved_specs" --argjson live "$live_forwards" '[ $saved[] , $live[].spec ] | unique_by(.id) | sort_by(.localPort)') || {
  printf 'Saved port-forward definitions could not be combined.\n'
  exit 2
}

conflict=$(jq -r 'group_by(.localPort)[] | select(length > 1) | .[0].localPort' <<< "$specs" | head -n 1)
if [[ -n "$conflict" ]]; then
  printf 'Local port %s has multiple saved port-forward mappings; no process was changed.\n' "$conflict"
  exit 2
fi

spec_count=$(jq 'length' <<< "$specs")
if (( spec_count == 0 )); then
  printf 'No eligible kubectl port-forwards are currently configured.\n'
  exit 0
fi

while IFS= read -r spec; do
  [[ -n "$spec" ]] || continue
  id=$(jq -r '.id' <<< "$spec")
  local_port=$(jq -r '.localPort' <<< "$spec")
  remote_port=$(jq -r '.remotePort' <<< "$spec")
  executable=$(jq -r '.executable' <<< "$spec")
  working_dir=$(jq -r '.workingDir' <<< "$spec")
  if command -v cygpath >/dev/null 2>&1; then
    executable=$(cygpath -u "$executable")
    working_dir=$(cygpath -u "$working_dir")
  fi
  matches=$(jq -c --arg id "$id" '[.[] | select(.spec.id == $id)]' <<< "$live_forwards")
  match_count=$(jq 'length' <<< "$matches")
  if (( match_count > 1 )); then
    printf 'Local port %s has multiple matching processes; no process was changed.\n' "$local_port"
    exit 2
  fi

  owner_json=$(helper kubectl-forward-owners "$local_port")
  helper_status=$?
  if (( helper_status != 0 )); then
    printf 'The owner of local port %s could not be inspected.\n' "$local_port"
    exit 2
  fi
  owner_count=$(jq 'length' <<< "$owner_json")
  if (( owner_count > 1 )); then
    printf 'Local port %s has multiple owners; no process was changed.\n' "$local_port"
    exit 2
  fi

  current_pid=''
  current_created=''
  if (( match_count == 1 )); then
    current_pid=$(jq -r '.[0].pid' <<< "$matches")
    current_created=$(jq -r '.[0].createTime' <<< "$matches")
    if (( owner_count == 1 )) && [[ "$(jq -r '.[0].pid' <<< "$owner_json")" != "$current_pid" ]]; then
      printf 'Local port %s belongs to another process and was left untouched.\n' "$local_port"
      exit 2
    fi
  elif (( owner_count > 0 )); then
    printf 'Local port %s belongs to another process and was left untouched.\n' "$local_port"
    exit 2
  fi

  if (( match_count == 1 && owner_count == 1 )); then
    request=$(jq -cn --argjson spec "$spec" --argjson pid "$current_pid" --argjson created "$current_created" '{spec:$spec,pid:$pid,createTime:$created}')
    helper kubectl-forward-ready <<< "$request"
    ready_status=$?
    if (( ready_status == 0 )); then
      printf 'Loopback port %s to remote port %s is healthy.\n' "$local_port" "$remote_port"
      encoded_spec=$(printf '%s' "$spec" | base64 | tr -d '\r\n')
      printf 'NALA_JOB_FORWARD_SPEC:%s\n' "$encoded_spec"
      continue
    fi
  fi

  if (( match_count == 1 )); then
    request=$(jq -cn --argjson spec "$spec" --argjson pid "$current_pid" --argjson created "$current_created" '{spec:$spec,pid:$pid,createTime:$created}')
    helper kubectl-forward-stop <<< "$request"
    stop_status=$?
    if (( stop_status != 0 )); then
      printf 'Local port %s was left untouched because its process identity changed or could not be verified.\n' "$local_port"
      exit 2
    fi
  fi

  port_released=0
  for _ in {1..50}; do
    helper kubectl-forward-port-free "$local_port"
    free_status=$?
    if (( free_status == 0 )); then
      port_released=1
      break
    elif (( free_status > 1 )); then
      printf 'Local port %s could not be safely inspected after stopping its forward.\n' "$local_port"
      exit 2
    fi
    sleep 0.1
  done
  if (( port_released == 0 )); then
    printf 'Local port %s is still occupied; no process was started.\n' "$local_port"
    exit 2
  fi

  args=()
  while IFS= read -r -d '' argument; do
    args+=("$argument")
  done < <(jq -j '.args[] | ., "\u0000"' <<< "$spec")
  if [[ ! -x "$executable" ]] || [[ ! -d "$working_dir" ]] || (( ${#args[@]} == 0 )); then
    printf 'The saved kubectl executable, arguments, or working directory are unavailable.\n'
    exit 2
  fi

  (cd "$working_dir" && MSYS2_ARG_CONV_EXCL='*' exec "$executable" "${args[@]}") >/dev/null 2>&1 &
  started_pid=''
  started_created=''
  ready=0
  for _ in {1..80}; do
    identity=$(helper kubectl-forward-find <<< "$spec")
    identity_status=$?
    if (( identity_status == 0 )); then
      started_pid=$(jq -r '.pid' <<< "$identity")
      started_created=$(jq -r '.createTime' <<< "$identity")
      ready_request=$(jq -cn --argjson spec "$spec" --argjson pid "$started_pid" --argjson created "$started_created" '{spec:$spec,pid:$pid,createTime:$created}')
      helper kubectl-forward-ready <<< "$ready_request"
      ready_status=$?
      if (( ready_status == 0 )); then
        ready=1
        break
      elif (( ready_status > 1 )); then
        break
      fi
    elif (( identity_status > 1 )); then
      break
    fi
    sleep 0.1
  done
  if (( ready == 0 )); then
    if [[ -n "$started_pid" && -n "$started_created" ]]; then
      stop_request=$(jq -cn --argjson spec "$spec" --argjson pid "$started_pid" --argjson created "$started_created" '{spec:$spec,pid:$pid,createTime:$created}')
      helper kubectl-forward-stop <<< "$stop_request" >/dev/null 2>&1
    fi
    printf 'The restarted forward on local port %s did not become healthy.\n' "$local_port"
    exit 2
  fi

  encoded_spec=$(printf '%s' "$spec" | base64 | tr -d '\r\n')
  printf 'NALA_JOB_FORWARD_SPEC:%s\n' "$encoded_spec"
  printf 'NALA_JOB_FORWARD_STARTED:%s:%s\n' "$id" "$started_pid"
  printf 'Restarted the port-forward on local port %s using its saved mapping.\n' "$local_port"
done < <(jq -c '.[]' <<< "$specs")

exit 0
