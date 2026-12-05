package relay

import (
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"keeplink/internal/protocol"
)

type Config struct {
	Listen        string              `json:"listen"`
	StatusListen  string              `json:"status_listen,omitempty"`
	OpenDashboard *bool               `json:"open_dashboard,omitempty"`
	TLSEnable     bool                `json:"tls_enable,omitempty"`
	TLSCert       string              `json:"tls_cert,omitempty"`
	TLSKey        string              `json:"tls_key,omitempty"`
	AuthToken     string              `json:"auth_token,omitempty"`
	Targets       map[string]string   `json:"targets"`
	Tokens        map[string][]string `json:"tokens,omitempty"` // token -> allowed target names
	SessionTTLSec int                 `json:"session_ttl_sec"`
	BufferBytes   int                 `json:"buffer_bytes"`
}

type sessionRecord struct {
	bridge     *protocol.SessionBridge
	target     string
	remoteAddr string
	createdAt  time.Time
}

type SessionInfo struct {
	ID           string `json:"id"`
	Target       string `json:"target"`
	RemoteAddr   string `json:"remote_addr"`
	Connected    bool   `json:"connected"`
	CreatedAt    string `json:"created_at"`
	LastActivity string `json:"last_activity"`
}

type StatusSnapshot struct {
	Version          string              `json:"version"`
	Listen           string              `json:"listen"`
	StatusListen     string              `json:"status_listen"`
	OpenDashboard    bool                `json:"open_dashboard"`
	TLSEnabled       bool                `json:"tls_enabled"`
	TLSCert          string              `json:"tls_cert,omitempty"`
	TLSKey           string              `json:"tls_key,omitempty"`
	Targets          map[string]string   `json:"targets"`
	Tokens           map[string][]string `json:"tokens"`
	SessionTTLSec    int                 `json:"session_ttl_sec"`
	BufferBytes      int                 `json:"buffer_bytes"`
	ActiveSessions   int                 `json:"active_sessions"`
	ConnectedTunnels int                 `json:"connected_tunnels"`
	DetachedTunnels  int                 `json:"detached_tunnels"`
	Sessions         []SessionInfo       `json:"sessions"`
}

type Server struct {
	cfg      Config
	cfgPath  string
	cfgMu    sync.RWMutex
	ln       net.Listener
	httpSrv  *http.Server
	mu       sync.Mutex
	sessions map[string]*sessionRecord
	stopCh   chan struct{}
	stopOnce sync.Once
}

func NewServer(cfg Config, cfgPath ...string) *Server {
	if cfg.SessionTTLSec <= 0 {
		cfg.SessionTTLSec = 180
	}
	if cfg.BufferBytes <= 0 {
		cfg.BufferBytes = 16 * 1024 * 1024
	}
	if cfg.Targets == nil {
		cfg.Targets = make(map[string]string)
	}
	if cfg.Tokens == nil {
		cfg.Tokens = make(map[string][]string)
	}
	path := ""
	if len(cfgPath) > 0 {
		path = cfgPath[0]
	}
	return &Server{
		cfg:      cfg,
		cfgPath:  path,
		sessions: make(map[string]*sessionRecord),
		stopCh:   make(chan struct{}),
	}
}

func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	if s.cfg.TLSEnable {
		tlsCfg, fp, err := protocol.LoadOrCreateServerTLS(s.cfg.TLSCert, s.cfg.TLSKey)
		if err != nil {
			_ = ln.Close()
			return err
		}
		ln = tls.NewListener(ln, tlsCfg)
		log.Printf("[relay] TLS 1.3 enabled (sha256 pin=%s)", fp)
	}
	s.ln = ln
	go s.reapLoop()
	go s.acceptLoop()
	if s.cfg.StatusListen != "" {
		s.startStatusHTTP()
	}
	return nil
}

func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

func (s *Server) ActiveSessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		if s.ln != nil {
			_ = s.ln.Close()
		}
		if s.httpSrv != nil {
			_ = s.httpSrv.Close()
		}
		s.mu.Lock()
		for _, rec := range s.sessions {
			rec.bridge.Close()
		}
		s.sessions = make(map[string]*sessionRecord)
		s.mu.Unlock()
	})
}

