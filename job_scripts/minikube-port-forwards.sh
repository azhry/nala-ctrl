#!/usr/bin/env bash
set -u
umask 077

for required in jq tr; do
  if ! command -v "$required" >/dev/null 2>&1; then
    printf '%s is required to inspect local kubectl port-forwards safely.\n' "$required"
    exit 2
  fi
done

# Native Windows tools commonly emit CRLF even when their stdout is a pipe.
# Strip only transport carriage returns so jq's JSON and raw values parse the
# same in Git Bash and on Unix.
jq(){
  local output jq_status
  output=$(command jq "$@")
  jq_status=$?
  output=${output//$'\r'/}
  printf '%s\n' "$output"
  return "$jq_status"
}

state_dir=${NALA_JOB_STATE_DIR:-}
[[ -n "$state_dir" ]] || { printf 'The job state folder is unavailable.\n'; exit 2; }
windows_mode=0
if [[ "$OSTYPE" == msys* || "$OSTYPE" == cygwin* ]]; then
  windows_mode=1
  for required in powershell.exe iconv base64 cygpath; do
    if ! command -v "$required" >/dev/null 2>&1; then
      printf '%s is required to inspect Windows kubectl port-forwards safely.\n' "$required"
      exit 2
    fi
  done
elif [[ -d /proc ]]; then
  for required in lsof nc readlink; do
    if ! command -v "$required" >/dev/null 2>&1; then
      printf '%s is required to inspect local kubectl port-forwards safely.\n' "$required"
      exit 2
    fi
  done
else
  printf 'Minikube process identity inspection is not supported on this operating system.\n'
  exit 2
fi
if (( windows_mode )); then state_dir=$(cygpath -u "$state_dir"); fi
mkdir -p "$state_dir" || { printf 'The Minikube job state folder could not be created.\n'; exit 2; }
state_file="$state_dir/minikube-port-forwards.json"

ps_source=$(cat <<'POWERSHELL'
$ErrorActionPreference='Stop'
if([IntPtr]::Size -ne 8){[Console]::Error.WriteLine('64-bit PowerShell is required.');exit 2}
Add-Type -TypeDefinition @'
using System;
using System.IO;
using System.Net;
using System.Net.Sockets;
using System.Runtime.InteropServices;
using System.Text;
public static class NalaJobNative{
 [StructLayout(LayoutKind.Sequential)] struct PBI{public IntPtr R;public IntPtr Peb;public IntPtr A;public IntPtr B;public IntPtr Pid;public IntPtr Parent; }
 [StructLayout(LayoutKind.Sequential)] struct FT{public uint L;public uint H; }
 [DllImport("kernel32.dll",SetLastError=true)]static extern IntPtr OpenProcess(uint a,bool i,int p);
 [DllImport("kernel32.dll",SetLastError=true)]static extern bool CloseHandle(IntPtr h);
 [DllImport("kernel32.dll",SetLastError=true)]static extern bool ReadProcessMemory(IntPtr h,IntPtr p,byte[] b,int n,out IntPtr r);
 [DllImport("kernel32.dll",SetLastError=true,CharSet=CharSet.Unicode)]static extern bool QueryFullProcessImageName(IntPtr h,uint f,StringBuilder p,ref int n);
 [DllImport("kernel32.dll",SetLastError=true)]static extern bool GetProcessTimes(IntPtr h,out FT c,out FT e,out FT k,out FT u);
 [DllImport("kernel32.dll",SetLastError=true)]static extern bool TerminateProcess(IntPtr h,uint c);
 [DllImport("ntdll.dll")]static extern int NtQueryInformationProcess(IntPtr h,int c,out PBI b,int n,out int r);
 [DllImport("shell32.dll",CharSet=CharSet.Unicode)]static extern IntPtr CommandLineToArgvW(string s,out int n);
 [DllImport("kernel32.dll")]static extern IntPtr LocalFree(IntPtr p);
 public sealed class I{public int pid;public long created;public string executable;public string workingDir; }
 static byte[] Read(IntPtr h,IntPtr p,int n){byte[] b=new byte[n];IntPtr r;if(!ReadProcessMemory(h,p,b,n,out r)||r.ToInt64()!=n)throw new InvalidOperationException();return b; }
 static IntPtr Add(IntPtr p,int n){return new IntPtr(checked(p.ToInt64()+n)); }
 public static bool SamePath(string a,string b){string x=Path.GetFullPath(a),y=Path.GetFullPath(b),xr=Path.GetPathRoot(x),yr=Path.GetPathRoot(y);if(!String.Equals(x,xr,StringComparison.OrdinalIgnoreCase))x=x.TrimEnd(Path.DirectorySeparatorChar,Path.AltDirectorySeparatorChar);if(!String.Equals(y,yr,StringComparison.OrdinalIgnoreCase))y=y.TrimEnd(Path.DirectorySeparatorChar,Path.AltDirectorySeparatorChar);return String.Equals(x,y,StringComparison.OrdinalIgnoreCase); }
 static I Inspect(IntPtr h,int pid){PBI b;int r;if(NtQueryInformationProcess(h,0,out b,Marshal.SizeOf(typeof(PBI)),out r)!=0||b.Peb==IntPtr.Zero)throw new InvalidOperationException();IntPtr pp=new IntPtr(BitConverter.ToInt64(Read(h,Add(b.Peb,32),8),0));byte[] d=Read(h,Add(pp,56),16);int len=BitConverter.ToUInt16(d,0);long ptr=BitConverter.ToInt64(d,8);if(len<2||len>32766||(len&1)!=0||ptr==0)throw new InvalidOperationException();FT c,e,k,u;if(!GetProcessTimes(h,out c,out e,out k,out u))throw new InvalidOperationException();StringBuilder path=new StringBuilder(32768);int size=path.Capacity;if(!QueryFullProcessImageName(h,0,path,ref size))throw new InvalidOperationException();long fileTime=((long)c.H<<32)|c.L;return new I{pid=pid,created=(fileTime-116444736000000000L)/10000L,executable=path.ToString(),workingDir=Encoding.Unicode.GetString(Read(h,new IntPtr(ptr),len))}; }
 static IntPtr Open(int pid,bool kill){IntPtr h=OpenProcess(0x0400|0x0010|(kill?1u:0u),false,pid);if(h==IntPtr.Zero)throw new InvalidOperationException();return h; }
 public static I Info(int pid){IntPtr h=Open(pid,false);try{return Inspect(h,pid); }finally{CloseHandle(h); }}
 public static bool Stop(int pid,long created,string exe,string cwd){IntPtr h=Open(pid,true);try{I i=Inspect(h,pid);return i.created==created&&String.Equals(i.executable,exe,StringComparison.OrdinalIgnoreCase)&&SamePath(i.workingDir,cwd)&&TerminateProcess(h,1); }finally{CloseHandle(h); }}
 public static string[] Args(string s){int n;IntPtr p=CommandLineToArgvW(s,out n);if(p==IntPtr.Zero)throw new InvalidOperationException();try{string[] a=new string[n];for(int i=0;i<n;i++)a[i]=Marshal.PtrToStringUni(Marshal.ReadIntPtr(p,i*IntPtr.Size));return a; }finally{LocalFree(p); }}
 public static bool Probe(int port,string address,bool mongo){using(TcpClient c=new TcpClient()){IAsyncResult a=c.BeginConnect(address,port,null,null);if(!a.AsyncWaitHandle.WaitOne(1500))return false;c.EndConnect(a);c.ReceiveTimeout=1500;c.SendTimeout=1500;return !mongo||Mongo(c); }}
  static bool Mongo(TcpClient c){byte[] d=new byte[31];BitConverter.GetBytes(31).CopyTo(d,0);int o=4;d[o++]=16;Encoding.ASCII.GetBytes("hello\0").CopyTo(d,o);o+=6;BitConverter.GetBytes(1).CopyTo(d,o);o+=4;d[o++]=2;Encoding.ASCII.GetBytes("$db\0").CopyTo(d,o);o+=4;BitConverter.GetBytes(6).CopyTo(d,o);o+=4;Encoding.ASCII.GetBytes("admin\0").CopyTo(d,o);d[30]=0;byte[] m=new byte[52];BitConverter.GetBytes(52).CopyTo(m,0);BitConverter.GetBytes(1).CopyTo(m,4);BitConverter.GetBytes(2013).CopyTo(m,12);d.CopyTo(m,21);NetworkStream s=c.GetStream();s.Write(m,0,m.Length);byte[] h=Exact(s,16);int size=BitConverter.ToInt32(h,0);if(size<21||size>65536||BitConverter.ToInt32(h,12)!=2013)return false;byte[] b=Exact(s,size-16);return b.Length>=10&&b[4]==0&&ReadOk(b,5,b.Length); }
 static byte[] Exact(NetworkStream s,int n){byte[] b=new byte[n];int p=0;while(p<n){int k=s.Read(b,p,n-p);if(k<=0)throw new IOException();p+=k; }return b; }
 static bool ReadOk(byte[] d,int start,int available){int size=BitConverter.ToInt32(d,start);if(size<5||size>available)return false;int end=start+size-1,p=start+4;while(p<end){byte t=d[p++];int n=p;while(p<end&&d[p]!=0)p++;if(p>=end)return false;string name=Encoding.UTF8.GetString(d,n,p-n);p++;int v=p;if(name=="ok"){if(t==1)return BitConverter.ToDouble(d,v)==1.0;if(t==16)return BitConverter.ToInt32(d,v)==1;if(t==18)return BitConverter.ToInt64(d,v)==1;if(t==8)return d[v]!=0;return false; }int z=Size(t,d,p,end);if(z<0||p+z>end)return false;p+=z; }return false; }
 static int CString(byte[] d,int p,int end){while(p<end&&d[p]!=0)p++;return p<end?p+1:-1; }
 static int Size(byte t,byte[] d,int p,int end){switch(t){case 1:case 9:case 17:case 18:return 8;case 2:case 13:case 14:case 12:if(p+4>end)return -1;int a=BitConverter.ToInt32(d,p);return a>0&&p+4+a+(t==12?12:0)<=end?4+a+(t==12?12:0):-1;case 3:case 4:case 15:if(p+4>end)return -1;int b=BitConverter.ToInt32(d,p);return b>=5&&p+b<=end?b:-1;case 5:if(p+5>end)return -1;int c=BitConverter.ToInt32(d,p);return c>=0&&p+5+c<=end?5+c:-1;case 6:case 10:case 127:case 255:return 0;case 7:return 12;case 8:return 1;case 11:int x=CString(d,p,end);if(x<0)return -1;int y=CString(d,x,end);return y<0?-1:y-p;case 16:return 4;case 19:return 16;default:return -1; }}
}
'@
function GetArgs($p){$a=@([NalaJobNative]::Args($p.CommandLine));if($a.Count -gt 0 -and [IO.Path]::GetFileName([string]$a[0]) -ieq [IO.Path]::GetFileName([string]$p.ExecutablePath)){$a=@($a|Select-Object -Skip 1)};return $a}
function GetOwners($port){$a=@();try{$connections=@(Get-NetTCPConnection -State Listen -LocalPort ([int]$port) -ErrorAction Stop)}catch{if($_.FullyQualifiedErrorId -like 'CmdletizationQuery_NotFound,*'){return @()};throw};foreach($c in $connections){$a += [pscustomobject]@{pid=[int]$c.OwningProcess;address=[string]$c.LocalAddress}};return @($a|Sort-Object pid,address -Unique)}
[Console]::Out.WriteLine('{"ready":true}');[Console]::Out.Flush()
while($null -ne ($line=[Console]::In.ReadLine())){
 if([string]::IsNullOrWhiteSpace($line)){continue}
 $response=$null
 try{
  $r=ConvertFrom-Json $line
  if($r.action -eq 'exit'){break}
 switch($r.action){
  'scan'{
   $items=@();$errors=@()
   foreach($p in @(Get-CimInstance Win32_Process -Filter "Name='kubectl.exe' OR Name='kubectl'")){
    if([string]::IsNullOrWhiteSpace($p.CommandLine)){continue}
    try{$a=@(GetArgs $p)}catch{$errors+='A kubectl command line could not be inspected.';continue}
    if($a -cnotcontains 'port-forward'){continue}
    try{$i=[NalaJobNative]::Info([int]$p.ProcessId);if([IO.Path]::GetFileName($i.executable) -inotmatch '^kubectl(\.exe)?$'){throw 'not kubectl'};$items += [pscustomobject]@{pid=$i.pid;created=$i.created;executable=$i.executable;workingDir=$i.workingDir;args=$a}}catch{$errors+='A kubectl process identity could not be verified.'}
   }
   $response=ConvertTo-Json -InputObject ([pscustomobject]@{items=@($items);errors=@($errors)}) -Compress -Depth 8
  }
  'scan-port'{
   $items=@();$errors=@();$portOwners=@(GetOwners $r.port)
   foreach($owner in $portOwners){$ip=$null;if(-not [Net.IPAddress]::TryParse($owner.address,[ref]$ip) -or -not [Net.IPAddress]::IsLoopback($ip)){$errors+='The local port has a non-loopback owner.'}}
   foreach($owner in @($portOwners|Sort-Object pid -Unique)){
    $p=Get-CimInstance Win32_Process -Filter "ProcessId=$($owner.pid)";if($null -eq $p){continue}
    if([string]$p.Name -inotmatch '^kubectl(\.exe)?$'){continue}
    if([string]::IsNullOrWhiteSpace($p.CommandLine)){$errors+='A kubectl command line could not be inspected.';continue}
    try{$a=@(GetArgs $p)}catch{$errors+='A kubectl command line could not be inspected.';continue}
    if($a -cnotcontains 'port-forward'){continue}
    try{$i=[NalaJobNative]::Info([int]$p.ProcessId);if([IO.Path]::GetFileName($i.executable) -inotmatch '^kubectl(\.exe)?$'){throw 'not kubectl'};$items += [pscustomobject]@{pid=$i.pid;created=$i.created;executable=$i.executable;workingDir=$i.workingDir;args=$a}}catch{$errors+='A kubectl process identity could not be verified.'}
   }
   $response=ConvertTo-Json -InputObject ([pscustomobject]@{items=@($items);errors=@($errors)}) -Compress -Depth 8
  }
  'owners'{$response=ConvertTo-Json -InputObject @(GetOwners $r.port) -Compress -Depth 4}
  'probe'{$ok=$false;foreach($a in @($r.addresses)){try{if([NalaJobNative]::Probe([int]$r.localPort,[string]$a,([int]$r.remotePort -eq 27017))){$ok=$true;break}}catch{}};if($ok){$response='{"healthy":true}'}else{$response='{"healthy":false}'} }
   'excluded-port'{$known=$true;$excluded=$false;foreach($family in @('ipv4','ipv6')){try{$ranges=@(& "$env:SystemRoot\System32\netsh.exe" int $family show excludedportrange protocol=tcp 2>$null);if($LASTEXITCODE -ne 0){$known=$false;continue};foreach($range in $ranges){if([string]$range -match '^\s*(\d+)\s+(\d+)(?:\s+\*)?\s*$' -and [int]$r.port -ge [int]$Matches[1] -and [int]$r.port -le [int]$Matches[2]){$excluded=$true}}}catch{$known=$false}};$response=ConvertTo-Json -InputObject ([pscustomobject]@{known=$known;excluded=$excluded}) -Compress}
  'stop'{
   $owners=@(GetOwners $r.localPort);foreach($o in $owners){$ip=$null;if($o.pid -ne [int]$r.pid -or -not [Net.IPAddress]::TryParse($o.address,[ref]$ip) -or -not [Net.IPAddress]::IsLoopback($ip)){throw 'unsafe port owner'}}
   $p=Get-CimInstance Win32_Process -Filter "ProcessId=$($r.pid)";if($null -eq $p){throw 'process is missing'}
   $a=@(GetArgs $p);$e=@($r.args);if($a.Count -ne $e.Count){throw 'arguments changed'};for($i=0;$i -lt $a.Count;$i++){if([string]$a[$i] -cne [string]$e[$i]){throw 'arguments changed'}}
   $i=[NalaJobNative]::Info([int]$r.pid);if($i.created -ne [long]$r.created -or $i.executable -ine [string]$r.executable -or -not [NalaJobNative]::SamePath($i.workingDir,[string]$r.workingDir)){throw 'process identity changed'}
   if(-not [NalaJobNative]::Stop([int]$r.pid,[long]$r.created,[string]$r.executable,[string]$r.workingDir)){throw 'process could not be stopped'};$response='{"ok":true}'
  }
  default{throw 'unsupported action'}
 }
 }catch{[Console]::Error.WriteLine('The local kubectl process identity could not be verified.');$response='{"error":true}'}
 if($null -ne $response){[Console]::Out.WriteLine($response);[Console]::Out.Flush()}
}
POWERSHELL
)

ps_request(){
  local request=$1 response
  [[ -n "$ps_helper_pid" ]]||return 2
  printf '%s\n' "$request" >&"$ps_helper_in_fd"||return 2
  IFS= read -r response <&"$ps_helper_out_fd"||return 2
  response=${response//$'\r'/}
  printf '%s' "$response"
}
port_is_excluded(){
  local result status
  (( windows_mode ))||return 1
  result=$(ps_request "$(jq -cn --argjson port "$1" '{action:"excluded-port",port:$port}')")||{ status=$?;return "$status"; }
  jq -e 'type=="object" and .known==true and (.excluded|type=="boolean")' >/dev/null 2>&1<<<"$result"||return 2
  jq -e '.excluded==true' >/dev/null 2>&1<<<"$result"
}
ps_start(){
  local encoded ready
  encoded=$(printf '%s' "$ps_source"|iconv -f UTF-8 -t UTF-16LE|base64|tr -d '\r\n')||return 2
  coproc NALA_PS_HELPER { MSYS2_ARG_CONV_EXCL='*' powershell.exe -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand "$encoded" 2>/dev/null; }
  ps_helper_pid=${NALA_PS_HELPER_PID:-}
  ps_helper_in_fd=${NALA_PS_HELPER[1]-}
  ps_helper_out_fd=${NALA_PS_HELPER[0]-}
  [[ -n "$ps_helper_pid"&&-n "$ps_helper_in_fd"&&-n "$ps_helper_out_fd" ]]||return 2
  IFS= read -r ready <&"$ps_helper_out_fd"||return 2
  ready=${ready//$'\r'/}
  [[ "$ready" == '{"ready":true}' ]]
}
ps_shutdown(){
  [[ -n "${ps_helper_pid:-}" ]]||return 0
  printf '%s\n' '{"action":"exit"}' >&"$ps_helper_in_fd" 2>/dev/null||true
  wait "$ps_helper_pid" 2>/dev/null||true
  ps_helper_pid=''
}
if (( windows_mode ));then
  trap ps_shutdown EXIT
  ps_start||{ printf 'PowerShell process inspection could not be started safely.\n';exit 2; }
fi
unix_process_start(){
  local pid=$1 stat rest
  [[ -r "/proc/$pid/stat" ]]||return 1
  stat=$(<"/proc/$pid/stat");rest=${stat##*) }
  local -a fields;read -r -a fields <<< "$rest"
  [[ ${#fields[@]} -ge 20 ]]||return 1
  printf '%s' "${fields[19]}"
}
unix_process_args(){
  local pid=$1 executable=$2 arg
  local -a args
  mapfile -d '' -t args < "/proc/$pid/cmdline" 2>/dev/null || return 1
  if (( ${#args[@]} > 0 )) && [[ "${args[0]##*/}" == "${executable##*/}" ]];then args=("${args[@]:1}");fi
  printf '%s\n' "${args[@]}"|jq -R .|jq -s .
}
scan_forwards(){
  if (( windows_mode ));then ps_request '{"action":"scan"}';return $?;fi
  local proc_dir pid executable cwd created args_json item items='[]' argument active
  local -a args
  for proc_dir in /proc/[0-9]*;do
    [[ -d "$proc_dir" ]]||continue
    pid=${proc_dir##*/}
    executable=$(readlink -f "$proc_dir/exe" 2>/dev/null)||continue
    [[ "${executable##*/}" == kubectl ]]||continue
    cwd=$(readlink -f "$proc_dir/cwd" 2>/dev/null)||continue
    created=$(unix_process_start "$pid")||continue
    mapfile -d '' -t args < "$proc_dir/cmdline" 2>/dev/null||continue
    (( ${#args[@]} > 0 ))||continue
    if [[ "${args[0]##*/}" == "${executable##*/}" ]];then args=("${args[@]:1}");fi
    active=0;for argument in "${args[@]}";do [[ "$argument" == port-forward ]]&&active=1;done
    ((active))||continue
    args_json=$(printf '%s\n' "${args[@]}"|jq -R .|jq -s .)||return 2
    item=$(jq -cn --argjson pid "$pid" --argjson created "$created" --arg executable "$executable" --arg workingDir "$cwd" --argjson args "$args_json" '{pid:$pid,created:$created,executable:$executable,workingDir:$workingDir,args:$args}')||return 2
    items=$(jq -cn --argjson old "$items" --argjson item "$item" '$old+[$item]')||return 2
  done
  jq -cn --argjson items "$items" '{items:$items,errors:[]}'
}
scan_port(){
  local port=$1 request
  if (( windows_mode ));then
    request=$(jq -cn --arg p "$port" '{action:"scan-port",port:($p|tonumber)}')||return 2
    ps_request "$request"
  else
    scan_forwards
  fi
}
unix_port_owners(){
  local port=$1 output status pid name address owners='[]' connected=0
  output=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -Fpn 2>/dev/null);status=$?
  if (( status != 0 ))&&[[ -z "$output" ]];then
    nc -z -w 1 127.0.0.1 "$port" >/dev/null 2>&1&&connected=1
    nc -6 -z -w 1 ::1 "$port" >/dev/null 2>&1&&connected=1
    ((connected==0))||return 2
    printf '[]';return 0
  fi
  pid=''
  while IFS= read -r record;do
    case "$record" in
      p*)pid=${record#p};;
      n*)
        name=${record#n};name=${name%\ (LISTEN\)}
        address=${name%:"$port"}
        [[ "$address" == \[*\] ]]&&address=${address:1:${#address}-2}
        [[ "$pid" =~ ^[0-9]+$&&-n "$address" ]]||return 2
        owners=$(jq -cn --argjson old "$owners" --argjson pid "$pid" --arg address "$address" '$old+[{pid:$pid,address:$address}]')||return 2
        ;;
    esac
  done<<<"$output"
  jq -c 'unique_by([.pid,.address])'<<<"$owners"
}
same_path(){ local a=${1//\\//} b=${2//\\//};a=$(printf '%s' "$a"|tr '[:upper:]' '[:lower:]');b=$(printf '%s' "$b"|tr '[:upper:]' '[:lower:]');[[ "${a%/}" == "${b%/}" ]]; }

parse_addresses(){
  local value=$1 address x y z
  local -a parts seen
  IFS=',' read -r -a parts <<< "$value";parsed_addresses=();seen=()
  for address in "${parts[@]}";do
    address=${address//[[:space:]]/}
    if [[ "$address" == ::1 ]];then [[ " ${seen[*]} " == *' ::1 '* ]]|| { parsed_addresses+=(::1);seen+=(::1); }
    elif [[ "$address" =~ ^127\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]];then
      x=${BASH_REMATCH[1]};y=${BASH_REMATCH[2]};z=${BASH_REMATCH[3]};((10#$x<=255&&10#$y<=255&&10#$z<=255))||return 1
      [[ " ${seen[*]} " == *" $address "* ]]|| { parsed_addresses+=("$address");seen+=("$address"); }
    else return 1;fi
  done
  ((${#parsed_addresses[@]}>0))
}
valid_resource(){ local v=$1 slash;slash=$(printf '%s' "$1"|tr -cd '/');[[ -n "$v"&&"$v" != -*&&"$v" != *..*&&"$v" =~ ^[a-zA-Z0-9._/-]+$&&"$slash" != */*/* ]]; }
duration_seconds(){
  local value=$1 seconds
  [[ "$value" == 0 ]]&&{ printf '0';return 0; }
  seconds=$(jq -nr --arg value "$value" '
    def unit_seconds($unit):
      if $unit == "ns" then 0.000000001
      elif $unit == "us" or $unit == "µs" or $unit == "μs" then 0.000001
      elif $unit == "ms" then 0.001
      elif $unit == "s" then 1
      elif $unit == "m" then 60
      elif $unit == "h" then 3600
      else error("invalid duration unit") end;
    ([$value | match("([0-9]+([.][0-9]+)?|[.][0-9]+)(ns|us|µs|μs|ms|s|m|h)"; "g") |
      {length: .length, seconds: ((.captures[0].string | tonumber) * unit_seconds(.captures[2].string))}]) as $parts
    | if ($parts | length) == 0 or ([$parts[].length] | add) != ($value | length)
      then error("invalid duration")
      else (($parts | map(.seconds) | add) | ceil)
      end
  ' 2>/dev/null) || return 1
  [[ "$seconds" =~ ^[0-9]+$ ]]||return 1
  printf '%s' "$seconds"
}

parse_args(){
  local -n args_ref=$1
  local i arg name value cmd=-1 res='' map='' addr='127.0.0.1,::1'
  parsed_lp='';parsed_rp='';parsed_map_index=-1;parsed_addr_json='';parsed_kubeconfig='';parsed_context='';parsed_namespace='';parsed_resource='';parsed_pod_running_timeout='1m0s';parsed_pod_running_timeout_seconds=60
  for ((i=0;i<${#args_ref[@]};i++));do if [[ "${args_ref[$i]}" == port-forward ]];then ((cmd<0))||return 1;cmd=$i;fi;done
  ((cmd>=0))||return 1
  for ((i=0;i<${#args_ref[@]};i++));do
    arg=${args_ref[$i]};[[ "$arg" == port-forward ]]&&continue
    if [[ "$arg" == -* ]];then
      name=${arg%%=*};value='';[[ "$arg" == *=* ]]&&value=${arg#*=}
      case "$name" in
       --address)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value" ]]||return 1;addr=$value;;
       --kubeconfig)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value"&&"$value" != *[$'\t\r\n']* ]]||return 1;parsed_kubeconfig=$value;;
       --namespace|-n)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value"&&"$value" != *[$'\t\r\n']* ]]||return 1;parsed_namespace=$value;;
       --context)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value"&&"$value" != *[$'\t\r\n']* ]]||return 1;parsed_context=$value;;
       --pod-running-timeout)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value"&&"$value" != *[$'\t\r\n']* ]]||return 1;parsed_pod_running_timeout=$value;;
       --request-timeout)if [[ "$arg" != *=* ]];then ((i+1<${#args_ref[@]}))||return 1;i=$((i+1));value=${args_ref[$i]};fi;[[ -n "$value"&&"$value" != *[$'\t\r\n']* ]]||return 1;;
       *)return 1;;
      esac
      continue
    fi
    ((i>=cmd))||return 1
    if [[ -z "$res" ]];then res=$arg;elif [[ -z "$map" ]];then map=$arg;parsed_map_index=$i;else return 1;fi
  done
  valid_resource "$res"||return 1
  parsed_resource=$res
  if [[ "$map" =~ ^([0-9]{1,5}):([0-9]{1,5})$ ]];then parsed_lp=${BASH_REMATCH[1]};parsed_rp=${BASH_REMATCH[2]}
  elif [[ "$map" =~ ^[0-9]{1,5}$ ]];then parsed_lp=$map;parsed_rp=$map
  else return 1;fi
  ((parsed_lp>=1&&parsed_lp<=65535&&parsed_rp>=1&&parsed_rp<=65535))||return 1
  parsed_pod_running_timeout_seconds=$(duration_seconds "$parsed_pod_running_timeout")||return 1
  ((parsed_pod_running_timeout_seconds<=540))||return 1
  parse_addresses "$addr"||return 1
  parsed_addr_json=$(printf '%s\n' "${parsed_addresses[@]}"|jq -R .|jq -cs .)
}

declare -A spec_cluster_identity_cache=()
spec_cluster_identity(){
  local spec=$1 exe cwd context kubeconfig server cache_key cluster_identity
  local -a args kubeconfig_args=()
  mapfile -t args < <(jq -r '.args[]'<<<"$spec");parse_args args||return 1
  exe=$(path_to_bash "$(jq -r '.executable'<<<"$spec")")||return 1
  cwd=$(path_to_bash "$(jq -r '.workingDir'<<<"$spec")")||return 1
  [[ -x "$exe"&&-d "$cwd" ]]||return 1
  context=$parsed_context;kubeconfig=$parsed_kubeconfig
  cache_key="$exe|$cwd|$kubeconfig|$context"
  if [[ -n "${spec_cluster_identity_cache[$cache_key]+cached}" ]];then printf '%s' "${spec_cluster_identity_cache[$cache_key]}";return 0;fi
  [[ -z "$kubeconfig" ]]||kubeconfig_args+=(--kubeconfig "$kubeconfig")
  if [[ -z "$context" ]];then
    context=$(cd "$cwd"&&MSYS2_ARG_CONV_EXCL='*' "$exe" "${kubeconfig_args[@]}" config current-context 2>/dev/null)||return 1
    context=${context%$'\r'}
  fi
  [[ -n "$context"&&"$context" != *$'\n'* ]]||return 1
  server=$(cd "$cwd"&&MSYS2_ARG_CONV_EXCL='*' "$exe" "${kubeconfig_args[@]}" --context "$context" config view --minify -o 'jsonpath={.clusters[0].cluster.server}' 2>/dev/null)||return 1
  server=${server%$'\r'}
  [[ -n "$server"&&"$server" != *$'\n'* ]]||return 1
  cluster_identity=$(jq -cn --arg context "$context" --arg server "$server" '{context:$context,server:$server}')||return 1
  spec_cluster_identity_cache[$cache_key]=$cluster_identity
  printf '%s' "$cluster_identity"
}

spec_mapping_key(){
  local spec=$1 resource namespace local_port remote_port addresses cluster
  local -a args
  mapfile -t args < <(jq -r '.args[]'<<<"$spec");parse_args args||return 1
  resource=$parsed_resource;namespace=$parsed_namespace;local_port=$parsed_lp;remote_port=$parsed_rp;addresses=$parsed_addr_json
  cluster=$(spec_cluster_identity "$spec")||return 1
  jq -cn --arg resource "$resource" --arg namespace "$namespace" --argjson local "$local_port" --argjson remote "$remote_port" --argjson addresses "$addresses" --argjson cluster "$cluster" '{resource:$resource,namespace:$namespace,localPort:$local,remotePort:$remote,addresses:$addresses,cluster:$cluster}'
}

same_mapping(){
  local expected=$1 candidate=$2 ignore_local=${3:-0} expected_key candidate_key
  expected_key=$(spec_mapping_key "$expected")||return 1
  candidate_key=$(spec_mapping_key "$candidate")||return 1
  if ((ignore_local));then
    jq -ne --argjson a "$expected_key" --argjson b "$candidate_key" '($a|del(.localPort))==($b|del(.localPort))' >/dev/null 2>&1
  else
    jq -ne --argjson a "$expected_key" --argjson b "$candidate_key" '$a==$b' >/dev/null 2>&1
  fi
}

matching_live_owner(){
  local spec=$1 owners_json=$2 owner_count owner_pid item item_pid matches=0 candidate=''
  owner_count=$(jq '[.[].pid]|unique|length'<<<"$owners_json")||return 1
  ((owner_count==1))||return 1
  owner_pid=$(jq -r '.[0].pid'<<<"$owners_json")||return 1
  while IFS= read -r item;do
    [[ -n "$item" ]]||continue
    item_pid=$(jq -r '.pid'<<<"$item")||return 1
    [[ "$item_pid" == "$owner_pid" ]]||continue
    if same_mapping "$spec" "$item";then matches=$((matches+1));candidate=$item;fi
  done<<<"$(jq -c '.[]'<<<"$live_specs")"
  ((matches==1))||return 1
  jq -c .<<<"$candidate"
}

healthy_replacement_result=''
healthy_replacement_reason='no healthy matching replacement was found'
healthy_replacement(){
  local stale=$1 stale_port=$2 candidate candidate_port owner_json owner_spec owner_count owner_pid exact_matches candidate_id
  healthy_replacement_result=''
  healthy_replacement_reason='no matching service mapping was found'
  while IFS= read -r candidate;do
    [[ -n "$candidate" ]]||continue
    candidate_port=$(jq -r '.localPort'<<<"$candidate")||return 1
    [[ "$candidate_port" != "$stale_port" ]]||continue
    if ! same_mapping "$stale" "$candidate" 1;then
      healthy_replacement_reason='replacement belongs to a different cluster or target'
      continue
    fi
    owner_json=$(owners "$candidate_port")|| { healthy_replacement_reason='replacement port owner could not be checked';continue; }
    if ! jq -e 'type=="array" and all(.[];(.pid|type=="number") and (.address|type=="string") and (.address|test("^(127\\.|::1$)")))' >/dev/null 2>&1<<<"$owner_json";then
      healthy_replacement_reason='replacement is not owned only by a loopback process'
      continue
    fi
    owner_count=$(jq '[.[].pid]|unique|length'<<<"$owner_json")||continue
    if ((owner_count!=1));then
      healthy_replacement_reason='replacement does not have one verified owner'
      continue
    fi
    owner_pid=$(jq -r '.[0].pid'<<<"$owner_json")||continue
    candidate_id=$(jq -r '.id'<<<"$candidate")||continue
    exact_matches=$(jq -c --arg id "$candidate_id" --argjson pid "$owner_pid" '[.[]|select(.id==$id and .pid==$pid)]'<<<"$live_specs")||continue
    if [[ "$(jq 'length'<<<"$exact_matches")" == 1 ]];then
      if probe "$candidate";then healthy_replacement_result=$(jq -c .<<<"$candidate");return 0;fi
      healthy_replacement_reason='matching replacement did not respond to a health check'
      continue
    fi
    owner_spec=$(matching_live_owner "$candidate" "$owner_json")|| { healthy_replacement_reason='replacement owner does not match a unique kubectl forward';continue; }
    if probe "$candidate";then healthy_replacement_result=$(jq -c .<<<"$candidate");return 0;fi
    healthy_replacement_reason='matching replacement did not respond to a health check'
  done<<<"$(jq -c '.[]'<<<"$specs")"
  return 1
}

make_spec(){
  local exe=$1 cwd=$2 args_json=$3 id;local -a a
  mapfile -t a < <(jq -r '.[]'<<<"$args_json");parse_args a||return 1
  local exe_id=$exe cwd_id=$cwd
  if (( windows_mode ));then
    exe_id=$(cygpath -am "$exe")||return 1
    cwd_id=$(cygpath -am "$cwd")||return 1
    exe_id=${exe_id,,};cwd_id=${cwd_id,,}
    if [[ "$cwd_id" != [a-z]:/ ]];then while [[ "$cwd_id" == */ ]];do cwd_id=${cwd_id%/};done;fi
  fi
  id=$(jq -cn --arg e "$exe_id" --arg c "$cwd_id" --argjson a "$args_json" '[$e,$c,$a]|@json')
  jq -cn --arg id "$id" --arg e "$exe" --arg c "$cwd" --argjson a "$args_json" --argjson lp "$parsed_lp" --argjson rp "$parsed_rp" --argjson add "$parsed_addr_json" '{id:$id,executable:$e,workingDir:$c,args:$a,localPort:$lp,remotePort:$rp,addresses:$add}'
}

reassignment_port_min=30000
reassignment_port_max=32767
reassignment_port_attempts=256
reassignment_port_step=137
reserved_reassignment_ports=()
find_reassignment_port(){
  local old_port=$1 index candidate offset owner_json owner_count status used_port reserved
  local port_count=$((reassignment_port_max-reassignment_port_min+1))
  offset=$((old_port%port_count))
  for ((index=0;index<reassignment_port_attempts;index++));do
    candidate=$((reassignment_port_min+((offset+index*reassignment_port_step)%port_count)))
    if jq -e --argjson port "$candidate" 'any(.[];.localPort==$port)' >/dev/null 2>&1<<<"$specs";then continue;fi
    reserved=0
    for used_port in "${reserved_reassignment_ports[@]}";do if [[ "$used_port" == "$candidate" ]];then reserved=1;break;fi;done
    ((reserved))&&continue
    owner_json=$(owners "$candidate")||return 2
    jq -e 'type=="array" and all(.[];(.pid|type=="number") and (.address|type=="string"))' >/dev/null 2>&1<<<"$owner_json"||return 2
    owner_count=$(jq 'length'<<<"$owner_json")||return 2
    ((owner_count==0))||continue
    if ((windows_mode));then
      port_is_excluded "$candidate";status=$?
      ((status==0))&&continue
      ((status==1))||return 2
    fi
    printf '%s' "$candidate"
    return 0
  done
  return 1
}
reassign_spec_local_port(){
  local spec=$1 new_port=$2 index args_json new_spec old_id
  local -a command_args
  mapfile -t command_args < <(jq -r '.args[]'<<<"$spec")
  parse_args command_args||return 1
  index=$parsed_map_index
  ((index>=0))||return 1
  [[ "$new_port" =~ ^[0-9]{1,5}$ ]]&&((new_port>=reassignment_port_min&&new_port<=reassignment_port_max))||return 1
  args_json=$(jq -cn --argjson args "$(jq -c '.args'<<<"$spec")" --argjson index "$index" --arg mapping "${new_port}:${parsed_rp}" '$args|.[$index]=$mapping')||return 1
  new_spec=$(make_spec "$(jq -r '.executable'<<<"$spec")" "$(jq -r '.workingDir'<<<"$spec")" "$args_json")||return 1
  old_id=$(jq -r '.recoveredFrom // .id'<<<"$spec")||return 1
  jq -cn --argjson spec "$new_spec" --arg old "$old_id" '$spec+{recoveredFrom:$old}'
}
discover(){
  local data=$1 item spec;live='[]'
  jq -e '((.items|type)=="array") and ((.errors|type)=="array")' >/dev/null 2>&1<<<"$data"||return 2
  if (( $(jq '.errors|length'<<<"$data")>0 ));then printf 'A kubectl port-forward process could not be verified safely.\n';return 2;fi
  while IFS= read -r item;do
    [[ -n "$item" ]]||continue
    spec=$(make_spec "$(jq -r '.executable'<<<"$item")" "$(jq -r '.workingDir'<<<"$item")" "$(jq -c '.args'<<<"$item")")|| { printf 'A port-forward command has unsupported options and was left untouched.\n';return 2; }
    live=$(jq -cn --argjson l "$live" --argjson s "$spec" --argjson p "$(jq -r '.pid'<<<"$item")" --argjson c "$(jq -r '.created'<<<"$item")" '$l+[$s+{pid:$p,createTime:$c}]')
  done<<<"$(jq -c '.items[]'<<<"$data")"
}
owners(){ if (( windows_mode ));then ps_request "$(jq -cn --arg p "$1" '{action:"owners",port:($p|tonumber)}')";else unix_port_owners "$1";fi; }
probe(){
  local s=$1 result address port remote;port=$(jq -r '.localPort'<<<"$s");remote=$(jq -r '.remotePort'<<<"$s")
  if (( windows_mode ));then result=$(ps_request "$(jq -cn --argjson s "$s" '{action:"probe",localPort:$s.localPort,remotePort:$s.remotePort,addresses:$s.addresses}')")||return 2;jq -e '.healthy==true' >/dev/null 2>&1<<<"$result";return $?;fi
  for address in $(jq -r '.addresses[]'<<<"$s");do
    if (( remote==27017 ));then
      command -v python3 >/dev/null 2>&1||return 2
      if python3 - "$address" "$port" <<'PY'
import socket, struct, sys
host, port = sys.argv[1], int(sys.argv[2])
def cstr(v): return v.encode() + b'\0'
doc = b'\x10' + cstr('hello') + struct.pack('<i', 1)
value = b'admin\0'
doc += b'\x02' + cstr('$db') + struct.pack('<i', len(value)) + value
doc = struct.pack('<i', len(doc) + 5) + doc + b'\0'
request = struct.pack('<iiii', 21 + len(doc), 1, 0, 2013) + struct.pack('<iB', 0, 0) + doc
def exact(sock, length):
    chunks=[]
    while length:
        part=sock.recv(length)
        if not part: raise OSError()
        chunks.append(part);length-=len(part)
    return b''.join(chunks)
def cstring(data, offset):
    end=data.index(b'\0',offset);return data[offset:end],end+1
def value_size(kind,data,offset):
    if kind in (1,9,17,18): return 8
    if kind in (2,13,14,12):
        length=struct.unpack_from('<i',data,offset)[0]
        return 4+length+(12 if kind==12 else 0)
    if kind in (3,4,15): return struct.unpack_from('<i',data,offset)[0]
    if kind==5: return 5+struct.unpack_from('<i',data,offset)[0]
    if kind in (6,10,127,255): return 0
    if kind==7: return 12
    if kind==8: return 1
    if kind==11:
        _,p=cstring(data,offset);_,p=cstring(data,p);return p-offset
    if kind==16: return 4
    if kind==19: return 16
    raise ValueError()
try:
    with socket.create_connection((host,port),timeout=1) as sock:
        sock.settimeout(1);sock.sendall(request);header=exact(sock,16)
        size,_,_,opcode=struct.unpack('<iiii',header)
        if size<21 or size>65536 or opcode!=2013: raise ValueError()
        body=exact(sock,size-16)
        if body[4]!=0: raise ValueError()
        data=body[5:];declared=struct.unpack_from('<i',data)[0]
        if declared!=len(data): raise ValueError()
        offset=4;ok=None
        while offset<len(data)-1:
            kind=data[offset];offset+=1;name,offset=cstring(data,offset);value_offset=offset
            if name==b'ok':
                if kind==1: ok=struct.unpack_from('<d',data,value_offset)[0]
                elif kind==16: ok=struct.unpack_from('<i',data,value_offset)[0]
                elif kind==18: ok=struct.unpack_from('<q',data,value_offset)[0]
                elif kind==8: ok=bool(data[value_offset])
                break
            offset+=value_size(kind,data,offset)
        if ok!=1: raise ValueError()
except Exception:
    sys.exit(1)
PY
      then return 0;fi
    elif [[ "$address" == ::1 ]];then nc -6 -z -w 1 ::1 "$port" >/dev/null 2>&1&&return 0
    else nc -z -w 1 "$address" "$port" >/dev/null 2>&1&&return 0;fi
  done
  return 1
}
stop_exact(){
  local p=$1 s=$2 req pid created executable cwd args_json current_args owners_json owner_count
  if (( windows_mode ));then
    req=$(jq -cn --argjson p "$p" --argjson s "$s" '{action:"stop",pid:$p.pid,created:$p.createTime,executable:$s.executable,workingDir:$s.workingDir,args:$s.args,localPort:$s.localPort}')
    ps_request "$req">/dev/null;return $?
  fi
  pid=$(jq -r '.pid'<<<"$p");created=$(jq -r '.createTime'<<<"$p");executable=$(readlink -f "/proc/$pid/exe")||return 1;cwd=$(readlink -f "/proc/$pid/cwd")||return 1
  [[ "$(unix_process_start "$pid")" == "$created" && "$executable" == "$(jq -r '.executable'<<<"$s")" && "$cwd" == "$(jq -r '.workingDir'<<<"$s")" ]]||return 1
  current_args=$(unix_process_args "$pid" "$executable")||return 1
  [[ "$current_args" == "$(jq -c '.args'<<<"$s")" ]]||return 1
  owners_json=$(unix_port_owners "$(jq -r '.localPort'<<<"$s")")||return 2
  owner_count=$(jq '[.[].pid]|unique|length'<<<"$owners_json")
  if (( owner_count>0 ));then
    [[ "$owner_count" == 1 && "$(jq -r '.[0].pid'<<<"$owners_json")" == "$pid" ]]||return 1
    jq -e 'all(.[]; .address|test("^(127\\.|::1$)"))' >/dev/null 2>&1<<<"$owners_json"||return 1
  fi
  [[ "$(unix_process_start "$pid")" == "$created" ]]||return 1
  kill "$pid"
}
valid_spec(){
  local s=$1 exe cwd args lp rp addr; jq -e 'type=="object" and (.id|type=="string") and (.executable|type=="string") and (.workingDir|type=="string") and (.args|type=="array" and length>0) and (.localPort|type=="number" and .>=1 and .<=65535) and (.remotePort|type=="number" and .>=1 and .<=65535) and (.addresses|type=="array" and length>0) and ((.recoveredFrom? // "")|type=="string")' >/dev/null 2>&1<<<"$s"||return 1
  exe=$(jq -r '.executable'<<<"$s");cwd=$(jq -r '.workingDir'<<<"$s");args=$(jq -c '.args'<<<"$s")
  local exe_base=${exe##*/};exe_base=${exe_base##*\\}
  if (( windows_mode ));then [[ "$exe" =~ ^[A-Za-z]:[\\\\/]&&"$cwd" =~ ^[A-Za-z]:[\\\\/] ]]||return 1
  else [[ "$exe" == /*&&"$cwd" == /* ]];fi
  [[ "$exe_base" == kubectl.exe || "$exe_base" == kubectl ]]||return 1
  local -a a;mapfile -t a < <(jq -r '.[]'<<<"$args");parse_args a||return 1
  lp=$(jq -r '.localPort'<<<"$s");rp=$(jq -r '.remotePort'<<<"$s");addr=$(jq -c '.addresses'<<<"$s")
  [[ "$lp" == "$parsed_lp"&&"$rp" == "$parsed_rp"&&"$addr" == "$parsed_addr_json" ]]
}
path_to_bash(){ if (( windows_mode ));then cygpath -u "$1";else printf '%s' "$1";fi; }
resolve_missing_kubeconfig(){
  local s=$1 exe cwd kubeconfig_path contexts_output profile_output profile context result target expected candidate='' matches=0 reachable=0 query_errors=0 old_id recovered_from rebuilt_json new_spec i arg status
  local -a a profile_names configured_contexts contexts rebuilt namespace_arg=() validation_context=()
  mapfile -t a < <(jq -r '.args[]'<<<"$s");parse_args a||return 1
  recovered_from=$(jq -r '.recoveredFrom // empty'<<<"$s")
  [[ -n "$parsed_kubeconfig"||-n "$recovered_from" ]]||{ printf '%s' "$s";return 0; }
  target=$parsed_resource;expected=${target##*/}
  exe=$(path_to_bash "$(jq -r '.executable'<<<"$s")")||return 1
  cwd=$(path_to_bash "$(jq -r '.workingDir'<<<"$s")")||return 1
  if [[ -n "$parsed_kubeconfig" ]];then
    kubeconfig_path=$(path_to_bash "$parsed_kubeconfig")||return 1
    [[ "$kubeconfig_path" == /* ]]||kubeconfig_path="$cwd/$kubeconfig_path"
    if [[ -n "$parsed_namespace" ]];then namespace_arg=(--namespace "$parsed_namespace");fi
    if [[ -n "$parsed_context" ]];then validation_context=(--context "$parsed_context");fi
    if [[ -f "$kubeconfig_path"&&-z "$recovered_from" ]];then
      if result=$(cd "$cwd"&&MSYS2_ARG_CONV_EXCL='*' "$exe" --kubeconfig "$parsed_kubeconfig" "${validation_context[@]}" get "$target" "${namespace_arg[@]}" -o name --request-timeout=5s 2>&1);then
        result=${result%$'\r'}
        if [[ -n "$result"&&"$result" != *$'\n'*&&"${result##*/}" == "$expected" ]];then printf '%s' "$s";return 0;fi
        return 1
      elif [[ "$result" != *"(NotFound)"*&&"$result" != *"Unable to connect to the server"*&&"$result" != *"The connection to the server"*&&"$result" != *"no such host"*&&"$result" != *"dial tcp"*&&"$result" != *"i/o timeout"*&&"$result" != *"context deadline exceeded"*&&"$result" != *"request timed out"* ]];then
        return 1
      fi
    fi
  fi
  [[ -x "$exe"&&-d "$cwd" ]]||return 1
  profile_output=$(minikube profile list -o json 2>/dev/null)||return 1
  jq -e 'type=="object" and (.valid|type=="array")' >/dev/null 2>&1<<<"$profile_output"||return 1
  mapfile -t profile_names < <(jq -r '.valid[]?|.Name // empty'<<<"$profile_output")
  ((${#profile_names[@]}>0))||return 1
  contexts_output=$(cd "$cwd"&&MSYS2_ARG_CONV_EXCL='*' "$exe" config get-contexts -o name 2>/dev/null)||return 1
  mapfile -t configured_contexts<<<"$contexts_output"
  if [[ -n "$parsed_context"&&-z "$recovered_from" ]];then
    for profile in "${profile_names[@]}";do [[ "$parsed_context" == "$profile" ]]&&contexts+=("$parsed_context");done
  else
    for profile in "${profile_names[@]}";do
      for context in "${configured_contexts[@]}";do
        context=${context%$'\r'}
        [[ -n "$context"&&"$context" == "$profile" ]]&&contexts+=("$context")
      done
    done
  fi
  ((${#contexts[@]}>0))||return 1
  [[ -n "$parsed_namespace" ]]&&namespace_arg=(--namespace "$parsed_namespace")
  for context in "${contexts[@]}";do
    context=${context%$'\r'}
    [[ -n "$context" ]]||continue
    if result=$(cd "$cwd"&&MSYS2_ARG_CONV_EXCL='*' "$exe" --context "$context" get "$target" "${namespace_arg[@]}" -o name --request-timeout=5s 2>&1);then
      result=${result%$'\r'}
      if [[ -z "$result" ]];then reachable=$((reachable+1));
      elif [[ "$result" != *$'\n'*&&"${result##*/}" == "$expected" ]];then candidate=$context;matches=$((matches+1));
      else query_errors=$((query_errors+1));fi
    elif [[ "$result" == *"(NotFound)"* ]];then
      reachable=$((reachable+1))
    elif [[ "$result" != *"Unable to connect to the server"*&&"$result" != *"The connection to the server"*&&"$result" != *"no such host"*&&"$result" != *"dial tcp"*&&"$result" != *"i/o timeout"*&&"$result" != *"context deadline exceeded"*&&"$result" != *"request timed out"* ]];then
      query_errors=$((query_errors+1))
    fi
  done
  if ((matches==0&&reachable>0&&query_errors==0));then return 3;fi
  ((matches==1&&query_errors==0))||return 1
  mapfile -t a < <(jq -r '.args[]'<<<"$s");rebuilt=()
  for ((i=0;i<${#a[@]};i++));do
    arg=${a[$i]}
    if [[ "$arg" == --kubeconfig ]];then ((i+1<${#a[@]}))||return 1;i=$((i+1));continue;fi
    [[ "$arg" == --kubeconfig=* ]]&&continue
    if [[ -n "$recovered_from"&&"$arg" == --context ]];then ((i+1<${#a[@]}))||return 1;i=$((i+1));continue;fi
    [[ -n "$recovered_from"&&"$arg" == --context=* ]]&&continue
    if [[ "$arg" == port-forward&&(-z "$parsed_context"||-n "$recovered_from") ]];then rebuilt+=(--context "$candidate");fi
    rebuilt+=("$arg")
  done
  rebuilt_json=$(printf '%s\n' "${rebuilt[@]}"|jq -R .|jq -cs .)||return 1
  old_id=$(jq -r '.recoveredFrom // .id'<<<"$s")
  new_spec=$(make_spec "$(jq -r '.executable'<<<"$s")" "$(jq -r '.workingDir'<<<"$s")" "$rebuilt_json")||return 1
  jq -cn --argjson spec "$new_spec" --arg old "$old_id" '$spec+{recoveredFrom:$old}'
}
save_state(){ local data=$1 tmp="$state_file.tmp.$$";printf '%s\n' "$data">"$tmp"&&chmod 600 "$tmp" 2>/dev/null||return 1;mv -f "$tmp" "$state_file"; }
report_mapping(){
  local name=$1 port=$2 remote=$3 status=$4 detail=${5:-}
  if [[ -n "${reassigned_from:-}" ]];then
    if [[ "$status" == 'NOT HEALTHY' ]];then [[ -z "$detail" ]]||detail="$detail; ";detail+="reassigned from local $reassigned_from"
    elif [[ "$status" == 'HEALTHY' ]];then detail="reassigned from local $reassigned_from";fi
  fi
  printf '%s | local %s -> remote %s | %s' "$name" "$port" "$remote" "$status"
  if [[ "$status" == 'NOT HEALTHY' && -n "$detail" ]];then printf ' (%s)' "$detail";fi
  if [[ "$status" == 'HEALTHY' && -n "${reassigned_from:-}" ]];then printf ' (%s)' "$detail";fi
  printf '\n'
}
report_replaced_mapping(){
  local name=$1 port=$2 remote=$3 replacement=$4
  printf '%s | local %s -> remote %s | NOT HEALTHY (replaced by local %s)\n' "$name" "$port" "$remote" "$replacement"
}

saved='[]'
if [[ -f "$state_file" ]];then saved=$(cat "$state_file")|| { printf 'Saved Minikube job state could not be read.\n';exit 2; };jq -e 'type=="array"' >/dev/null 2>&1<<<"$saved"|| { printf 'Saved Minikube job state is invalid.\n';exit 2; };fi
while IFS= read -r s;do [[ -n "$s" ]]||continue;valid_spec "$s"|| { printf 'A saved kubectl port-forward definition is unsafe.\n';exit 2; };done<<<"$(jq -c '.[]'<<<"$saved")"
legacy_specs='[]'
jobs_file="$state_dir/jobs.json"
job_id=${NALA_JOB_ID:-minikube-port-forwards}
if [[ -f "$jobs_file" ]];then
  legacy_raw=$(jq -ce --arg id "$job_id" 'if (.jobs|type)!="array" then error else ([.jobs[]|select(.id==$id)|(.forwardSpecs//[])]|if all(.[];type=="array") then add else error end) end' "$jobs_file" 2>/dev/null)|| { printf 'Existing Minikube port-forward state could not be read.\n';exit 2; }
  (( $(jq 'length'<<<"$legacy_raw")<=128 ))|| { printf 'Existing Minikube port-forward state contains too many definitions.\n';exit 2; }
  while IFS= read -r legacy;do
    [[ -n "$legacy" ]]||continue
    valid_spec "$legacy"|| { printf 'An older saved port-forward definition is unsafe.\n';exit 2; }
    rebuilt=$(make_spec "$(jq -r '.executable'<<<"$legacy")" "$(jq -r '.workingDir'<<<"$legacy")" "$(jq -c '.args'<<<"$legacy")")|| { printf 'An older saved port-forward command could not be converted safely.\n';exit 2; }
    [[ "$(jq -r '.localPort'<<<"$legacy")" == "$(jq -r '.localPort'<<<"$rebuilt")" && "$(jq -r '.remotePort'<<<"$legacy")" == "$(jq -r '.remotePort'<<<"$rebuilt")" && "$(jq -c '.addresses'<<<"$legacy")" == "$(jq -c '.addresses'<<<"$rebuilt")" ]]|| { printf 'An older saved port-forward mapping did not match its command.\n';exit 2; }
    legacy_specs=$(jq -cn --argjson all "$legacy_specs" --argjson spec "$rebuilt" '$all+[$spec]')||exit 2
  done<<<"$(jq -c '.[]'<<<"$legacy_raw")"
  legacy_specs=$(jq -cn --argjson current "$saved" --argjson old "$legacy_specs" '[ $old[] as $item | select(all($current[]; (.recoveredFrom // "") != $item.id)) | $item]')|| { printf 'Existing Minikube port-forward state could not be reconciled.\n';exit 2; }
fi
saved=$(jq -cn --argjson current "$saved" --argjson legacy "$legacy_specs" '[$current[],$legacy[]]|unique_by(.id)|sort_by(.localPort)')||exit 2
(( $(jq 'length'<<<"$saved")<=128 ))|| { printf 'Saved Minikube port-forward state contains too many definitions.\n';exit 2; }
data=$(scan_forwards)|| { printf 'Local kubectl port-forward processes could not be inspected.\n';exit 2; }
discover "$data"||exit 2
live_specs=$live
live_only=$(jq -c '[.[]|del(.pid,.createTime)]'<<<"$live_specs")
live_only=$(jq -cn --argjson s "$saved" --argjson l "$live_only" '[ $l[] | . as $process | select(all($s[]; .localPort != $process.localPort)) ]')||exit 2
specs=$(jq -cn --argjson s "$saved" --argjson l "$live_only" '[$s[],$l[]]|unique_by(.id)|sort_by(.localPort)')
(( $(jq 'length'<<<"$specs")<=128 ))|| { printf 'More than 128 kubectl port-forwards were discovered; no process was changed.\n';exit 2; }
retired_lines=();retired_specs='[]';replacement_failures='[]'
while IFS= read -r spec;do
  [[ -n "$spec" ]]||continue
  port=$(jq -r '.localPort'<<<"$spec");remote=$(jq -r '.remotePort'<<<"$spec")
  if port_is_excluded "$port";then
    if healthy_replacement "$spec" "$port";then
      mapping_args=();mapfile -t mapping_args < <(jq -r '.args[]'<<<"$spec")
      if parse_args mapping_args;then
        replacement_port=$(jq -r '.localPort'<<<"$healthy_replacement_result")
        retired_lines+=("$(jq -cn --arg name "$parsed_resource" --argjson port "$port" --argjson remote "$remote" --argjson replacement "$replacement_port" '{name:$name,port:$port,remote:$remote,replacement:$replacement}')")
        continue
      fi
    else
      replacement_failures=$(jq -cn --argjson old "$replacement_failures" --arg id "$(jq -r '.id'<<<"$spec")" --arg reason "$healthy_replacement_reason" '$old+[{id:$id,reason:$reason}]')||exit 2
    fi
  fi
  retired_specs=$(jq -cn --argjson all "$retired_specs" --argjson spec "$spec" '$all+[$spec]')||exit 2
done<<<"$(jq -c '.[]'<<<"$specs")"
specs=$retired_specs
dupe_ports=$(jq -c '[group_by(.localPort)[]|select(length>1)|.[0].localPort]'<<<"$specs")||exit 2
if (( ! windows_mode ))&&! command -v python3 >/dev/null 2>&1&&jq -e 'any(.[];.remotePort==27017)' >/dev/null 2>&1<<<"$specs";then printf 'python3 is required to verify MongoDB port-forwards on this operating system.\n';exit 2;fi
healthy_count=0;restarted_count=0;unavailable_count=0;retired_count=${#retired_lines[@]}
save_state "$specs"|| { printf 'Minikube job state could not be saved.\n';exit 2; }
if [[ "$(jq 'length'<<<"$specs")" == 0 ]];then printf 'No eligible kubectl port-forwards are currently configured.\n';exit 0;fi

while IFS= read -r spec;do
  [[ -n "$spec" ]]||continue
  id=$(jq -r '.id'<<<"$spec");port=$(jq -r '.localPort'<<<"$spec");remote=$(jq -r '.remotePort'<<<"$spec")
  reassigned_from=''
  mapping_args=();mapfile -t mapping_args < <(jq -r '.args[]'<<<"$spec")
  if ! parse_args mapping_args;then report_mapping 'unknown forward' "$port" "$remote" 'NOT HEALTHY' 'saved command could not be parsed';unavailable_count=$((unavailable_count+1));continue;fi
  forward_name=$parsed_resource
  if jq -e --argjson port "$port" 'any(.[]; . == $port)' >/dev/null 2>&1<<<"$dupe_ports";then report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'conflicting local-port mappings';unavailable_count=$((unavailable_count+1));continue;fi
  recovered_from=$(jq -r '.recoveredFrom // empty'<<<"$spec")
  matches=$(jq -c --arg id "$id" '[.[]|select(.id==$id)]'<<<"$live_specs");mc=$(jq 'length'<<<"$matches")
  os=$(owners "$port")|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'local port owner could not be inspected';unavailable_count=$((unavailable_count+1));continue; }
  jq -e 'type=="array" and all(.[];(.pid|type=="number") and (.address|type=="string"))' >/dev/null 2>&1<<<"$os"|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'local port owner identity is invalid';unavailable_count=$((unavailable_count+1));continue; }
  oc=$(jq '[.[].pid]|unique|length'<<<"$os")
  current='';if ((mc==1));then current=$(jq -c '.[0]'<<<"$matches");fi
  if ((oc>0));then
    owner_pid=$(jq -r '.[0].pid'<<<"$os")
    exact_owner=0
    if ((mc==1))&&[[ "$(jq -r '.pid'<<<"$current")" == "$owner_pid" ]];then exact_owner=1;fi
    if ((exact_owner));then
      if probe "$spec";then report_mapping "$forward_name" "$port" "$remote" 'HEALTHY';healthy_count=$((healthy_count+1));continue;fi
      report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'matching kubectl owner did not respond; left untouched';unavailable_count=$((unavailable_count+1));continue
    else
      owner_spec=$(matching_live_owner "$spec" "$os")||owner_spec=''
      if [[ -n "$owner_spec" ]];then
        if probe "$spec";then report_mapping "$forward_name" "$port" "$remote" 'HEALTHY' 'verified matching kubectl forward';healthy_count=$((healthy_count+1));continue;fi
        report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'matching kubectl owner did not respond; left untouched';unavailable_count=$((unavailable_count+1));continue
      fi
      conflict_reason='different process owns the port; left untouched'
      if jq -e 'any(.[];(.address|test("^(127\\.|::1$)"))|not)' >/dev/null 2>&1<<<"$os";then conflict_reason='non-loopback owner left untouched'
      elif ((oc>1));then conflict_reason='multiple local owners left untouched';fi
      if ((mc==0));then
        replacement_port=$(find_reassignment_port "$port");replacement_status=$?
        if ((replacement_status==0));then
          replacement_spec=$(reassign_spec_local_port "$spec" "$replacement_port")|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved mapping could not be reassigned safely';unavailable_count=$((unavailable_count+1));continue; }
          reassigned_from=$port
          reserved_reassignment_ports+=("$replacement_port")
          spec=$replacement_spec;port=$replacement_port
        else
          if ((replacement_status==2));then conflict_detail="$conflict_reason; replacement port safety could not be verified"
          else conflict_detail="$conflict_reason; no free replacement port was found in 30000-32767";fi
          report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' "$conflict_detail";unavailable_count=$((unavailable_count+1));continue
        fi
      else
        report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' "$conflict_reason";unavailable_count=$((unavailable_count+1));continue
      fi
    fi
  fi
  if ((mc>1));then report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'multiple matching kubectl processes';unavailable_count=$((unavailable_count+1));continue;fi
  if port_is_excluded "$port";then
    replacement_reason=$(jq -r --arg id "$id" '[.[]|select(.id==$id)|.reason][0] // empty'<<<"$replacement_failures")
    if [[ -n "$replacement_reason" ]];then report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' "Windows excludes this port; $replacement_reason"
    else report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'port is excluded by Windows';fi
    unavailable_count=$((unavailable_count+1));continue
  fi
  if launch_spec=$(resolve_missing_kubeconfig "$spec");then
    :
  else
    status=$?
    if ((status==3));then
      if [[ -n "$recovered_from" ]]&&((mc==1));then stop_exact "$current" "$spec"|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'stale forward could not be stopped safely';unavailable_count=$((unavailable_count+1));continue; };fi
      report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved target was not found in a responsive Minikube context';unavailable_count=$((unavailable_count+1));continue
    fi
    report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved kubeconfig could not be resolved safely';unavailable_count=$((unavailable_count+1));continue
  fi
  launch_id=$(jq -r '.id'<<<"$launch_spec")
  if [[ "$launch_id" == "$id" ]]&&((mc==1&&oc==1))&&probe "$launch_spec";then report_mapping "$forward_name" "$port" "$remote" 'HEALTHY';healthy_count=$((healthy_count+1));continue;fi
  if ((mc==1));then stop_exact "$current" "$spec"|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'process identity changed; left untouched';unavailable_count=$((unavailable_count+1));continue; };fi
  free=0;owners_error=0;for _ in {1..50};do os=$(owners "$port")|| { owners_error=1;break; };if [[ "$(jq '[.[].pid]|unique|length'<<<"$os")" == 0 ]];then free=1;break;fi;sleep .1;done
  if ((owners_error));then report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'local port could not be rechecked';unavailable_count=$((unavailable_count+1));continue;fi
  if ((!free));then report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'local port is still occupied';unavailable_count=$((unavailable_count+1));continue;fi
  exe=$(path_to_bash "$(jq -r '.executable'<<<"$launch_spec")");cwd=$(path_to_bash "$(jq -r '.workingDir'<<<"$launch_spec")");mapfile -t args < <(jq -r '.args[]'<<<"$launch_spec")
  parse_args args|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved kubectl command is unsupported';unavailable_count=$((unavailable_count+1));continue; }
  pod_running_timeout_seconds=$parsed_pod_running_timeout_seconds
  [[ -x "$exe"&&-d "$cwd"&&${#args[@]} -gt 0 ]]|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved command or working directory is unavailable';unavailable_count=$((unavailable_count+1));continue; }
  original_dir=$PWD
  cd "$cwd"|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'saved working directory is unavailable';unavailable_count=$((unavailable_count+1));continue; }
  MSYS2_ARG_CONV_EXCL='*' "$exe" "${args[@]}" >/dev/null 2>&1 &
  cd "$original_dir"|| { report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'job working directory could not be restored';exit 2; }
  started='';ready=0
  ready_deadline=$((SECONDS+pod_running_timeout_seconds+5))
  while ((SECONDS<ready_deadline));do
    data=$(scan_port "$port")||break;discover "$data"||break
    found=$(jq -c --arg id "$launch_id" '[.[]|select(.id==$id)]'<<<"$live");fc=$(jq 'length'<<<"$found")
    if ((fc==1));then
      started=$(jq -c '.[0]'<<<"$found");printf 'NALA_SCRIPT_CHILD:%s\n' "$(jq -r '.pid'<<<"$started")"
      os=$(owners "$port")||break
      if jq -e --argjson p "$(jq -r '.pid'<<<"$started")" 'type=="array" and length>0 and all(.[];.pid==$p and ((.address|startswith("127.")) or .address=="::1"))' >/dev/null 2>&1<<<"$os"&&probe "$launch_spec";then ready=1;break;fi
    elif ((fc>1));then break;fi
    sleep .25
  done
  if ((ready==0));then [[ -z "$started" ]]||stop_exact "$started" "$launch_spec" >/dev/null 2>&1||true;report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'forward did not become ready';unavailable_count=$((unavailable_count+1));continue;fi
  specs=$(jq -cn --argjson all "$specs" --arg id "$id" --argjson s "$launch_spec" '[ $all[] | select(.id!=$id and .localPort!=$s.localPort) ] + [$s] | unique_by(.id) | sort_by(.localPort)')|| { stop_exact "$started" "$launch_spec" >/dev/null 2>&1||true;report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'recovered mapping could not be saved';unavailable_count=$((unavailable_count+1));continue; }
  save_state "$specs"|| { stop_exact "$started" "$launch_spec" >/dev/null 2>&1||true;report_mapping "$forward_name" "$port" "$remote" 'NOT HEALTHY' 'recovered mapping could not be saved';unavailable_count=$((unavailable_count+1));continue; }
  report_mapping "$forward_name" "$port" "$remote" 'HEALTHY' 'restarted'
  healthy_count=$((healthy_count+1))
  restarted_count=$((restarted_count+1))
done<<<"$(jq -c '.[]'<<<"$specs")"
for retired in "${retired_lines[@]}";do
  report_replaced_mapping "$(jq -r '.name'<<<"$retired")" "$(jq -r '.port'<<<"$retired")" "$(jq -r '.remote'<<<"$retired")" "$(jq -r '.replacement'<<<"$retired")"
done
((unavailable_count==0))
