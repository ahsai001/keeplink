package gateway_test

import (
	"bytes"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"keeplink/internal/client"
	"keeplink/internal/gateway"
	"keeplink/internal/relay"
)

func TestZeroDowntimeBlueGreenSwitchWithResume(t *testing.T) {
	// Mock SQL Server
	dbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dbLn.Close()
	go func() {
		for {
			c, err := dbLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// Start Relay Blue (v1) & Relay Green (v2)
	blue := relay.NewServer(relay.Config{
		Listen:        "127.0.0.1:0",
		Targets:       map[string]string{"kai": dbLn.Addr().String()},
		Tokens:        map[string][]string{"tok-kai": {"kai"}},
		SessionTTLSec: 30,
	})
	if err := blue.Start(); err != nil {
		t.Fatal(err)
	}
	defer blue.Stop()

	green := relay.NewServer(relay.Config{
		Listen:        "127.0.0.1:0",
		Targets:       map[string]string{"kai": dbLn.Addr().String()},
		Tokens:        map[string][]string{"tok-kai": {"kai"}},
		SessionTTLSec: 30,
	})
	if err := green.Start(); err != nil {
		t.Fatal(err)
	}
	defer green.Stop()

	// Start Gateway pointing to Blue
	gw, err := gateway.NewGateway(gateway.Config{
		Listen:     "127.0.0.1:0",
		ActiveSlot: "blue",
		Slots: map[string]string{
			"blue":  blue.Addr(),
			"green": green.Addr(),
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	// Client 1 connects -> should land on Blue
	cli1 := client.NewClient(client.Config{
		Listen:    "127.0.0.1:0",
		RelayAddr: gw.Addr(),
		AuthToken: "tok-kai",
	})
	if err := cli1.Start(); err != nil {
		t.Fatal(err)
	}
	defer cli1.Stop()

	c1, err := net.DialTimeout("tcp", cli1.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := c1.Write([]byte("BEFORE_SWITCH")); err != nil {
		t.Fatal(err)
	}
	buf1 := make([]byte, len("BEFORE_SWITCH"))
	if _, err := io.ReadFull(c1, buf1); err != nil {
		t.Fatal(err)
	}
	if blue.ActiveSessionCount() != 1 || green.ActiveSessionCount() != 0 {
		t.Fatalf("expected Blue=1 Green=0, got Blue=%d Green=%d", blue.ActiveSessionCount(), green.ActiveSessionCount())
	}

	// Live zero-downtime switch to Green!
	if err := gw.SwitchSlot("green"); err != nil {
		t.Fatal(err)
	}

	// Simulate tunnel drop on Client 1 -> must RESUME back to Blue, NOT Green!
	cli1.ForceDropTunnels()
	if _, err := c1.Write([]byte("AFTER_SWITCH_RESUME")); err != nil {
		t.Fatal(err)
	}
	buf2 := make([]byte, len("AFTER_SWITCH_RESUME"))
	_ = c1.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c1, buf2); err != nil || !bytes.Equal(buf2, []byte("AFTER_SWITCH_RESUME")) {
		t.Fatalf("client 1 failed after switch+resume: got=%q err=%v", buf2, err)
	}
	if blue.ActiveSessionCount() != 1 || green.ActiveSessionCount() != 0 {
		t.Fatalf("expected Client 1 to stay on Blue after resume, got Blue=%d Green=%d", blue.ActiveSessionCount(), green.ActiveSessionCount())
	}

	// New Client 2 connects -> should land on Green
	cli2 := client.NewClient(client.Config{
		Listen:    "127.0.0.1:0",
		RelayAddr: gw.Addr(),
		AuthToken: "tok-kai",
	})
	if err := cli2.Start(); err != nil {
		t.Fatal(err)
	}
	defer cli2.Stop()

	c2, err := net.DialTimeout("tcp", cli2.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err := c2.Write([]byte("NEW_ON_GREEN")); err != nil {
		t.Fatal(err)
	}
	buf3 := make([]byte, len("NEW_ON_GREEN"))
	if _, err := io.ReadFull(c2, buf3); err != nil {
		t.Fatal(err)
	}
	if blue.ActiveSessionCount() != 1 || green.ActiveSessionCount() != 1 {
		t.Fatalf("expected Blue=1 Green=1, got Blue=%d Green=%d", blue.ActiveSessionCount(), green.ActiveSessionCount())
	}
}

func TestLiveAddAndRemoveSlot(t *testing.T) {
	gw, err := gateway.NewGateway(gateway.Config{
		Listen:     "127.0.0.1:0",
		ActiveSlot: "blue",
		Slots: map[string]string{
			"blue": "127.0.0.1:29433",
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	if err := gw.AddSlot("canary", "127.0.0.1:29439"); err != nil {
		t.Fatalf("AddSlot failed: %v", err)
	}
	snap := gw.Snapshot()
	if len(snap.Slots) != 2 {
		t.Fatalf("expected 2 slots after AddSlot, got %d", len(snap.Slots))
	}

	// Cannot remove active slot
	if err := gw.RemoveSlot("blue"); err == nil {
		t.Fatal("expected RemoveSlot on active slot to fail")
	}

	// Remove inactive slot canary
	if err := gw.RemoveSlot("canary"); err != nil {
		t.Fatalf("RemoveSlot canary failed: %v", err)
	}
	snap = gw.Snapshot()
	if len(snap.Slots) != 1 {
		t.Fatalf("expected 1 slot after RemoveSlot, got %d", len(snap.Slots))
	}
}

func TestTLSEncryptedTunnelWithPinning(t *testing.T) {
	dbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dbLn.Close()
	go func() {
		for {
			c, err := dbLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	blue := relay.NewServer(relay.Config{
		Listen:        "127.0.0.1:0",
		Targets:       map[string]string{"kai": dbLn.Addr().String()},
		Tokens:        map[string][]string{"tok-kai": {"kai"}},
		SessionTTLSec: 30,
	})
	if err := blue.Start(); err != nil {
		t.Fatal(err)
	}
	defer blue.Stop()

	tmp := t.TempDir()
	gw, err := gateway.NewGateway(gateway.Config{
		Listen:     "127.0.0.1:0",
		TLSEnable:  true,
		TLSCert:    filepath.Join(tmp, "gw.crt"),
		TLSKey:     filepath.Join(tmp, "gw.key"),
		ActiveSlot: "blue",
		Slots:      map[string]string{"blue": blue.Addr()},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
	defer gw.Stop()

	snap := gw.Snapshot()
	if !snap.TLSEnabled || len(snap.TLSFingerprint) != 64 {
		t.Fatalf("expected TLS enabled with 64-char sha256 fingerprint, got enabled=%v fp=%q", snap.TLSEnabled, snap.TLSFingerprint)
	}

	// 1. Client with matching SHA-256 pin -> succeeds and survives tunnel drop
	cliGood := client.NewClient(client.Config{
		Listen:       "127.0.0.1:0",
		RelayAddr:    gw.Addr(),
		AuthToken:    "tok-kai",
		TLSEnable:    true,
		TLSPinSHA256: snap.TLSFingerprint,
	})
	if err := cliGood.Start(); err != nil {
		t.Fatal(err)
	}
	defer cliGood.Stop()

	conn, err := net.DialTimeout("tcp", cliGood.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("TLS_SECURE_OK")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("TLS_SECURE_OK"))
	if _, err := io.ReadFull(conn, buf); err != nil || !bytes.Equal(buf, []byte("TLS_SECURE_OK")) {
		t.Fatalf("TLS data mismatch: got=%q err=%v", buf, err)
	}

	// 2. Client with WRONG SHA-256 pin -> must fail handshake (MITM protection)
	cliBad := client.NewClient(client.Config{
		Listen:       "127.0.0.1:0",
		RelayAddr:    gw.Addr(),
		AuthToken:    "tok-kai",
		TLSEnable:    true,
		TLSPinSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	})
	if err := cliBad.Start(); err != nil {
		t.Fatal(err)
	}
	defer cliBad.Stop()

	badConn, err := net.DialTimeout("tcp", cliBad.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer badConn.Close()
	_ = badConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var one [1]byte
	if _, err := badConn.Read(one[:]); err == nil {
		t.Fatal("expected bad TLS fingerprint to be rejected")
	}
}

func TestGatewayUpdateConfig(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "gateway.json")
	gw, err := gateway.NewGateway(gateway.Config{
		Listen:          "127.0.0.1:19433",
		DashboardListen: "127.0.0.1:19436",
		ActiveSlot:      "blue",
		Slots:           map[string]string{"blue": "127.0.0.1:29433"},
	}, cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := gw.UpdateConfig("", "127.0.0.1:19436", "", "", true, true); err == nil {
		t.Fatal("expected empty listen to fail")
	}
	certPath := filepath.Join(tmp, "keeplink.crt")
	keyPath := filepath.Join(tmp, "keeplink.key")
	if err := gw.UpdateConfig("0.0.0.0:19433", "127.0.0.1:19436", certPath, keyPath, false, true); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	snap := gw.Snapshot()
	if snap.Listen != "0.0.0.0:19433" || snap.OpenDashboard || !snap.TLSEnabled || snap.TLSCert != certPath {
		t.Fatalf("unexpected gateway snapshot after UpdateConfig: %+v", snap)
	}
}
