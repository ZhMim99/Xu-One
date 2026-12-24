# Third-party notices and license history

Xu-One v0.6.0-port1 and later versions include a ported copy of the
[**kcp-over-tcp**](https://github.com/filefox/kcp-over-tcp) transport engine
(version v1.6.1, source archive provided by the project owner).

## kcp-over-tcp

- Upstream project: <https://github.com/filefox/kcp-over-tcp>
- Upstream license: **GNU Affero General Public License v3.0** (`LICENSE`)
- Vendored/ported locations:
  - `internal/kco/` — engine packages (FakeTCP, rawlink, packet, crypto,
    tunnel, SOCKS5/VLESS/HTTP inbounds, config, firewall, ...)
  - `internal/kcoapp/` — upstream command-line entry point adapted into a
    library; only the `Run` entry point was exported and the command name was
    changed for the Xu-One wrappers
  - `internal/kco/kcpgo/` — the kcp-over-tcp fork of `xtaci/kcp-go/v5`
    v5.7.12 (originally MIT); its upstream module path was rewritten to this
    module so the original MIT `third_party/kcp-go` fork used by legacy
    Xu-One code can remain side by side
- Modifications for Xu-One:
  - import paths rewritten to `github.com/ZhMim99/Xu-One/internal/kco/...`;
  - `cmd/xuone-client` and `cmd/xuone-server` are thin wrappers that keep the
    `-config`/`-c` command-line shape and default client/server role; the
    client wrapper also writes rotated diagnostic logs;
  - Windows firewall suppression rules renamed from `kcp-over-tcp-in/out` to
    `xuone-in/out` so Xu-One and an installed kcp-over-tcp client do not
    overwrite each other's rules;
  - new YAML configuration files (`kcp.yaml` on both ends), MTU 1350,
    KCP windows 4096, Brutal mode, 300 Mbps, auto-tune enabled, FEC disabled.

Because this is a derivative work combining Xu-One code with AGPL-3.0 code,
**the combined repository and distributed binaries are licensed under
AGPL-3.0** (see `LICENSE`). The original, self-written Xu-One code that was
previously released under MIT remains available under the MIT terms preserved
in `LICENSE-Xu-One-MIT`; recipients of this repository receive the combined
work under AGPL-3.0.

## Other dependencies

- `github.com/xtaci/kcp-go/v5` — MIT (legacy fork retained at
  `third_party/kcp-go`; the kcp-over-tcp fork is under `internal/kco/kcpgo`)
- `github.com/xtaci/smux` — MIT
- `golang.org/x/crypto`, `golang.org/x/net`, `golang.org/x/sys` — BSD-3-Clause
- `github.com/google/gopacket` — BSD-3-Clause
- `github.com/juju/ratelimit` — LGPL-3.0
- `gopkg.in/yaml.v3` — MIT/Apache-2.0
- WinDivert 2.2.2 (legacy Windows packaging) — LGPLv3, unmodified
- Npcap — runtime requirement of the ported Windows client; not bundled