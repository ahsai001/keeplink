# KeepLink Architecture

This document explains **KeepLink**'s internal architecture, data flow, and design decisions across packages.

---

## 1. High-Level Overview

KeepLink separates the **local stateful application TCP connection** (which cannot tolerate network drops) from the **internet tunnel connection** (which frequently experiences packet loss, IP changes / multi-WAN failover, or NAT timeouts).

```mermaid
flowchart LR
    subgraph PC["Client Machine (Remote Site)"]
        APP["Desktop App<br/>(ERP / SSMS / ODBC)"]
        CLI["keeplink-client<br/>127.0.0.1:1433<br/>+ Dynamic RingBuffer + Tray"]
        APP <-->|"TCP Loopback<br/>(Always Stable)"| CLI
    end

    subgraph NET["Public Network (TLS 1.3 + SHA-256 Pinning)"]
        TUN["Resilient Framed Tunnel<br/>(HELLO / RESUME / DATA / ACK / PING)"]
    end

    subgraph SRV["Central Server (Stable Network)"]
        GW["keeplink-gateway :19433<br/>(Session-Sticky Blue/Green)"]
        RB["keeplink-relay (Blue :29433)"]
        RG["keeplink-relay (Green :29434)"]
        DB["Target TCP / SQL Server<br/>(10.0.0.10:1433)"]

        GW -->|"Existing Session (RESUME)"| RB
        GW -->|"New Session (HELLO)"| RG
        RB <-->|"LAN < 1ms"| DB
        RG <-->|"LAN < 1ms"| DB
    end

    CLI <--> TUN <--> GW
```

---

## 2. Code Map

| Path | Role | Key Files / Symbols |
|---|---|---|
| `internal/protocol/` | Core tunnel engine & security | `protocol.go` (framing + `TuneTCP`), `ringbuf.go` (`RingBuffer`), `session.go` (`SessionBridge`), `tls.go` (`LoadOrCreateServerTLS`, `NewClientTLSConfig`) |
| `internal/client/` | Local listener & auto-resume loop | `client.go` (`Client`, `handleLocalConn`, `dialAndHandshake`, HTTP status/config dashboard) |
| `internal/gateway/` | Blue/Green router & live slot manager | `gateway.go` (`Gateway`, `handleConn`, `SwitchSlot`, `AddSlot`, `RemoveSlot`, Web Dashboard) |
| `internal/relay/` | Tunnel terminator & upstream dialer | `relay.go` (`Server`, `handleConn`, `resolveAllowedTarget`, `reapLoop`, Status/Config Dashboard) |
| `cmd/client/` | Client entrypoint + Windows System Tray | `main.go`, `tray_windows.go` (Win32 `Shell_NotifyIconW`, zero CGo), `tray_other.go` |
| `cmd/gateway/` | Gateway entrypoint + auto-open dashboard | `main.go` |
| `cmd/relay/` | Relay entrypoint + auto-open dashboard | `main.go` |
| `deploy/` | Auto-restart daemon scripts | `install_windows_services.ps1`, `add_windows_relay.ps1`, `install_client_autostart.ps1`, `*.service` |

---

## 3. How `SessionBridge` & `RingBuffer` Work

Each incoming application connection to `keeplink-client` is wrapped in a `SessionBridge` on the Client and a matching `SessionBridge` on the Relay, linked by a 16-byte random hex `SessionID`.

```mermaid
sequenceDiagram
    participant App as Desktop App
    participant C as keeplink-client
    participant G as keeplink-gateway
    participant R as keeplink-relay
    participant DB as Target DB / TCP

    App->>C: TCP Connect (127.0.0.1:1433)
    C->>G: TLS 1.3 + HELLO(token, sid, target)
    G->>R: Forward HELLO to active_slot
    R->>DB: TCP Connect (10.0.0.10:1433)
    R-->>C: READY(peerAck=0)

    Note over C,R: Client internet drops or IP changes!
    C--xG: TCP RST / Timeout
    Note over R,DB: Relay KEEPS upstream DB connection alive (TTL 180s)

    C->>G: TLS 1.3 + RESUME(token, sid, ackSeq=N)
    G->>R: Sticky route sid to owning Relay
    R-->>C: READY(peerAck=M)
    R->>C: Replay unacknowledged RingBuffer[N..]
    C->>R: Replay unacknowledged RingBuffer[M..]
    Note over App,DB: Application never sees a disconnect!
```

### Zero Data Loss & Zero Duplicates
1. Every byte read from `localConn` (local app or upstream DB) is written to `outBuf` (dynamic `RingBuffer`, `64 KiB` → up to `16 MiB` default cap) with a monotonic stream offset `seq`.
2. The receiver tracks `recvSeq` (total contiguous bytes written to its `localConn`) and sends `FrameAck(recvSeq)` (which also lets `RingBuffer.Ack` advance `baseSeq` and shrink memory back to `64 KiB`).
3. On `RESUME`, the sender replays from `peerAckSeq`. Any already-received bytes (`seq < recvSeq`) are trimmed (`data = data[expected-seq:]`), guaranteeing **zero loss and zero duplicates**.

---

## 4. Zero-Downtime Blue/Green Gateway

- `keeplink-gateway` peeks at the **first frame** (`HELLO` or `RESUME`) after TLS termination:
  - **`HELLO`**: routed to the current `active_slot` (`blue` or `green`), and `sid -> slotName` is recorded in `routes`.
  - **`RESUME`**: looks up `sid` in `routes` and routes the reconnect to the **owning Relay**, even if `active_slot` has since moved to a new slot.
- `AddSlot`, `RemoveSlot`, and `SwitchSlot` update in-memory routing atomically and persist `gateway.json` without closing the listener or active tunnels.

---

## 5. Security

1. **TLS 1.3 + SHA-256 Pinning (`internal/protocol/tls.go`):**
   - When `tls_enable: true` and certificate files are missing, the Gateway auto-generates an ECDSA P-256 certificate (`keeplink.crt` / `keeplink.key`).
   - The Client verifies the server certificate's SHA-256 fingerprint (`tls_pin_sha256`) inside `VerifyConnection` to prevent MITM attacks even without a domain or public CA.
2. **Token-Scoped Target Isolation (`internal/relay/relay.go`):**
   - `tokens` maps each `auth_token` to its allowed target list.
   - If the client sends `target: ""` or `"default"` and the token maps to a single target, the Relay auto-selects it without exposing target names in `client.json`.
   - Attempts to access another tenant's target are immediately rejected with `FrameErr("forbidden target")`.
3. **Panic Recovery:**
   - Connection handlers in Gateway and Relay wrap execution with `defer recover()` so an unexpected panic on one connection cannot bring down the daemon.
