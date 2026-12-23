# Xu-One

SOCKS5 代理隧道：**本机 SOCKS5 → smux 多路复用 → TLS 1.3（双向证书 pin）→ KCP（stream 模式）→ FakeTCP（伪装 TCP 的原始套接字 / WinDivert）→ 服务端 → 目标站点**。

- 服务端：Debian 11 x86_64（systemd + iptables/ip6tables），支持 IPv4 与 IPv6 双栈监听，raw `ip6:tcp` / `ip4:tcp` 套接字。
- 客户端：Windows 10/11 x64（WinDivert 2.2.2），也可以直接在 FlClash 中作为本地 SOCKS5 节点使用（`xu-one-clash.yaml` 已随安装器生成）。
- 依赖库：`github.com/xtaci/kcp-go/v5 v5.6.70`、`github.com/xtaci/smux v1.5.63`、Go 标准库 `crypto/tls`；Go 1.24.x。**没有自创任何加密算法**：认证与机密性来自 Go 标准库 TLS 1.3（ECDSA P-256 自签证书 + SHA-256 证书 pin + 双向 client/server 证书校验）。

> 仅用于你拥有或获得授权的网络与设备。FakeTCP 会发送真实 TCP 报文；服务端需要 root（raw socket），客户端需要管理员（WinDivert）。

---

## 1. 目录结构

```
Xu-One/
├── .github/workflows/release.yml     # tag v* 触发：交叉编译 + 打包 WinDivert + 发布 Release
├── cmd/
│   ├── xuone-server/main.go          # 服务端（Linux）
│   ├── xuone-client/main.go          # 客户端（Windows / Linux）
│   ├── xuone-keygen/main.go          # 生成证书、服务端 config.json、客户端 bundle
│   ├── fakeserver/main.go            # 阶段 1 调试工具：FakeTCP echo 服务端
│   └── fakeclient/main.go            # 阶段 1 调试工具：FakeTCP echo 客户端
├── internal/
│   ├── faketcp/                      # 伪装 TCP 的传输层（序号/ACK/窗口/重传/keepalive）
│   │   ├── segment.go                # TCP 段构造/解析、IPv4/IPv6 校验和、options
│   │   ├── conn.go                   # 连接状态机、监听器、PacketConn（net.Conn 兼容）
│   │   ├── transport_linux.go        # Linux raw ip4:tcp / ip6:tcp 套接字（服务端）
│   │   ├── transport_windows.go      # Windows WinDivert 2.2 收发（客户端）
│   │   ├── segment_test.go           # 纯单测
│   │   ├── pacer_test.go             # 匀速发包（pacing）单测
│   │   └── loopback_linux_test.go    # 回环集成测试（需要 CAP_NET_RAW）
│   └── tunnel/
│       ├── config.go                 # 配置结构（含 FEC/窗口/限速）、bundle 编解码
│       ├── stats.go                  # KCP 全局计数器快照（重传/丢包/FEC 恢复）
│       ├── certs.go                  # 证书生成、pin、双向 TLS 配置
│       ├── proto.go                  # 目标地址请求编码、双向转发
│       ├── server.go                 # 服务端：KCP → TLS → smux → 拨号目标（SSRF 防护）
│       ├── client.go                 # 客户端：SOCKS5 → smux → TLS → KCP → FakeTCP
│       ├── config_test.go            # 配置归一化 / FEC 校验 / 限速换算单测
│       ├── tunnel_test.go            # 纯单测（bundle / 请求编码 / mTLS 双向 pin）
│       └── loopback_linux_test.go    # 端到端回环测试（IPv4 + IPv6，需要 CAP_NET_RAW）
├── scripts/
│   ├── install-server.sh             # 服务端一键安装 / 卸载 / 打印 bundle
│   ├── install-client.ps1            # Windows 一键安装 / 卸载（管理员 PowerShell，UTF-8 with BOM）
│   ├── README-client.txt             # 打包进 Windows zip 的使用说明
│   └── xuone-clash.yaml              # FlClash / Mihomo 配置模板
├── go.mod / go.sum
├── LICENSE                           # MIT（自写代码；未使用 AGPL 的 filefox/kcp-over-tcp 代码）
└── README.md
```

---

