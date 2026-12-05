package client

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"keeplink/internal/protocol"
)

type Config struct {
	Listen       string `json:"listen"`
	RelayAddr    string `json:"relay_addr"`
	Target       string `json:"target"`
	AuthToken    string `json:"auth_token"`
	TLSEnable    bool   `json:"tls_enable,omitempty"`
	TLSPinSHA256 string `json:"tls_pin_sha256,omitempty"`
	StatusListen string `json:"status_listen"`
	BufferBytes  int    `json:"buffer_bytes"`
}

type sessionEntry struct {
	bridge    *protocol.SessionBridge
	connected atomic.Bool
	reconnCnt atomic.Int64
	tunnelMu  sync.Mutex
	curTunnel net.Conn
}

type StatusSnapshot struct {
	Version          string `json:"version"`
	Listen           string `json:"listen"`
	StatusListen     string `json:"status_listen"`
	RelayAddr        string `json:"relay_addr"`
	Target           string `json:"target"`
	AuthToken        string `json:"auth_token"`
	TLSEnabled       bool   `json:"tls_enabled"`
	TLSPinSHA256     string `json:"tls_pin_sha256"`
	ActiveSessions   int    `json:"active_sessions"`
	ConnectedTunnels int    `json:"connected_tunnels"`
	Reconnecting     int    `json:"reconnecting"`
	TotalReconnects  int64  `json:"total_reconnects"`
	Status           string `json:"status"`
}

type Client struct {
	cfg             Config
	cfgPath         string
	cfgMu           sync.RWMutex
	tlsCfg          *tls.Config
	ln              net.Listener
	httpSrv         *http.Server
	mu              sync.Mutex
	sessions        map[string]*sessionEntry
	totalReconnects atomic.Int64
	stopCh          chan struct{}
	stopOnce        sync.Once
}

func NewClient(cfg Config, cfgPath ...string) *Client {
	if cfg.BufferBytes <= 0 {
		cfg.BufferBytes = 16 * 1024 * 1024
	}
	path := ""
	if len(cfgPath) > 0 {
		path = cfgPath[0]
	}
	return &Client{
		cfg:      cfg,
		cfgPath:  path,
		sessions: make(map[string]*sessionEntry),
		stopCh:   make(chan struct{}),
	}
}

func (c *Client) Start() error {
	if c.cfg.TLSEnable {
		tlsCfg, err := protocol.NewClientTLSConfig(c.cfg.TLSPinSHA256)
		if err != nil {
			return err
		}
		c.tlsCfg = tlsCfg
	}
	ln, err := net.Listen("tcp", c.cfg.Listen)
	if err != nil {
		return err
	}
	c.ln = ln
	go c.acceptLoop()
	if c.cfg.StatusListen != "" {
		c.startStatusHTTP()
	}
	return nil
}

func (c *Client) Addr() string {
	if c.ln == nil {
		return ""
	}
	return c.ln.Addr().String()
}

func (c *Client) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
		if c.ln != nil {
			_ = c.ln.Close()
		}
		if c.httpSrv != nil {
			_ = c.httpSrv.Close()
		}
		c.mu.Lock()
		for _, se := range c.sessions {
			se.bridge.Close()
		}
		c.sessions = make(map[string]*sessionEntry)
		c.mu.Unlock()
	})
}

func (c *Client) Snapshot() StatusSnapshot {
	c.mu.Lock()
	active := len(c.sessions)
	connCount := 0
	reconnCount := 0
	for _, se := range c.sessions {
		if se.connected.Load() {
			connCount++
		} else {
			reconnCount++
		}
	}
	c.mu.Unlock()

	status := "Standby (No active DB session)"
	if active > 0 && reconnCount == 0 {
		status = "Connected"
	} else if reconnCount > 0 {
		status = fmt.Sprintf("Reconnecting (%d/%d)", reconnCount, active)
	}

	c.cfgMu.RLock()
	cfgCopy := c.cfg
	c.cfgMu.RUnlock()

	return StatusSnapshot{
		Version:          protocol.Version,
		Listen:           cfgCopy.Listen,
		StatusListen:     cfgCopy.StatusListen,
		RelayAddr:        cfgCopy.RelayAddr,
		Target:           cfgCopy.Target,
		AuthToken:        cfgCopy.AuthToken,
		TLSEnabled:       cfgCopy.TLSEnable,
		TLSPinSHA256:     cfgCopy.TLSPinSHA256,
		ActiveSessions:   active,
		ConnectedTunnels: connCount,
		Reconnecting:     reconnCount,
		TotalReconnects:  c.totalReconnects.Load(),
		Status:           status,
	}
}

