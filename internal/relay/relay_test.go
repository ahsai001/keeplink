package relay_test

import (
	"path/filepath"
	"strings"
	"testing"

	"keeplink/internal/relay"
)

func TestLiveTargetAndTokenManagement(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "relay.json")
	srv := relay.NewServer(relay.Config{
		Listen: "127.0.0.1:0",
		Targets: map[string]string{
			"tenant-a": "10.0.0.10:1433",
		},
		Tokens: map[string][]string{
			"tok-a": {"tenant-a"},
		},
	}, cfgPath)

	// 1. Add target tenant-b
	if err := srv.SetTarget("tenant-b", "10.0.0.11:1433"); err != nil {
		t.Fatalf("SetTarget failed: %v", err)
	}

	// 2. Auto-generate token for tenant-b
	genTok, err := srv.SetToken("", []string{"tenant-b"})
	if err != nil {
		t.Fatalf("SetToken auto-gen failed: %v", err)
	}
	if !strings.HasPrefix(genTok, "kl_") || len(genTok) < 20 {
		t.Fatalf("unexpected generated token format: %q", genTok)
	}

	// 3. Reject unknown target in SetToken
	if _, err := srv.SetToken("tok-bad", []string{"nonexistent"}); err == nil {
		t.Fatal("expected SetToken with unknown target to fail")
	}

	// 4. Reject deleting target still referenced by a token
	if err := srv.DeleteTarget("tenant-b"); err == nil {
		t.Fatal("expected DeleteTarget while referenced by token to fail")
	}

	// 5. Delete token then delete target cleanly
	if err := srv.DeleteToken(genTok); err != nil {
		t.Fatalf("DeleteToken failed: %v", err)
	}
	if err := srv.DeleteTarget("tenant-b"); err != nil {
		t.Fatalf("DeleteTarget after token removal failed: %v", err)
	}

	snap := srv.Snapshot()
	if len(snap.Targets) != 1 || len(snap.Tokens) != 1 {
		t.Fatalf("unexpected final counts: targets=%d tokens=%d", len(snap.Targets), len(snap.Tokens))
	}

	// 6. Update general relay config
	if err := srv.UpdateConfig("", "127.0.0.1:19435", "", "", false, false, 120, 1024); err == nil {
		t.Fatal("expected empty listen to fail")
	}
	if err := srv.UpdateConfig("127.0.0.1:29433", "127.0.0.1:19435", "keeplink.crt", "keeplink.key", false, true, 120, 1048576); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	snap = srv.Snapshot()
	if snap.Listen != "127.0.0.1:29433" || snap.SessionTTLSec != 120 || snap.BufferBytes != 1048576 || !snap.TLSEnabled || snap.OpenDashboard {
		t.Fatalf("unexpected relay snapshot after UpdateConfig: %+v", snap)
	}
}