## 2. 协议与安全模型（第一版）

| 层 | 内容 |
|---|---|
| 传输 | FakeTCP：真实 TCP 报文（SYN/SYN-ACK/ACK/PSH/ACK/FIN、选项 MSS=1440/SACK/时间戳/窗口缩放），由原始套接字（Linux）或 WinDivert（Windows）直接收发；内核 TCP 栈不参与 |
| 可靠性 | KCP（`kcp-go v5.6.70`，stream 模式，MTU 1200，NoDelay(1,20,2,1)，窗口 4096/4096，**FEC 10 数据 + 3 校验**，无 block crypt） |
| 认证 + 加密 | TLS 1.3（`MinVersion=TLS1.3`），双方各持一张自签 ECDSA P-256 证书（10 年）；服务端 `RequireAnyClientCert` + 校验客户端证书 SHA-256 pin；客户端 `InsecureSkipVerify` + `VerifyPeerCertificate` 校验服务端证书 SHA-256 pin（pin 即信任锚，来自 `xuone-keygen`） |
| 多路复用 | `smux v1.5.63`，协议版本 2（支持半关闭 `CloseWrite`），KeepAlive 10s / 超时 30s，MaxFrameSize 32768，MaxReceiveBuffer 16MB，MaxStreamBuffer 2MB |
| 抗突发 | FakeTCP `inboxSize` 8192 个报文；可选 `tx_rate_kbps` 在两端的 FakeTCP 发送路径做匀速限速（pacing，默认 0=不限）；每 5 秒打印一次 KCP 重传/丢包/FEC 恢复与 `rx_dropped` |
| 本地代理 | SOCKS5 无用户名密码（仅监听 `127.0.0.1:1080`），仅 CONNECT（TCP），不支持 UDP ASSOCIATE |
| 服务端出口 | 服务端直接 `net.Dial` 目标，拒绝回环/私网/链路本地/组播/CGNAT/保留地址（SSRF 防护） |

**已知限制（第一版）：**

- 不支持 UDP（浏览器 QUIC/HTTP3 会回退到 TCP；FlClash 配置里 `udp: false`）。
- SOCKS5 本机端口无认证，任何本机进程都能用它——这是本地代理的常规做法，但同一台机器的其他用户/恶意软件可以用它上网。
- 服务端是**单机直出**，没有流量混淆/域名前置/抗 DPI 的额外层：ISP 若主动识别"没有三次握手却有数据的 TCP 流"可能阻断；这正是阶段 0 基准要观察的现象。
- 证书 10 年有效，轮换用 `install-server.sh --rotate-keys`（会重新生成 bundle，客户端需重新安装）。
- `internal/faketcp` 用序列号/窗口模拟 TCP 状态机，但不做拥塞控制（KCP 自己管节奏）。

---

## 3. 依赖与版本

| 组件 | 版本 | 说明 |
|---|---|---|
| Go | 1.24.x（go.mod `go 1.24.0`） | 本机验证用 Go 1.24.3 |
| `github.com/xtaci/kcp-go/v5` | v5.6.70 | 要求 go >= 1.24.0 |
| `github.com/xtaci/smux` | v1.5.63 | 要求 go >= 1.24.0 |
| WinDivert | 2.2.2-A（x64） | LGPLv3，原样随 Windows 客户端 zip 分发，附 `LICENSE-WinDivert.txt` |

Go 模块代理：国内环境可 `go env -w GOPROXY=https://goproxy.cn,direct`。

---

## 4. 编译

### Windows（PowerShell，普通权限即可编译）

```powershell
cd Xu-One
$env:GOTOOLCHAIN='local'      # 避免自动下载其它 Go 工具链
go build ./...
go test ./internal/tunnel -run 'TestBundleRoundTrip|TestRequestRoundTrip|TestTLSMutualPinning' -v
# 本地编译 Windows 客户端（需要自行把 WinDivert.dll / WinDivert64.sys 放同目录）
go build -trimpath -ldflags "-s -w -X main.version=dev" -o dist\xuone-client.exe .\cmd\xuone-client
```

### Debian（root 或普通用户均可编译）

