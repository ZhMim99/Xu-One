# FakeTCP + KCP 代理 — 阶段 1（仅 FakeTCP 收发测试）

本目录是阶段 1 的完整代码：用"伪装成 TCP 的原始 IP 包"在 Windows 客户端与 Debian 服务端之间收发数据。
**没有认证、没有加密**，只能用于短时间测试。

## 目录结构

```
faketcp-kcp/
├── go.mod                               module faketcp-kcp，go 1.23，仅标准库（零第三方依赖）
├── internal/faketcp/
│   ├── segment.go                        TCP 头构造/解析、校验和、IPv4 头校验和
│   ├── conn.go                           PacketConn（实现 net.PacketConn）：握手、peer 表、超时、统计
│   ├── transport_linux.go     [linux]    原始 ip4:tcp 套接字 + BPF 端口过滤
│   ├── transport_windows.go   [windows]  WinDivert 2.2 收发
│   ├── segment_test.go                   单元测试（校验和、往返解析）
│   └── loopback_linux_test.go [linux]    127.0.0.1 端到端测试（需 root/CAP_NET_RAW，否则跳过）
├── cmd/fakeserver/main.go     [Debian]   监听 + 原样回显 + 统计
└── cmd/fakeclient/main.go     任意平台   握手 + 定速发包 + 回显校验 + 丢包/RTT/中断统计
```

## 依赖

- 源码：Go 标准库，`go.mod` 要求 go >= 1.23（Go 1.23.0 / linux amd64 上实测）。
- 运行时（仅 Windows 客户端）：WinDivert **2.2.2**，把 `WinDivert.dll` 和 `WinDivert64.sys` 放在 `fakeclient.exe` 同目录。
  不要用 2.0/2.1：`WINDIVERT_ADDRESS` 结构不同。

## 编译

```powershell
# Windows（在 fakeclient 所在机器，管理员不需要）
cd E:\ai\Xu-one\faketcp-kcp
go build -o fakeclient.exe .\cmd\fakeclient
go vet ./...
```

```bash
# Debian（也可在 Debian 上交叉编译出 Windows exe）
cd ~/faketcp-kcp
CGO_ENABLED=0 go build -o fakeserver ./cmd/fakeserver
CGO_ENABLED=0 go build -o fakeclient ./cmd/fakeclient
# 可选：在 Debian 上直接产出 Windows 客户端，再 scp 过去（无需在 Windows 装 Go）
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o fakeclient.exe ./cmd/fakeclient
```

## 服务端部署与运行（Debian，需要 root）

```bash
# 查网卡上的实际 IPv4（Listen 必须用它，不能用 0.0.0.0）
ip -4 addr

# 1) 丢弃内核因"无人监听 4000 端口"而发出的 RST（开机不保留，重启后要重加）
sudo nft add table inet kcpt
sudo nft add chain inet kcpt out '{ type filter hook output priority 0; }'
sudo nft add rule inet kcpt out tcp sport 4000 tcp flags '&' rst == rst drop

# 2) 可选：测试期间只允许客户端 IP 访问 4000（强烈建议阶段 1/2 加上）
sudo nft add table inet kcpt_in
sudo nft add chain inet kcpt_in in '{ type filter hook input priority 0; }'
sudo nft add rule inet kcpt_in in tcp dport 4000 ip saddr != <客户端公网IP> drop

# 3) 运行（前台；root 或 setcap cap_net_raw+ep）
sudo ./fakeserver -listen <网卡IPv4> -port 4000 -stats 5s
```

撤销：

```bash
sudo nft delete table inet kcpt
sudo nft delete table inet kcpt_in
```

云厂商安全组：入方向放行 TCP 4000（建议源限制为客户端 IP），出方向不限。

## 客户端运行（Windows，需要管理员）

```powershell
# 管理员 PowerShell；fakeclient.exe、WinDivert.dll、WinDivert64.sys 同目录
.\fakeclient.exe -server <服务器IP>:4000 -duration 10m -rate 50 -size 200 -stats 5s
```

如果开着 Clash TUN / 全局 VPN，需要让服务器 IP 走物理网关（管理员）：

```powershell
route add <服务器IP> mask 255.255.255.255 <物理网关IP> metric 1
# 撤销
route delete <服务器IP>
```

## 参数

fakeserver：`-listen`（必填，本机网卡 IPv4）、`-port`（4000）、`-stats`（5s）、`-max-echo`（1440）。

fakeclient：`-server`（必填 host:port）、`-rate`（50 包/秒）、`-size`（200，16..1200）、`-duration`（10m）、
`-timeout`（3s，超过即记丢包）、`-stats`（5s）。

## 预期输出（本机回环实测输出，见"验证状态"）

客户端：

```
handshake ok in 4ms: local 127.0.0.1:28867 -> server 127.0.0.1:4000
sending: rate=50 pps size=200 bytes duration=22s timeout=3s
[   5.0s] sent=250 echo=249 loss=0(0.00%) inflight=1 dup=0 corrupt=0 ooo=0 rtt_win_avg=390µs rtt_win_max=970µs tx=9.8KB/s rx=9.7KB/s
...
==== summary ====
stop_reason=duration reached elapsed=22.0s
packets_sent=1100 packets_echoed=1100 lost=0 (0.00%) timed_out_waiting=0 still_in_flight=0 dup=0 corrupt=0 out_of_order=0
bytes: tx=220000 (9.8 KB/s) rx=220000 (9.8 KB/s)
segments: tx=1101 rx=2203 rx_rst_ignored=1102 rx_dropped=0 tx_errors=0
rtt: min=190µs avg=390µs p50=370µs p95=590µs p99=780µs max=1.31ms (n=1100)
max_silence_between_echoes=23ms stats_windows=4 windows_without_echo=0
verdict: PASS
```

