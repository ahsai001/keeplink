# Operations & Deployment Guide — KeepLink

## 1. Distribution Packages (`dist/`)

Running `./build.sh` produces three self-contained deployment folders:

| Component | Folder | Contents | Target Host |
|---|---|---|---|
| **Client** | `dist/client/` | `keeplink-client.exe`, `keeplink-client-cli.exe`, `client.json`, `install_client_autostart.ps1` | Each User PC / Remote Site |
| **Gateway** | `dist/gateway/` | `keeplink-gateway.exe`, `keeplink-gateway-linux`, `gateway.json`, Windows/Linux service scripts *(auto-generates `keeplink.crt` & `keeplink.key` when `tls_enable: true`)* | Central Server (Public Port `19433`) |
| **Relay** | `dist/relay/` | `keeplink-relay.exe`, `keeplink-relay-linux`, `relay.json`, add/remove & service scripts | Central Server (Near Target DB) |

---

## 2. Architecture Summary

```text
[Client Machine]                             [Central Server]
App Client (127.0.0.1:1433)                  keeplink-gateway (:19433, TLS 1.3)
        │                                      ├── Active Slot (new HELLO)  ──► keeplink-relay (Green :29434)
        ▼                                      └── Existing Session (RESUME) ──► keeplink-relay (Blue  :29433)
keeplink-client.exe (:1433) ── Internet ───────────────────────────────────────► SQL Server (10.0.0.10:1433)
```

- **Client (`keeplink-client.exe`)** only points to the Gateway (`19433`) and never needs changes when Relays are updated.
- **Gateway (`keeplink-gateway`)** routes new `HELLO` sessions to `active_slot` and `RESUME(SessionID)` reconnects back to the owning Relay.
- **Relay (`keeplink-relay`)** holds upstream SQL Server connections alive up to `session_ttl_sec` (default `180s`) during client network drops and enforces per-token target isolation.

---

## 3. Central Server Setup

### A. Windows Server
1. Copy `dist/gateway/*` and `dist/relay/*` to `C:\Aplikasi\KeepLink\`.
2. Prepare config files:
   - `C:\Aplikasi\KeepLink\gateway.json`
   - `C:\Aplikasi\KeepLink\relay-blue.json` (port `127.0.0.1:29433`, dashboard `127.0.0.1:19435`)
   - `C:\Aplikasi\KeepLink\relay-green.json` (port `127.0.0.1:29434`, dashboard `127.0.0.1:19437`)
3. Open PowerShell **Run as Administrator** and register auto-start/auto-restart tasks:
   ```powershell
   powershell -ExecutionPolicy Bypass -File C:\Aplikasi\KeepLink\install_windows_services.ps1 -InstallDir "C:\Aplikasi\KeepLink"
   Start-ScheduledTask -TaskName "KeepLink_Relay_Blue"
   Start-ScheduledTask -TaskName "KeepLink_Relay_Green"
   Start-ScheduledTask -TaskName "KeepLink_Gateway"
   ```
4. Allow **TCP `19433`** in Windows Firewall for `keeplink-gateway.exe`.

### B. Linux Server (`systemd`)
```bash
chmod +x deploy/install_linux_services.sh
./deploy/install_linux_services.sh
```
Check status and logs:
```bash
sudo systemctl status keeplink-gateway keeplink-relay@blue
sudo journalctl -u keeplink-gateway -f
```

---

## 4. Client Machine Setup

1. Copy `dist/client/keeplink-client.exe` and `configs/client.json` to `C:\Aplikasi\KeepLink\`.
2. Configure `client.json` (without `"target"`):
   ```json
   {
     "listen": "127.0.0.1:1433",
     "relay_addr": "YOUR_GATEWAY_PUBLIC_IP:19433",
     "auth_token": "CHANGE_ME_RANDOM_TOKEN_TENANT_A",
     "tls_enable": true,
     "tls_pin_sha256": "<64-char-hex-from-gateway-dashboard>",
     "status_listen": "127.0.0.1:19434",
     "buffer_bytes": 16777216
   }
   ```
   *(If port `1433` is already used by a local SQL Server on the PC, set `listen` to `127.0.0.1:11433`.)*
3. Register System Tray auto-start on user login:
   ```powershell
   powershell -ExecutionPolicy Bypass -File C:\Aplikasi\KeepLink\install_client_autostart.ps1 -InstallDir "C:\Aplikasi\KeepLink"
   ```
4. Point your ERP/DB client to `127.0.0.1` (or `127.0.0.1,11433`).

---

## 5. Zero-Downtime Relay Update SOP

1. Create a new Relay config, e.g., `relay-v2.json` with `"listen": "127.0.0.1:29435"` and `"status_listen": "127.0.0.1:19438"`.
2. Start the new Relay service:
   - **Windows:** `powershell -ExecutionPolicy Bypass -File C:\Aplikasi\KeepLink\add_windows_relay.ps1 -SlotName v2`
   - **Linux:** `sudo systemctl enable --now keeplink-relay@v2`
3. Open **Gateway Web Dashboard** (`http://127.0.0.1:19436`):
   - Fill **"+ Add New Relay Slot"**: Slot `v2`, Address `127.0.0.1:29435` → click **Add** (no Gateway restart required).
   - Verify `v2` shows **`ONLINE`**, then switch `active_slot` to `v2`.
4. Monitor the old slot on the dashboard until **`Active Tunnels: 0`** and **`Bound Sessions: 0`**.
5. Stop & remove the old Relay service:
   - **Windows:** `powershell -ExecutionPolicy Bypass -File C:\Aplikasi\KeepLink\remove_windows_relay.ps1 -SlotName blue`
   - **Linux:** `sudo systemctl disable --now keeplink-relay@blue`
   - Then click **Remove Slot** in the Gateway Web Dashboard.

---

## 6. Multi-Tenant Security & Isolation
- Configure unique random tokens per tenant in `relay.json` (e.g., `"TOKEN_TENANT_A": ["tenant-a"]`, `"TOKEN_TENANT_B": ["tenant-b"]`).
- Omit `"target"` in `client.json` — the Relay automatically resolves the token's assigned target and rejects attempts to access other targets (`forbidden target`).