```bash
cd Xu-One
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=dev" -o dist/xuone-server-linux-amd64 ./cmd/xuone-server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=dev" -o dist/xuone-keygen-linux-amd64 ./cmd/xuone-keygen
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=dev" -o dist/xuone-server-linux-arm64 ./cmd/xuone-server
```

### 回环集成测试（Linux，需要 CAP_NET_RAW，可用用户命名空间代替 root）

```bash
# Debian/Ubuntu，普通用户：unshare 创建独立网络命名空间 + root 映射
unshare -Urn sh -c 'ip link set lo up; go test ./internal/faketcp/ ./internal/tunnel/ -v -count=1 -timeout 240s'
```

预期输出（已实测，Linux 6.6，Go 1.24.3）：

```
=== RUN   TestLoopbackEcho                 ... --- PASS
=== RUN   TestTunnelLoopbackIPv4           ... --- PASS
=== RUN   TestTunnelLoopbackIPv6           ... --- PASS
ok  	github.com/ZhMim99/Xu-One/internal/faketcp	5.186s
ok  	github.com/ZhMim99/Xu-One/internal/tunnel	15.686s
```

---

## 5. 发布（GitHub Actions）

- 推送 `v*` 标签触发 `.github/workflows/release.yml`：Linux amd64/arm64 构建 `xuone-server` / `xuone-keygen` / `xuone-client`，Windows amd64 构建 `xuone-client.exe` 并与 WinDivert 2.2.2 打成 `XuOne-client-windows-amd64.zip`，全部挂到 GitHub Release。
- Release 资产名固定：
  - `xuone-server-linux-amd64`、`xuone-server-linux-arm64`
  - `xuone-keygen-linux-amd64`、`xuone-keygen-linux-arm64`
  - `xuone-client-linux-amd64`、`xuone-client-linux-arm64`
  - `XuOne-client-windows-amd64.zip`（内含 `xuone-client.exe`、`WinDivert.dll`、`WinDivert64.sys`、`LICENSE`、`LICENSE-WinDivert.txt`、`xu-one-clash.yaml`、`README-client.txt`）
- 手动触发：Actions → release → Run workflow（产物只存 artifact，不发布 Release）。

---

## 6. 服务端一键安装（Debian，root）

### 6.1 在线安装（服务器可访问 github.com）

```bash
# Debian，root
curl -fsSL https://raw.githubusercontent.com/ZhMim99/Xu-One/main/scripts/install-server.sh -o /tmp/install-server.sh
bash /tmp/install-server.sh --listen <SERVER_IPV6> --port 4000
```

不传 `--listen` 时自动挑选第一个全局单播地址（优先 IPv6）。首次安装会：安装二进制到 `/usr/local/bin`，在 `/etc/xu-one/` 生成证书/配置/bundle，注册 `xu-one-firewall.service`（iptables/ip6tables 丢弃内核在 4000 端口发出的 RST）与 `xu-one.service`，并打印 Windows 一键安装命令。

### 6.2 离线安装（服务器只能 IPv6 / GitHub 不可达时）

```powershell
# Windows PowerShell：交叉编译并 scp 到服务器（root 密码登录）
$env:GOTOOLCHAIN='local'; $env:GOOS='linux'; $env:GOARCH='amd64'; $env:CGO_ENABLED='0'
cd Xu-One
New-Item -ItemType Directory -Force dist | Out-Null
go build -trimpath -ldflags "-s -w" -o dist\xuone-server-linux-amd64 .\cmd\xuone-server
go build -trimpath -ldflags "-s -w" -o dist\xuone-keygen-linux-amd64 .\cmd\xuone-keygen
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
scp dist\xuone-server-linux-amd64 dist\xuone-keygen-linux-amd64 scripts\install-server.sh "root@[<SERVER_IPV6>]:/tmp/"
```

```bash
# Debian，root
mkdir -p /tmp/xu-bin && mv /tmp/xuone-server-linux-amd64 /tmp/xu-bin/xuone-server-linux-amd64 && mv /tmp/xuone-keygen-linux-amd64 /tmp/xu-bin/xuone-keygen-linux-amd64
bash /tmp/install-server.sh --binary-dir /tmp/xu-bin --listen <SERVER_IPV6> --port 4000
```

### 6.3 安装后检查（Debian，root）

