#Requires -Version 5.1
<#
.SYNOPSIS
  Xu-One Windows one-click upgrade to the latest release (called by upgrade-windows.bat).

.DESCRIPTION
  - keeps the existing config.json / PSK / certificates (no bundle needed)
  - upgrades the primary node (C:\Program Files\XuOne) via install-client.ps1
  - upgrades every extra node listed in C:\Program Files\XuOne\nodes.json
    (copies the new xuone-client.exe + WinDivert files, restarts its task, -check)
  - backs up the replaced exe as xuone-client.prev.exe in each install dir
  - rebuilds the merged FlClash profile xu-one-clash.yaml with all nodes
#>
[CmdletBinding()]
param(
  [string]$Version = "latest",
  [switch]$SkipCheck
)

$ErrorActionPreference = "Stop"
$Repo = "ZhMim99/Xu-One"
$Branch = "main"
$PrimaryDir = "C:\Program Files\XuOne"
$PrimaryExe = Join-Path $PrimaryDir "xuone-client.exe"
$PrimaryCfg = Join-Path $PrimaryDir "config.json"

function Write-Info([string]$m) { Write-Host "[xu-one] $m" }
function Fail([string]$m) { Write-Host "[xu-one] ERROR: $m" -ForegroundColor Red; exit 1 }

$me = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  Fail "需要管理员权限：请右键 upgrade-windows.bat -> 以管理员身份运行。"
}
if (-not (Test-Path -LiteralPath $PrimaryExe) -or -not (Test-Path -LiteralPath $PrimaryCfg)) {
  Fail "没有找到已安装的 Xu-One 客户端 ($PrimaryCfg)。首次安装请用 onekey-windows.bat。"
}

# ---------------------------------------------------------------------------
# resolve target version
# ---------------------------------------------------------------------------
if ($Version -eq "latest") {
  try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    $req = [Net.HttpWebRequest]::Create("https://github.com/$Repo/releases/latest")
    $req.AllowAutoRedirect = $false
    $req.UserAgent = "xu-one-upgrader"
    $resp = $null
    try { $resp = $req.GetResponse() } catch [Net.WebException] { if ($_.Exception.Response) { $resp = $_.Exception.Response } }
    if ($resp -and $resp.Headers["Location"]) {
      $loc = [string]$resp.Headers["Location"]
      if ($loc -match '/tag/([^/]+)$') { $Version = $Matches[1] }
    }
    if ($resp) { $resp.Close() }
  } catch { }
  if ($Version -eq "latest") {
    try {
      $rel = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -UseBasicParsing -Headers @{ "User-Agent" = "xu-one-upgrader" }
      $Version = [string]$rel.tag_name
    } catch { Fail "无法查询最新版本: $($_.Exception.Message)  (可加参数 -Version v0.3.0)" }
  }
}

$before = "unknown"
try { $before = (& $PrimaryExe -version 2>&1 | Out-String).Trim() } catch { }
Write-Info "当前版本: $before  ->  目标版本: $Version"

$tmp = Join-Path $env:TEMP "xuone-upgrade"
if (-not (Test-Path -LiteralPath $tmp)) { New-Item -ItemType Directory -Force -Path $tmp | Out-Null }
function Get-RepoScript([string]$name) {
  $dest = Join-Path $tmp $name
  $url = "https://raw.githubusercontent.com/$Repo/$Branch/scripts/$name"
  try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $dest -ErrorAction Stop
  } catch { Fail "下载 $url 失败: $($_.Exception.Message)" }
  return $dest
}

# ---------------------------------------------------------------------------
# 1. primary node (keeps existing config, no -Bundle)
# ---------------------------------------------------------------------------
try { Copy-Item -LiteralPath $PrimaryExe -Destination (Join-Path $PrimaryDir "xuone-client.prev.exe") -Force } catch { }
$installClient = Get-RepoScript "install-client.ps1"
Write-Info "升级主节点 (C:\Program Files\XuOne) ..."
& powershell -NoProfile -ExecutionPolicy Bypass -File $installClient -Version $Version
if ($LASTEXITCODE -ne 0) { Fail "主节点升级失败 (exit $LASTEXITCODE)" }

