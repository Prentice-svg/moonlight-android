package config

import (
	"path/filepath"
	"testing"
)

func TestValidateChannelsBlocksForbiddenPorts(t *testing.T) {
	if err := ValidateChannels(DefaultSunshineChannels()); err != nil {
		t.Fatalf("default sunshine channels should be valid: %v", err)
	}

	// Must block 47990 (Sunshine Web UI)
	bad := append(DefaultSunshineChannels(), ChannelSpec{Name: "webui", Network: "tcp", Port: 47990})
	if err := ValidateChannels(bad); err == nil {
		t.Fatal("expected port 47990 to be rejected")
	}

	// Must block 7500 (frps Dashboard)
	badDash := []ChannelSpec{{Name: "dash", Network: "tcp", Port: 7500}}
	if err := ValidateChannels(badDash); err == nil {
		t.Fatal("expected port 7500 to be rejected")
	}

	// Must block duplicate channel
	dup := []ChannelSpec{
		{Name: "a", Network: "tcp", Port: 47984},
		{Name: "b", Network: "tcp", Port: 47984},
	}
	if err := ValidateChannels(dup); err == nil {
		t.Fatal("expected duplicate tcp/47984 to be rejected")
	}
}

func TestSaveAndLoadJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.json")
	orig := DefaultClientConfig(dir)
	orig.ActiveMode = ModeTailcatSelfHosted
	orig.RelayServerHost = "47.108.251.233"

	if err := SaveJSON(path, orig); err != nil {
		t.Fatalf("SaveJSON failed: %v", err)
	}
	var loaded ClientConfig
	if err := LoadJSON(path, &loaded); err != nil {
		t.Fatalf("LoadJSON failed: %v", err)
	}
	if loaded.ActiveMode != ModeTailcatSelfHosted || loaded.RelayServerHost != "47.108.251.233" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
}
