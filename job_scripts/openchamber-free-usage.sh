#!/usr/bin/env bash
set -u

for required in curl jq; do
  if ! command -v "$required" >/dev/null 2>&1; then
    printf '%s is required to run this OpenChamber job.\n' "$required"
    exit 2
  fi
done
temporary_dir=$(mktemp -d 2>/dev/null)
if [[ -z "$temporary_dir" || ! -d "$temporary_dir" ]]; then
  printf 'A private temporary folder could not be created.\n'
  exit 2
fi
chmod 700 "$temporary_dir" 2>/dev/null || true
trap 'rm -rf "$temporary_dir"' EXIT
response_file="$temporary_dir/response.json"
request_file="$temporary_dir/request.json"

urlencode() {
  local value=$1 character code index
  local LC_ALL=C
  local result=''
  for ((index = 0; index < ${#value}; index++)); do
    character=${value:index:1}
    case "$character" in
      [a-zA-Z0-9.~_-]) result+=$character ;;
      *) printf -v code '%%%02X' "'${character}"; result+=$code ;;
    esac
  done
  printf '%s' "$result"
}

windows_process_query() {
  local request=$1 encoded status
  if ! command -v powershell.exe >/dev/null 2>&1 || ! command -v iconv >/dev/null 2>&1 || ! command -v base64 >/dev/null 2>&1; then
    return 2
  fi
  encoded=$(printf '%s' "$windows_process_query_source" | iconv -f UTF-8 -t UTF-16LE | base64 | tr -d '\r\n') || return 2
  printf '%s' "$request" | MSYS2_ARG_CONV_EXCL='*' powershell.exe -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand "$encoded"
  status=$?
  return "$status"
}

windows_process_query_source=$(cat <<'POWERSHELL'
$ErrorActionPreference = 'Stop'
$request = ConvertFrom-Json ([Console]::In.ReadToEnd())
function Get-OpenChamberProcess($targetId) {
  $process = Get-CimInstance Win32_Process -Filter "ProcessId=$targetId"
  if ($null -eq $process -or [string]::IsNullOrWhiteSpace($process.ExecutablePath)) { return $null }
  $name = [IO.Path]::GetFileName($process.ExecutablePath)
  if ($name -ine 'OpenChamber.exe' -and $name -ine 'OpenChamber') { return $null }
  $created = [Management.ManagementDateTimeConverter]::ToDateTime($process.CreationDate).ToUniversalTime().ToUnixTimeMilliseconds()
  return [pscustomobject]@{ Pid=[int]$process.ProcessId; Created=[long]$created; Name=$name }
}
function Get-LoopbackListeners {
  $listeners = @()
  foreach ($connection in @(Get-NetTCPConnection -State Listen -ErrorAction Stop)) {
    $ip = $null
    if (-not [Net.IPAddress]::TryParse([string]$connection.LocalAddress, [ref]$ip) -or -not [Net.IPAddress]::IsLoopback($ip)) { continue }
    $process = Get-OpenChamberProcess ([int]$connection.OwningProcess)
    if ($null -eq $process) { continue }
    $address = if ($ip.AddressFamily -eq [Net.Sockets.AddressFamily]::InterNetworkV6) { "[$($ip.ToString())]:$($connection.LocalPort)" } else { "$($ip.ToString()):$($connection.LocalPort)" }
    $listeners += [pscustomobject]@{ pid=$process.Pid; created=$process.Created; address=$address }
  }
  return @($listeners | Sort-Object pid,address -Unique)
}
try {
  if ($request.action -eq 'list') {
    $listeners = @(Get-LoopbackListeners)
    ConvertTo-Json -InputObject $listeners -Compress -Depth 4
    exit 0
  }
  if ($request.action -eq 'guard') {
    $target = Get-OpenChamberProcess ([int]$request.pid)
    if ($null -eq $target -or $target.Created -ne [long]$request.created) { exit 1 }
    $split = [string]$request.address -split ':(?=[^:]+$)', 2
    if ($split.Count -ne 2) { exit 1 }
    $ipText = $split[0].Trim('[',']')
    $ip = [Net.IPAddress]::Parse($ipText)
    $port = [int]$split[1]
    if (-not [Net.IPAddress]::IsLoopback($ip) -or $port -lt 1 -or $port -gt 65535) { exit 1 }
    $matches = @(Get-NetTCPConnection -State Listen -LocalPort $port -ErrorAction Stop | Where-Object { $_.LocalAddress -eq $ipText })
    if ($matches.Count -eq 0 -or @($matches | Where-Object { [int]$_.OwningProcess -ne [int]$request.pid }).Count -gt 0) { exit 1 }
    if (@($matches | Where-Object { [int]$_.OwningProcess -eq [int]$request.pid }).Count -eq 0) { exit 1 }
    $target = Get-OpenChamberProcess ([int]$request.pid)
    if ($null -eq $target -or $target.Created -ne [long]$request.created) { exit 1 }
    '{"ok":true}'
    exit 0
  }
  exit 2
} catch {
  [Console]::Error.WriteLine('OpenChamber listener identity could not be verified.')
  exit 2
}
POWERSHELL
)

unix_openchamber_listeners() {
  local pid command address created
  command -v lsof >/dev/null 2>&1 || return 2
  while IFS=$'\t' read -r pid command address; do
    [[ "$pid" =~ ^[0-9]+$ && -n "$command" && -n "$address" ]] || continue
    [[ "${command##*/}" == 'OpenChamber' || "${command##*/}" == 'OpenChamber.exe' ]] || continue
    created=$(ps -p "$pid" -o lstart= 2>/dev/null | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
    [[ -n "$created" ]] || continue
    printf '%s\t%s\t%s\n' "$pid" "$created" "$address"
  done < <(lsof -nP -iTCP -sTCP:LISTEN -Fpcn 2>/dev/null | awk 'BEGIN{FS=""} /^p/{pid=substr($0,2)} /^c/{cmd=substr($0,2)} /^n/{name=substr($0,2); if(name ~ /^127\.0\.0\.1:/ || name ~ /^\[::1\]:/ || name ~ /^::1:/){sub(/ \(LISTEN\)$/, "", name); print pid "\t" cmd "\t" name}}')
}

list_openchamber_listeners() {
  if [[ "$OSTYPE" == msys* || "$OSTYPE" == cygwin* ]]; then
    local response status
    response=$(windows_process_query '{"action":"list"}')
    status=$?
    (( status == 0 )) || return "$status"
    jq -r '.[] | [.pid,.created,.address] | @tsv' <<< "$response"
  else
    unix_openchamber_listeners
  fi
}

guard_listener() {
  if [[ "$OSTYPE" == msys* || "$OSTYPE" == cygwin* ]]; then
    windows_process_query "$(jq -cn --arg pid "$target_pid" --arg created "$target_created" --arg address "$target_address" '{action:"guard",pid:$pid,created:$created,address:$address}')" | jq -e '.ok == true' >/dev/null 2>&1
    return $?
  fi
  local current output pid record name address expected_address port found=0
  port=${target_address##*:}
  expected_address=${target_address%:*}
  expected_address=${expected_address#[}
  expected_address=${expected_address%]}
  output=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -Fpn 2>/dev/null) || return 1
  pid=''
  while IFS= read -r record; do
    case "$record" in
      p*) pid=${record#p} ;;
      n*)
        name=${record#n}
        address=${name%:"$port"}
        address=${address#[}
        address=${address%]}
        if [[ "$address" == "$expected_address" ]]; then
          [[ "$pid" == "$target_pid" ]] || return 1
          found=1
        fi
        ;;
    esac
  done <<< "$output"
  (( found == 1 )) || return 1
  current=$(unix_openchamber_listeners | awk -F '\t' -v pid="$target_pid" -v created="$target_created" -v address="$target_address" '$1==pid && $2==created && $3==address {found++} END{print found+0}')
  [[ "$current" == 1 ]]
}

request_api() {
  local method=$1 path=$2 payload=${3:-} limit=${4:-16384} with_directory=${5:-yes}
  guard_listener || return 90
  local -a curl_args
  curl_args=(--noproxy '*' --proto '=http' --max-redirs 0 --connect-timeout 2 --max-time 90 --max-filesize "$limit" --silent --show-error --output "$response_file" --write-out '%{http_code}' -X "$method" -H 'Accept: application/json')
  if [[ "$with_directory" == yes ]]; then
    curl_args+=(-H "x-opencode-directory: $encoded_directory")
  fi
  if [[ -n "$payload" ]]; then
    printf '%s' "$payload" > "$request_file"
    curl_args+=(-H 'Content-Type: application/json' --data-binary "@$request_file")
  fi
  REQUEST_STATUS=$(curl "${curl_args[@]}" "http://$target_address$path" 2>/dev/null)
  REQUEST_CURL_STATUS=$?
  [[ "$REQUEST_CURL_STATUS" == 0 ]]
}

same_path() {
  local left=${1//\\//} right=${2//\\//}
  if [[ "$OSTYPE" == msys* || "$OSTYPE" == cygwin* ]]; then
    left=$(printf '%s' "$left" | tr '[:upper:]' '[:lower:]')
    right=$(printf '%s' "$right" | tr '[:upper:]' '[:lower:]')
  fi
  [[ "${left%/}" == "${right%/}" ]]
}

target_pid=''
target_created=''
target_address=''
target_count=0
selected_target=''
listeners=$(list_openchamber_listeners)
listener_status=$?
if (( listener_status != 0 )); then
  printf 'OpenChamber loopback listeners could not be inspected.\n'
  exit 2
fi
while IFS=$'\t' read -r candidate_pid candidate_created candidate_address; do
  [[ -n "$candidate_pid" && -n "$candidate_created" && -n "$candidate_address" ]] || continue
  target_pid=$candidate_pid
  target_created=$candidate_created
  target_address=$candidate_address
  if ! request_api GET /api/info '' 16384 no; then
    continue
  fi
  if [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e '(.hostname | type == "string" and length > 0) and (.version | type == "string" and length > 0) and (.urls | type == "array" and length > 0)' "$response_file" >/dev/null 2>&1; then
    continue
  fi
  target_count=$((target_count + 1))
  selected_target="$candidate_pid|$candidate_created|$candidate_address"
done <<< "$listeners"

if (( target_count != 1 )); then
  printf 'OpenChamber loopback API is missing or ambiguous.\n'
  exit 2
fi
IFS='|' read -r target_pid target_created target_address <<< "$selected_target"
guard_listener || {
  printf 'The verified OpenChamber listener changed before the check could run.\n'
  exit 2
}

home_directory=${HOME:-}
if [[ -z "$home_directory" ]]; then
  printf 'The user home directory is unavailable.\n'
  exit 2
fi
project_directory="$home_directory/Documents/Projects/Nala Ctrl Usage Monitor"
if [[ "$project_directory" != /* ]]; then
  printf 'The OpenChamber project directory is not absolute.\n'
  exit 2
fi
if command -v cygpath >/dev/null 2>&1; then
  project_directory=$(cygpath -aw "$project_directory")
fi
encoded_directory=$(urlencode "$project_directory")

if ! request_api GET /api/config/settings '' 262144 no || [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e '.projects | type == "array"' "$response_file" >/dev/null 2>&1; then
  printf 'The OpenChamber project list could not be read.\n'
  exit 2
fi

project_matches=0
resolved_project=''
while IFS= read -r candidate_path; do
  [[ -n "$candidate_path" ]] || continue
  if same_path "$candidate_path" "$project_directory"; then
    project_matches=$((project_matches + 1))
    resolved_project=$candidate_path
  fi
done < <(jq -r '.projects[]? | .path // empty' "$response_file")
if (( project_matches > 1 )); then
  printf 'The dedicated OpenChamber project is ambiguous.\n'
  exit 2
fi
if (( project_matches == 0 )); then
  project_payload=$(jq -cn --arg path "$project_directory" '{path:$path,create:true}')
  if ! request_api POST /api/openchamber/directory "$project_payload" 16384 no || [[ "$REQUEST_STATUS" -lt 200 || "$REQUEST_STATUS" -ge 300 ]] || ! jq -e --arg path "$project_directory" '.success == true and (.path | type == "string" and length > 0)' "$response_file" >/dev/null 2>&1; then
    printf 'The dedicated OpenChamber project could not be created.\n'
    exit 2
  fi
  resolved_project=$(jq -r '.path' "$response_file")
  if ! same_path "$resolved_project" "$project_directory"; then
    printf 'OpenChamber created a different project directory.\n'
    exit 2
  fi
else
  project_directory=$resolved_project
  encoded_directory=$(urlencode "$project_directory")
fi

nonce=$(od -An -N16 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')
if [[ -z "$nonce" ]]; then
  printf 'A unique OpenChamber read restriction could not be created.\n'
  exit 2
fi
blocked_directory="${TMPDIR:-/tmp}/nala-ctrl-openchamber-no-read-$nonce"
if [[ -e "$blocked_directory" ]]; then
  printf 'The OpenChamber read restriction path is already in use.\n'
  exit 2
fi
if command -v cygpath >/dev/null 2>&1; then
  blocked_directory=$(cygpath -aw "$blocked_directory")
fi
read_resource="$blocked_directory/*"

timestamp=$(date '+%Y-%m-%d %H:%M:%S')
session_payload=$(jq -cn --arg title "OpenChamber free usage check $timestamp" --arg directory "$project_directory" --arg read "$read_resource" '{title:$title,agent:"build",model:{providerID:"opencode",id:"deepseek-v4.1-flash-free",variant:"default"},location:{directory:$directory},metadata:{openchamber:{kind:"scheduled"}},permissions:[{action:"*",resource:"*",effect:"deny"},{action:"read",resource:$read,effect:"allow"}]}')
if ! request_api POST /api/session "$session_payload" 16384 || [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e --arg read "$read_resource" '.data | (.id | type == "string" and length > 0) and .agent == "build" and .model.providerID == "opencode" and .model.id == "deepseek-v4.1-flash-free" and .model.variant == "default" and (.location.directory | type == "string") and .metadata.openchamber.kind == "scheduled" and any(.permissions[]?; .action == "*" and .resource == "*" and .effect == "deny") and any(.permissions[]?; .action == "read" and .resource == $read and .effect == "allow")' "$response_file" >/dev/null 2>&1; then
  printf 'OpenChamber did not confirm the requested restricted probe session.\n'
  exit 2
fi
session_id=$(jq -r '.data.id' "$response_file")
session_directory=$(jq -r '.data.location.directory' "$response_file")
if ! same_path "$session_directory" "$project_directory"; then
  printf 'OpenChamber created the probe session in a different project.\n'
  exit 2
fi
session_path=$(jq -rn --arg value "$session_id" '$value|@uri')
probe_started_ms=$(($(date +%s) * 1000))

send_probe() {
  model_payload='{"model":{"providerID":"opencode","id":"deepseek-v4.1-flash-free","variant":"default"}}'
  if ! request_api POST "/api/session/$session_path/model" "$model_payload" 16384 || [[ "$REQUEST_STATUS" -lt 200 || "$REQUEST_STATUS" -ge 300 ]]; then
    return 1
  fi
  agent_payload='{"agent":"build"}'
  if ! request_api POST "/api/session/$session_path/agent" "$agent_payload" 16384 || [[ "$REQUEST_STATUS" -lt 200 || "$REQUEST_STATUS" -ge 300 ]]; then
    return 1
  fi
  if ! request_api GET "/api/session/$session_path" '' 16384 || [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e --arg path "$project_directory" '.data.agent == "build" and .data.model.providerID == "opencode" and .data.model.id == "deepseek-v4.1-flash-free" and .data.model.variant == "default" and (.data.location.directory | type == "string")' "$response_file" >/dev/null 2>&1; then
    return 1
  fi
  actual_directory=$(jq -r '.data.location.directory' "$response_file")
  same_path "$actual_directory" "$project_directory" || return 1
  prompt_payload='{"text":"Reply only with OK. Do not use tools."}'
  if ! request_api POST "/api/session/$session_path/prompt" "$prompt_payload" 16384 || [[ "$REQUEST_STATUS" -lt 200 || "$REQUEST_STATUS" -ge 300 ]]; then
    return 1
  fi
  request_api POST "/api/experimental/session/$session_path/wait" '' 16384 || return 1
  [[ "$REQUEST_STATUS" -ge 200 && "$REQUEST_STATUS" -lt 300 ]]
}

read_probe_result() {
  request_api GET "/api/session/$session_path/message" '' 16384 || return 2
  [[ "$REQUEST_STATUS" == 200 ]] || return 2
  jq -e '.data | type == "array"' "$response_file" >/dev/null 2>&1 || return 2
  message=$(jq -c '[.data[] | select((.type // "" | ascii_downcase) == "assistant")] | last // empty' "$response_file")
  [[ -n "$message" ]] || return 2
  model=$(jq -r '(.model.providerID // "") + "/" + (.model.id // "")' <<< "$message")
  [[ "$model" == 'opencode/deepseek-v4.1-flash-free' ]] || return 2
  error_json=$(jq -c '.error // null' <<< "$message")
  error_text=$(printf '%s' "$error_json" | tr '[:upper:]' '[:lower:]')
  if [[ "$error_text" == *'provider.free-limit'* || "$error_text" == *'freeusagelimiterror'* || "$error_text" == *'free usage limit reached'* ]]; then
    return 1
  fi
  if [[ "$error_json" != null ]] || [[ "$(jq -r '.finish // "" | ascii_downcase' <<< "$message")" == error ]]; then
    return 2
  fi
  if jq -e 'any(.content[]?; ((.type // "" | ascii_downcase) == "tool" or (.type // "" | ascii_downcase) == "tool-call" or (.type // "" | ascii_downcase) == "tool-result"))' <<< "$message" >/dev/null 2>&1; then
    return 2
  fi
  if jq -e 'any(.content[]?; ((.type // "" | ascii_downcase) == "text" and (.text // "" | length > 0)))' <<< "$message" >/dev/null 2>&1; then
    return 0
  fi
  return 2
}

if ! send_probe; then
  printf 'The OpenChamber session did not accept the configured free-model probe.\n'
  exit 2
fi
read_probe_result
probe_status=$?
if (( probe_status == 0 )); then
  printf 'The OpenCode Zen free model responded; free usage is available.\n'
  exit 0
elif (( probe_status > 1 )); then
  printf 'OpenCode Zen free usage could not be confirmed from the probe session.\n'
  exit 2
fi

delay_deadline=$(($(date +%s) + 30))
idle_deadline=0
observed_file="$temporary_dir/observed-sessions.txt"
: > "$observed_file"
while :; do
  if ! request_api GET /api/session/active '' 262144 no || [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e '.data | type == "object"' "$response_file" >/dev/null 2>&1; then
    printf 'OpenChamber active-session state could not be checked before retry.\n'
    exit 2
  fi
  active_count=0
  while IFS= read -r active_id; do
    [[ -n "$active_id" ]] || continue
    active_count=$((active_count + 1))
    if ! grep -Fqx -- "$active_id" "$observed_file"; then
      printf '%s\n' "$active_id" >> "$observed_file"
    fi
  done < <(jq -r '(.data // {}) | to_entries[] | select((.value.type // "" | ascii_downcase) != "idle") | .key' "$response_file")

  while IFS= read -r observed_id; do
    [[ -n "$observed_id" && "$observed_id" != "$session_id" ]] || continue
    observed_path=$(jq -rn --arg value "$observed_id" '$value|@uri')
    if ! request_api GET "/api/session/$observed_path" '' 16384 no || [[ "$REQUEST_STATUS" != 200 ]]; then
      printf 'An active OpenChamber session could not be inspected safely.\n'
      exit 2
    fi
    if [[ "$(jq -r '(.data.model.providerID // "") + "/" + (.data.model.id // "")' "$response_file")" != 'opencode/deepseek-v4.1-flash-free' ]]; then
      continue
    fi
    if ! request_api GET "/api/session/$observed_path/message?type=assistant&order=desc&limit=10" '' 262144 no || [[ "$REQUEST_STATUS" != 200 ]] || ! jq -e '.data | type == "array"' "$response_file" >/dev/null 2>&1; then
      printf 'A matching OpenChamber session response could not be checked.\n'
      exit 2
    fi
    if jq -e --argjson after "$probe_started_ms" 'any(.data[]?; ((.type // "" | ascii_downcase) == "assistant") and .model.providerID == "opencode" and .model.id == "deepseek-v4.1-flash-free" and (.error == null) and ((.finish // "" | ascii_downcase) != "error") and ((.time.firstToken // 0) >= $after) and ((.time.completed // 0) > 0))' "$response_file" >/dev/null 2>&1; then
      printf 'The free model responded in another OpenChamber session; free usage is available.\n'
      exit 0
    fi
  done < "$observed_file"

  now=$(date +%s)
  if (( now >= delay_deadline )); then
    if (( active_count == 0 )); then
      break
    fi
    if (( idle_deadline == 0 )); then
      idle_deadline=$((now + 180))
    elif (( now >= idle_deadline )); then
      printf 'Free usage is unknown because another session kept the same model active.\n'
      exit 2
    fi
  fi
  sleep 5
done

if ! send_probe; then
  printf 'The delayed free-model retry was not accepted by OpenChamber.\n'
  exit 2
fi
read_probe_result
probe_status=$?
if (( probe_status == 0 )); then
  printf 'The OpenCode Zen free model responded on retry; free usage is available.\n'
  exit 0
elif (( probe_status == 1 )); then
  printf 'OpenCode Zen still reports the free usage limit after the delayed retry.\n'
  exit 1
fi
printf 'OpenCode Zen free usage could not be confirmed after the delayed retry.\n'
exit 2
