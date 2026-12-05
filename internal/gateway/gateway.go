package gateway

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Listen          string            `json:"listen"`
	DashboardListen string            `json:"dashboard_listen"`
	OpenDashboard   *bool             `json:"open_dashboard,omitempty"`
	TLSEnable       bool              `json:"tls_enable,omitempty"`
	TLSCert         string            `json:"tls_cert,omitempty"`
	TLSKey          string            `json:"tls_key,omitempty"`
	ActiveSlot      string            `json:"active_slot"`
	Slots           map[string]string `json:"slots"`
}

type slotRoute struct {
	slot      string
	lastSeen  time.Time
	activeCnt atomic.Int64
}

type SlotStatus struct {
	Name          string `json:"name"`
	Addr          string `json:"addr"`
	IsActive      bool   `json:"is_active"`
	Healthy       bool   `json:"healthy"`
	ActiveTunnels int64  `json:"active_tunnels"`
	KnownSessions int    `json:"known_sessions"`
}

type StatusSnapshot struct {
	Version         string       `json:"version"`
	Listen          string       `json:"listen"`
	DashboardListen string       `json:"dashboard_listen"`
	OpenDashboard   bool         `json:"open_dashboard"`
	TLSEnabled      bool         `json:"tls_enabled"`
	TLSCert         string       `json:"tls_cert,omitempty"`
	TLSKey          string       `json:"tls_key,omitempty"`
	TLSFingerprint  string       `json:"tls_fingerprint,omitempty"`
	ActiveSlot      string       `json:"active_slot"`
	Slots           []SlotStatus `json:"slots"`
}

type Gateway struct {
	cfg        Config
	cfgPath    string
	ln         net.Listener
	httpSrv    *http.Server
	mu         sync.RWMutex
	activeSlot string
	tlsFP      string
	routes     map[string]*slotRoute
	slotActive map[string]*atomic.Int64
	stopCh     chan struct{}
	stopOnce   sync.Once
}

func NewGateway(cfg Config, cfgPath string) (*Gateway, error) {
	if len(cfg.Slots) == 0 {
		return nil, errors.New("slots cannot be empty")
	}
	if _, ok := cfg.Slots[cfg.ActiveSlot]; !ok {
		for k := range cfg.Slots {
			cfg.ActiveSlot = k
			break
		}
	}
	slotActive := make(map[string]*atomic.Int64, len(cfg.Slots))
	for k := range cfg.Slots {
		slotActive[k] = &atomic.Int64{}
	}
	return &Gateway{
		cfg:        cfg,
		cfgPath:    cfgPath,
		activeSlot: cfg.ActiveSlot,
		routes:     make(map[string]*slotRoute),
		slotActive: slotActive,
		stopCh:     make(chan struct{}),
	}, nil
}

func (g *Gateway) Start() error {
	ln, err := net.Listen("tcp", g.cfg.Listen)
	if err != nil {
		return err
	}
	if g.cfg.TLSEnable {
		tlsCfg, fp, err := protocol.LoadOrCreateServerTLS(g.cfg.TLSCert, g.cfg.TLSKey)
		if err != nil {
			_ = ln.Close()
			return err
		}
		g.tlsFP = fp
		ln = tls.NewListener(ln, tlsCfg)
		log.Printf("[gateway] TLS 1.3 enabled (sha256 pin=%s)", fp)
	}
	g.ln = ln
	go g.acceptLoop()
	go g.cleanupLoop()
	if g.cfg.DashboardListen != "" {
		g.startDashboardHTTP()
	}
	return nil
}

func (g *Gateway) Addr() string {
	if g.ln == nil {
		return ""
	}
	return g.ln.Addr().String()
}

func (g *Gateway) Stop() {
	g.stopOnce.Do(func() {
		close(g.stopCh)
		if g.ln != nil {
			_ = g.ln.Close()
		}
		if g.httpSrv != nil {
			_ = g.httpSrv.Close()
		}
	})
}

func (g *Gateway) SwitchSlot(slot string) error {
	g.mu.Lock()
	if _, ok := g.cfg.Slots[slot]; !ok {
		g.mu.Unlock()
		return fmt.Errorf("unknown slot: %s", slot)
	}
	prev := g.activeSlot
	g.activeSlot = slot
	g.cfg.ActiveSlot = slot
	cfgCopy := g.cfg
	g.mu.Unlock()

	g.saveConfig(cfgCopy)
	log.Printf("[gateway] switched active_slot: %s -> %s (zero-downtime)", prev, slot)
	return nil
}

