#Requires -Version 5.1
<#
.SYNOPSIS
  Xu-One Windows client one-click installer (run in an Administrator PowerShell).

.DESCRIPTION
  Installs xuone-client.exe + WinDivert 2.2 into "C:\Program Files\XuOne",
  writes config.json from -Bundle, adds a persistent direct route for the
  server IP (so a FlClash/Clash TUN interface does not capture the tunnel),
  writes a ready-to-import FlClash/Mihomo profile (xu-one-clash.yaml),
  registers a boot-time SYSTEM scheduled task "XuOneClient", starts it and
  runs a connectivity check (xuone-client.exe -check).

.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File .\install-client.ps1 -Bundle '<base64url from the server installer>'

.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File .\install-client.ps1 -SourceDir .\XuOne-client-windows-amd64 -Bundle '<...>'

.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File .\install-client.ps1 -Uninstall
#>
[CmdletBinding()]
param(
  [string]$Bundle = "",
  [string]$Version = "latest",
  [string]$InstallDir = "",
  [string]$SourceDir = "",
  [switch]$Uninstall,
  [switch]$NoRoute,
  [switch]$NoStart,
  [switch]$SkipCheck,
  [switch]$Purge
)

$ErrorActionPreference = "Stop"
$Repo = "ZhMim99/Xu-One"
$TaskName = "XuOneClient"

function Write-Info([string]$m) { Write-Host "[xu-one] $m" }
function Fail([string]$m) { Write-Host "[xu-one] ERROR: $m" -ForegroundColor Red; exit 1 }

$me = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  Fail "请右键 PowerShell -> 以管理员身份运行 (Run as Administrator) 后重试。"
}

if ([string]::IsNullOrWhiteSpace($InstallDir)) { $InstallDir = Join-Path $env:ProgramFiles "XuOne" }
$ConfigPath = Join-Path $InstallDir "config.json"
$ExePath = Join-Path $InstallDir "xuone-client.exe"

function Get-ServerHost([string]$cfgPath) {
  if (-not (Test-Path -LiteralPath $cfgPath)) { return $null }
  try { $cfg = Get-Content -LiteralPath $cfgPath -Raw -Encoding UTF8 | ConvertFrom-Json } catch { return $null }
  if (-not $cfg.server) { return $null }
  $s = [string]$cfg.server
  if ($s.StartsWith("[")) { return $s.Substring(1, $s.IndexOf("]") - 1) }
  return ($s -split ":")[0]
}

function Add-ServerRoute([string]$hostIp) {
  try {
    if ($hostIp.Contains(":")) {
      $existing = Get-NetRoute -AddressFamily IPv6 -DestinationPrefix "$hostIp/128" -ErrorAction SilentlyContinue
      if ($existing) { Write-Info "IPv6 直连路由已存在: $hostIp/128"; return }
      $def = Get-NetRoute -AddressFamily IPv6 -DestinationPrefix "::/0" -ErrorAction SilentlyContinue | Sort-Object RouteMetric | Select-Object -First 1
      if (-not $def) { Write-Info "警告: 未找到 IPv6 默认路由，跳过直连路由 (如果 FlClash 开了 TUN 接管 IPv6，请手动为服务器地址加直连路由)"; return }
      New-NetRoute -AddressFamily IPv6 -DestinationPrefix "$hostIp/128" -InterfaceIndex $def.ifIndex -NextHop "::" -RouteMetric 1 -PolicyStore ActiveStore | Out-Null
      New-NetRoute -AddressFamily IPv6 -DestinationPrefix "$hostIp/128" -InterfaceIndex $def.ifIndex -NextHop "::" -RouteMetric 1 -PolicyStore PersistentStore | Out-Null
      Write-Info "已添加 IPv6 直连路由: $hostIp/128 (ifIndex $($def.ifIndex), 持久化)"
    } else {
      $existing = Get-NetRoute -AddressFamily IPv4 -DestinationPrefix "$hostIp/32" -ErrorAction SilentlyContinue
      if ($existing) { Write-Info "IPv4 直连路由已存在: $hostIp/32"; return }
      $def = Get-NetRoute -AddressFamily IPv4 -DestinationPrefix "0.0.0.0/0" -ErrorAction SilentlyContinue | Sort-Object RouteMetric | Select-Object -First 1
      if (-not $def) { Write-Info "警告: 未找到 IPv4 默认路由，跳过直连路由"; return }
      New-NetRoute -AddressFamily IPv4 -DestinationPrefix "$hostIp/32" -InterfaceIndex $def.ifIndex -NextHop $def.NextHop -RouteMetric 1 -PolicyStore ActiveStore | Out-Null
      New-NetRoute -AddressFamily IPv4 -DestinationPrefix "$hostIp/32" -InterfaceIndex $def.ifIndex -NextHop $def.NextHop -RouteMetric 1 -PolicyStore PersistentStore | Out-Null
      Write-Info "已添加 IPv4 直连路由: $hostIp/32 via $($def.NextHop) (持久化)"
    }
  } catch { Write-Info "警告: 添加直连路由失败: $($_.Exception.Message)" }
}

