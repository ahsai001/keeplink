# Contributing & Developer Guide

## 1. Prerequisites
- **Go 1.20+** (no CGo, GCC, or external dependencies required — 100% Go standard library).
  - Use **Go 1.22+** for modern Windows (10/11, Server 2016+), Linux, and macOS.
  - Use **Go 1.20** (`GOTOOLCHAIN=go1.20.14 ./build.sh`) when building binaries for **Windows Server 2012 R2 / Windows 7 / 8**, as Go 1.21+ dropped support for those OS versions.
- Supported development OS: macOS, Linux, or Windows.

## 2. Running Tests
Always run unit and integration tests with the race detector enabled:
```bash
go vet ./...
go test -v -race ./...
```

Current test suites:
- `internal/protocol/ringbuf_test.go`:
  - `TestDynamicRingBufferGrowthAndShrink` — verifies 64 KiB initial allocation, dynamic growth on unacknowledged bursts, replay accuracy, and shrink-on-ack.
  - `TestDynamicRingBufferOverflowCap` — verifies `maxCapacity` enforcement and `ErrAckOutOfRange` on overwritten offsets.
- `internal/client/client_test.go`:
  - `TestTunnelDropAndTransparentResume` — simulates mid-stream tunnel drops and verifies zero data loss across a single persistent target connection.
  - `TestTokenScopedTargetIsolation` — verifies per-token target isolation and `"default"` target auto-resolution.
  - `TestClientLiveUpdateConfig` — verifies live config updates and `tls_pin_sha256` validation.
- `internal/gateway/gateway_test.go`:
  - `TestZeroDowntimeBlueGreenSwitchWithResume` — verifies Blue → Green switching while keeping existing sessions sticky to Blue.
  - `TestLiveAddAndRemoveSlot` — verifies live slot addition/removal and active-slot deletion protection.
  - `TestTLSEncryptedTunnelWithPinning` — verifies TLS 1.3 handshakes with matching vs. mismatched SHA-256 pins.
  - `TestGatewayUpdateConfig` — verifies gateway config updates and auto-generated TLS certificates.
- `internal/relay/relay_test.go`:
  - `TestLiveTargetAndTokenManagement` — verifies live target/token CRUD and persistence.

## 3. Cross-Platform Build
```bash
# Modern OS (Windows 10+/Server 2016+, Linux)
./build.sh

# Legacy Windows (Windows Server 2012 R2 / Windows 7 / 8)
GOTOOLCHAIN=go1.20.14 ./build.sh
```
Build artifacts are placed in `dist/` (ignored by `.gitignore`):
- `keeplink-client.exe` (Windows amd64, GUI System Tray without console window)
- `keeplink-client-cli.exe` (Windows amd64, console mode for debugging)
- `keeplink-gateway.exe` & `keeplink-gateway-linux`
- `keeplink-relay.exe` & `keeplink-relay-linux`

## 4. Quick Local Run (3 Terminals)
1. **Start Relay:**
   ```bash
   go run ./cmd/relay -config configs/relay.json
   ```
2. **Start Gateway:**
   ```bash
   go run ./cmd/gateway -config configs/gateway.json
   ```
3. **Start Client:**
   ```bash
   go run ./cmd/client -config configs/client.json -nogui
   ```

## 5. Code Conventions
- Keep the module **zero external dependencies** to simplify security audits and offline builds.
- Retain `defer recover()` in long-lived connection handler goroutines.
- Any protocol or routing changes must include `*_test.go` coverage passing under `-race`.