func (s *Server) Snapshot() StatusSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	list := make([]SessionInfo, 0, len(s.sessions))
	connCnt := 0
	detCnt := 0
	for sid, rec := range s.sessions {
		up := rec.bridge.HasTunnel()
		if up {
			connCnt++
		} else {
			detCnt++
		}
		list = append(list, SessionInfo{
			ID:           shortID(sid),
			Target:       rec.target,
			RemoteAddr:   rec.remoteAddr,
			Connected:    up,
			CreatedAt:    rec.createdAt.Format("15:04:05"),
			LastActivity: rec.bridge.LastActivity().Format("15:04:05"),
		})
	}
	s.cfgMu.RLock()
	openDash := s.cfg.OpenDashboard == nil || *s.cfg.OpenDashboard
	cfgCopy := s.cfg
	targetsCopy := make(map[string]string, len(s.cfg.Targets))
	for k, v := range s.cfg.Targets {
		targetsCopy[k] = v
	}
	tokensCopy := make(map[string][]string, len(s.cfg.Tokens))
	for k, v := range s.cfg.Tokens {
		cp := make([]string, len(v))
		copy(cp, v)
		tokensCopy[k] = cp
	}
	s.cfgMu.RUnlock()

	return StatusSnapshot{
		Version:          protocol.Version,
		Listen:           cfgCopy.Listen,
		StatusListen:     cfgCopy.StatusListen,
		OpenDashboard:    openDash,
		TLSEnabled:       cfgCopy.TLSEnable,
		TLSCert:          cfgCopy.TLSCert,
		TLSKey:           cfgCopy.TLSKey,
		Targets:          targetsCopy,
		Tokens:           tokensCopy,
		SessionTTLSec:    cfgCopy.SessionTTLSec,
		BufferBytes:      cfgCopy.BufferBytes,
		ActiveSessions:   len(s.sessions),
		ConnectedTunnels: connCnt,
		DetachedTunnels:  detCnt,
		Sessions:         list,
	}
}

func (s *Server) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.stopCh:
				return
			default:
				log.Printf("[relay] accept error: %v", err)
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[relay] recovered panic in handleConn: %v", r)
			_ = conn.Close()
		}
	}()
	protocol.TuneTCP(conn)
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := protocol.ReadFrame(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return
	}

	switch typ {
	case protocol.FrameHello:
		token, sid, target, err := protocol.DecodeHello(payload)
		if err != nil {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("invalid hello"))
			_ = conn.Close()
			return
		}
		if !s.validToken(token) {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("unauthorized"))
			_ = conn.Close()
			return
		}
		resolvedTarget, allowed := s.resolveAllowedTarget(token, target)
		if !allowed {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("forbidden target"))
			_ = conn.Close()
			return
		}
		s.cfgMu.RLock()
		targetAddr, ok := s.cfg.Targets[resolvedTarget]
		s.cfgMu.RUnlock()
		if !ok {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("unknown target: "+resolvedTarget))
			_ = conn.Close()
			return
		}

		dbConn, err := net.DialTimeout("tcp", targetAddr, 10*time.Second)
		if err != nil {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("db dial failed: "+err.Error()))
			_ = conn.Close()
			return
		}

		bridge := protocol.NewSessionBridge(sid, dbConn, s.cfg.BufferBytes, nil)
		rec := &sessionRecord{
			bridge:     bridge,
			target:     resolvedTarget,
			remoteAddr: conn.RemoteAddr().String(),
			createdAt:  time.Now(),
		}
		s.mu.Lock()
		if existing, exists := s.sessions[sid]; exists {
			existing.bridge.Close()
		}
		s.sessions[sid] = rec
		s.mu.Unlock()

		go func() {
			<-bridge.Done()
			s.mu.Lock()
			if cur, ok := s.sessions[sid]; ok && cur == rec {
				delete(s.sessions, sid)
			}
			s.mu.Unlock()
			log.Printf("[relay] session %s closed permanently", shortID(sid))
		}()

		if err := protocol.WriteFrame(conn, protocol.FrameReady, protocol.EncodeReady(0)); err != nil {
			bridge.Close()
			_ = conn.Close()
			return
		}
		log.Printf("[relay] new session %s -> target=%s (%s) from %s", shortID(sid), resolvedTarget, targetAddr, conn.RemoteAddr())
		err = bridge.AttachTunnel(conn, 0, 10*time.Second)
		if err != nil && !bridge.IsClosed() {
			log.Printf("[relay] session %s tunnel detached (waiting resume): %v", shortID(sid), err)
		}

	case protocol.FrameResume:
		token, sid, clientAckSeq, err := protocol.DecodeResume(payload)
		if err != nil {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("invalid resume"))
			_ = conn.Close()
			return
		}
		if !s.validToken(token) {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("unauthorized"))
			_ = conn.Close()
			return
		}

		s.mu.Lock()
		rec, ok := s.sessions[sid]
		if ok {
			rec.remoteAddr = conn.RemoteAddr().String()
		}
		s.mu.Unlock()
		if !ok || rec.bridge.IsClosed() {
			_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("session not found or expired"))
			_ = conn.Close()
			return
		}
		bridge := rec.bridge

		if err := protocol.WriteFrame(conn, protocol.FrameReady, protocol.EncodeReady(bridge.RecvSeq())); err != nil {
			_ = conn.Close()
			return
		}
		log.Printf("[relay] resumed session %s from %s (clientAck=%d)", shortID(sid), conn.RemoteAddr(), clientAckSeq)
		err = bridge.AttachTunnel(conn, clientAckSeq, 10*time.Second)
		if err != nil && !errors.Is(err, protocol.ErrSessionClosed) && !bridge.IsClosed() {
			log.Printf("[relay] session %s tunnel detached (waiting resume): %v", shortID(sid), err)
		}

	default:
		_ = protocol.WriteFrame(conn, protocol.FrameErr, []byte("unexpected initial frame"))
		_ = conn.Close()
	}
}