func (g *Gateway) AddSlot(name, addr string) error {
	if name == "" || addr == "" {
		return errors.New("slot name and addr are required")
	}
	g.mu.Lock()
	if g.cfg.Slots == nil {
		g.cfg.Slots = make(map[string]string)
	}
	g.cfg.Slots[name] = addr
	if _, ok := g.slotActive[name]; !ok {
		g.slotActive[name] = &atomic.Int64{}
	}
	cfgCopy := g.cloneConfigLocked()
	g.mu.Unlock()

	g.saveConfig(cfgCopy)
	log.Printf("[gateway] added/updated slot %s -> %s (zero-downtime)", name, addr)
	return nil
}

func (g *Gateway) RemoveSlot(name string) error {
	g.mu.Lock()
	if _, ok := g.cfg.Slots[name]; !ok {
		g.mu.Unlock()
		return fmt.Errorf("unknown slot: %s", name)
	}
	if name == g.activeSlot {
		g.mu.Unlock()
		return errors.New("cannot remove currently active slot")
	}
	if c, ok := g.slotActive[name]; ok && c.Load() > 0 {
		g.mu.Unlock()
		return errors.New("cannot remove slot while active tunnels are connected")
	}
	delete(g.cfg.Slots, name)
	cfgCopy := g.cloneConfigLocked()
	g.mu.Unlock()

	g.saveConfig(cfgCopy)
	log.Printf("[gateway] removed slot %s (zero-downtime)", name)
	return nil
}

// UpdateConfig updates gateway settings and persists gateway.json.
func (g *Gateway) UpdateConfig(listen, dashboardListen, tlsCert, tlsKey string, openDashboard, tlsEnable bool) error {
	listen = strings.TrimSpace(listen)
	dashboardListen = strings.TrimSpace(dashboardListen)
	tlsCert = strings.TrimSpace(tlsCert)
	tlsKey = strings.TrimSpace(tlsKey)
	if listen == "" {
		return errors.New("listen address is required")
	}

	g.mu.Lock()
	g.cfg.Listen = listen
	g.cfg.DashboardListen = dashboardListen
	g.cfg.OpenDashboard = &openDashboard
	g.cfg.TLSEnable = tlsEnable
	if tlsCert != "" {
		g.cfg.TLSCert = tlsCert
	}
	if tlsKey != "" {
		g.cfg.TLSKey = tlsKey
	}
	if tlsEnable {
		if _, fp, err := protocol.LoadOrCreateServerTLS(g.cfg.TLSCert, g.cfg.TLSKey); err == nil {
			g.tlsFP = fp
		}
	}
	cfgCopy := g.cloneConfigLocked()
	g.mu.Unlock()

	g.saveConfig(cfgCopy)
	log.Printf("[gateway] saved updated config to %s", g.cfgPath)
	return nil
}

func (g *Gateway) cloneConfigLocked() Config {
	cp := g.cfg
	cp.Slots = make(map[string]string, len(g.cfg.Slots))
	for k, v := range g.cfg.Slots {
		cp.Slots[k] = v
	}
	return cp
}

func (g *Gateway) saveConfig(cfgCopy Config) {
	if g.cfgPath == "" {
		return
	}
	if b, err := json.MarshalIndent(cfgCopy, "", "  "); err == nil {
		_ = os.WriteFile(g.cfgPath, b, 0644)
	}
}

func (g *Gateway) Snapshot() StatusSnapshot {
	g.mu.RLock()
	active := g.activeSlot
	slotsCopy := make(map[string]string, len(g.cfg.Slots))
	for k, v := range g.cfg.Slots {
		slotsCopy[k] = v
	}
	knownPerSlot := make(map[string]int, len(slotsCopy))
	for _, r := range g.routes {
		knownPerSlot[r.slot]++
	}
	g.mu.RUnlock()

	statuses := make([]SlotStatus, 0, len(slotsCopy))
	for name, addr := range slotsCopy {
		healthy := checkTCP(addr)
		var tunCnt int64
		if c, ok := g.slotActive[name]; ok {
			tunCnt = c.Load()
		}
		statuses = append(statuses, SlotStatus{
			Name:          name,
			Addr:          addr,
			IsActive:      name == active,
			Healthy:       healthy,
			ActiveTunnels: tunCnt,
			KnownSessions: knownPerSlot[name],
		})
	}
	openDash := g.cfg.OpenDashboard == nil || *g.cfg.OpenDashboard
	return StatusSnapshot{
		Version:         protocol.Version,
		Listen:          g.cfg.Listen,
		DashboardListen: g.cfg.DashboardListen,
		OpenDashboard:   openDash,
		TLSEnabled:      g.cfg.TLSEnable,
		TLSCert:         g.cfg.TLSCert,
		TLSKey:          g.cfg.TLSKey,
		TLSFingerprint:  g.tlsFP,
		ActiveSlot:      active,
		Slots:           statuses,
	}
}

