# KeepLink Wire Protocol Specification

KeepLink uses a lightweight binary framing protocol over TCP (or TLS 1.3) between **Client**, **Gateway**, and **Relay**.

---

## 1. Binary Frame Format

Every message is sent with a fixed 5-byte header:

```text
+------------+------------------+---------------------------+
| Type (1 B) | Length (4 B BE)  | Payload (Length bytes)    |
+------------+------------------+---------------------------+
```

- `Length` is a **Big-Endian `uint32`**, capped at `4 MiB` (`maxFrameSize = 4 * 1024 * 1024`).
- Strings inside payloads are length-prefixed as `[len: uint16 Big-Endian][UTF-8 bytes]`.

---

## 2. Frame Types

| Code | Name | Direction | Payload | Purpose |
|---|---|---|---|---|
| `1` | `HELLO` | Client → Relay | `string(token)`, `string(sessionID)`, `string(target)` | Open a new session to the target TCP/DB endpoint |
| `2` | `RESUME` | Client → Relay | `string(token)`, `string(sessionID)`, `uint64(ackSeq)` | Resume an existing disconnected session |
| `3` | `READY` | Relay → Client | `uint64(peerAckSeq)` | Confirm `HELLO`/`RESUME` success + last byte offset received by Relay |
| `4` | `DATA` | Bidirectional | `uint64(seq)`, `bytes(data)` | Stream payload chunk starting at byte offset `seq` |
| `5` | `ACK` | Bidirectional | `uint64(ackSeq)` | Acknowledge receipt up to byte offset `ackSeq` |
| `6` | `PING` | Bidirectional | *(empty)* | Heartbeat sent every 10s while tunnel is active |
| `7` | `PONG` | Bidirectional | *(empty)* | Heartbeat response (tunnel read deadline: 35s) |
| `8` | `CLOSE` | Bidirectional | *(empty)* | Clean stream shutdown (`EOF` from local app or target) |
| `9` | `ERR` | Relay/GW → Client | `bytes(message)` | Fatal error (e.g., `unauthorized`, `forbidden target`, `session not found or expired`) |

---

## 3. Stream Consistency Rules

1. **Initialization (`HELLO`):**
   - Both directions start `seq` at `0`.
   - The Relay replies `READY(0)` after opening the upstream TCP connection to the target.
2. **Transfer (`DATA` & `ACK`):**
   - The sender writes each chunk to `RingBuffer` at offset `seq` and transmits `DATA(seq, chunk)`.
   - The receiver validates `seq` against `recvSeq`:
     - `seq + len(data) <= recvSeq`: duplicate replay → ignore and reply `ACK(recvSeq)`.
     - `seq < recvSeq`: partial overlap → slice `data[recvSeq - seq:]`, write to `localConn`, advance `recvSeq`, send `ACK(recvSeq)`.
     - `seq == recvSeq`: write directly to `localConn`, advance `recvSeq`, send `ACK(recvSeq)`.
     - `seq > recvSeq`: stream gap detected → drop tunnel to trigger `RESUME`.
3. **Recovery (`RESUME`):**
   - On tunnel drop, the Client retries with exponential backoff (`500ms` → `1s` → `2s` → `4s` → `5s`).
   - The Client sends `RESUME(token, sessionID, localRecvSeq)`.
   - The Relay replies `READY(relayRecvSeq)` and both peers replay unacknowledged `RingBuffer` bytes from the peer's `ackSeq` before sending new `DATA`.