func (s *Server) reapLoop() {
	ttl := time.Duration(s.cfg.SessionTTLSec) * time.Second
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			now := time.Now()
			var expired []*protocol.SessionBridge
			s.mu.Lock()
			for sid, rec := range s.sessions {
				if !rec.bridge.HasTunnel() && now.Sub(rec.bridge.LastActivity()) > ttl {
					expired = append(expired, rec.bridge)
					delete(s.sessions, sid)
				}
			}
			s.mu.Unlock()
			for _, b := range expired {
				log.Printf("[relay] expiring idle detached session %s (TTL=%s)", shortID(b.ID), ttl)
				b.Close()
			}
		}
	}
}

func (s *Server) validToken(tok string) bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if len(s.cfg.Tokens) > 0 {
		for k := range s.cfg.Tokens {
			if subtle.ConstantTimeCompare([]byte(tok), []byte(k)) == 1 {
				return true
			}
		}
		return false
	}
	if s.cfg.AuthToken == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.AuthToken)) == 1
}

// resolveAllowedTarget verifies that token is permitted to access target.
// If target is empty or "default" and the token maps to exactly 1 target, it auto-selects it
// so client.json does not need to expose any server target name.
func (s *Server) resolveAllowedTarget(tok, target string) (string, bool) {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	if len(s.cfg.Tokens) == 0 {
		return target, true
	}
	var allowedList []string
	for k, list := range s.cfg.Tokens {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(k)) == 1 {
			allowedList = list
			break
		}
	}
	if len(allowedList) == 0 {
		return "", false
	}
	if (target == "" || target == "default") && len(allowedList) == 1 {
		return allowedList[0], true
	}
	for _, a := range allowedList {
		if a == target {
			return target, true
		}
	}
	return "", false
}

// SetTarget adds or updates a target DB/TCP address live and persists relay.json.
func (s *Server) SetTarget(name, addr string) error {
	name = strings.TrimSpace(name)
	addr = strings.TrimSpace(addr)
	if name == "" || addr == "" {
		return errors.New("target name and addr are required")
	}
	s.cfgMu.Lock()
	s.cfg.Targets[name] = addr
	s.saveConfigLocked()
	s.cfgMu.Unlock()
	log.Printf("[relay] updated target %s -> %s (live)", name, addr)
	return nil
}