function Remove-ServerRoute([string]$hostIp) {
  if (-not $hostIp) { return }
  try {
    if ($hostIp.Contains(":")) { $pfx = "$hostIp/128"; $af = "IPv6" } else { $pfx = "$hostIp/32"; $af = "IPv4" }
    foreach ($store in @("ActiveStore", "PersistentStore")) {
      Get-NetRoute -AddressFamily $af -DestinationPrefix $pfx -PolicyStore $store -ErrorAction SilentlyContinue |
        Remove-NetRoute -Confirm:$false -ErrorAction SilentlyContinue
    }
    Write-Info "已删除直连路由 $pfx (如果存在)"
  } catch { Write-Info "警告: 删除直连路由失败: $($_.Exception.Message)" }
}

# ---------------------------------------------------------------------------
# uninstall
# ---------------------------------------------------------------------------
if ($Uninstall) {
  $hostIp = Get-ServerHost $ConfigPath
  & schtasks.exe /End /TN $TaskName 2>$null | Out-Null
  & schtasks.exe /Delete /TN $TaskName /F 2>$null | Out-Null
  Write-Info "已删除计划任务 $TaskName (如果存在)"
  Remove-ServerRoute $hostIp
  if ($Purge) {
    if (Test-Path -LiteralPath $InstallDir) { Remove-Item -LiteralPath $InstallDir -Recurse -Force }
    Write-Info "已删除 $InstallDir"
  } else {
    Write-Info "保留 $InstallDir (含 config.json 与 FlClash 配置)；加 -Purge 可一并删除"
  }
  Write-Info "卸载完成。如果你已把 xu-one-clash.yaml 导入 FlClash，请在 FlClash 中移除该配置。"
  exit 0
}

