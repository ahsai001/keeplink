# KeepLink Features

This document summarizes all features implemented in **KeepLink**, along with their purpose and configuration.

---

## 1. Core Resilient Tunneling

### Session-Preserving TCP Tunnel (`SessionBridge`)
- Decouples the local application's TCP socket (`127.0.0.1`) from the internet-facing tunnel socket.
- If the client's internet drops briefly or its public IP changes (multi-WAN failover), **the Relay keeps the upstream DB/TCP connection alive** for up to `session_ttl_sec` (default `180` seconds).

### Zero-Loss, Zero-Duplicate Dynamic Replay (`RingBuffer`)
- Outgoing bytes are retained in a dynamic circular replay buffer starting at **64 KiB** per session, growing on demand up to `buffer_bytes` (default `16 MiB`) during bursts or disconnects, and shrinking back to 64 KiB once acknowledged.
- On tunnel recovery (`RESUME`), both Client and Relay replay unacknowledged bytes and deduplicate overlapping sequences so the local application sees zero errors and zero data corruption.

### Exponential Backoff Reconnect + Heartbeat
- `PING` / `PONG` every **10 seconds** (tunnel read deadline **35 seconds**) plus TCP KeepAlive to prevent NAT routers/firewalls from dropping idle connections.
- When a tunnel drops, the Client automatically retries `RESUME` with exponential backoff (`0.5s → 1s → 2s → 4s → 5s`).

---

## 2. Security & Multi-Tenant Isolation

### End-to-End TLS 1.3 Encryption (`tls_enable: true`)
- Encrypts all internet traffic (including plaintext database protocols such as SQL Server TDS).
- **Auto-Generated ECDSA P-256 Certificate:** When `tls_enable` is enabled and certificate files do not exist, the Gateway automatically generates `keeplink.crt` & `keeplink.key` (custom CA-signed certificates are also supported via `tls_cert` & `tls_key`).

### SHA-256 Certificate Pinning (`tls_pin_sha256`)
- The Client verifies the server certificate's SHA-256 fingerprint on every TLS handshake to prevent Man-in-the-Middle (MITM) attacks even when connecting via raw IP without a domain or public CA.

### Token-Scoped Target Isolation (`tokens` in `relay.json`)
- Each tenant uses a unique `auth_token` scoped to its allowed target(s).
- `client.json` does not need a target name (the Relay auto-resolves it from the token), and attempts to access another tenant's target are rejected (`forbidden target`).

---

## 3. Zero-Downtime Gateway & Multi-Relay

### Session-Sticky Blue/Green Routing (`keeplink-gateway`)
- Clients only point to **one Gateway address** (`:19433`) and never need reconfiguration when Relays are upgraded.
- New sessions (`HELLO`) are routed to `active_slot`, while existing sessions (`RESUME`) remain sticky to their owning Relay until closed.

### Live Slot Management via Web Dashboard (`http://127.0.0.1:19436`)
- **Switch Active Slot** (`BLUE ↔ GREEN` or any custom slot) in one click without restarting the Gateway.
- **Add & Remove Relay Slots** directly from the dashboard (persisted to `gateway.json`), with built-in protection against removing an active slot or a slot with live sessions.
- Live slot health status (**ONLINE / OFFLINE**, **Active Tunnels**, **Bound Sessions**) and **TLS 1.3 SHA-256 Pin** display.

---

## 4. Monitoring, UI & Operations

### Windows System Tray + Client Dashboard (`http://127.0.0.1:19434`)
- `keeplink-client.exe` runs in the Windows System Tray (native Win32 API, zero CGo) with live status tooltips (`Connected` / `Reconnecting`), an **Open Status Dashboard** menu item, live config editing, and a **Force Reconnect Tunnel** test button.

### Relay Status Dashboard (`http://127.0.0.1:19435`)
- Displays active sessions in real time (*Session ID, Target, Client IP, Connected/Waiting Resume status, Start, Last Activity*) plus live **Targets** and **Tokens** management without restarting the Relay.
- Supports `open_dashboard: true` (auto-opens browser on startup) or `-no-browser` for headless/service mode.

### Daemon Resilience & Auto-Restart (`deploy/`)
- **Panic Recovery (`recover()`)** in Gateway and Relay connection handlers so a single faulty connection cannot crash the daemon.
- Ready-to-use deployment scripts for **Windows Task Scheduler** (`AtStartup`, `SYSTEM`, `RestartCount = 999`) and **Linux `systemd`** (`Restart=always`, `RestartSec=2`).

### Zero External Dependencies
- 100% Go standard library; easily cross-compiled from macOS/Linux into single Windows `.exe` and Linux binaries via `./build.sh`.