// DeleteTarget removes a target if no token references it.
func (s *Server) DeleteTarget(name string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if _, ok := s.cfg.Targets[name]; !ok {
		return fmt.Errorf("unknown target: %s", name)
	}
	for _, list := range s.cfg.Tokens {
		for _, t := range list {
			if t == name {
				return fmt.Errorf("target %s is still referenced by a token", name)
			}
		}
	}
	delete(s.cfg.Targets, name)
	s.saveConfigLocked()
	log.Printf("[relay] deleted target %s (live)", name)
	return nil
}

// SetToken adds or updates a token -> targets mapping live and persists relay.json.
// If token is empty, a secure random token ("kl_<48hex>") is generated.
func (s *Server) SetToken(token string, targets []string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		var raw [24]byte
		_, _ = rand.Read(raw[:])
		token = "kl_" + hex.EncodeToString(raw[:])
	}
	if len(targets) == 0 {
		return "", errors.New("at least one target is required")
	}

	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cleaned := make([]string, 0, len(targets))
	for _, t := range targets {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, ok := s.cfg.Targets[t]; !ok {
			return "", fmt.Errorf("unknown target: %s", t)
		}
		cleaned = append(cleaned, t)
	}
	if len(cleaned) == 0 {
		return "", errors.New("at least one valid target is required")
	}
	s.cfg.Tokens[token] = cleaned
	s.saveConfigLocked()
	log.Printf("[relay] updated token (len=%d) -> targets=%v (live)", len(token), cleaned)
	return token, nil
}

// DeleteToken removes a token live and persists relay.json.
func (s *Server) DeleteToken(token string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if _, ok := s.cfg.Tokens[token]; !ok {
		return errors.New("token not found")
	}
	delete(s.cfg.Tokens, token)
	s.saveConfigLocked()
	log.Printf("[relay] deleted token (live)")
	return nil
}

// UpdateConfig updates general relay settings and persists relay.json.
func (s *Server) UpdateConfig(listen, statusListen, tlsCert, tlsKey string, openDashboard, tlsEnable bool, sessionTTLSec, bufferBytes int) error {
	listen = strings.TrimSpace(listen)
	statusListen = strings.TrimSpace(statusListen)
	tlsCert = strings.TrimSpace(tlsCert)
	tlsKey = strings.TrimSpace(tlsKey)
	if listen == "" {
		return errors.New("listen address is required")
	}
	if sessionTTLSec <= 0 {
		sessionTTLSec = 180
	}
	if bufferBytes <= 0 {
		bufferBytes = 16 * 1024 * 1024
	}

	s.cfgMu.Lock()
	s.cfg.Listen = listen
	s.cfg.StatusListen = statusListen
	s.cfg.OpenDashboard = &openDashboard
	s.cfg.TLSEnable = tlsEnable
	s.cfg.TLSCert = tlsCert
	s.cfg.TLSKey = tlsKey
	s.cfg.SessionTTLSec = sessionTTLSec
	s.cfg.BufferBytes = bufferBytes
	s.saveConfigLocked()
	s.cfgMu.Unlock()

	log.Printf("[relay] saved updated config to %s", s.cfgPath)
	return nil
}

