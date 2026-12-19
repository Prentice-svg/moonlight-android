package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// RouteMode selects which transport path the client uses while keeping local 127.0.0.1 fixed.
type RouteMode string

const (
	ModeTailcatPublic     RouteMode = "tailcat-public"
	ModeTailcatSelfHosted RouteMode = "tailcat-selfhosted"
	ModeRelayDirect       RouteMode = "relay-direct"
)

// AllRouteModes returns the valid client route modes in display order.
func AllRouteModes() []RouteMode {
	return []RouteMode{
		ModeTailcatSelfHosted,
		ModeTailcatPublic,
		ModeRelayDirect,
	}
}

// Valid checks whether a route mode is supported.
func (m RouteMode) Valid() bool {
	return slices.Contains(AllRouteModes(), m)
}

// Label returns a human-readable Chinese label for UI display.
func (m RouteMode) Label() string {
	switch m {
	case ModeTailcatPublic:
		return "Tailcat P2P（公共中继）"
	case ModeTailcatSelfHosted:
		return "Tailcat P2P（自建成都中继）"
	case ModeRelayDirect:
		return "纯自建服务器中转"
	default:
		return string(m)
	}
}

// ChannelSpec describes a single TCP or UDP port forwarded through the bridge.
type ChannelSpec struct {
	Name    string `json:"name"`
	Network string `json:"network"` // "tcp" or "udp"
	Port    uint16 `json:"port"`
}

// ForbiddenPorts are strictly blocked at code level and can never be forwarded.
// 47990 = Sunshine Web Management UI; 7500 = frps Dashboard.
var ForbiddenPorts = []uint16{47990, 7500}

// DefaultSunshineChannels returns the exact 7 Sunshine GameStream ports (excluding 47990).
func DefaultSunshineChannels() []ChannelSpec {
	return []ChannelSpec{
		{Name: "sunshine-https", Network: "tcp", Port: 47984},
		{Name: "sunshine-http", Network: "tcp", Port: 47989},
		{Name: "sunshine-rtsp", Network: "tcp", Port: 48010},
		{Name: "sunshine-video", Network: "udp", Port: 47998},
		{Name: "sunshine-control", Network: "udp", Port: 47999},
		{Name: "sunshine-audio", Network: "udp", Port: 48000},
		{Name: "sunshine-mic", Network: "udp", Port: 48002},
	}
}

// ValidateChannels enforces strict safety rules (including blocking 47990 and 7500).
func ValidateChannels(channels []ChannelSpec) error {
	if len(channels) == 0 {
		return errors.New("at least one channel must be configured")
	}
	seen := make(map[string]struct{}, len(channels))
	for _, ch := range channels {
		if ch.Network != "tcp" && ch.Network != "udp" {
			return fmt.Errorf("invalid network %q for channel %q", ch.Network, ch.Name)
		}
		if ch.Port == 0 || ch.Port == 1 {
			return fmt.Errorf("port %d is reserved", ch.Port)
		}
		if slices.Contains(ForbiddenPorts, ch.Port) {
			return fmt.Errorf("port %d is strictly forbidden from forwarding for security", ch.Port)
		}
		k := fmt.Sprintf("%s/%d", ch.Network, ch.Port)
		if _, dup := seen[k]; dup {
			return fmt.Errorf("duplicate channel %s", k)
		}
		seen[k] = struct{}{}
	}
	return nil
}

// HostConfig stores persistent settings for the home host agent.
type HostConfig struct {
	HostName             string        `json:"host_name"`
	LocalTargetIP        string        `json:"local_target_ip"`         // default "127.0.0.1"
	EnableTailcatPublic  bool          `json:"enable_tailcat_public"`   // Route 1
	SelfHostedDERPMapURL string        `json:"selfhosted_derp_map_url"` // Route 2
	RelayServerHost      string        `json:"relay_server_host"`       // Route 3 (e.g. "47.108.251.233")
	HubURL               string        `json:"hub_url,omitempty"`       // Private pairing hub URL
	HubHostSecret        string        `json:"hub_host_secret,omitempty"`
	UIListenAddr         string        `json:"ui_listen_addr"` // default "127.0.0.1:19876"
	StateDir             string        `json:"state_dir"`
	Channels             []ChannelSpec `json:"channels"`
}

const (
	// DefaultChengduDERPMapURL is the deployed self-hosted Chengdu 200M DERP map URL.
	DefaultChengduDERPMapURL = "https://derp.prentice.top/derp-ba19d57b6cd87307.json"
	// DefaultRelayServerHost is the Aliyun Chengdu 200M server public IP for Route 3.
	DefaultRelayServerHost = "47.108.251.233"
	// DefaultHubURL is the private pairing and status hub on Chengdu server.
	DefaultHubURL = "https://derp.prentice.top/hub"
)

// DefaultHostConfig returns safe defaults for the home Windows host.
func DefaultHostConfig(stateDir string) HostConfig {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "home-sunshine-pc"
	}
	return HostConfig{
		HostName:             hostname,
		LocalTargetIP:        "127.0.0.1",
		EnableTailcatPublic:  true,
		SelfHostedDERPMapURL: DefaultChengduDERPMapURL,
		RelayServerHost:      DefaultRelayServerHost,
		HubURL:               DefaultHubURL,
		UIListenAddr:         "127.0.0.1:19876",
		StateDir:             stateDir,
		Channels:             DefaultSunshineChannels(),
	}
}

// ClientConfig stores persistent settings for the external control client.
type ClientConfig struct {
	DeviceName           string        `json:"device_name"`
	ActiveMode           RouteMode     `json:"active_mode"`
	LocalBindIP          string        `json:"local_bind_ip"`           // default "127.0.0.1"
	TailcatPublicAddr    string        `json:"tailcat_public_addr"`     // Route 1 target addr
	TailcatSelfHostAddr  string        `json:"tailcat_selfhost_addr"`   // Route 2 target addr
	SelfHostedDERPMapURL string        `json:"selfhosted_derp_map_url"` // Route 2 DERP map URL
	RelayServerHost      string        `json:"relay_server_host"`       // Route 3 host (e.g. "47.108.251.233")
	HubURL               string        `json:"hub_url,omitempty"`       // Private pairing hub URL
	PairedHostName       string        `json:"paired_host_name"`
	UIListenAddr         string        `json:"ui_listen_addr"` // default "127.0.0.1:19877"
	StateDir             string        `json:"state_dir"`
	Channels             []ChannelSpec `json:"channels"`
}

// DefaultClientConfig returns safe defaults for the remote client.
func DefaultClientConfig(stateDir string) ClientConfig {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "remote-client"
	}
	return ClientConfig{
		DeviceName:           hostname,
		ActiveMode:           ModeTailcatSelfHosted,
		LocalBindIP:          "127.0.0.1",
		SelfHostedDERPMapURL: DefaultChengduDERPMapURL,
		RelayServerHost:      DefaultRelayServerHost,
		HubURL:               DefaultHubURL,
		UIListenAddr:         "127.0.0.1:19877",
		StateDir:             stateDir,
		Channels:             DefaultSunshineChannels(),
	}
}

// DefaultStateDir returns a user-scoped config directory for p2p-remote-link.
func DefaultStateDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ".p2p-remote-link"
	}
	return filepath.Join(dir, "p2p-remote-link")
}

// SaveJSON writes v atomically as formatted JSON with restricted file permissions.
func SaveJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		// Windows may ignore POSIX chmod bits; ignore error on unsupported OS.
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// LoadJSON reads JSON from path into dst. Returns os.ErrNotExist if missing.
func LoadJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