```bash
systemctl status xu-one --no-pager          # active (running)
journalctl -u xu-one -n 20 --no-pager       # 应看到 listening on [2407:...]:4000
ip6tables -S OUTPUT | grep 4000             # 应有 --sport 4000 --tcp-flags RST,RST -j DROP
cat /etc/xu-one/client-bundle.txt           # Windows 安装用 bundle（敏感，等同客户端私钥）
```

> raw 套接字不会出现在 `ss -ltn` 里，这是正常现象（阶段 1 已验证）。
> 云厂商安全组/防火墙需放行 **TCP 4000**（以及 UDP 4000，方便以后切换）入站。

### 6.4 服务端撤销 / 卸载

```bash
# Debian，root
bash /tmp/install-server.sh --uninstall            # 停服务、删 unit、删规则、删二进制；保留 /etc/xu-one
bash /tmp/install-server.sh --uninstall --purge    # 连同 /etc/xu-one（私钥、配置、bundle）一起删
/etc/xu-one/firewall.sh down                       # 只撤销防火墙规则
# 等价手工撤销：iptables -D OUTPUT -p tcp --sport 4000 --tcp-flags RST RST -j DROP ; ip6tables -D OUTPUT -p tcp --sport 4000 --tcp-flags RST RST -j DROP
```

---

## 7. Windows 客户端一键安装（管理员 PowerShell）

```powershell
# Windows，管理员 PowerShell
irm https://raw.githubusercontent.com/ZhMim99/Xu-One/main/scripts/install-client.ps1 -OutFile $env:TEMP\install-client.ps1
powershell -NoProfile -ExecutionPolicy Bypass -File $env:TEMP\install-client.ps1 -Bundle "<服务器安装脚本打印的 BUNDLE=... 后面的字符串>"
```

安装器做的事：

1. 从 GitHub Release 下载 `XuOne-client-windows-amd64.zip`，解压到 `C:\Program Files\XuOne`（含 `xuone-client.exe`、`WinDivert.dll`、`WinDivert64.sys`）。
2. `-Bundle` base64url 解码写入 `config.json`，并 `icacls` 收紧为仅 SYSTEM/Administrators 可读（内含客户端私钥）。
3. 生成 `C:\Program Files\XuOne\xu-one-clash.yaml`（FlClash/Mihomo 配置：`socks5 127.0.0.1:1080, udp: false`，规则 `MATCH,Proxy`）。
4. 为服务器 IP 添加**持久化**直连路由（`netsh interface ipv6|ipv4 add route ... store=persistent`，下一跳取默认路由的网关，IPv6 `/128` 或 IPv4 `/32`，metric 1），防止 FlClash TUN 把隧道流量再抓回去。注意不能把 `/128` 写成 on-link（`::`）——若服务器不在同一二层链路会直接断网（实测踩过）。
5. `Register-ScheduledTask -TaskName XuOneClient -Trigger AtStartup -Principal SYSTEM(Highest)` 注册开机自启任务并立即启动。
6. 运行 `xuone-client.exe -check` 做一次 FakeTCP 握手 + TLS 1.3 + smux 检查。

> `install-client.ps1` 带中文提示，文件必须保存为 **UTF-8 with BOM**（Windows PowerShell 5.1 对无 BOM 的 UTF-8 脚本按 ANSI 解码会报语法错误）。修改脚本后请确认 BOM 仍在。

常用参数：`-Version v0.1.0` 指定版本；`-SourceDir .\XuOne-client-windows-amd64` 用本地解压目录代替下载；`-NoRoute` 不添加路由；`-NoStart` 只安装不启动；`-SkipCheck` 跳过检查；`-Uninstall` 卸载（加 `-Purge` 同时删安装目录）。