func (s *Server) saveConfigLocked() {
	if s.cfgPath == "" {
		return
	}
	if b, err := json.MarshalIndent(s.cfg, "", "  "); err == nil {
		_ = os.WriteFile(s.cfgPath, b, 0644)
	}
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (s *Server) startStatusHTTP() {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Snapshot())
	})
	mux.HandleFunc("/api/targets", func(w http.ResponseWriter, r *http.Request) {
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
		if err := s.SetTarget(req.Name, req.Addr); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Snapshot())
	})
	mux.HandleFunc("/api/targets/delete", func(w http.ResponseWriter, r *http.Request) {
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
		if err := s.DeleteTarget(req.Name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Snapshot())
	})
	mux.HandleFunc("/api/tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Token   string   `json:"token"`
			Targets []string `json:"targets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		tok, err := s.SetToken(req.Token, req.Targets)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Token    string         `json:"token"`
			Snapshot StatusSnapshot `json:"snapshot"`
		}{Token: tok, Snapshot: s.Snapshot()})
	})
	mux.HandleFunc("/api/tokens/delete", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := s.DeleteToken(req.Token); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Snapshot())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Listen        string `json:"listen"`
			StatusListen  string `json:"status_listen"`
			OpenDashboard bool   `json:"open_dashboard"`
			TLSEnable     bool   `json:"tls_enable"`
			TLSCert       string `json:"tls_cert"`
			TLSKey        string `json:"tls_key"`
			SessionTTLSec int    `json:"session_ttl_sec"`
			BufferBytes   int    `json:"buffer_bytes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if err := s.UpdateConfig(req.Listen, req.StatusListen, req.TLSCert, req.TLSKey, req.OpenDashboard, req.TLSEnable, req.SessionTTLSec, req.BufferBytes); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Snapshot())
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(relayDashboardHTML))
	})

	s.httpSrv = &http.Server{
		Addr:    s.cfg.StatusListen,
		Handler: mux,
	}
	go func() {
		if err := s.httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[relay] status http error: %v", err)
		}
	}()
}