# ---------------------------------------------------------------------------
# acquire files
# ---------------------------------------------------------------------------
if ([string]::IsNullOrWhiteSpace($SourceDir)) {
  if ($Version -eq "latest") {
    try {
      [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
      $rel = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -UseBasicParsing -Headers @{ "User-Agent" = "xu-one-installer" }
      $Version = [string]$rel.tag_name
    } catch {
      Fail "无法查询最新版本: $($_.Exception.Message)  (可以用 -Version v0.1.0 指定版本，或用 -SourceDir 指定本地目录)"
    }
  }
  Write-Info "版本: $Version"
}
if (-not (Test-Path -LiteralPath $InstallDir)) { New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null }
$stage = Join-Path $env:TEMP ("xuone-stage-" + [Guid]::NewGuid().ToString("N"))
if ([string]::IsNullOrWhiteSpace($SourceDir)) {
  $zip = Join-Path $env:TEMP "XuOne-client-windows-amd64.zip"
  if (Test-Path -LiteralPath $zip) { Remove-Item -LiteralPath $zip -Force }
  $url = "https://github.com/$Repo/releases/download/$Version/XuOne-client-windows-amd64.zip"
  Write-Info "下载 $url"
  try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    Invoke-WebRequest -Uri $url -OutFile $zip -UseBasicParsing
  } catch { Fail "下载失败: $($_.Exception.Message)" }
  New-Item -ItemType Directory -Force -Path $stage | Out-Null
  Expand-Archive -LiteralPath $zip -DestinationPath $stage -Force
  $src = $stage
} else {
  if (-not (Test-Path -LiteralPath $SourceDir)) { Fail "SourceDir 不存在: $SourceDir" }
  $src = (Resolve-Path -LiteralPath $SourceDir).Path
}
foreach ($f in @("xuone-client.exe", "WinDivert.dll", "WinDivert64.sys")) {
  $p = Join-Path $src $f
  if (-not (Test-Path -LiteralPath $p)) { Fail "缺少文件: $p" }
  Copy-Item -LiteralPath $p -Destination (Join-Path $InstallDir $f) -Force
}
foreach ($f in @("LICENSE", "LICENSE-WinDivert.txt", "README-client.txt")) {
  $p = Join-Path $src $f
  if (Test-Path -LiteralPath $p) { Copy-Item -LiteralPath $p -Destination (Join-Path $InstallDir $f) -Force }
}
if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue }
Write-Info "程序文件已安装到 $InstallDir"

# ---------------------------------------------------------------------------
# config.json from -Bundle
# ---------------------------------------------------------------------------
if (-not [string]::IsNullOrWhiteSpace($Bundle)) {
  $b = $Bundle.Trim()
  $b = $b.Replace("-", "+").Replace("_", "/")
  switch ($b.Length % 4) { 2 { $b += "==" } 3 { $b += "=" } }
  try { $json = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($b)) } catch { Fail "Bundle 不是合法的 base64url 字符串" }
  try { $cfg = $json | ConvertFrom-Json } catch { Fail "Bundle 解码后不是合法 JSON" }
  foreach ($k in @("server", "cert_pin", "client_cert", "client_key")) {
    if (-not $cfg.$k) { Fail "Bundle 缺少字段: $k" }
  }
  [IO.File]::WriteAllText($ConfigPath, $json, (New-Object Text.UTF8Encoding($false)))
  Write-Info "已写入 $ConfigPath (server=$($cfg.server))"
} elseif (Test-Path -LiteralPath $ConfigPath) {
  Write-Info "未提供 -Bundle，继续使用已有 $ConfigPath"
} else {
  Fail "首次安装必须提供 -Bundle '<服务器安装脚本输出的 BUNDLE 字符串>'"
}
# config.json contains the client private key: only SYSTEM and Administrators may read it
& icacls.exe $ConfigPath /inheritance:r /grant:r "SYSTEM:F" "Administrators:F" | Out-Null

# ---------------------------------------------------------------------------
# FlClash / Mihomo profile
# ---------------------------------------------------------------------------
$cfgNow = Get-Content -LiteralPath $ConfigPath -Raw -Encoding UTF8 | ConvertFrom-Json
$socks = [string]$cfgNow.socks_listen
if ([string]::IsNullOrWhiteSpace($socks)) { $socks = "127.0.0.1:1080" }
$socksHost = ($socks -split ":")[0]
$socksPort = [int](($socks -split ":")[-1])
$clashPath = Join-Path $InstallDir "xu-one-clash.yaml"
$yaml = @"
# Xu-One local SOCKS5 node for FlClash / Mihomo / Clash.Meta
# FlClash: 配置(Profiles) -> 添加/导入 -> 从本地文件导入 -> 选 xu-one-clash.yaml -> 启用
mixed-port: 7890
allow-lan: false
mode: rule
log-level: info
ipv6: true
proxies:
  - name: "Xu-One"
    type: socks5
    server: $socksHost
    port: $socksPort
    udp: false
proxy-groups:
  - name: "Proxy"
    type: select
    proxies:
      - "Xu-One"
      - "DIRECT"