// UpdateConfig updates relay_addr, auth_token, target, tls_enable, and tls_pin_sha256 live
// and persists the changes to client.json.
func (c *Client) UpdateConfig(relayAddr, authToken, target, tlsPin string, tlsEnable bool) error {
	return c.UpdateFullConfig("", "", relayAddr, authToken, target, tlsPin, tlsEnable)
}

// UpdateFullConfig updates client settings (including listen and status_listen) and persists client.json.
func (c *Client) UpdateFullConfig(listen, statusListen, relayAddr, authToken, target, tlsPin string, tlsEnable bool) error {
	listen = strings.TrimSpace(listen)
	statusListen = strings.TrimSpace(statusListen)
	relayAddr = strings.TrimSpace(relayAddr)
	authToken = strings.TrimSpace(authToken)
	target = strings.TrimSpace(target)
	tlsPin = strings.TrimSpace(tlsPin)
	if relayAddr == "" {
		return errors.New("relay_addr is required")
	}

	var nextTLS *tls.Config
	if tlsEnable {
		var err error
		nextTLS, err = protocol.NewClientTLSConfig(tlsPin)
		if err != nil {
			return err
		}
	}

	c.cfgMu.Lock()
	if listen != "" {
		c.cfg.Listen = listen
	}
	if statusListen != "" {
		c.cfg.StatusListen = statusListen
	}
	c.cfg.RelayAddr = relayAddr
	c.cfg.AuthToken = authToken
	c.cfg.Target = target
	c.cfg.TLSEnable = tlsEnable
	c.cfg.TLSPinSHA256 = tlsPin
	c.tlsCfg = nextTLS
	if c.cfgPath != "" {
		if b, err := json.MarshalIndent(c.cfg, "", "  "); err == nil {
			_ = os.WriteFile(c.cfgPath, b, 0644)
		}
	}
	c.cfgMu.Unlock()

	log.Printf("[client] updated config live (relay=%s tls=%v)", relayAddr, tlsEnable)
	return nil
}

// ForceDropTunnels closes active tunnel sockets without closing local ERP/DB Client connections,
// triggering immediate transparent RESUME across all active sessions.
func (c *Client) ForceDropTunnels() int {
	c.mu.Lock()
	entries := make([]*sessionEntry, 0, len(c.sessions))
	for _, se := range c.sessions {
		entries = append(entries, se)
	}
	c.mu.Unlock()

	dropped := 0
	for _, se := range entries {
		se.tunnelMu.Lock()
		t := se.curTunnel
		se.tunnelMu.Unlock()
		if t != nil {
			_ = t.Close()
			dropped++
		}
	}
	return dropped
}