const relayDashboardHTML = `<!doctype html>
<html lang="id">
<head>
<meta charset="utf-8">
<title>KeepLink Relay Dashboard</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background:#0f172a; color:#e2e8f0; margin:0; padding:24px; }
  .wrap { max-width:760px; margin:0 auto; }
  .card { background:#1e293b; border-radius:12px; padding:20px 24px; box-shadow:0 10px 25px rgba(0,0,0,.35); margin-bottom:16px; }
  h2 { margin:0 0 12px; font-size:20px; color:#38bdf8; }
  .grid { display:grid; grid-template-columns:repeat(3, 1fr); gap:12px; margin-top:12px; }
  .stat { background:#0f172a; border-radius:8px; padding:12px; text-align:center; }
  .stat .num { font-size:24px; font-weight:700; color:#38bdf8; }
  .stat .lbl { font-size:12px; color:#94a3b8; margin-top:4px; }
  table { width:100%; border-collapse:collapse; margin-top:10px; font-size:13px; }
  th, td { text-align:left; padding:8px 10px; border-bottom:1px solid #334155; }
  th { color:#94a3b8; font-weight:600; }
  .badge { padding:3px 9px; border-radius:999px; font-weight:600; font-size:11px; }
  .ok { background:#065f46; color:#6ee7b7; }
  .warn { background:#92400e; color:#fcd34d; }
  .form-row { display:flex; gap:8px; margin-top:10px; flex-wrap:wrap; }
  input { flex:1; min-width:140px; padding:8px 10px; border-radius:8px; border:1px solid #334155; background:#0f172a; color:#e2e8f0; font-size:13px; }
  button { padding:8px 12px; border:0; border-radius:8px; background:#0284c7; color:#fff; font-weight:600; font-size:12px; cursor:pointer; }
  button:hover { background:#0369a1; }
  .btn-sm { padding:4px 8px; font-size:11px; }
  .btn-del { background:#991b1b; }
  .btn-del:hover { background:#b91c1c; }
  .fld { margin-bottom:10px; }
  .fld label { display:block; font-size:12px; color:#94a3b8; margin-bottom:4px; }
  .fld input { width:100%; box-sizing:border-box; }
  .chk { display:flex; align-items:center; gap:8px; font-size:13px; margin:8px 0; }
  .chk input { min-width:auto; flex:0; width:auto; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h2>KeepLink Relay — Status &amp; Token Dashboard <span id="ver" style="font-size:12px;color:#94a3b8;font-weight:500;"></span></h2>
    <div id="meta" style="font-size:13px;color:#94a3b8;">Loading...</div>
    <div class="grid">
      <div class="stat"><div class="num" id="active">0</div><div class="lbl">Total Sessions</div></div>
      <div class="stat"><div class="num" id="conn" style="color:#34d399;">0</div><div class="lbl">Connected</div></div>
      <div class="stat"><div class="num" id="det" style="color:#fbbf24;">0</div><div class="lbl">Waiting Resume</div></div>
    </div>
  </div>
  <div class="card">
    <h3 style="margin:0 0 8px;font-size:15px;">Client Sessions</h3>
    <table>
      <thead><tr><th>Session</th><th>Target</th><th>Client IP</th><th>Status</th><th>Start</th><th>Last Activity</th></tr></thead>
      <tbody id="rows"><tr><td colspan="6" style="color:#94a3b8;">No clients connected yet.</td></tr></tbody>
    </table>
  </div>
  <div class="card">
    <h3 style="margin:0 0 8px;font-size:15px;">Manage Tokens (Live Without Restart)</h3>
    <table>
      <thead><tr><th>Token</th><th>Allowed Targets</th><th>Action</th></tr></thead>
      <tbody id="tokRows"></tbody>
    </table>
    <div class="form-row">
      <input id="tokVal" placeholder="Token (leave blank to auto-generate)">
      <input id="tokTargets" placeholder="Targets (comma-separated, e.g. tenant-a)">
      <button onclick="saveToken()">Save / Generate Token</button>
    </div>
    <div id="tokMsg" style="margin-top:6px;font-size:12px;color:#6ee7b7;"></div>
  </div>
  <div class="card">
    <h3 style="margin:0 0 8px;font-size:15px;">Manage Targets (Upstream DB / TCP)</h3>
    <table>
      <thead><tr><th>Target Name</th><th>IP:Port Address</th><th>Action</th></tr></thead>
      <tbody id="tgtRows"></tbody>
    </table>
    <div class="form-row">
      <input id="tgtName" placeholder="Target name (e.g. tenant-a)">
      <input id="tgtAddr" placeholder="Target IP:Port (e.g. 10.0.0.10:1433)">
      <button onclick="saveTarget()">Save Target</button>
    </div>
    <div id="tgtMsg" style="margin-top:6px;font-size:12px;color:#fca5a5;"></div>
  </div>
  <div class="card">
    <h3 style="margin:0 0 10px;font-size:15px;">Relay Settings (Save to relay.json)</h3>
    <div class="fld"><label>Listen Addr (listen)</label><input id="cfgListen"></div>
    <div class="fld"><label>Status Dashboard Listen (status_listen)</label><input id="cfgStatus"></div>
    <div class="fld"><label>Session TTL (seconds)</label><input id="cfgTTL" type="number"></div>
    <div class="fld"><label>Buffer Size (bytes)</label><input id="cfgBuf" type="number"></div>
    <label class="chk"><input type="checkbox" id="cfgOpen"> Auto-Open Dashboard on Start (open_dashboard)</label>
    <button style="background:#059669;width:100%;margin-top:8px;" onclick="saveRelayCfg()">Save Relay Settings</button>
    <div id="cfgMsg" style="margin-top:8px;font-size:12px;"></div>
  </div>
</div>
<script>
let relayFormLoaded = false;
async function refresh() {
  try {
    const r = await fetch('/api/status');
    const d = await r.json();
    document.getElementById('ver').textContent = d.version || 'dev';
    document.getElementById('meta').textContent = 'Listen: ' + d.listen + ' | Session TTL: ' + d.session_ttl_sec + 's | Targets: ' + Object.keys(d.targets || {}).join(', ');
    document.getElementById('active').textContent = d.active_sessions;
    document.getElementById('conn').textContent = d.connected_tunnels;
    document.getElementById('det').textContent = d.detached_tunnels;

    const tb = document.getElementById('rows');
    if (!d.sessions || d.sessions.length === 0) {
      tb.innerHTML = '<tr><td colspan="6" style="color:#94a3b8;">No clients connected yet.</td></tr>';
    } else {
      tb.innerHTML = d.sessions.map(s =>
        '<tr><td><code>' + s.id + '</code></td><td>' + s.target + '</td><td>' + s.remote_addr + '</td><td><span class="badge ' + (s.connected ? 'ok' : 'warn') + '">' + (s.connected ? 'Connected' : 'Waiting Resume') + '</span></td><td>' + s.created_at + '</td><td>' + s.last_activity + '</td></tr>'
      ).join('');
    }

    const tokTb = document.getElementById('tokRows');
    const toks = Object.entries(d.tokens || {}).sort((a,b) => a[0].localeCompare(b[0]));
    tokTb.innerHTML = toks.length === 0
      ? '<tr><td colspan="3" style="color:#94a3b8;">No tokens configured.</td></tr>'
      : toks.map(([k, v]) =>
          '<tr><td><code>' + k + '</code></td><td>' + v.join(', ') + '</td><td>' +
          '<button class="btn-sm" onclick="navigator.clipboard.writeText(\'' + k + '\')">Copy</button> ' +
          '<button class="btn-sm btn-del" onclick="delToken(\'' + k + '\')">Delete</button></td></tr>'
        ).join('');

    const tgtTb = document.getElementById('tgtRows');
    const tgts = Object.entries(d.targets || {}).sort((a,b) => a[0].localeCompare(b[0]));
    tgtTb.innerHTML = tgts.length === 0
      ? '<tr><td colspan="3" style="color:#94a3b8;">No targets configured.</td></tr>'
      : tgts.map(([k, v]) =>
          '<tr><td><strong>' + k + '</strong></td><td><code>' + v + '</code></td><td>' +
          '<button class="btn-sm btn-del" onclick="delTarget(\'' + k + '\')">Delete</button></td></tr>'
        ).join('');

    if (!relayFormLoaded) {
      document.getElementById('cfgListen').value = d.listen || '';
      document.getElementById('cfgStatus').value = d.status_listen || '';
      document.getElementById('cfgTTL').value = d.session_ttl_sec || 180;
      document.getElementById('cfgBuf').value = d.buffer_bytes || 16777216;
      document.getElementById('cfgOpen').checked = !!d.open_dashboard;
      relayFormLoaded = true;
    }
  } catch (e) {}
}
async function saveToken() {
  const token = document.getElementById('tokVal').value.trim();
  const targets = document.getElementById('tokTargets').value.split(',').map(s => s.trim()).filter(Boolean);
  const r = await fetch('/api/tokens', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({token, targets}) });
  const msg = document.getElementById('tokMsg');
  if (!r.ok) { msg.style.color='#fca5a5'; msg.textContent = await r.text(); return; }
  const res = await r.json();
  msg.style.color='#6ee7b7';
  msg.textContent = 'Active token: ' + res.token;
  document.getElementById('tokVal').value = '';
  document.getElementById('tokTargets').value = '';
  refresh();
}
async function delToken(token) {
  const r = await fetch('/api/tokens/delete', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({token}) });
  if (!r.ok) { document.getElementById('tokMsg').style.color='#fca5a5'; document.getElementById('tokMsg').textContent = await r.text(); }
  refresh();
}
async function saveTarget() {
  const name = document.getElementById('tgtName').value.trim();
  const addr = document.getElementById('tgtAddr').value.trim();
  const r = await fetch('/api/targets', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name, addr}) });
  const msg = document.getElementById('tgtMsg');
  if (!r.ok) { msg.textContent = await r.text(); return; }
  msg.textContent = '';
  document.getElementById('tgtName').value = '';
  document.getElementById('tgtAddr').value = '';
  refresh();
}
async function delTarget(name) {
  const r = await fetch('/api/targets/delete', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify({name}) });
  if (!r.ok) { document.getElementById('tgtMsg').textContent = await r.text(); }
  refresh();
}
async function saveRelayCfg() {
  const msg = document.getElementById('cfgMsg');
  const body = {
    listen: document.getElementById('cfgListen').value.trim(),
    status_listen: document.getElementById('cfgStatus').value.trim(),
    session_ttl_sec: parseInt(document.getElementById('cfgTTL').value, 10) || 180,
    buffer_bytes: parseInt(document.getElementById('cfgBuf').value, 10) || 16777216,
    open_dashboard: document.getElementById('cfgOpen').checked
  };
  const r = await fetch('/api/config', { method:'POST', headers:{'Content-Type':'application/json'}, body: JSON.stringify(body) });
  if (!r.ok) { msg.style.color='#fca5a5'; msg.textContent = await r.text(); return; }
  msg.style.color='#6ee7b7';
  msg.textContent = 'Saved to relay.json (restart Relay if listen port changed).';
  relayFormLoaded = false;
  refresh();
}
refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>`