卸载（Windows，管理员 PowerShell）：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File install-client.ps1 -Uninstall           # 删计划任务 + 路由
powershell -NoProfile -ExecutionPolicy Bypass -File install-client.ps1 -Uninstall -Purge   # 另删 C:\Program Files\XuOne
```

### 7.1 FlClash 用法

1. FlClash → **配置（Profiles）→ 添加/导入 → 从本地文件导入** → 选 `C:\Program Files\XuOne\xu-one-clash.yaml` → 启用。
2. 节点组 **Proxy** 选 **Xu-One**（或 DIRECT 直连）。
3. 打开"系统代理"或"TUN 模式"均可：TUN 模式下服务器地址已有 `/128` 直连路由，不会被 TUN 捕获造成回环。
4. 不要为这个节点开启 UDP（SOCKS5 无 UDP ASSOCIATE，QUIC 会失败，浏览器自动回退 TCP）。

### 7.2 Windows 手动运行 / 排查（管理员）

```powershell
& "C:\Program Files\XuOne\xuone-client.exe" -check -config "C:\Program Files\XuOne\config.json"   # 握手检查
& "C:\Program Files\XuOne\xuone-client.exe" -config "C:\Program Files\XuOne\config.json"          # 前台常驻
curl.exe -x socks5h://127.0.0.1:1080 -m 15 https://api.ipify.org -w "`nHTTP %{http_code}`n"       # 经代理访问
schtasks /Query /TN XuOneClient /V /FO LIST                                                       # 查看任务状态
schtasks /End /TN XuOneClient ; schtasks /Run /TN XuOneClient                                     # 重启任务
Get-NetRoute -AddressFamily IPv6 -DestinationPrefix "<server>/128"                                # 查看直连路由
Remove-NetRoute -AddressFamily IPv6 -DestinationPrefix "<server>/128" -Confirm:$false             # 撤销活动直连路由
netsh interface ipv6 delete route prefix=<server>/128 interface=<ifIndex> store=persistent        # 撤销持久化直连路由
```

---

## 8. 预期输出

服务端（`journalctl -u xu-one -f`）：

```
listening on [<SERVER_IPV6>]:4000 ...
session ... connected
stats ...
```

客户端 `-check`：打印 FakeTCP 握手 + TLS 1.3 + smux 建链耗时并以退出码 0 结束；失败时打印原因并以非 0 退出。

---

## 8.1 性能调优配置（两端 config.json）

服务端 `/etc/xu-one/config.json` 与客户端 `config.json`（或 keygen 打出的 bundle）新增以下字段，旧配置缺少这些字段时自动取默认值：

| 字段（json） | 默认 | 含义 |
|---|---|---|
| `fec_data` | `10` | KCP FEC 数据分片数；与 `fec_parity` 同时为 0 视为未设置 → 用默认值 |
| `fec_parity` | `3` | KCP FEC 校验分片数；设 0（且 `fec_data > 0`）显式关闭 FEC；`fec_data + fec_parity` 不能超过 256 |
| `kcp_window` | `4096` | KCP 发送/接收窗口（报文数），范围 16..65535 |
| `tx_rate_kbps` | `0` | 该端 FakeTCP 发送路径的匀速限速（kbit/s，0=不限）。看视频卡顿时优先在**服务端**设置（下行是瓶颈）；客户端设置则限制上行了 |

> ⚠ **两端 `fec_data` / `fec_parity` 必须一致**（kcp-go 不做 FEC 协商，不一致会解不开包）。`kcp_window` 两端可以不同，但建议一致。`tx_rate_kbps` 是各端独立的本端发送限速。

`xuone-keygen` 对应参数：`-fec-data 10 -fec-parity 3 -kcp-window 4096 -tx-rate-kbps 0`（写入服务端 config.json 与客户端 bundle；客户端 bundle 的 `tx_rate_kbps` 固定 0，客户端如需限速手工改 client config.json）。

限速实现：`faketcp.PacketConn.SetSendRate(bytesPerSec)`，在 `WriteTo` 取锁前按 `len(payload)+40` 字节（近似 IP+TCP 头开销）计算时间槽并 sleep，把突发平滑成匀速；SYN/SYN-ACK 握手不受限。换算：`bytes/s = tx_rate_kbps * 1000 / 8`。

每 5 秒统计日志：

```
# 服务端 journalctl -u xu-one
stats peers=1 rx_seg=... tx_seg=... rx_bytes=... tx_bytes=... rx_dropped=0 rst=0 tx_err=0 sessions=1/64 | kcp retrans=... lost=... fec_recovered=... fec_errs=... in_seg=... out_seg=...
# 客户端
kcp stats retrans=... lost=... fec_recovered=... fec_errs=... rx_dropped=... in_seg=... out_seg=... srtt_ms=... rto_ms=... connected=true
```

说明：`kcp-go` 的计数器在进程内是**全局**的（`kcp.DefaultSnmp`，所有会话共享，无 per-session 接口）；`retrans`=KCP 重传报文数，`lost`=被判定丢失的报文数，`fec_recovered`=靠 FEC 恢复无需重传的报文数，`rx_dropped`=FakeTCP 收包队列满而本地丢弃的报文数（`inboxSize=8192`）。注意这些是自进程启动以来的累计值，观察 5 秒日志的**增量**。

---

## 9. 常见错误排查

| 现象 | 可能原因 | 验证方法 | 处理 |
|---|---|---|---|
| 客户端 `-check` 超时：`faketcp: handshake ... timed out` | 云安全组/防火墙未放行 TCP 4000；`--listen` 填了服务器没有的地址 | 服务器 `journalctl -u xu-one` 看是否有收到 SYN 的日志；`ip6tables -L INPUT -n -v`；云控制台看安全组 | 放行 TCP 4000 入站；`--listen` 用服务器真实全局单播地址或留空自动探测 |
| `WinDivertOpen failed` / `The specified module could not be found` | 缺 `WinDivert.dll`/`WinDivert64.sys` 或不在 exe 同目录；不是管理员 | `dir "C:\Program Files\XuOne"` | 重跑安装器；用管理员 PowerShell |
| 客户端报 `load WinDivert.dll: ...` | 用了 WinDivert 2.0/2.1 的旧 DLL | 文件版本应为 2.2.2 | 用 Release zip 里自带的 DLL |
| `-check` 通过但浏览器打不开 | FlClash 没启用配置/没选 Xu-One 节点；系统代理没开；访问的是 IPv4-only 网站而服务器是 IPv6-only 出口 | `curl.exe -x socks5h://127.0.0.1:1080 -m 15 https://api.ipify.org`；服务器 `curl -4 -m 5 https://api.ipify.org` | 见 §10 "IPv6-only 服务器"；FlClash 里确认节点组 |
| 服务端日志 TLS handshake 失败 | 客户端 config.json 与服务器证书不匹配（重新跑过 `--rotate-keys` 但没重装客户端） | 对比服务器 pin（`/etc/xu-one/keygen.out`）与客户端连接日志 | 用新 bundle 重跑 `install-client.ps1 -Bundle ...` |
| 服务端日志 `blocked target` | 目标解析到私网/回环（SSRF 防护） | 看日志里目标地址 | 正常现象；测试内网目标需在测试代码里启用 `AllowLocalTargets` |
| `systemctl status xu-one` 失败，日志 `open raw ip6:tcp socket ... operation not permitted` | systemd 丢了 CAP_NET_RAW（改用了非 root 用户或自定义 CapabilityBoundingSet） | `journalctl -u xu-one -n 30` | 用脚本生成的 unit（root + NoNewPrivileges 不影响 root 的 CAP_NET_RAW） |
| 日志有大量 `RxRST` | 中途设备的 RST（被忽略，不影响）或服务器内核 RST 未被丢弃 | 服务器 `ip6tables -S OUTPUT \| grep 4000` | 确认 `xu-one-firewall.service` active；`/etc/xu-one/firewall.sh up` |
| 开了 FlClash TUN 就断 | TUN 把去服务器的包抓回代理，形成环路 | `Get-NetRoute -AddressFamily IPv6 -DestinationPrefix "<server>/128"` | 重跑 `install-client.ps1 -Bundle ...`（会补路由），或手动 `New-NetRoute` |
| 页面部分资源失败 / 视频卡 | 服务器是 IPv6-only，纯 IPv4 的站点/节点不可达 | 服务器 `curl -4 -m 5 https://www.google.com` 返回 000 | 见 §10 |
| `certificate pin mismatch` | 中间人、连到别的服务器、或 bundle 过期 | 对比 `/etc/xu-one/keygen.out` 中的 pin | 重新分发 bundle |

