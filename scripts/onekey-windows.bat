@echo off
setlocal EnableExtensions
title Xu-One + Xu Windows one-key install/upgrade

rem ============================================================
rem  Xu-One (TCP) + Xu (UDP) Windows client one-key installer
rem  Double-click to run; auto-elevates to Administrator.
rem  Local packages: put xuone-client*.exe / xu-windows-amd64.zip
rem    next to this bat or in update\ ; otherwise downloads latest
rem    GitHub Release automatically.
rem  Configs: put server-generated kcp.yaml / xu-client.yaml into
rem    client-configs\ ; they are installed with backup of old ones.
rem  Extra server node: onekey-windows.bat -Node <name> [-Ssh root@host] [-SshPort 22]
rem    (configs fetched via ssh from /etc/xu-one/client-bundle, or from client-configs-<name>\;
rem     uses local 1082/10809, creates tasks XuOneClient-<name>/XuOneUdpClient-<name>, adds FlClash nodes xu-<name>-tcp/udp)
rem  Switches: -DryRun (plan only)  -LocalOnly (no download)
rem            -NoSmoke (skip connectivity test)
rem ============================================================

net session >nul 2>&1
if not "%errorlevel%"=="0" (
  echo Requesting administrator privileges, click Yes in the UAC prompt...
  powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath '%~f0' -ArgumentList '%*' -Verb RunAs"
  exit /b
)

powershell -NoProfile -ExecutionPolicy Bypass -Command "$raw=[IO.File]::ReadAllText('%~f0',[Text.Encoding]::UTF8); $m='#__PS'+'1__'; $i=$raw.IndexOf($m); if($i -lt 0){Write-Host 'PS payload missing'; exit 9}; $env:XUONE_BAT_DIR='%~dp0'; $env:XUONE_ARGS='%*'; Invoke-Expression $raw.Substring($i)"
set "RC=%ERRORLEVEL%"
echo.
if "%RC%"=="0" (echo Done.) else (echo FAILED with exit code %RC%, see messages above.)
pause
exit /b %RC%

#__PS1__
# ================= Xu-One + Xu Windows installer (PowerShell) =================
$ErrorActionPreference = 'Stop'
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch {}
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072