rules:
  - "IP-CIDR,127.0.0.0/8,DIRECT,no-resolve"
  - "IP-CIDR,10.0.0.0/8,DIRECT,no-resolve"
  - "IP-CIDR,172.16.0.0/12,DIRECT,no-resolve"
  - "IP-CIDR,192.168.0.0/16,DIRECT,no-resolve"
  - "IP-CIDR6,::1/128,DIRECT,no-resolve"
  - "IP-CIDR6,fc00::/7,DIRECT,no-resolve"
  - "IP-CIDR6,fe80::/10,DIRECT,no-resolve"
  - "MATCH,Proxy"
"@
[IO.File]::WriteAllText($clashPath, ($yaml -replace "`r`n", "`n"), (New-Object Text.UTF8Encoding($false)))
Write-Info "已生成 FlClash 配置: $clashPath"

# ---------------------------------------------------------------------------
# direct route to the server (so TUN proxies do not loop the tunnel)
# ---------------------------------------------------------------------------
$hostIp = Get-ServerHost $ConfigPath
if (-not $NoRoute -and $hostIp) { Add-ServerRoute $hostIp }

# ---------------------------------------------------------------------------
# boot-time SYSTEM task + start + check
# ---------------------------------------------------------------------------
$tr = "`"$ExePath`" -config `"$ConfigPath`""
& schtasks.exe /Create /TN $TaskName /SC ONSTART /RU SYSTEM /RL HIGHEST /TR $tr /F | Out-Null
if ($LASTEXITCODE -ne 0) { Fail "schtasks 创建计划任务失败 (exit $LASTEXITCODE)" }
Write-Info "已注册开机自启任务: $TaskName (SYSTEM, 最高权限)"

if (-not $NoStart) {
  & schtasks.exe /Run /TN $TaskName | Out-Null
  Start-Sleep -Seconds 1
  Write-Info "已启动后台隧道客户端 (SOCKS5 监听: $socks)"
}

if (-not $SkipCheck) {
  Write-Info "连通性检查: xuone-client.exe -check ..."
  & $ExePath -check -config $ConfigPath
  if ($LASTEXITCODE -eq 0) {
    Write-Info "连通性检查通过: FakeTCP 握手 + TLS 1.3 双向证书固定 + smux 会话建立成功"
  } else {
    Write-Info "警告: 连通性检查失败 (exit $LASTEXITCODE)。请确认云防火墙/安全组已放行 TCP 与 UDP 的服务端端口，并查看下方排查说明。"
  }
}

Write-Host ""
Write-Host "==================== Xu-One 客户端已安装 ===================="
Write-Host "安装目录      : $InstallDir"
Write-Host "配置文件      : $ConfigPath"
Write-Host "本地 SOCKS5   : $socks (仅本机 127.0.0.1，无 UDP ASSOCIATE)"
Write-Host "开机任务      : $TaskName  (查询: schtasks /Query /TN $TaskName /V /FO LIST)"
Write-Host "FlClash 配置  : $clashPath"
Write-Host ""
Write-Host "下一步 - 在 FlClash 中使用："
Write-Host "  1) FlClash -> 配置 -> 添加/导入 -> 从本地文件导入 -> 选择 $clashPath"
Write-Host "  2) 启用该配置，并选择节点组 Proxy 里的 Xu-One"
Write-Host "  3) 需要 TUN 模式时直接开启即可（已为服务器地址添加 /128 直连路由，隧道流量不会被 TUN 回环捕获）"
Write-Host ""
Write-Host "常用命令："
Write-Host "  手动前台运行 : `"$ExePath`" -config `"$ConfigPath`""
Write-Host "  连通性检查   : `"$ExePath`" -check -config `"$ConfigPath`""
Write-Host "  立即测试代理 : curl.exe -x socks5h://$socks -m 15 https://api.ipify.org"
Write-Host "  重启任务     : schtasks /End /TN $TaskName ; schtasks /Run /TN $TaskName"
Write-Host "  卸载         : powershell -NoProfile -ExecutionPolicy Bypass -File install-client.ps1 -Uninstall [-Purge]"
Write-Host "============================================================"