（回环上 `rx_rst_ignored` 很大是正常的：本机内核看到无人监听的端口会回 RST，被假 TCP 层忽略；公网上应为 0 或极小。）

退出码：0 = PASS，1 = FAIL/握手失败，2 = 参数错误。

## 阶段 1 公网验收标准

1. 握手成功（`handshake ok in ...ms`，耗时 ≈ 1×RTT）。
2. 跑满 10 分钟：`stop_reason=duration reached`，`verdict: PASS`。
3. `lost%` ≈ 线路本身丢包率（阶段 1 不做重传，丢包是线性的、属预期）；`corrupt=0`；`windows_without_echo=0`。
4. `rtt` 的 avg ≈ 线路 RTT；`max_silence_between_echoes` 远小于 5s。
5. 服务端 `peers=1`，`syn_ok=1`，`echoed == 客户端 packets_echoed`，`drop=0`，`tx_err=0`。
6. `sudo tcpdump -ni any 'tcp port 4000 and tcp[tcpflags] & tcp-syn != 0' -c 3` 能看到 SYN / SYN-ACK，且用 Wireshark 看校验和正确。

## 验证状态（务必区分）

已验证（在 Linux 6.6 / Go 1.23.0 上实际编译并运行；项目文件 SHA-256 与当时测试的副本逐字节一致）：

- `go vet ./...`（linux 与 GOOS=windows 交叉 vet）通过；`GOOS=windows GOARCH=amd64 go build ./cmd/fakeclient` 通过。
- `go test`：`TestIPv4HeaderChecksumKnownVector`、`TestTCPChecksumVerifies`、`TestTCPSegmentRoundTrip`、
  `TestParseSegmentRejectsBadInput`、`TestSeqAfter` 通过。
- 在 `unshare -Urn`（带 CAP_NET_RAW）里：`TestLoopbackEcho`（握手、100 次回显、读超时、Close 后报错、1223 字节上限）
  与 `TestDialNoServerTimesOut`（约 5s 后报握手超时）通过。
- `fakeserver` + `fakeclient` 127.0.0.1 回环：22s×50pps×200B PASS；10s×100pps×1200B PASS；
  服务端 `-max-echo 100` 人为丢弃时客户端正确报 `lost=100% verdict: FAIL`。
- Linux 侧事实：`net.ListenIP("ip4:tcp")` 的 `ReadFromIP` 返回的缓冲区**不含** IPv4 头（实测）；
  原始套接字上挂经典 BPF（`ldb [9]; jeq #6; ldxb 4*([0]&0xf); ldh [x+2]; jeq #port`）能按目的端口过滤（实测）。
- WinDivert 2.2.2 的 `WINDIVERT_ADDRESS` 为 80 字节、`Outbound` 为 bit 17、`WinDivertSend` 以 `Outbound=1` 注入出站路径、
  校验和标志位为"有效"标志（已对照官方 windivert.h / WinDivert.html 核对）。

未验证：

- **Windows 端从未实际运行**（本机没有 Go 和 WinDivert 运行环境）：`transport_windows.go` 只做了交叉编译和 `go vet`。
- 未做跨公网测试；未在真实丢包/乱序下测试（沙箱内核无 netem 模块，无法注入丢包）。
- 未测试 NAT / 云安全组 / 中间盒行为。

## 常见错误排查

| 现象 | 原因 | 处理 |
|---|---|---|
| 服务端 `listen ... operation not permitted` | 非 root 且无 CAP_NET_RAW | `sudo` 运行，或 `sudo setcap cap_net_raw+ep ./fakeserver` |
| 服务端 `bind: cannot assign requested address` | `-listen` 不是本机网卡 IP | `ip -4 addr` 查实际 IP |
| 客户端 `load WinDivert.dll: ...` | dll 不在 exe 同目录或位数不对 | 用 x64 的 WinDivert.dll + WinDivert64.sys |
| 客户端 `WinDivertOpen failed: The requested operation requires elevation` | 不是管理员 | 管理员 PowerShell 运行 |
| 客户端 `handshake ... timed out` | 安全组/nft 拦了；或服务器 IP 走了 TUN；或服务端 `-listen` 错；或中间设备丢包 | 服务端 `tcpdump -ni any 'tcp port 4000'` 看 SYN 是否到达、SYN-ACK 是否发出；客户端核对路由 |
| 服务端看得到 SYN 但客户端收不到 SYN-ACK | 云安全组有状态过滤不放行"无状态 SYN-ACK"；或服务器在 NAT 后源端口被改写 | 抓包确认；需要独立公网 IP 或 1:1 静态 NAT |
| 握手成功但 `corrupt>0` | 负载被截断/被动过 | 检查路径 MTU；`-size` 先用 200 |
| 回环测试时 `rx_rst_ignored` 很大 | 本机内核回的 RST 被忽略 | 正常，忽略 |
| `pick local port: no free port in 20000-29999` | Windows 排除了该端口段（Hyper-V/WSL） | `netsh int ipv4 show excludedportrange protocol=tcp` 确认；改代码中的端口段 |
| 服务端日志 `peer established` 打印后 60s 变 `peers=0` | 客户端停了，空闲清理生效 | 正常 |