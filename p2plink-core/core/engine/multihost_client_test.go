package engine

import "testing"

func TestMultiHostLoopbackAllocation(t *testing.T) {
	dir := t.TempDir()
	mc, err := NewMultiHostClient(dir, "https://derp.prentice.top/hub")
	if err != nil {
		t.Fatal(err)
	}

	// Pure client starts at 127.0.0.1
	ip1 := mc.allocateLoopbackIPLocked("3700X")
	if ip1 != "127.0.0.1" {
		t.Fatalf("expected 127.0.0.1 for pure client, got %s", ip1)
	}
	mc.state.Hosts = append(mc.state.Hosts, PairedHostRecord{HostID: "3700X", LocalBindIP: ip1})

	ip2 := mc.allocateLoopbackIPLocked("Mac-mini-M4")
	if ip2 != "127.0.0.2" {
		t.Fatalf("expected 127.0.0.2 for second host, got %s", ip2)
	}

	// Bidirectional host+client skips 127.0.0.1 to avoid local Apollo/Sunshine conflict
	dir2 := t.TempDir()
	bi, err := NewMultiHostClient(dir2, "https://derp.prentice.top/hub")
	if err != nil {
		t.Fatal(err)
	}
	bi.SetSkipPrimaryLoopback(true)
	biIP := bi.allocateLoopbackIPLocked("Mac-mini-M4")
	if biIP != "127.0.0.2" {
		t.Fatalf("expected 127.0.0.2 on bidirectional host+client, got %s", biIP)
	}
}

func TestMultiHostRename(t *testing.T) {
	dir := t.TempDir()
	mc, err := NewMultiHostClient(dir, "https://derp.prentice.top/hub")
	if err != nil {
		t.Fatal(err)
	}
	mc.state.Hosts = append(mc.state.Hosts, PairedHostRecord{
		HostID:      "3700X",
		HostName:    "3700X",
		HostOS:      "windows/amd64",
		LocalBindIP: "127.0.0.2",
	})

	if err := mc.RenameHost("3700X", "家里主力机"); err != nil {
		t.Fatalf("RenameHost failed: %v", err)
	}
	views := mc.Views()
	if len(views) != 1 || views[0].DisplayName != "家里主力机" || views[0].Alias != "家里主力机" {
		t.Fatalf("unexpected views after rename: %+v", views)
	}

	// Verify persistence across reload
	reloaded, err := NewMultiHostClient(dir, "https://derp.prentice.top/hub")
	if err != nil {
		t.Fatal(err)
	}
	rViews := reloaded.Views()
	if len(rViews) != 1 || rViews[0].DisplayName != "家里主力机" || rViews[0].HostOS != "windows/amd64" {
		t.Fatalf("unexpected reloaded views: %+v", rViews)
	}

	// Clearing alias falls back to HostName
	if err := reloaded.RenameHost("3700X", ""); err != nil {
		t.Fatalf("clear alias failed: %v", err)
	}
	cViews := reloaded.Views()
	if cViews[0].DisplayName != "3700X" || cViews[0].Alias != "" {
		t.Fatalf("expected fallback to HostName, got: %+v", cViews)
	}
}