# make sure the new release zip files are in place even if install-client skipped anything
$newExe = Join-Path $PrimaryDir "xuone-client.exe"

# ---------------------------------------------------------------------------
# 2. extra nodes from nodes.json
# ---------------------------------------------------------------------------
$regPath = Join-Path $PrimaryDir "nodes.json"
$nodes = @()
if (Test-Path -LiteralPath $regPath) {
  try { $nodes = @(Get-Content -LiteralPath $regPath -Raw -Encoding UTF8 | ConvertFrom-Json | Where-Object { $_ -and $_.name }) } catch { $nodes = @() }
}
$failed = @()
foreach ($n in $nodes) {
  $dir = [string]$n.install_dir
  if ([string]::IsNullOrWhiteSpace($dir) -or -not (Test-Path -LiteralPath $dir)) { Write-Info "跳过节点 $($n.name): 目录不存在 $dir"; continue }
  $nExe = Join-Path $dir "xuone-client.exe"
  Write-Info "升级附加节点 $($n.name) ($dir, SOCKS 127.0.0.1:$($n.socks_port)) ..."
  try {
    # stop the node's task and make sure its process has exited (Windows locks the running exe)
    if ($n.task_name) {
      try { Stop-ScheduledTask -TaskName $n.task_name -ErrorAction SilentlyContinue } catch { }
    }
    for ($i = 0; $i -lt 30; $i++) {
      $procs = @(Get-Process -Name "xuone-client" -ErrorAction SilentlyContinue | Where-Object { $_.Path -and ($_.Path -ieq $nExe) })
      if ($procs.Count -eq 0) { break }
      if ($i -ge 10) { $procs | Stop-Process -Force -ErrorAction SilentlyContinue }
      Start-Sleep -Milliseconds 200
    }
    if (Test-Path -LiteralPath $nExe) { Copy-Item -LiteralPath $nExe -Destination (Join-Path $dir "xuone-client.prev.exe") -Force }
    foreach ($f in @("xuone-client.exe", "WinDivert.dll", "WinDivert64.sys")) {
      $src = Join-Path $PrimaryDir $f
      if (-not (Test-Path -LiteralPath $src)) { continue }
      $dst = Join-Path $dir $f
      $copied = $false
      for ($try = 0; $try -lt 10 -and -not $copied; $try++) {
        try { Copy-Item -LiteralPath $src -Destination $dst -Force -ErrorAction Stop; $copied = $true }
        catch { Start-Sleep -Milliseconds 300 }
      }
      if (-not $copied) { throw "无法覆盖 $dst (文件被占用)" }
    }
    if ($n.task_name) {
      try { Start-ScheduledTask -TaskName $n.task_name } catch { Write-Info "警告: 启动任务 $($n.task_name) 失败: $($_.Exception.Message)"; $failed += $n.name }
    }
  } catch {
    Write-Info "警告: 升级节点 $($n.name) 出错: $($_.Exception.Message)"
    $failed += $n.name
  }
}
if ($nodes.Count -gt 0) { Start-Sleep -Seconds 1 }

