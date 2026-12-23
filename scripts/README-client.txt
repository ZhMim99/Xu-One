Xu-One Windows client package
=============================
Contents:
  xuone-client.exe                SOCKS5 client (FakeTCP via WinDivert 2.2 + KCP + TLS 1.3 + smux)
  WinDivert.dll, WinDivert64.sys  WinDivert 2.2.2 x64 (LGPLv3, unmodified, https://reqrypt.org), see LICENSE-WinDivert.txt
  xu-one-clash.yaml               example FlClash/Mihomo profile pointing to 127.0.0.1:1080
  install-client.ps1              one-click installer (Administrator PowerShell)
  LICENSE                         MIT license of Xu-One

Install (Administrator PowerShell), one line produced by the server installer:
  powershell -NoProfile -ExecutionPolicy Bypass -File install-client.ps1 -Bundle '<bundle from server installer>'

Manual run (Administrator PowerShell / cmd; config.json in the same directory as the exe):
  xuone-client.exe -check     one FakeTCP handshake + TLS 1.3 + smux check, then exit
  xuone-client.exe            SOCKS5 on 127.0.0.1:1080 (see config.json "socks_listen")