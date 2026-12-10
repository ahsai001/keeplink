# AGENTS.md — AI Coding Agent Guidelines

> **Project:** KeepLink  
> **Language / Runtime:** Go 1.20+ (100% standard library, zero external dependencies; use `GOTOOLCHAIN=go1.20.14` when targeting Windows Server 2012 R2 / Windows 7–8)

This document defines the architecture, safety rules, quality gates, and project-specific conventions for AI coding agents working in this repository.

---

## 1. Core Safety & Integrity Rules

- **No Hardcoded Secrets:** Never commit passwords, TLS private keys (`*.key`), certificates (`*.crt`), or production `auth_token` values. Keep `configs/*.json` as sanitized templates.
- **No Dummy Fallbacks:** Never mask network/database errors or empty states with fake fallback data. Return explicit errors or clear empty states.
- **Input Validation & Security:**
  - Validate user-supplied addresses, slot names, target names, and `tls_pin_sha256` values at API/config boundaries.
  - Never expose dashboard HTTP servers (`127.0.0.1`) to public interfaces without explicit user intent.
  - Use `subtle.ConstantTimeCompare` for token validation.
- **Keep Changes Surgical:** Only modify files directly relevant to the requested task, match existing code style, and clean up unused imports/variables.

---

## 2. Go Quality Gates (Mandatory Before Done)

Run both checks before completing any code change:

```bash
go vet ./...
go test -v -race ./...
```

To cross-compile distribution packages (`dist/client`, `dist/gateway`, `dist/relay`):

```bash
./build.sh
# Or for Windows Server 2012 R2 / Windows 7–8 compatibility:
GOTOOLCHAIN=go1.20.14 ./build.sh
```

---

## 3. Project Architecture & Code Map

### Core Engine & Entrypoints
- `internal/protocol/protocol.go` — Binary framing (`WriteFrame`, `ReadFrame`), encode/decode (`HELLO`, `RESUME`, `READY`, `DATA`, `ACK`, `PING`, `PONG`, `CLOSE`, `ERR`), `NewSessionID`, `TuneTCP`.
- `internal/protocol/ringbuf.go` — Thread-safe dynamic circular replay `RingBuffer` (starts at `64 KiB` per session, grows up to `buffer_bytes` [default `16 MiB`] on unacknowledged bursts, shrinks back on `Ack`).
- `internal/protocol/session.go` — `SessionBridge` decoupling `localConn` from detachable/resumable `tunnel` connections with `seq`/`recvSeq` deduplication.
- `internal/protocol/tls.go` — `LoadOrCreateServerTLS` (auto-generates 10-year ECDSA P-256 `keeplink.crt`/`keeplink.key`, TLS 1.3) & `NewClientTLSConfig` (SHA-256 fingerprint pinning).
- `internal/client/client.go` — Local TCP proxy, exponential-backoff auto-resume loop (`0.5s` → `5s`), `ForceDropTunnels`, live config updates, Status Dashboard (`19434`).
- `internal/gateway/gateway.go` — Session-sticky Blue/Green router (`HELLO` → `active_slot`, `RESUME(sid)` → owning Relay), live slot management (`SwitchSlot`, `AddSlot`, `RemoveSlot`), Web Dashboard (`19436`).
- `internal/relay/relay.go` — Multi-tenant Relay server, token-scoped target authorization (`resolveAllowedTarget`), TTL reaper (`reapLoop`), Status/Config Dashboard (`19435`).
- `cmd/client/`, `cmd/gateway/`, `cmd/relay/` — CLI entrypoints (`cmd/client/tray_windows.go` provides a zero-CGo native Win32 System Tray).
- `deploy/` — Auto-start/auto-restart scripts for Windows Task Scheduler (`*.ps1`) and Linux `systemd` (`*.service`, `install_linux_services.sh`).

### Project Conventions & Quirks
- **Zero External Dependencies:** `go.mod` uses only the Go standard library — keep it dependency-free for fast cross-compilation and easy security audits.
- **No UTF-8 BOM on Windows Configs:** When editing `.json` files from PowerShell on Windows, write UTF-8 without BOM (`UTF8Encoding($false)`), because `encoding/json` rejects BOM.
- **Gateway ↔ Relay Plain Internal Hop:** Gateway inspects the first frame after TLS termination; `Gateway ↔ Relay` runs locally without TLS so `SessionID` can be routed per session.
- **Panic Safety:** Retain `defer recover()` in `handleConn` in `gateway.go` and `relay.go`.
