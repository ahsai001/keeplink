# KeepLink

> **Resilient, session-preserving TCP tunnel proxy** with **TLS 1.3**, **SHA-256 certificate pinning**, **dynamic replay ring buffer**, and **zero-downtime Blue/Green relay switching** — built in pure Go with zero external dependencies.

**KeepLink** keeps stateful TCP desktop applications (ERP clients, SQL Server / TDS, SSMS, PostgreSQL, MySQL, SSH, RDP) connected smoothly even when the client's internet drops briefly, switches networks (multi-WAN / Wi-Fi ↔ 4G failover), or hits NAT timeouts.

---

## Use Cases

KeepLink operates at the **encrypted TCP stream layer (TLS 1.3)**, making it ideal for stabilizing stateful TCP connections over unreliable networks:

- **Desktop ERP / Accounting / Operations Apps:** PowerBuilder, .NET, Delphi, or other desktop clients that hold persistent database connections.
- **SQL Server (TDS `1433`) & BI/Admin Tools:** SSMS, DBeaver, Power BI Desktop, Crystal Reports, and ODBC/OLEDB connections from remote sites.
- **Other TCP Databases:** PostgreSQL (`5432`), MySQL/MariaDB (`3306`), Redis (`6379`).
- **Private Internal TCP Access Without Exposing Multiple Ports:** SSH (`22`), RDP (`3389`), or internal TCP services behind a single public Gateway port (`19433`).

> **Note:** UDP traffic (VoIP, video calls, WireGuard) is not supported because KeepLink is TCP-only, and stateless HTTPS REST APIs generally do not need it.

---

## Architecture Overview

```text
[Client Machine]                             [Central Server]
App Client (127.0.0.1:1433)                  keeplink-gateway (:19433, TLS 1.3)
       │                                       ├── Active Slot (new HELLO)  ──► keeplink-relay (Green :29434)
       ▼                                       └── Existing Session (RESUME) ──► keeplink-relay (Blue  :29433)
keeplink-client ── Internet (TLS 1.3) ─────────────────────────────────────────► Target DB / TCP (:1433)
```

---

## Key Features
- **Seamless Session Resume:** The Relay keeps the upstream target connection alive for up to `session_ttl_sec` (default `180s`) when the client's network drops or changes IP, then auto-resumes with zero-loss byte replay (`RingBuffer`).
- **Dynamic Replay Ring Buffer:** Starts at **64 KiB** per session (minimal memory footprint when idle), grows dynamically up to `buffer_bytes` (default **16 MiB**) during bursts or disconnects, and shrinks back to 64 KiB once acknowledged.
- **TLS 1.3 + SHA-256 Certificate Pinning:** End-to-end encryption over the internet with auto-generated ECDSA P-256 certificates (no domain/CA required) and anti-MITM fingerprint verification.
- **Zero-Downtime Blue/Green Gateway:** Add, remove, and switch Relay slots live from the **Web Dashboard** (`http://127.0.0.1:19436`) without restarting the Gateway or reconfiguring clients.
- **Token-Scoped Target Isolation:** Each tenant uses a unique `auth_token` in `relay.json`; clients do not specify target names and cannot access targets belonging to other tokens.
- **Zero External Dependencies:** Built 100% with the Go standard library — produces lightweight single binaries including a native **Windows System Tray** (`Shell_NotifyIconW`).

---

## Quick Start

```bash
# 1. Run all tests (with race detector)
go vet ./...
go test -v -race ./...

# 2. Build distribution packages (dist/client, dist/gateway, dist/relay)
./build.sh
```

---

## Repository Structure
- `cmd/client/`, `cmd/gateway/`, `cmd/relay/` — Entrypoints for each component (including Windows Tray for Client)
- `internal/protocol/` — Binary framing, dynamic `RingBuffer`, `SessionBridge`, & `TLS 1.3` helpers
- `internal/client/` — Local TCP listener, auto-resume loop, & status/config dashboard
- `internal/gateway/` — Session-sticky Blue/Green router & live slot dashboard
- `internal/relay/` — Multi-tenant target router, TTL reaper, & live token/target dashboard
- `configs/` — Sample `client.json`, `gateway.json`, and `relay.json` templates
- `deploy/` — Auto-start/auto-restart scripts for Windows (`*.ps1`) & Linux (`systemd`)

---

## Documentation
- [Features](docs/FEATURES.md) — Detailed overview of tunneling, security, gateway, and operational features
- [Architecture & Data Flow](docs/ARCHITECTURE.md) — Internal design, sequence diagrams, and code map
- [Wire Protocol Specification](docs/PROTOCOL.md) — Binary frame format, `HELLO`/`RESUME`, and `seq`/`ack` deduplication
- [Operations & Deployment Guide](docs/OPERATIONS.md) — Production setup and zero-downtime update SOP
- [Contributing Guide](CONTRIBUTING.md) — Testing, building, and code conventions

---

## Security Considerations
- **Dashboard Access:** All web dashboards (Client `:19434`, Gateway `:19436`, Relay `:19435`) bind to `127.0.0.1` by default and **do not include HTTP authentication** — never expose dashboard ports publicly; access them locally or via SSH port forwarding.
- **Production TLS:** Always enable `tls_enable: true` on Gateway & Client and configure `tls_pin_sha256` on Client to prevent MITM attacks over public networks.
- **Tokens & Certificates:** Use strong random `auth_token` values per tenant and never commit `*.crt`, `*.key`, or production configs to version control.

---

## License
Distributed under the **MIT License**. See [LICENSE](LICENSE) for more information.