func checkTCP(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 700*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func (g *Gateway) acceptLoop() {
	for {
		conn, err := g.ln.Accept()
		if err != nil {
			select {
			case <-g.stopCh:
				return
			default:
				log.Printf("[gateway] accept error: %v", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		go g.handleConn(conn)
	}
}

func (g *Gateway) handleConn(clientConn net.Conn) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[gateway] recovered panic in handleConn: %v", r)
			_ = clientConn.Close()
		}
	}()
	protocol.TuneTCP(clientConn)
	_ = clientConn.SetReadDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := protocol.ReadFrame(clientConn)
	_ = clientConn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = clientConn.Close()
		return
	}

	var slotName string
	switch typ {
	case protocol.FrameHello:
		_, sid, _, derr := protocol.DecodeHello(payload)
		if derr != nil {
			_ = protocol.WriteFrame(clientConn, protocol.FrameErr, []byte("invalid hello"))
			_ = clientConn.Close()
			return
		}
		g.mu.Lock()
		slotName = g.activeSlot
		g.routes[sid] = &slotRoute{slot: slotName, lastSeen: time.Now()}
		g.mu.Unlock()

	case protocol.FrameResume:
		_, sid, _, derr := protocol.DecodeResume(payload)
		if derr != nil {
			_ = protocol.WriteFrame(clientConn, protocol.FrameErr, []byte("invalid resume"))
			_ = clientConn.Close()
			return
		}
		g.mu.Lock()
		if r, ok := g.routes[sid]; ok {
			slotName = r.slot
			r.lastSeen = time.Now()
		} else {
			slotName = g.activeSlot
			g.routes[sid] = &slotRoute{slot: slotName, lastSeen: time.Now()}
		}
		g.mu.Unlock()

	default:
		_ = protocol.WriteFrame(clientConn, protocol.FrameErr, []byte("unexpected initial frame"))
		_ = clientConn.Close()
		return
	}

	g.mu.RLock()
	backendAddr := g.cfg.Slots[slotName]
	g.mu.RUnlock()

	backendConn, err := net.DialTimeout("tcp", backendAddr, 8*time.Second)
	if err != nil {
		_ = protocol.WriteFrame(clientConn, protocol.FrameErr, []byte("relay unavailable: "+err.Error()))
		_ = clientConn.Close()
		return
	}
	protocol.TuneTCP(backendConn)

	// Forward the initial HELLO/RESUME frame to the chosen Relay slot
	if err := protocol.WriteFrame(backendConn, typ, payload); err != nil {
		_ = backendConn.Close()
		_ = clientConn.Close()
		return
	}

	counter := g.slotActive[slotName]
	if counter != nil {
		counter.Add(1)
		defer counter.Add(-1)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(backendConn, clientConn)
		_ = backendConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, backendConn)
		_ = clientConn.Close()
	}()
	wg.Wait()
}

func (g *Gateway) cleanupLoop() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-g.stopCh:
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-24 * time.Hour)
			g.mu.Lock()
			for sid, r := range g.routes {
				if r.lastSeen.Before(cutoff) {
					delete(g.routes, sid)
				}
			}
			g.mu.Unlock()
		}
	}
}

