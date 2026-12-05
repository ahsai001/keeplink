package client_test

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"keeplink/internal/client"
	"keeplink/internal/relay"
)

func TestTunnelDropAndTransparentResume(t *testing.T) {
	// 1. Mock SQL Server that accepts 1 persistent connection and echoes everything back
	dbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dbLn.Close()

	var dbConnCount atomic.Int32
	go func() {
		for {
			c, err := dbLn.Accept()
			if err != nil {
				return
			}
			dbConnCount.Add(1)
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// 2. Start Relay Server
	rSrv := relay.NewServer(relay.Config{
		Listen:        "127.0.0.1:0",
		AuthToken:     "test-secret",
		Targets:       map[string]string{"kai": dbLn.Addr().String()},
		SessionTTLSec: 30,
		BufferBytes:   1024 * 1024,
	})
	if err := rSrv.Start(); err != nil {
		t.Fatal(err)
	}
	defer rSrv.Stop()

	// 3. Start Client Proxy
	cli := client.NewClient(client.Config{
		Listen:      "127.0.0.1:0",
		RelayAddr:   rSrv.Addr(),
		Target:      "kai",
		AuthToken:   "test-secret",
		BufferBytes: 1024 * 1024,
	})
	if err := cli.Start(); err != nil {
		t.Fatal(err)
	}
	defer cli.Stop()

	// 4. Connect simulated ERP/DB Client client
	appConn, err := net.DialTimeout("tcp", cli.Addr(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer appConn.Close()

	// Send initial payload before drop
	msg1 := []byte("TDS_LOGIN_AND_QUERY_BATCH_1|")
	if _, err := appConn.Write(msg1); err != nil {
		t.Fatal(err)
	}
	got1 := make([]byte, len(msg1))
	if _, err := io.ReadFull(appConn, got1); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(msg1, got1) {
		t.Fatalf("mismatch before drop: got %q want %q", got1, msg1)
	}

	// 5. Abruptly kill the underlying tunnel (simulating Starlink/4G drop)
	dropped := cli.ForceDropTunnels()
	if dropped != 1 {
		t.Fatalf("expected 1 tunnel dropped, got %d", dropped)
	}

	// Immediately write multiple chunks while tunnel is reconnecting
	var expected bytes.Buffer
	for i := 0; i < 20; i++ {
		chunk := []byte(fmt.Sprintf("QUERY_CHUNK_%02d_KEEP_ALIVE_DATA|", i))
		expected.Write(chunk)
		if _, err := appConn.Write(chunk); err != nil {
			t.Fatalf("write chunk %d failed: %v", i, err)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Read back all bytes from ERP/DB Client side
	_ = appConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	got2 := make([]byte, expected.Len())
	if _, err := io.ReadFull(appConn, got2); err != nil {
		t.Fatalf("read after resume failed: %v", err)
	}
	if !bytes.Equal(expected.Bytes(), got2) {
		t.Fatalf("data corruption after resume:\ngot : %q\nwant: %q", got2, expected.Bytes())
	}

	// Verify SQL Server only ever saw 1 persistent connection and client resumed >= 1 time
	if gotDB := dbConnCount.Load(); gotDB != 1 {
		t.Fatalf("expected SQL Server to see 1 persistent connection, got %d", gotDB)
	}
	snap := cli.Snapshot()
	if snap.TotalReconnects < 1 {
		t.Fatalf("expected TotalReconnects >= 1, got %d", snap.TotalReconnects)
	}
}

func TestTokenScopedTargetIsolation(t *testing.T) {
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

	rSrv := relay.NewServer(relay.Config{
		Listen: "127.0.0.1:0",
		Targets: map[string]string{
			"kai": dbLn.Addr().String(),
			"kwn": dbLn.Addr().String(),
		},
		Tokens: map[string][]string{
			"tok-kai": {"kai"},
			"tok-kwn": {"kwn"},
		},
	})
	if err := rSrv.Start(); err != nil {
		t.Fatal(err)
	}
	defer rSrv.Stop()

	// Client with tok-kai trying to guess "kwn" target -> must be rejected
	evilCli := client.NewClient(client.Config{
		Listen:    "127.0.0.1:0",
		RelayAddr: rSrv.Addr(),
		Target:    "kwn",
		AuthToken: "tok-kai",
	})
	if err := evilCli.Start(); err != nil {
		t.Fatal(err)
	}
	defer evilCli.Stop()

	conn1, err := net.DialTimeout("tcp", evilCli.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	_ = conn1.SetReadDeadline(time.Now().Add(2 * time.Second))
	var one [1]byte
	if _, err := conn1.Read(one[:]); err == nil {
		t.Fatal("expected connection to be rejected when guessing another company's target")
	}

	// Client with tok-kai using "default" -> auto-resolves to "kai" without exposing target name
	goodCli := client.NewClient(client.Config{
		Listen:    "127.0.0.1:0",
		RelayAddr: rSrv.Addr(),
		Target:    "default",
		AuthToken: "tok-kai",
	})
	if err := goodCli.Start(); err != nil {
		t.Fatal(err)
	}
	defer goodCli.Stop()

	conn2, err := net.DialTimeout("tcp", goodCli.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	if _, err := conn2.Write([]byte("OK")); err != nil {
		t.Fatal(err)
	}
	var two [2]byte
	if _, err := io.ReadFull(conn2, two[:]); err != nil || string(two[:]) != "OK" {
		t.Fatalf("expected default target auto-resolve to succeed, got %q err=%v", two[:], err)
	}
}

func TestClientLiveUpdateConfig(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "client.json")
	cli := client.NewClient(client.Config{
		Listen:    "127.0.0.1:0",
		RelayAddr: "127.0.0.1:19433",
		AuthToken: "tok-old",
	}, cfgPath)

	// Reject invalid TLS pin
	if err := cli.UpdateConfig("127.0.0.1:19433", "tok-new", "", "not-hex", true); err == nil {
		t.Fatal("expected invalid tls_pin_sha256 to fail")
	}

	// Valid live update
	pin := "e105793f06b609f301e517aa77c328687c02db21f791dab22be64443a68a4de3"
	if err := cli.UpdateConfig("10.20.30.40:19433", "tok-new", "tenant-a", pin, true); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	snap := cli.Snapshot()
	if snap.RelayAddr != "10.20.30.40:19433" || snap.AuthToken != "tok-new" || !snap.TLSEnabled || snap.TLSPinSHA256 != pin {
		t.Fatalf("unexpected snapshot after UpdateConfig: %+v", snap)
	}
}
