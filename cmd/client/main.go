package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"keeplink/internal/client"
	"keeplink/internal/protocol"
)

func main() {
	defaultCfg := "client.json"
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "client.json")
		if _, err := os.Stat(cand); err == nil {
			defaultCfg = cand
		}
	}

	cfgPath := flag.String("config", defaultCfg, "path to client config JSON")
	noGUI := flag.Bool("nogui", false, "run without Windows system tray UI")
	flag.Parse()

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Fatalf("failed to read config %s: %v", *cfgPath, err)
	}
	var cfg client.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Fatalf("invalid config %s: %v", *cfgPath, err)
	}

	cli := client.NewClient(cfg, *cfgPath)
	if err := cli.Start(); err != nil {
		log.Fatalf("failed to start client proxy: %v", err)
	}
	log.Printf("KeepLink Client %s listening on %s -> gateway %s (status=http://%s)",
		protocol.Version, cli.Addr(), cfg.RelayAddr, cfg.StatusListen)

	doneCh := make(chan struct{})
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		close(doneCh)
	}()

	if !*noGUI {
		runTray(cli, doneCh)
	} else {
		<-doneCh
	}

	log.Println("Shutting down client proxy...")
	cli.Stop()
}