func (c *Client) acceptLoop() {
	for {
		localConn, err := c.ln.Accept()
		if err != nil {
			select {
			case <-c.stopCh:
				return
			default:
				log.Printf("[client] accept error: %v", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		go c.handleLocalConn(localConn)
	}
}

func (c *Client) handleLocalConn(localConn net.Conn) {
	sid := protocol.NewSessionID()
	short := sid[:8]

	// Initial handshake with Relay before bridging
	tConn, peerAck, err := c.dialAndHandshake(sid, false, 0)
	if err != nil {
		log.Printf("[client] session %s initial connect failed: %v", short, err)
		_ = localConn.Close()
		return
	}

	se := &sessionEntry{}
	se.connected.Store(true)

	bridge := protocol.NewSessionBridge(sid, localConn, c.cfg.BufferBytes, func(up bool) {
		se.connected.Store(up)
	})
	se.bridge = bridge

	c.mu.Lock()
	c.sessions[sid] = se
	c.mu.Unlock()

	defer func() {
		bridge.Close()
		c.mu.Lock()
		delete(c.sessions, sid)
		c.mu.Unlock()
		log.Printf("[client] session %s closed", short)
	}()

	log.Printf("[client] session %s established -> relay=%s target=%s", short, c.cfg.RelayAddr, c.cfg.Target)

	backoff := 500 * time.Millisecond
	for !bridge.IsClosed() {
		select {
		case <-c.stopCh:
			return
		default:
		}

		se.tunnelMu.Lock()
		se.curTunnel = tConn
		se.tunnelMu.Unlock()

		attachErr := bridge.AttachTunnel(tConn, peerAck, 10*time.Second)

		se.tunnelMu.Lock()
		se.curTunnel = nil
		se.tunnelMu.Unlock()

		if bridge.IsClosed() || errors.Is(attachErr, protocol.ErrSessionClosed) {
			return
		}
		se.connected.Store(false)
		log.Printf("[client] session %s tunnel lost (%v), auto-resuming...", short, attachErr)

		// Reconnect loop with backoff
		for !bridge.IsClosed() {
			select {
			case <-c.stopCh:
				return
			case <-time.After(backoff):
			}

			nextConn, nextAck, rerr := c.dialAndHandshake(sid, true, bridge.RecvSeq())
			if rerr != nil {
				log.Printf("[client] session %s resume attempt failed: %v", short, rerr)
				if errors.Is(rerr, errFatalRelay) {
					return
				}
				if backoff < 5*time.Second {
					backoff *= 2
					if backoff > 5*time.Second {
						backoff = 5 * time.Second
					}
				}
				continue
			}

			tConn = nextConn
			peerAck = nextAck
			backoff = 500 * time.Millisecond
			se.reconnCnt.Add(1)
			c.totalReconnects.Add(1)
			log.Printf("[client] session %s RESUMED cleanly (peerAck=%d)", short, peerAck)
			break
		}
	}
}

var errFatalRelay = errors.New("fatal relay error")

func (c *Client) dialAndHandshake(sid string, resume bool, localRecvSeq uint64) (net.Conn, uint64, error) {
	c.cfgMu.RLock()
	relayAddr := c.cfg.RelayAddr
	authToken := c.cfg.AuthToken
	target := c.cfg.Target
	tlsCfg := c.tlsCfg
	c.cfgMu.RUnlock()

	rawConn, err := net.DialTimeout("tcp", relayAddr, 8*time.Second)
	if err != nil {
		return nil, 0, err
	}
	protocol.TuneTCP(rawConn)
	_ = rawConn.SetDeadline(time.Now().Add(12 * time.Second))

	var conn net.Conn = rawConn
	if tlsCfg != nil {
		tConn := tls.Client(rawConn, tlsCfg)
		if err := tConn.Handshake(); err != nil {
			_ = rawConn.Close()
			return nil, 0, fmt.Errorf("tls handshake failed: %w", err)
		}
		conn = tConn
	}

	if resume {
		err = protocol.WriteFrame(conn, protocol.FrameResume, protocol.EncodeResume(authToken, sid, localRecvSeq))
	} else {
		err = protocol.WriteFrame(conn, protocol.FrameHello, protocol.EncodeHello(authToken, sid, target))
	}
	if err != nil {
		_ = conn.Close()
		return nil, 0, err
	}

	typ, payload, err := protocol.ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	_ = conn.SetDeadline(time.Time{})

	switch typ {
	case protocol.FrameReady:
		ack, err := protocol.DecodeReady(payload)
		if err != nil {
			_ = conn.Close()
			return nil, 0, err
		}
		return conn, ack, nil
	case protocol.FrameErr:
		_ = conn.Close()
		return nil, 0, fmt.Errorf("%w: %s", errFatalRelay, string(payload))
	default:
		_ = conn.Close()
		return nil, 0, fmt.Errorf("unexpected handshake frame %d", typ)
	}
}

func (c *Client) startStatusHTTP() {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(c.Snapshot())
	})
	mux.HandleFunc("/api/force-reconnect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		n := c.ForceDropTunnels()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"dropped":%d}`, n)
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Listen       string `json:"listen"`
			StatusListen string `json:"status_listen"`
			RelayAddr    string `json:"relay_addr"`
			AuthToken    string `json:"auth_token"`
			Target       string `json:"target"`
			TLSEnable    bool   `json:"tls_enable"`
			TLSPinSHA256 string `json:"tls_pin_sha256"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := c.UpdateFullConfig(req.Listen, req.StatusListen, req.RelayAddr, req.AuthToken, req.Target, req.TLSPinSHA256, req.TLSEnable); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c.ForceDropTunnels()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(c.Snapshot())
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(statusPageHTML))
	})

	c.httpSrv = &http.Server{
		Addr:    c.cfg.StatusListen,
		Handler: mux,
	}
	go func() {
		if err := c.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[client] status http error: %v", err)
		}
	}()
}

const statusPageHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>KeepLink Status</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background:#0f172a; color:#e2e8f0; margin:0; padding:24px; }
  .card { max-width:560px; margin:0 auto 16px; background:#1e293b; border-radius:12px; padding:20px 24px; box-shadow:0 10px 25px rgba(0,0,0,.35); }
  h2 { margin:0 0 12px; font-size:20px; color:#38bdf8; }
  h3 { margin:0 0 12px; font-size:15px; color:#e2e8f0; }
  .row { display:flex; justify-content:space-between; padding:8px 0; border-bottom:1px solid #334155; font-size:14px; }
  .badge { padding:3px 10px; border-radius:999px; font-weight:600; font-size:12px; }
  .ok { background:#065f46; color:#6ee7b7; }
  .warn { background:#92400e; color:#fcd34d; }
  .idle { background:#334155; color:#cbd5e1; }
  button { margin-top:16px; width:100%; padding:10px; border:0; border-radius:8px; background:#0284c7; color:#fff; font-weight:600; cursor:pointer; }
  button:hover { background:#0369a1; }
  .fld { margin-bottom:10px; }
  .fld label { display:block; font-size:12px; color:#94a3b8; margin-bottom:4px; }
  .fld input[type="text"] { width:100%; box-sizing:border-box; padding:8px 10px; border-radius:8px; border:1px solid #334155; background:#0f172a; color:#e2e8f0; font-size:13px; }
  .chk { display:flex; align-items:center; gap:8px; font-size:13px; margin:10px 0; }
</style>
</head>
<body>
<div class="card">
  <h2>KeepLink Proxy <span id="ver" style="font-size:12px;color:#94a3b8;font-weight:500;"></span></h2>
  <div class="row"><span>Status</span><span id="status" class="badge idle">Loading...</span></div>
  <div class="row"><span>Local Listen</span><span id="listen">-</span></div>
  <div class="row"><span>Gateway Address</span><span id="relay">-</span></div>
  <div class="row"><span>Tunnel Encryption</span><span id="tls">-</span></div>
  <div class="row"><span>Active Sessions</span><span id="active">0</span></div>
  <div class="row"><span>Connected Tunnels</span><span id="conn">0</span></div>
  <div class="row"><span>Reconnecting</span><span id="reconn">0</span></div>
  <div class="row"><span>Total Auto-Resumes</span><span id="total">0</span></div>
  <button onclick="forceReconn()">Simulate Drop &amp; Auto-Resume Tunnel</button>
</div>
<div class="card">
  <h3>Client Settings (Save to client.json)</h3>
  <div class="fld"><label>Local Listen (listen)</label><input type="text" id="cfgListen"></div>
  <div class="fld"><label>Dashboard Listen (status_listen)</label><input type="text" id="cfgDashListen"></div>
  <div class="fld"><label>Gateway Address</label><input type="text" id="cfgRelay"></div>
  <div class="fld"><label>Auth Token (auth_token)</label><input type="text" id="cfgToken"></div>
  <label class="chk"><input type="checkbox" id="cfgTLS"> Enable TLS 1.3 Encryption</label>
  <div class="fld"><label>TLS SHA-256 Pin (tls_pin_sha256)</label><input type="text" id="cfgPin"></div>
  <button onclick="saveCfg()" style="background:#059669;">Save &amp; Apply Settings</button>
  <div id="cfgMsg" style="margin-top:8px;font-size:12px;"></div>
</div>
<script>
let formLoaded = false;
async function refresh() {
  try {
    const r = await fetch('/api/status');
    const d = await r.json();
    document.getElementById('ver').textContent = d.version || 'dev';
    const st = document.getElementById('status');
    st.textContent = d.status;
    st.className = 'badge ' + (d.reconnecting > 0 ? 'warn' : (d.active_sessions > 0 ? 'ok' : 'idle'));
    document.getElementById('listen').textContent = d.listen;
    document.getElementById('relay').textContent = d.relay_addr;
    document.getElementById('tls').textContent = d.tls_enabled ? 'TLS 1.3 (Encrypted)' : 'Plain TCP';
    document.getElementById('active').textContent = d.active_sessions;
    document.getElementById('conn').textContent = d.connected_tunnels;
    document.getElementById('reconn').textContent = d.reconnecting;
    document.getElementById('total').textContent = d.total_reconnects;
    if (!formLoaded) {
      document.getElementById('cfgListen').value = d.listen || '';
      document.getElementById('cfgDashListen').value = d.status_listen || '';
      document.getElementById('cfgRelay').value = d.relay_addr || '';
      document.getElementById('cfgToken').value = d.auth_token || '';
      document.getElementById('cfgTLS').checked = !!d.tls_enabled;
      document.getElementById('cfgPin').value = d.tls_pin_sha256 || '';
      formLoaded = true;
    }
  } catch(e) {}
}
async function forceReconn() {
  await fetch('/api/force-reconnect', {method:'POST'});
  setTimeout(refresh, 400);
}
async function saveCfg() {
  const msg = document.getElementById('cfgMsg');
  const body = {
    listen: document.getElementById('cfgListen').value.trim(),
    status_listen: document.getElementById('cfgDashListen').value.trim(),
    relay_addr: document.getElementById('cfgRelay').value.trim(),
    auth_token: document.getElementById('cfgToken').value.trim(),
    tls_enable: document.getElementById('cfgTLS').checked,
    tls_pin_sha256: document.getElementById('cfgPin').value.trim()
  };
  const r = await fetch('/api/config', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify(body) });
  if (!r.ok) { msg.style.color='#fca5a5'; msg.textContent = await r.text(); return; }
  msg.style.color='#6ee7b7';
  msg.textContent = 'Settings saved & applied.';
  formLoaded = false;
  refresh();
}
refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>`