# ---------------------------------------------------------------------------
# 3. rebuild merged FlClash profile with all nodes
# ---------------------------------------------------------------------------
try {
  $primaryCfgObj = Get-Content -LiteralPath $PrimaryCfg -Raw -Encoding UTF8 | ConvertFrom-Json
  $primarySocks = [string]$primaryCfgObj.socks_listen
  if ([string]::IsNullOrWhiteSpace($primarySocks)) { $primarySocks = "127.0.0.1:1080" }
  $proxies = New-Object System.Collections.ArrayList
  [void]$proxies.Add([pscustomobject]@{ name = "Xu-One"; port = [int](($primarySocks -split ":")[-1]) })
  foreach ($n in $nodes) { [void]$proxies.Add([pscustomobject]@{ name = [string]$n.name; port = [int]$n.socks_port }) }
  $sb = New-Object Text.StringBuilder
  [void]$sb.AppendLine("# Xu-One local SOCKS5 nodes for FlClash / Mihomo / Clash.Meta (auto-generated by upgrade/upgrade-windows.ps1)")
  [void]$sb.AppendLine("mixed-port: 7890")
  [void]$sb.AppendLine("allow-lan: false")
  [void]$sb.AppendLine("mode: rule")
  [void]$sb.AppendLine("log-level: info")
  [void]$sb.AppendLine("ipv6: true")
  [void]$sb.AppendLine("proxies:")
  foreach ($p in $proxies) {
    [void]$sb.AppendLine("  - name: `"$($p.name)`"")
    [void]$sb.AppendLine("    type: socks5")
    [void]$sb.AppendLine("    server: 127.0.0.1")
    [void]$sb.AppendLine("    port: $($p.port)")
    [void]$sb.AppendLine("    udp: false")
  }
  [void]$sb.AppendLine("proxy-groups:")
  [void]$sb.AppendLine("  - name: `"Proxy`"")
  [void]$sb.AppendLine("    type: select")
  [void]$sb.AppendLine("    proxies:")
  foreach ($p in $proxies) { [void]$sb.AppendLine("      - `"$($p.name)`"") }
  [void]$sb.AppendLine("      - `"DIRECT`"")
  [void]$sb.AppendLine("rules:")
  [void]$sb.AppendLine("  - `"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR6,::1/128,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR6,fc00::/7,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"IP-CIDR6,fe80::/10,DIRECT,no-resolve`"")
  [void]$sb.AppendLine("  - `"MATCH,Proxy`"")
  $yamlPath = Join-Path $PrimaryDir "xu-one-clash.yaml"
  [IO.File]::WriteAllText($yamlPath, ($sb.ToString() -replace "`r`n", "`n"), (New-Object Text.UTF8Encoding($false)))
  Write-Info "已更新 FlClash 配置: $yamlPath (节点: $(($proxies | ForEach-Object { $_.name }) -join ', '))"
} catch { Write-Info "警告: 重建 FlClash 配置失败: $($_.Exception.Message)" }

# ---------------------------------------------------------------------------
# 4. report
# ---------------------------------------------------------------------------
$after = "unknown"
try { $after = (& $newExe -version 2>&1 | Out-String).Trim() } catch { }
Write-Host ""
Write-Host "==================== Xu-One 升级完成 ===================="
Write-Host "升级前        : $before"
Write-Host "升级后主节点  : $after"
foreach ($n in $nodes) {
  $nExe = Join-Path ([string]$n.install_dir) "xuone-client.exe"
  $nv = "unknown"
  try { $nv = (& $nExe -version 2>&1 | Out-String).Trim() } catch { }
  Write-Host "附加节点 $($n.name) : $nv (SOCKS 127.0.0.1:$($n.socks_port))"
}
if (-not $SkipCheck) {
  $ports = @()
  try {
    $pc = (Get-Content -LiteralPath $PrimaryCfg -Raw -Encoding UTF8 | ConvertFrom-Json).socks_listen
    if (-not $pc) { $pc = "127.0.0.1:1080" }
    $ports += [int](($pc -split ":")[-1])
  } catch { }
  foreach ($n in $nodes) { $ports += [int]$n.socks_port }
  foreach ($p in $ports) {
    $code = & curl.exe -s -o NUL -x "socks5h://127.0.0.1:$p" -m 15 -w "%{http_code}" https://www.google.com/generate_204 2>$null
    if ($code -eq "204") { Write-Host "代理测试 127.0.0.1:$p : OK (204)" }
    else { Write-Host "代理测试 127.0.0.1:$p : 未通过 ($code) —— 刚重启可能需等 2-40 秒重连" -ForegroundColor Yellow }
  }
}
Write-Host "回退单个节点: 把同目录的 xuone-client.prev.exe 改回 xuone-client.exe 并重启对应计划任务"
Write-Host "========================================================="
if ($failed.Count -gt 0) { exit 2 }
exit 0