$BatDir     = $env:XUONE_BAT_DIR
$ArgsRaw    = $env:XUONE_ARGS
$DryRun     = $ArgsRaw -match '-DryRun'
$LocalOnly  = $ArgsRaw -match '-LocalOnly'
$NoSmoke    = $ArgsRaw -match '-NoSmoke'
$InstallDir = 'C:\Program Files\XuOne-2'
$LogDir     = 'C:\ProgramData\XuOne\logs'
$TaskTcp    = 'XuOneClient2'
$TaskUdp    = 'XuOneUdpClient'
$Stamp      = Get-Date -Format 'yyyyMMdd-HHmmss'
$BackupDir  = Join-Path $InstallDir ('backup\' + $Stamp)
$Work       = Join-Path $env:TEMP ('xuone-onekey-' + (Get-Random))

function Info($m){ Write-Host ('[xu-one] ' + $m) -ForegroundColor Green }
function Warn($m){ Write-Host ('[xu-one] ' + $m) -ForegroundColor Yellow }
function Die($m){ Write-Host ('[xu-one] ERROR: ' + $m) -ForegroundColor Red; exit 1 }

function Download($url, $dest){
  $urls = @($url, ('https://ghproxy.net/' + $url), ('https://gh-proxy.com/' + $url))
  foreach($u in $urls){
    try {
      if (Get-Command curl.exe -ErrorAction SilentlyContinue) {
        $a = @('-fsSL','--connect-timeout','15','--max-time','180','--retry','1','-o',$dest)
        if ($script:ProxyUrl) { $a += @('-x', $script:ProxyUrl) } else { $a += @('--noproxy','*') }
        $a += $u
        & curl.exe @a
        if ($LASTEXITCODE -eq 0 -and (Test-Path $dest) -and (Get-Item $dest).Length -gt 0) { return $true }
      } else {
        Invoke-WebRequest -UseBasicParsing -Uri $u -OutFile $dest -TimeoutSec 180
        if (Test-Path $dest) { return $true }
      }
    } catch {}
    if (Test-Path $dest) { Remove-Item $dest -Force -ErrorAction SilentlyContinue }
  }
  return $false
}
function Get-LatestTag($repo){
  try {
    $a = @('-s','-o','NUL','-w','%{redirect_url}','--connect-timeout','15')
    if ($script:ProxyUrl) { $a += @('-x', $script:ProxyUrl) } else { $a += @('--noproxy','*') }
    $a += ('https://github.com/' + $repo + '/releases/latest')
    $r = & curl.exe @a
    if ($r -match '/tag/([^/\s]+)$') { return $Matches[1] }
  } catch {}
  return $null
}
function Find-Local($patterns){
  foreach($d in @($BatDir, (Join-Path $BatDir 'update'))){
    if (-not (Test-Path $d)) { continue }
    foreach($p in $patterns){
      $f = Get-ChildItem -Path $d -Filter $p -File -ErrorAction SilentlyContinue |
           Where-Object { $_.Name -notmatch '\.bak' } |
           Sort-Object LastWriteTime -Descending | Select-Object -First 1
      if ($f) { return $f.FullName }
    }
  }
  return $null
}
function Config-OK($path){
  if (-not (Test-Path $path)) { return $false }
  $c = Get-Content -LiteralPath $path -Raw
  return ($c -notmatch 'CHANGE_ME|REPLACE_WITH|SERVER_IP')
}
function Get-Sha256($path){
  $sha = [System.Security.Cryptography.SHA256]::Create()
  try {
    $fs = [IO.File]::OpenRead($path)
    try { return (($sha.ComputeHash($fs) | ForEach-Object { $_.ToString('x2') }) -join '') } finally { $fs.Dispose() }
  } finally { $sha.Dispose() }
}
function Stop-OurProcess($exeName, $dir){
  Get-CimInstance Win32_Process -Filter ("Name='" + $exeName + "'") -ErrorAction SilentlyContinue | ForEach-Object {
    $cl = $_.CommandLine
    if ($cl -and $cl -like ('*' + $dir + '*')) {
      Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue
    }
  }
}
function Ensure-Task($name, $exe, $arg){
  $action    = New-ScheduledTaskAction -Execute $exe -Argument $arg
  $trigger   = New-ScheduledTaskTrigger -AtStartup
  $principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
  $settings  = New-ScheduledTaskSettingsSet -RestartInterval (New-TimeSpan -Minutes 1) -RestartCount 999 -ExecutionTimeLimit (New-TimeSpan -Seconds 0) -MultipleInstances IgnoreNew -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
  Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
}

# ================= 追加节点模式 (-Node <name>) =================
# 用途: 已有主节点(1081/10808)后, 用第二台服务器(如破云)的配置再装一套本地客户端。
#   onekey-windows.bat -Node brea            # 读 client-configs-brea\ , 本地端口 1082(TCP)/10809(UDP)
#   onekey-windows.bat -Node brea -TcpPort 1083 -UdpPort 10810
$NodeName = $null
if ($ArgsRaw -match '-Node\s+([A-Za-z0-9_\-]+)') { $NodeName = $Matches[1] }
if ($NodeName) {
  $NTcp    = 'xu-' + $NodeName + '-tcp'
  $NUdp    = 'xu-' + $NodeName + '-udp'
  $nTcpTask = 'XuOneClient-' + $NodeName
  $nUdpTask = 'XuOneUdpClient-' + $NodeName
  $nTcpCfg  = Join-Path $InstallDir ('kcp-' + $NodeName + '.yaml')
  $nUdpCfg  = Join-Path $InstallDir ('xu-client-' + $NodeName + '.yaml')
  $nCfgSrc  = Join-Path $BatDir ('client-configs-' + $NodeName)
  # 端口: 同名节点已存在 → 沿用现有端口; 新节点 → 自动取下一个未用端口 (TCP 从 1082 起 / UDP 从 10809 起)
  $TcpPort = 0; $UdpPort = 0
  if (Test-Path $nTcpCfg) { $m = [regex]::Match((Get-Content $nTcpCfg -Raw), 'listen:\s*"?127\.0\.0\.1:(\d+)'); if ($m.Success) { $TcpPort = [int]$m.Groups[1].Value } }
  if (Test-Path $nUdpCfg) { $m = [regex]::Match((Get-Content $nUdpCfg -Raw), 'socks5:\s*"?127\.0\.0\.1:(\d+)'); if ($m.Success) { $UdpPort = [int]$m.Groups[1].Value } }
  if ($TcpPort -eq 0) {
    $TcpPort = 1082
    foreach($cf in (Get-ChildItem $InstallDir -Filter 'kcp-*.yaml' -File -ErrorAction SilentlyContinue)) {
      $m = [regex]::Match((Get-Content $cf.FullName -Raw), 'listen:\s*"?127\.0\.0\.1:(\d+)')
      if ($m.Success -and ([int]$m.Groups[1].Value -ge $TcpPort)) { $TcpPort = [int]$m.Groups[1].Value + 1 }
    }
  }
  if ($UdpPort -eq 0) {
    $UdpPort = 10809
    foreach($cf in (Get-ChildItem $InstallDir -Filter 'xu-client-*.yaml' -File -ErrorAction SilentlyContinue)) {
      $m = [regex]::Match((Get-Content $cf.FullName -Raw), 'socks5:\s*"?127\.0\.0\.1:(\d+)')
      if ($m.Success -and ([int]$m.Groups[1].Value -ge $UdpPort)) { $UdpPort = [int]$m.Groups[1].Value + 1 }
    }
  }
  if ($ArgsRaw -match '-TcpPort\s+(\d+)') { $TcpPort = [int]$Matches[1] }
  if ($ArgsRaw -match '-UdpPort\s+(\d+)') { $UdpPort = [int]$Matches[1] }
  # -Ssh root@1.2.3.4 [-SshPort 22]: 直接从服务器 /etc/xu-one/client-bundle 拉两份配置, 不用手动拷
  $SshTarget = $null; $SshPort = '22'
  if ($ArgsRaw -match '-Ssh\s+(\S+)') { $SshTarget = $Matches[1] }
  if ($ArgsRaw -match '-SshPort\s+(\d+)') { $SshPort = $Matches[1] }
  $nTcpLog  = Join-Path $LogDir ('client-' + $NodeName + '.log')
  $nUdpLog  = Join-Path $LogDir ('xu-client-' + $NodeName + '.log')
  $nTcpExe  = Join-Path $InstallDir 'xuone-client.exe'
  $nUdpExe  = Join-Path $InstallDir 'xu.exe'
  Info ('追加节点模式: ' + $NodeName + '  TCP 127.0.0.1:' + $TcpPort + ' / UDP 127.0.0.1:' + $UdpPort)
  if (-not (Test-Path $nCfgSrc) -and $SshTarget) {
    if (-not (Get-Command ssh.exe -ErrorAction SilentlyContinue)) { Die ('本机没有 ssh.exe：请把服务器 /etc/xu-one/client-bundle 的 kcp.yaml 与 xu-client.yaml 放到 ' + $nCfgSrc) }
    Info ('  从 ' + $SshTarget + ' 拉取客户端配置 (按提示输一次 SSH 密码)...')
    New-Item -ItemType Directory -Force -Path $nCfgSrc | Out-Null
    foreach($bn in @('kcp.yaml','xu-client.yaml')) {
      $outFile = Join-Path $nCfgSrc $bn
      $txt = & ssh.exe -p $SshPort -o StrictHostKeyChecking=accept-new $SshTarget ('cat /etc/xu-one/client-bundle/' + $bn) 2>$null
      if ($LASTEXITCODE -ne 0 -or -not $txt -or (($txt -join "`n").Length -lt 50)) { Die ('ssh 拉取 ' + $bn + ' 失败（检查地址/密码，或该服务器是否已跑过 install-server.sh）') }
      [IO.File]::WriteAllText($outFile, (($txt -join "`n") + "`n"), (New-Object System.Text.UTF8Encoding($false)))
    }
  }
  if (-not (Test-Path $nCfgSrc)) { Die ('缺少配置目录 ' + $nCfgSrc + '：要么加 -Ssh root@服务器地址 让它自己拉，要么手动放 kcp.yaml 与 xu-client.yaml 进去') }  foreach($need in @('kcp.yaml','xu-client.yaml')) {
    if (-not (Test-Path (Join-Path $nCfgSrc $need))) { Die ('缺少 ' + (Join-Path $nCfgSrc $need)) }
  }
  if (-not (Test-Path $nTcpExe)) { Die '本机还没装 xuone-client.exe：先不带 -Node 跑一次本脚本' }
  if (-not (Test-Path $nUdpExe)) { Die '本机还没装 xu.exe：先不带 -Node 跑一次本脚本' }
  $nTcpSrc = [IO.File]::ReadAllText((Join-Path $nCfgSrc 'kcp.yaml'))
  $nUdpSrc = [IO.File]::ReadAllText((Join-Path $nCfgSrc 'xu-client.yaml'))
  if ($nTcpSrc -notmatch 'listen:\s*"?127\.0\.0\.1:\d+') { Die ('kcp.yaml 里没找到 socks5 listen 127.0.0.1:<port>') }
  if ($nUdpSrc -notmatch 'socks5:\s*"?127\.0\.0\.1:\d+') { Die ('xu-client.yaml 里没找到 socks5: "127.0.0.1:<port>"') }
  if ($DryRun) {
    Info ('  [DryRun] 将写入 ' + $nTcpCfg + ' (listen 127.0.0.1:' + $TcpPort + ') 与 ' + $nUdpCfg + ' (socks5 127.0.0.1:' + $UdpPort + ')')
    Info ('  [DryRun] 将创建任务 ' + $nTcpTask + ' / ' + $nUdpTask + ' 并在 FlClash 添加 ' + $NTcp + ' / ' + $NUdp)
    exit 0
  }
  New-Item -ItemType Directory -Force -Path $LogDir, $BackupDir | Out-Null
  foreach($f in @($nTcpCfg, $nUdpCfg)) { if (Test-Path $f) { Copy-Item -LiteralPath $f -Destination $BackupDir -Force } }
  $nTcpOut = [regex]::Replace($nTcpSrc, '(?m)^(\s*listen:\s*"?127\.0\.0\.1:)\d+', ('${1}' + $TcpPort))
  $nUdpOut = [regex]::Replace($nUdpSrc, '(?m)^(\s*socks5:\s*"?127\.0\.0\.1:)\d+', ('${1}' + $UdpPort))
  [IO.File]::WriteAllText($nTcpCfg, $nTcpOut, (New-Object System.Text.UTF8Encoding($false)))
  [IO.File]::WriteAllText($nUdpCfg, $nUdpOut, (New-Object System.Text.UTF8Encoding($false)))
  Info ('  写入 ' + $nTcpCfg + ' 与 ' + $nUdpCfg)
  & cmd.exe /c ('schtasks /End /TN "' + $nTcpTask + '" >nul 2>&1')
  & cmd.exe /c ('schtasks /End /TN "' + $nUdpTask + '" >nul 2>&1')
  Start-Sleep -Milliseconds 800
  Ensure-Task $nTcpTask $nTcpExe ('-config "' + $nTcpCfg + '"')
  $nUdpArg = '/c ""' + $nUdpExe + '" client -c "' + $nUdpCfg + '" >> "' + $nUdpLog + '" 2>&1"'
  Ensure-Task $nUdpTask (Join-Path $env:SystemRoot 'System32\cmd.exe') $nUdpArg
  & schtasks.exe /Run /TN $nTcpTask | Out-Null
  & schtasks.exe /Run /TN $nUdpTask | Out-Null
  Info ('  已创建并启动任务 ' + $nTcpTask + ' / ' + $nUdpTask)
  # ---- FlClash 自动加节点 ----
  $flDir = Join-Path $env:APPDATA 'com.follow\clash\profiles'
  $flHit = 0
  if (Test-Path $flDir) {
    foreach($ff in (Get-ChildItem $flDir -Filter *.yaml -File -ErrorAction SilentlyContinue)) {
      $raw = [IO.File]::ReadAllText($ff.FullName)
      if ($raw -notmatch 'xu-one-tcp') { continue }
      $flHit++
      if ($raw -match ('name:\s*"?' + [regex]::Escape($NUdp) + '"?\s*,')) { Info ('  FlClash 已有 ' + $NUdp + ', 跳过 ' + $ff.Name); continue }
      $txt = $raw -replace "`r`n", "`n"
      $lines = New-Object 'System.Collections.Generic.List[string]'
      $lines.AddRange([string[]]($txt -split "`n"))
      $pi = -1
      for ($k = 0; $k -lt $lines.Count; $k++) { if ($lines[$k] -match '^\s*-\s*\{?\s*name:\s*"?xu-udp"?\s*[,}]') { $pi = $k; break } }
      if ($pi -lt 0) { Warn ('  ' + $ff.Name + ': 未找到 xu-udp 节点定义, 跳过 FlClash 自动添加'); continue }
      $pe = $pi
      if ($lines[$pi] -notmatch '\}') { for ($k = $pi + 1; $k -lt $lines.Count; $k++) { if ($lines[$k] -match '\}') { $pe = $k; break } } }
      $ins = New-Object 'System.Collections.Generic.List[string]'
      foreach($pair in @(@($NTcp, $TcpPort), @($NUdp, $UdpPort))) {
        $ins.Add('  - {name: "' + $pair[0] + '",')
        $ins.Add('     type: socks5,')
        $ins.Add('     server: 127.0.0.1,')
        $ins.Add('     port: ' + $pair[1] + ',')
        $ins.Add('     udp: false}')
      }
      $lines.InsertRange($pe + 1, $ins)
      $gj = -1; $indent = '      '
      for ($k = 0; $k -lt $lines.Count; $k++) { if ($lines[$k] -match '^(\s*)-\s*xu-udp\s*$') { $gj = $k; $indent = $Matches[1]; break } }
      if ($gj -ge 0) {
        $ins2 = New-Object 'System.Collections.Generic.List[string]'
        $ins2.Add($indent + '- ' + $NTcp)
        $ins2.Add($indent + '- ' + $NUdp)
        $lines.InsertRange($gj + 1, $ins2)
      } else { Warn '  未在分组里找到 "- xu-udp", 节点已加但未加入分组（请在 FlClash 里手动加入组）' }
      Copy-Item -LiteralPath $ff.FullName -Destination (Join-Path $BackupDir ('flclash-' + $ff.Name)) -Force
      [IO.File]::WriteAllText($ff.FullName, ($lines -join "`n"), (New-Object System.Text.UTF8Encoding($false)))
      Info ('  已在 FlClash 配置写入节点: ' + $NTcp + ' / ' + $NUdp + '  (' + $ff.Name + ', 原文件已备份)')
    }
  }
  if ($flHit -eq 0) { Warn '  没找到含 xu-one-tcp 的 FlClash 配置, 请手动添加 SOCKS5 节点 127.0.0.1:' + $TcpPort + ' / ' + $UdpPort }
  # ---- 烟测 ----
  if (-not $NoSmoke) {
    Start-Sleep -Seconds 3
    foreach($t in @(@('TCP', $TcpPort), @('UDP', $UdpPort))) {
      $code = '000'
      foreach($i in 1..3) {
        $code = & curl.exe -s -o NUL -w '%{http_code}' --socks5-hostname ('127.0.0.1:' + $t[1]) --max-time 12 https://www.gstatic.com/generate_204
        if ($code -eq '204') { break }
        Start-Sleep -Seconds 2
      }
      if ($code -eq '204') { Info ('  ' + $t[0] + ' 烟测通过 (HTTP 204, 端口 ' + $t[1] + ')') }
      else { Warn ('  ' + $t[0] + ' 烟测失败 (code=' + $code + '): 检查服务器/安全组/配置') }
    }
  }
  Info '=============================================='
  Info ('  节点 ' + $NodeName + ' 已就绪: FlClash 里重新载入配置(或重启 FlClash)后即可选 ' + $NTcp + ' / ' + $NUdp)
  Info '=============================================='
  exit 0
}
# ---------- 本地代理探测 (FlClash/Clash 混合端口, 环境变量 HTTPS_PROXY 等) ----------
$script:ProxyUrl = $null
$proxyCands = New-Object 'System.Collections.Generic.List[string]'
foreach($e in @($env:HTTPS_PROXY, $env:HTTP_PROXY, $env:https_proxy, $env:http_proxy)) { if ($e) { $proxyCands.Add($e) } }
foreach($pp in 7890,7897,7891,1080,1087,7892,2080,8889) { $proxyCands.Add('http://127.0.0.1:' + $pp) }
foreach($pu in $proxyCands) {
  $pr = & curl.exe -s -o NUL -w '%{http_code}' --connect-timeout 2 --max-time 4 -x $pu https://github.com/ZhMim99/Xu-One/releases/latest 2>$null
  if (("$pr") -match '^(200|301|302)$') { $script:ProxyUrl = $pu; break }
}
if ($script:ProxyUrl) { Info ('  使用本地代理: ' + $script:ProxyUrl) } else { Info '  未检测到本地代理, 直连 GitHub' }
Info ('安装目录: ' + $InstallDir)
if ($DryRun) { Warn 'DryRun 模式: 只打印计划, 不做任何改动' }
if (-not $DryRun) { New-Item -ItemType Directory -Force -Path $Work | Out-Null }

# ---------- 1. 寻找新版二进制 ----------
Info '[1/7] 寻找安装包...'
# 本地 update\ 里的包只作为“在线下载失败”时的兜底（以前优先用本地旧包，跑一次就把本机降级成旧版）
$LocalTcp    = Find-Local @('xuone-client*.exe')
$LocalUdpZip = Find-Local @('xu-windows-amd64*.zip')
$LocalUdpExe = Find-Local @('xu.exe','xu-windows-amd64.exe')
if ($LocalTcp) { Info ('  本地缓存 TCP 包(在线下载失败才用): ' + $LocalTcp) }
if ($LocalUdpZip) { Info ('  本地缓存 UDP 包(在线下载失败才用): ' + $LocalUdpZip) }
elseif ($LocalUdpExe) { Info ('  本地缓存 UDP 包(在线下载失败才用): ' + $LocalUdpExe) }
$TcpNew = $null; $UdpZip = $null; $UdpExe = $null

if (-not $LocalOnly -and -not $DryRun) {
  if (-not $TcpNew) {
    $tag = Get-LatestTag 'ZhMim99/Xu-One'
    if ($tag) {
      Info ('  下载 Xu-One ' + $tag + ' 客户端...')
      $d = Join-Path $Work 'xuone-client.exe'
      $u = 'https://github.com/ZhMim99/Xu-One/releases/download/' + $tag + '/xuone-client-windows-amd64.exe'
      if (Download $u $d) { $TcpNew = $d } else { Warn '  Xu-One Release 下载失败(v0.6.x 可能尚未发布), 保留现有版本' }
    } else { Warn '  无法查询 Xu-One 最新 Release, 保留现有版本' }
  }
  if (-not $UdpZip -and -not $UdpExe) {
    $got = $false
    # 优先取 Xu-One 自己 Release 的 xu（= 本仓库 xu/ fork 构建，含修复）；老 Release 没资产时回退上游 Xu
    $tagOne = Get-LatestTag 'ZhMim99/Xu-One'
    if ($tagOne) {
      Info ('  下载 Xu ' + $tagOne + ' 客户端 (Xu-One Release)...')
      $d = Join-Path $Work 'xu-windows-amd64.zip'
      $u = 'https://github.com/ZhMim99/Xu-One/releases/download/' + $tagOne + '/xu-windows-amd64.zip'
      if (Download $u $d) {
        $sums = Join-Path $Work 'SHA256SUMS.txt'
        $su = 'https://github.com/ZhMim99/Xu-One/releases/download/' + $tagOne + '/SHA256SUMS.txt'
        if (Download $su $sums) {
          $sumLine = Select-String -Path $sums -Pattern 'xu-windows-amd64\.zip' | Select-Object -First 1
          if ($sumLine) {
            $expect = $sumLine.Line.Split(' ')[0]
            $actual = Get-Sha256 $d
            if ($expect -ne $actual) { Die ('Xu 安装包 SHA256 不匹配: ' + $actual) }
            Info '  SHA256 校验通过'
          } else { Warn '  校验文件中无本包记录, 跳过校验' }
        } else { Warn '  SHA256SUMS 下载失败, 跳过校验' }
        $UdpZip = $d
        $got = $true
      }
    }
    if (-not $got) {
      $tag = Get-LatestTag 'ZhMim99/Xu'
      if ($tag) {
        Info ('  下载 Xu ' + $tag + ' 客户端...')
        $d = Join-Path $Work 'xu-windows-amd64.zip'
        $u = 'https://github.com/ZhMim99/Xu/releases/download/' + $tag + '/xu-windows-amd64.zip'
        if (Download $u $d) {
          $sums = Join-Path $Work 'SHA256SUMS.txt'
          $su = 'https://github.com/ZhMim99/Xu/releases/download/' + $tag + '/SHA256SUMS.txt'
          if (Download $su $sums) {
            $sumLine = Select-String -Path $sums -Pattern 'xu-windows-amd64\.zip' | Select-Object -First 1
            if ($sumLine) {
              $expect = $sumLine.Line.Split(' ')[0]
              $actual = Get-Sha256 $d
              if ($expect -ne $actual) { Die ('Xu 安装包 SHA256 不匹配: ' + $actual) }
              Info '  SHA256 校验通过'
            } else { Warn '  校验文件中无本包记录, 跳过校验' }
          } else { Warn '  SHA256SUMS 下载失败, 跳过校验' }
          $UdpZip = $d
        } else { Warn '  Xu Release 下载失败, 保留现有版本' }
      } else { Warn '  无法查询 Xu 最新 Release, 保留现有版本' }
    }
  }
}
if (-not $TcpNew) { $TcpNew = $LocalTcp }
if (-not $UdpZip) { $UdpZip = $LocalUdpZip }
if (-not $UdpExe) { $UdpExe = $LocalUdpExe }
if ($UdpZip -and -not $DryRun) {
  Expand-Archive -LiteralPath $UdpZip -DestinationPath (Join-Path $Work 'xu') -Force
  $f = Get-ChildItem -Path (Join-Path $Work 'xu') -Recurse -Include 'xu.exe','xu-windows-amd64.exe' -File | Select-Object -First 1
  if (-not $f) { Die 'Xu 压缩包内未找到 xu.exe' }
  $UdpExe = $f.FullName
}

$TcpOld = Join-Path $InstallDir 'xuone-client.exe'
$UdpOld = Join-Path $InstallDir 'xu.exe'
if (-not $TcpNew -and -not (Test-Path $TcpOld)) { Warn '没有 TCP 客户端安装包且本机未安装, 跳过 TCP 部分' }
if (-not $UdpExe -and -not (Test-Path $UdpOld)) { Warn '没有 UDP 客户端安装包且本机未安装, 跳过 UDP 部分' }

# ---------- 2. Npcap 检查 (TCP 需要) ----------
Info '[2/7] 检查 Npcap (TCP 客户端运行依赖)...'
$NpcapOK = (Test-Path (Join-Path $env:SystemRoot 'System32\Npcap\wpcap.dll')) -or (Test-Path (Join-Path $env:SystemRoot 'System32\wpcap.dll'))
if ($NpcapOK) { Info '  Npcap 已安装' } else { Warn '  未检测到 Npcap: TCP 客户端无法运行, 请安装 https://npcap.com/#download (UDP 不受影响)' }

# ---------- 3. 备份 ----------
Info '[3/7] 备份现有文件...'
if (-not $DryRun) {
  New-Item -ItemType Directory -Force -Path $InstallDir, $LogDir, $BackupDir | Out-Null
  foreach($f in @('xuone-client.exe','kcp.yaml','xu.exe','xu-client.yaml')){
    $p = Join-Path $InstallDir $f
    if (Test-Path $p) { Copy-Item -LiteralPath $p -Destination $BackupDir -Force }
  }
  Info ('  备份目录: ' + $BackupDir)
}

# ---------- 4. 配置文件 ----------
Info '[4/7] 安装配置...'
$CfgSrc = Join-Path $BatDir 'client-configs'
foreach($pair in @(@('kcp.yaml','TCP'), @('xu-client.yaml','UDP'))){
  $name = $pair[0]
  $src = Join-Path $CfgSrc $name
  $dst = Join-Path $InstallDir $name
  if (Test-Path $src) {
    if (-not $DryRun) { Copy-Item -LiteralPath $src -Destination $dst -Force }
    Info ('  ' + $pair[1] + ' 配置已更新: ' + $dst)
  } elseif (-not (Test-Path $dst)) {
    Warn ('  缺少 ' + $name + ': 请把服务器 install-server.sh 生成的配置放到 ' + $CfgSrc + ' 后重跑')
  } else { Info ('  ' + $pair[1] + ' 保留现有配置') }
}
$TcpCfgOK = Config-OK (Join-Path $InstallDir 'kcp.yaml')
$UdpCfgOK = Config-OK (Join-Path $InstallDir 'xu-client.yaml')

# ---------- 5. TCP 客户端 ----------
Info '[5/7] 安装 Xu-One TCP 客户端 (SOCKS5 127.0.0.1:1081)...'
if ($TcpNew -or (Test-Path $TcpOld)) {
  if (-not $DryRun) {
    & cmd.exe /c ('schtasks /End /TN ' + $TaskTcp + ' >nul 2>&1')
    Stop-OurProcess 'xuone-client.exe' $InstallDir
    Start-Sleep -Milliseconds 800
    if ($TcpNew) { Copy-Item -LiteralPath $TcpNew -Destination $TcpOld -Force }
    Ensure-Task $TaskTcp $TcpOld ('-config "' + $InstallDir + '\kcp.yaml"')
    if ($TcpCfgOK -and $NpcapOK) {
      & schtasks.exe /Run /TN $TaskTcp | Out-Null
      Info ('  已启动计划任务 ' + $TaskTcp)
    } else { Warn '  配置或 Npcap 未就绪, 任务已创建但未启动' }
  } else { Info ('  [DryRun] 将替换 exe 并重建/启动任务 ' + $TaskTcp) }
}

# ---------- 6. UDP 客户端 ----------
Info '[6/7] 安装 Xu UDP 客户端 (SOCKS5 127.0.0.1:10808)...'
if ($UdpExe -or (Test-Path $UdpOld)) {
  if (-not $DryRun) {
    & cmd.exe /c ('schtasks /End /TN ' + $TaskUdp + ' >nul 2>&1')
    Stop-OurProcess 'xu.exe' $InstallDir
    Start-Sleep -Milliseconds 800
    if ($UdpExe) { Copy-Item -LiteralPath $UdpExe -Destination $UdpOld -Force }
    $udpLog = Join-Path $LogDir 'xu-client.log'
    if ((Test-Path $udpLog) -and (Get-Item $udpLog).Length -gt 10MB) {
      Remove-Item ($udpLog + '.1') -Force -ErrorAction SilentlyContinue
      Move-Item $udpLog ($udpLog + '.1') -Force
    }
    $udpArg = '/c ""' + $InstallDir + '\xu.exe" client -c "' + $InstallDir + '\xu-client.yaml" >> "' + $udpLog + '" 2>&1"'
    Ensure-Task $TaskUdp (Join-Path $env:SystemRoot 'System32\cmd.exe') $udpArg
    if ($UdpCfgOK) {
      & schtasks.exe /Run /TN $TaskUdp | Out-Null
      Info ('  已启动计划任务 ' + $TaskUdp + ' (日志: ' + $udpLog + ')')
    } else { Warn '  配置未就绪, 任务已创建但未启动' }
  } else { Info ('  [DryRun] 将替换 xu.exe 并重建/启动任务 ' + $TaskUdp) }
}

# ---------- 7. FlClash 节点片段 + 烟测 ----------
Info '[7/7] 生成 FlClash 节点片段与连通测试...'
$snippet = @'
# Xu-One 双协议本地节点片段 — 合并进 FlClash 配置的 proxies 段,
# 并把节点名加入你的 proxy-groups。本脚本不会改动 FlClash 本身。
proxies:
  - name: xu-one-tcp
    type: socks5
    server: 127.0.0.1
    port: 1081
    udp: false
  - name: xu-udp
    type: socks5
    server: 127.0.0.1
    port: 10808
    udp: false
'@
if (-not $DryRun) {
  Set-Content -LiteralPath (Join-Path $InstallDir 'xu-one-clash-nodes.yaml') -Value $snippet -Encoding UTF8
  Info ('  节点片段: ' + $InstallDir + '\xu-one-clash-nodes.yaml')
}
if (-not $NoSmoke -and -not $DryRun) {
  Start-Sleep -Seconds 3
  foreach($t in @(@('TCP',1081,($TcpCfgOK -and $NpcapOK)), @('UDP',10808,$UdpCfgOK))){
    if (-not $t[2]) { continue }
    $code = '000'
    foreach($i in 1..3){
      $code = & curl.exe -s -o NUL -w '%{http_code}' --socks5-hostname ('127.0.0.1:' + $t[1]) --max-time 12 https://www.gstatic.com/generate_204
      if ($code -eq '204') { break }
      Start-Sleep -Seconds 2
    }
    if ($code -eq '204') { Info ('  ' + $t[0] + ' 烟测通过 (HTTP 204, 端口 ' + $t[1] + ')') }
    else { Warn ('  ' + $t[0] + ' 烟测失败 (code=' + $code + '): 检查配置/服务器/安全组') }
  }
}

# ---------- 重新拉起其它节点任务 (-Node 建的) ----------
if (-not $DryRun) {
  try {
    Get-ScheduledTask -ErrorAction SilentlyContinue | Where-Object { $_.TaskName -match '^XuOne(Client|UdpClient)-' } | ForEach-Object {
      & schtasks.exe /Run /TN $_.TaskName | Out-Null
      Info ('  已重启节点任务: ' + $_.TaskName)
    }
  } catch {}
}

# ---------- 汇总 ----------
Write-Host ''
Info '================ 安装/升级汇总 ================'
if (Test-Path $TcpOld) { Info ('  TCP: ' + (& $TcpOld --version | Select-Object -First 1)) }
if (Test-Path $UdpOld) { Info ('  UDP: ' + (& $UdpOld version | Select-Object -First 1)) }
Info ('  任务: ' + $TaskTcp + ' (TCP) / ' + $TaskUdp + ' (UDP), 开机自启+崩溃自动重启')
Info ('  日志: ' + $LogDir + '\client.log (TCP) / xu-client.log (UDP)')
if (-not $DryRun) { Info ('  回退: 把 ' + $BackupDir + ' 里的文件复制回 ' + $InstallDir + ' 后重跑本脚本(-LocalOnly)') }
Info '  FlClash 请自行添加两个 SOCKS5 节点: 127.0.0.1:1081 / 127.0.0.1:10808'
Info '=============================================='
Remove-Item $Work -Recurse -Force -ErrorAction SilentlyContinue
exit 0
