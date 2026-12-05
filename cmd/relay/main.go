package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"keeplink/internal/protocol"
	"keeplink/internal/relay"
)

func main() {
	defaultCfg := "relay.json"
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "relay.json")
		if _, err := os.Stat(cand); err == nil {
			defaultCfg = cand
		}
	}

	cfgPath := flag.String("config", defaultCfg, "path to relay config JSON")
	noBrowser := flag.Bool("no-browser", false, "do not auto-open status dashboard in browser")
	flag.Parse()

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("failed to read config %s: %v", *cfgPath, err)
	}
	var cfg relay.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatalf("invalid config %s: %v", *cfgPath, err)
	}

	srv := relay.NewServer(cfg, *cfgPath)
	if err := srv.Start(); err != nil {
		log.Fatalf("failed to start relay: %v", err)
	}
	log.Printf("KeepLink Relay %s listening on %s (targets=%v, ttl=%ds, status=http://%s)",
		protocol.Version, srv.Addr(), cfg.Targets, cfg.SessionTTLSec, cfg.StatusListen)

	shouldOpen := cfg.StatusListen != "" && !*noBrowser && (cfg.OpenDashboard == nil || *cfg.OpenDashboard)
	if shouldOpen {
		openBrowser("http://" + cfg.StatusListen)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	log.Println("Shutting down relay...")
	srv.Stop()
}

func openBrowser(urlStr string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", urlStr)
	case "darwin":
		cmd = exec.Command("open", urlStr)
	default:
		cmd = exec.Command("xdg-open", urlStr)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("[relay] failed to open dashboard %s: %v", urlStr, err)
	}
}