---

## 10. 重要说明：IPv6-only 服务器 + 宿主机 DNS64/NAT64

当前部署的服务器（SGLite6）**只有 IPv6 全局地址、没有 IPv4 默认路由**（`curl -4` 返回 000）。但它的上级网络提供了 **DNS64 + NAT64**：只有 A 记录的域名会被解析成 `2407:d840:20:1:...` 的合成 IPv6 地址并由 NAT64 出口访问 IPv4 互联网。

实测（经隧道）：`api.ipify.org`（仅 A 记录）→ 200，出口 IP `103.190.178.253`；`www.baidu.com` → 200；Google/Cloudflare/GitHub → 200。

限制：直接写 IPv4 字面量的目标（无 DNS 参与）在服务端没有 IPv4 路由，会失败；UDP 未支持。

---

## 11. 已验证 / 未验证清单

**已验证（实际运行过，2026-12-23）：**

- Windows x64 + Go 1.24.3：`go build ./...`、`go vet ./...`（windows/amd64 与 linux/amd64）通过。
- `internal/tunnel` 纯单测（bundle 编解码、目标地址编码、mTLS 双向 pin 含错误 pin 拒绝）在 Windows 通过。
- Linux 6.6 命名空间内（`unshare -Urn`，Go 1.24.3）：`internal/faketcp` 回环 echo 测试（IPv4）通过；`internal/tunnel` 的 SOCKS5 → FakeTCP（127.0.0.1 与 ::1）→ KCP → TLS 1.3 → smux → 目标 echo 端到端测试通过（IPv4 与 IPv6 均通过）。
- GitHub Actions `release` 工作流：v0.1.0 构建成功并发布 7 个 Release 资产（linux amd64/arm64 × server/keygen/client + `XuOne-client-windows-amd64.zip`）。
- 服务端 SGLite6（Debian 11 x86_64，kernel 5.10.0-11-cloud-amd64，IPv6-only + DNS64/NAT64）：`install-server.sh --binary-dir` 安装成功；`xu-one.service` / `xu-one-firewall.service` active；journal 显示 `listening on [<SERVER_IPV6>]:4000`、`session [...] up`；ip6tables/iptables OUTPUT RST-drop 规则生效。
- Windows 11 x64 真机（管理员，经公网 IPv6）：`xuone-client.exe -check` 通过（FakeTCP 握手 + TLS 1.3 双向 pin + smux，约 0.7–0.9s）；`install-client.ps1` 从 GitHub Release 一键安装成功（计划任务 `XuOneClient` SYSTEM 运行、`xu-one-clash.yaml` 生成、`/128` 持久化路由经默认网关）；经 `socks5h://127.0.0.1:1080`：google generate_204 = 204、api64.ipify.org 显示服务器 IPv6、api.ipify.org（IPv4-only，DNS64）= 200 / 103.190.178.253、cloudflare/github/baidu = 200；`-Uninstall` 能干净移除任务、进程、活动与持久路由。
- **WinDivert 路径**：IPv6 过滤器/发包/收包/校验和已在真机实测通过。IPv4 路径（`ip and tcp and ip.SrcAddr == ...`）仍未在 Windows 真机实测。

**未验证 / 需要你确认：**

- Windows 客户端 IPv4 服务器路径（当前部署的服务器是 IPv6，未覆盖）。
- FlClash 导入 `xu-one-clash.yaml` 后系统代理 / TUN 模式下的实际浏览体验（配置已生成并通过 YAML 校验，未在 FlClash 内实际加载）。
- 吞吐 / 延迟 / 长时间稳定性与运营商 QoS 表现（阶段 0 基准尚未回传）。
- 服务器重启后服务与防火墙规则是否自动恢复（由 systemd enable 保证，未实际 reboot 验证）。

---

## 12. 开发阶段记录

- 阶段 1：FakeTCP 传输层（Linux raw socket 服务端 + Windows WinDivert 客户端 + 回环测试）。
- 阶段 2+3：KCP + smux + TLS 1.3 双向 pin + SOCKS5 本机代理 + 服务端 SSRF 防护（本仓库当前状态）。
- 阶段 4（已做一部分）：性能调优——KCP FEC（默认 10/3，两端可配）、KCP 窗口 4096、smux 缓冲 16MB/2MB、FakeTCP inbox 8192、5 秒 KCP/FakeTCP 统计、FakeTCP 发送匀速限速（`tx_rate_kbps`）。