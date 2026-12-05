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

	"keeplink/internal/gateway"
	"keeplink/internal/protocol"
)

func main() {
	defaultCfg := "gateway.json"
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "gateway.json")
		if _, err := os.Stat(cand); err == nil {
			defaultCfg = cand
		}
	}

	cfgPath := flag.String("config", defaultCfg, "path to gateway config JSON")
	noBrowser := flag.Bool("no-browser", false, "do not auto-open gateway dashboard in browser")
	flag.Parse()

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("failed to read config %s: %v", *cfgPath, err)
	}
	var cfg gateway.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatalf("invalid config %s: %v", *cfgPath, err)
	}

	gw, err := gateway.NewGateway(cfg, *cfgPath)
	if err != nil {
		log.Fatalf("failed to init gateway: %v", err)
	}
	if err := gw.Start(); err != nil {
		log.Fatalf("failed to start gateway: %v", err)
	}
	log.Printf("KeepLink Gateway %s listening on %s (active=%s, slots=%v, dashboard=http://%s)",
		protocol.Version, gw.Addr(), cfg.ActiveSlot, cfg.Slots, cfg.DashboardListen)

	shouldOpen := cfg.DashboardListen != "" && !*noBrowser && (cfg.OpenDashboard == nil || *cfg.OpenDashboard)
	if shouldOpen {
		openBrowser("http://" + cfg.DashboardListen)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	log.Println("Shutting down gateway...")
	gw.Stop()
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
		log.Printf("[gateway] failed to open dashboard %s: %v", urlStr, err)
	}
}