func (g *Gateway) startDashboardHTTP() {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/api/switch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Slot string `json:"slot"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := g.SwitchSlot(req.Slot); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/api/slots", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Name string `json:"name"`
			Addr string `json:"addr"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := g.AddSlot(req.Name, req.Addr); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/api/slots/delete", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := g.RemoveSlot(req.Name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Listen          string `json:"listen"`
			DashboardListen string `json:"dashboard_listen"`
			OpenDashboard   bool   `json:"open_dashboard"`
			TLSEnable       bool   `json:"tls_enable"`
			TLSCert         string `json:"tls_cert"`
			TLSKey          string `json:"tls_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := g.UpdateConfig(req.Listen, req.DashboardListen, req.TLSCert, req.TLSKey, req.OpenDashboard, req.TLSEnable); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(gatewayDashboardHTML))
	})

	g.httpSrv = &http.Server{
		Addr:    g.cfg.DashboardListen,
		Handler: mux,
	}
	go func() {
		if err := g.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[gateway] dashboard http error: %v", err)
		}
	}()
}

const gatewayDashboardHTML = `<!doctype html>
<html lang="id">
<head>
<meta charset="utf-8">
<title>KeepLink Gateway — Blue/Green Control</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background:#0f172a; color:#e2e8f0; margin:0; padding:24px; }
  .wrap { max-width:720px; margin:0 auto; }
  .card { background:#1e293b; border-radius:12px; padding:20px 24px; box-shadow:0 10px 25px rgba(0,0,0,.35); margin-bottom:16px; }
  h2 { margin:0 0 8px; font-size:20px; color:#38bdf8; }
  .sub { font-size:13px; color:#94a3b8; margin-bottom:16px; }
  .slots { display:grid; grid-template-columns:repeat(auto-fit, minmax(260px, 1fr)); gap:14px; }
  .slot { background:#0f172a; border:2px solid #334155; border-radius:10px; padding:16px; }
  .slot.active { border-color:#10b981; }
  .row { display:flex; justify-content:space-between; align-items:center; margin:6px 0; font-size:13px; }
  .badge { padding:3px 9px; border-radius:999px; font-weight:600; font-size:11px; }
  .ok { background:#065f46; color:#6ee7b7; }
  .down { background:#7f1d1d; color:#fca5a5; }
  .act { background:#1d4ed8; color:#bfdbfe; }
  button { margin-top:12px; width:100%; padding:9px; border:0; border-radius:8px; background:#0284c7; color:#fff; font-weight:600; cursor:pointer; }
  button:hover:not(:disabled) { background:#0369a1; }
  button:disabled { background:#334155; color:#94a3b8; cursor:default; }
  .btn-del { margin-top:6px; background:#991b1b; }
  .btn-del:hover:not(:disabled) { background:#b91c1c; }
  .form-row { display:flex; gap:8px; margin-top:8px; }
  input { flex:1; padding:9px 10px; border-radius:8px; border:1px solid #334155; background:#0f172a; color:#e2e8f0; font-size:13px; }
  .fld { margin-bottom:10px; }
  .fld label { display:block; font-size:12px; color:#94a3b8; margin-bottom:4px; }
  .fld input { width:100%; box-sizing:border-box; }
  .chk { display:flex; align-items:center; gap:8px; font-size:13px; margin:8px 0; }
  .chk input { flex:0; width:auto; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h2>KeepLink Gateway (Zero-Downtime Switch) <span id="ver" style="font-size:12px;color:#94a3b8;font-weight:500;"></span></h2>
    <div class="sub" id="meta">Loading...</div>
    <div class="slots" id="slots"></div>
  </div>
  <div class="card">
    <h3 style="margin:0 0 6px;font-size:15px;">+ Add New Relay Slot (Zero Gateway Restart)</h3>
    <div class="form-row">
      <input id="slotName" placeholder="Slot name (e.g. relay3)">
      <input id="slotAddr" placeholder="Relay address (e.g. 127.0.0.1:29435)">
      <button style="width:auto;margin-top:0;padding:9px 16px;" onclick="addSlot()">Add</button>
    </div>
    <div id="msg" style="margin-top:8px;font-size:12px;color:#fca5a5;"></div>
  </div>
  <div class="card">
    <h3 style="margin:0 0 10px;font-size:15px;">Gateway Settings (Save to gateway.json)</h3>
    <div class="fld"><label>Public Listen (listen)</label><input id="cfgListen"></div>
    <div class="fld"><label>Dashboard Listen (dashboard_listen)</label><input id="cfgDash"></div>
    <label class="chk"><input type="checkbox" id="cfgTLS"> Enable TLS 1.3 (auto-generate keeplink.crt &amp; keeplink.key)</label>
    <label class="chk"><input type="checkbox" id="cfgOpen"> Auto-Open Dashboard on Start (open_dashboard)</label>
    <button style="background:#059669;" onclick="saveGwCfg()">Save Gateway Settings</button>
    <div id="cfgMsg" style="margin-top:8px;font-size:12px;"></div>
  </div>
</div>
<script>
let gwFormLoaded = false;
async function refresh() {
  try {
    const r = await fetch('/api/status');
    const d = await r.json();
    document.getElementById('ver').textContent = d.version || 'dev';
    document.getElementById('meta').innerHTML =
      'Public Listen: <code>' + d.listen + '</code> | Active Slot: <strong>' + d.active_slot.toUpperCase() + '</strong>' +
      (d.tls_enabled ? ' | <span class="badge ok">TLS 1.3 SECURE</span><br><span style="font-size:11px;color:#94a3b8;">SHA-256 Pin: <code>' + d.tls_fingerprint + '</code></span>' : ' | <span class="badge down">PLAIN TCP</span>');
    d.slots.sort((a,b) => a.name.localeCompare(b.name));
    document.getElementById('slots').innerHTML = d.slots.map(s => {
      const canDel = !s.is_active && s.active_tunnels === 0;
      return '<div class="slot ' + (s.is_active ? 'active' : '') + '">' +
        '<div class="row"><strong style="font-size:16px;">' + s.name.toUpperCase() + '</strong>' +
        '<div>' + (s.is_active ? '<span class="badge act">ACTIVE</span> ' : '') +
        '<span class="badge ' + (s.healthy ? 'ok' : 'down') + '">' + (s.healthy ? 'ONLINE' : 'OFFLINE') + '</span></div></div>' +
        '<div class="row"><span>Target Relay</span><code>' + s.addr + '</code></div>' +
        '<div class="row"><span>Active Tunnels</span><span>' + s.active_tunnels + '</span></div>' +
        '<div class="row"><span>Bound Sessions</span><span>' + s.known_sessions + '</span></div>' +
        '<button ' + (s.is_active ? 'disabled' : '') + ' onclick="switchSlot(\'' + s.name + '\')">' +
        (s.is_active ? 'Active for New Connections' : 'Route New Connections to ' + s.name.toUpperCase()) +
        '</button>' +
        '<button class="btn-del" ' + (canDel ? '' : 'disabled') + ' onclick="removeSlot(\'' + s.name + '\')">Remove Slot</button>' +
        '</div>';
    }).join('');
    if (!gwFormLoaded) {
      document.getElementById('cfgListen').value = d.listen || '';
      document.getElementById('cfgDash').value = d.dashboard_listen || '';
      document.getElementById('cfgTLS').checked = !!d.tls_enabled;
      document.getElementById('cfgOpen').checked = !!d.open_dashboard;
      gwFormLoaded = true;
    }
  } catch (e) {}
}
async function switchSlot(name) {
  document.getElementById('msg').textContent = '';
  const r = await fetch('/api/switch', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({slot: name}) });
  if (!r.ok) document.getElementById('msg').textContent = await r.text();
  refresh();
}
async function addSlot() {
  document.getElementById('msg').textContent = '';
  const name = document.getElementById('slotName').value.trim();
  const addr = document.getElementById('slotAddr').value.trim();
  const r = await fetch('/api/slots', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name, addr}) });
  if (!r.ok) { document.getElementById('msg').textContent = await r.text(); return; }
  document.getElementById('slotName').value = '';
  document.getElementById('slotAddr').value = '';
  refresh();
}
async function removeSlot(name) {
  document.getElementById('msg').textContent = '';
  const r = await fetch('/api/slots/delete', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name}) });
  if (!r.ok) document.getElementById('msg').textContent = await r.text();
  refresh();
}
async function saveGwCfg() {
  const msg = document.getElementById('cfgMsg');
  const body = {
    listen: document.getElementById('cfgListen').value.trim(),
    dashboard_listen: document.getElementById('cfgDash').value.trim(),
    tls_enable: document.getElementById('cfgTLS').checked,
    open_dashboard: document.getElementById('cfgOpen').checked
  };
  const r = await fetch('/api/config', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify(body) });
  if (!r.ok) { msg.style.color='#fca5a5'; msg.textContent = await r.text(); return; }
  msg.style.color='#6ee7b7';
  msg.textContent = 'Saved to gateway.json (restart Gateway if listen port / TLS changed).';
  gwFormLoaded = false;
  refresh();
}
refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>`
