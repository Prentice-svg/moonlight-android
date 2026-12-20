package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/pairing"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

// HubHostBrief describes an online/offline host returned by /hub/api/list-hosts.
type HubHostBrief struct {
	HostID   string `json:"host_id"`
	HostName string `json:"host_name"`
	HostOS   string `json:"host_os"`
	Online   bool   `json:"online"`
	HasCode  bool   `json:"has_code"`
}

// PairedHostRecord persists one bound remote host and its dedicated local loopback IP (127.0.0.1, 127.0.0.2, ...).
type PairedHostRecord struct {
	HostID               string           `json:"host_id"`
	HostName             string           `json:"host_name"`
	Alias                string           `json:"alias,omitempty"`
	HostOS               string           `json:"host_os,omitempty"`
	LocalBindIP          string           `json:"local_bind_ip"`
	ActiveMode           config.RouteMode `json:"active_mode"`
	TailcatPublicAddr    string           `json:"tailcat_public_addr,omitempty"`
	TailcatSelfHostAddr  string           `json:"tailcat_selfhost_addr,omitempty"`
	SelfHostedDERPMapURL string           `json:"selfhosted_derp_map_url,omitempty"`
	RelayServerHost      string           `json:"relay_server_host,omitempty"`
}

// MultiHostState is stored in multihost_clients.json inside stateDir.
type MultiHostState struct {
	DeviceName string             `json:"device_name"`
	HubURL     string             `json:"hub_url"`
	Hosts      []PairedHostRecord `json:"hosts"`
}

// HostClientView combines persistent host metadata with live telemetry for the unified GUI.
type HostClientView struct {
	HostID      string             `json:"host_id"`
	HostName    string             `json:"host_name"`
	Alias       string             `json:"alias,omitempty"`
	DisplayName string             `json:"display_name"`
	HostOS      string             `json:"host_os,omitempty"`
	LocalBindIP string             `json:"local_bind_ip"`
	BindWarning string             `json:"bind_warning,omitempty"`
	Snapshot    telemetry.Snapshot `json:"snapshot"`
}

// MultiHostClient manages multiple parallel ClientEngine instances simultaneously,
// assigning each host its own local loopback IP (127.0.0.1, 127.0.0.2, ...)
// so Moonlight shows 3700X and Mac mini M4 side-by-side without certificate collisions.
// When skipPrimaryLoopback is true (e.g. bidirectional host+client machine running local
// Apollo/Sunshine on 47989), newly bound remote hosts start at 127.0.0.2 to avoid collisions.
type MultiHostClient struct {
	mu                  sync.RWMutex
	stateDir            string
	path                string
	skipPrimaryLoopback bool
	state               MultiHostState
	engines             map[string]*ClientEngine
	warnings            map[string]string
	ctx                 context.Context
	cancel              context.CancelFunc
}

// SetSkipPrimaryLoopback tells the allocator to start remote hosts at 127.0.0.2
// and immediately migrates any existing remote host occupying 127.0.0.1 to 127.0.0.2+
// so local Apollo/Sunshine on 127.0.0.1 is never hijacked by an outgoing client tunnel.
func (m *MultiHostClient) SetSkipPrimaryLoopback(skip bool) {
	m.mu.Lock()
	m.skipPrimaryLoopback = skip
	var toRestart []PairedHostRecord
	if skip {
		for i := range m.state.Hosts {
			if m.state.Hosts[i].LocalBindIP == "127.0.0.1" {
				// Pick lowest free 127.0.0.X starting at 2
				m.state.Hosts[i].LocalBindIP = ""
				m.state.Hosts[i].LocalBindIP = m.allocateLoopbackIPLocked(m.state.Hosts[i].HostID)
				toRestart = append(toRestart, m.state.Hosts[i])
			}
		}
		if len(toRestart) > 0 {
			_ = config.SaveJSON(m.path, m.state)
		}
	}
	started := m.ctx != nil
	m.mu.Unlock()

	if started {
		for _, rec := range toRestart {
			m.startOneHost(rec)
		}
	}
}

// NewMultiHostClient loads multihost_clients.json (auto-migrating legacy client_config.json if present).
func NewMultiHostClient(stateDir, hubURL string) (*MultiHostClient, error) {
	if stateDir == "" {
		stateDir = config.DefaultStateDir()
	}
	if hubURL == "" {
		hubURL = config.DefaultHubURL
	}
	path := filepath.Join(stateDir, "multihost_clients.json")
	var st MultiHostState
	if err := config.LoadJSON(path, &st); err != nil {
		// Auto-migrate legacy single-host client_config.json if present so existing 3700X keeps working seamlessly.
		def := config.DefaultClientConfig(stateDir)
		st = MultiHostState{
			DeviceName: def.DeviceName,
			HubURL:     hubURL,
		}
		var legacy config.ClientConfig
		if lerr := config.LoadJSON(filepath.Join(stateDir, "client_config.json"), &legacy); lerr == nil {
			if legacy.DeviceName != "" {
				st.DeviceName = legacy.DeviceName
			}
			if legacy.TailcatPublicAddr != "" || legacy.TailcatSelfHostAddr != "" {
				name := legacy.PairedHostName
				if name == "" {
					name = "3700X"
				}
				bindIP := legacy.LocalBindIP
				if bindIP == "" {
					bindIP = "127.0.0.1"
				}
				st.Hosts = append(st.Hosts, PairedHostRecord{
					HostID:               name,
					HostName:             name,
					LocalBindIP:          bindIP,
					ActiveMode:           legacy.ActiveMode,
					TailcatPublicAddr:    legacy.TailcatPublicAddr,
					TailcatSelfHostAddr:  legacy.TailcatSelfHostAddr,
					SelfHostedDERPMapURL: legacy.SelfHostedDERPMapURL,
					RelayServerHost:      legacy.RelayServerHost,
				})
			}
		}
		_ = config.SaveJSON(path, st)
	}
	if st.HubURL == "" {
		st.HubURL = hubURL
	}
	return &MultiHostClient{
		stateDir: stateDir,
		path:     path,
		state:    st,
		engines:  make(map[string]*ClientEngine),
		warnings: make(map[string]string),
	}, nil
}

// Start launches all saved host tunnels in parallel.
func (m *MultiHostClient) Start(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	m.ctx = ctx
	m.cancel = cancel

	m.mu.Lock()
	// Repair any empty LocalBindIP from prior migration before starting.
	repaired := false
	for i := range m.state.Hosts {
		if m.state.Hosts[i].LocalBindIP == "" || (m.skipPrimaryLoopback && m.state.Hosts[i].LocalBindIP == "127.0.0.1") {
			m.state.Hosts[i].LocalBindIP = ""
			m.state.Hosts[i].LocalBindIP = m.allocateLoopbackIPLocked(m.state.Hosts[i].HostID)
			repaired = true
		}
	}
	if repaired {
		_ = config.SaveJSON(m.path, m.state)
	}
	hosts := append([]PairedHostRecord(nil), m.state.Hosts...)
	m.mu.Unlock()

	for _, rec := range hosts {
		m.startOneHost(rec)
	}
	return nil
}

func (m *MultiHostClient) startOneHost(rec PairedHostRecord) {
	cfg := config.ClientConfig{
		DeviceName:           m.state.DeviceName,
		ActiveMode:           rec.ActiveMode,
		LocalBindIP:          rec.LocalBindIP,
		TailcatPublicAddr:    rec.TailcatPublicAddr,
		TailcatSelfHostAddr:  rec.TailcatSelfHostAddr,
		SelfHostedDERPMapURL: rec.SelfHostedDERPMapURL,
		RelayServerHost:      rec.RelayServerHost,
		HubURL:               m.state.HubURL,
		PairedHostName:       rec.HostName,
		StateDir:             m.stateDir,
		Channels:             config.DefaultSunshineChannels(),
	}
	eng, err := NewClientEngine(cfg)
	if err != nil {
		m.mu.Lock()
		m.warnings[rec.HostID] = err.Error()
		m.mu.Unlock()
		return
	}
	// Prevent NewClientEngine's internal saves from overwriting legacy single-host path unexpectedly.
	eng.cfgPath = filepath.Join(m.stateDir, "host_client_"+sanitizeID(rec.HostID)+".json")

	if err := eng.Start(m.ctx); err != nil {
		msg := fmt.Sprintf("绑定本地地址 %s 失败: %v（macOS 请执行 sudo ifconfig lo0 alias %s）", rec.LocalBindIP, err, rec.LocalBindIP)
		log.Printf("[multihost] %s: %s", rec.HostID, msg)
		m.mu.Lock()
		m.warnings[rec.HostID] = msg
		m.mu.Unlock()
		return
	}

	m.mu.Lock()
	if old := m.engines[rec.HostID]; old != nil {
		old.Stop()
	}
	m.engines[rec.HostID] = eng
	delete(m.warnings, rec.HostID)
	m.mu.Unlock()
}

// allocateLoopbackIP assigns the lowest unused 127.0.0.X (starting at 127.0.0.2 when
// local Apollo/Sunshine occupies 127.0.0.1, or 127.0.0.1 on pure client devices).
func (m *MultiHostClient) allocateLoopbackIPLocked(hostID string) string {
	used := make(map[string]bool)
	for _, h := range m.state.Hosts {
		if h.HostID == hostID && h.LocalBindIP != "" {
			return h.LocalBindIP
		}
		if h.LocalBindIP != "" {
			used[h.LocalBindIP] = true
		}
	}
	startOctet := 1
	if m.skipPrimaryLoopback {
		startOctet = 2
	}
	for i := startOctet; i <= 250; i++ {
		ip := fmt.Sprintf("127.0.0.%d", i)
		if !used[ip] {
			return ip
		}
	}
	return "127.0.0.2"
}

// ListHubHosts queries the private hub for all online/offline hosts using the master password.
func (m *MultiHostClient) ListHubHosts(ctx context.Context, password string) ([]HubHostBrief, error) {
	raw, _ := json.Marshal(map[string]string{"password": password})
	endpoint := strings.TrimRight(m.state.HubURL, "/") + "/api/list-hosts"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接私有门户失败: %w", err)
	}
	defer resp.Body.Close()

	var res struct {
		Hosts []HubHostBrief `json:"hosts"`
		Error string         `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&res)
	if resp.StatusCode != http.StatusOK {
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		return nil, fmt.Errorf("门户返回错误 HTTP %d", resp.StatusCode)
	}
	return res.Hosts, nil
}

// PairByShortCode redeems any host's 6-digit code from the hub and adds/updates that host.
func (m *MultiHostClient) PairByShortCode(ctx context.Context, code string) (PairedHostRecord, error) {
	raw, _ := json.Marshal(map[string]string{"code": code})
	return m.pairViaHubEndpoint(ctx, "/api/redeem-code", raw)
}

// PairByMasterPassword redeems a specific host (or the first online host if hostID=="") via master password.
func (m *MultiHostClient) PairByMasterPassword(ctx context.Context, password, hostID string) (PairedHostRecord, error) {
	raw, _ := json.Marshal(map[string]string{"password": password, "host_id": hostID})
	return m.pairViaHubEndpoint(ctx, "/api/quick-pair", raw)
}

func (m *MultiHostClient) pairViaHubEndpoint(ctx context.Context, apiPath string, body []byte) (PairedHostRecord, error) {
	endpoint := strings.TrimRight(m.state.HubURL, "/") + apiPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return PairedHostRecord{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return PairedHostRecord{}, fmt.Errorf("连接私有门户失败: %w", err)
	}
	defer resp.Body.Close()

	var out struct {
		URI      string `json:"uri"`
		HostID   string `json:"host_id"`
		HostName string `json:"host_name"`
		HostOS   string `json:"host_os"`
		Error    string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		if out.Error != "" {
			return PairedHostRecord{}, errors.New(out.Error)
		}
		return PairedHostRecord{}, fmt.Errorf("门户返回 HTTP %d", resp.StatusCode)
	}
	rec, err := m.PairByInviteURI(ctx, out.URI)
	if err == nil && out.HostOS != "" {
		m.mu.Lock()
		for i := range m.state.Hosts {
			if m.state.Hosts[i].HostID == rec.HostID {
				m.state.Hosts[i].HostOS = out.HostOS
				rec.HostOS = out.HostOS
			}
		}
		_ = config.SaveJSON(m.path, m.state)
		m.mu.Unlock()
	}
	return rec, err
}

// PairByInviteURI performs the WireGuard pairing handshake with the target host,
// assigns a dedicated loopback IP, persists it, and immediately starts forwarding.
// If a 6-digit numeric short code is supplied instead of a p2plink:// URI, it automatically
// delegates to PairByShortCode so QR/manual inputs work uniformly.
func (m *MultiHostClient) PairByInviteURI(ctx context.Context, uri string) (PairedHostRecord, error) {
	trimmed := strings.TrimSpace(uri)
	if shortCode := pairing.ExtractShortCode(trimmed); shortCode != "" {
		return m.PairByShortCode(ctx, shortCode)
	}
	decodedPayload, _ := pairing.DecodeInvite(trimmed)

	tmpCfg := config.DefaultClientConfig(m.stateDir)
	tmpCfg.DeviceName = m.state.DeviceName
	tmpCfg.HubURL = m.state.HubURL
	tmpEng, err := NewClientEngine(tmpCfg)
	if err != nil {
		return PairedHostRecord{}, err
	}
	tmpEng.cfgPath = filepath.Join(m.stateDir, ".tmp_pair_ignore.json")
	pairedCfg, err := tmpEng.PairWithInvite(ctx, trimmed)
	tmpEng.Stop()
	if err != nil {
		return PairedHostRecord{}, err
	}

	hostID := pairedCfg.PairedHostName
	if hostID == "" {
		hostID = "host"
	}

	m.mu.Lock()
	bindIP := m.allocateLoopbackIPLocked(hostID)
	rec := PairedHostRecord{
		HostID:               hostID,
		HostName:             hostID,
		HostOS:               decodedPayload.HostOS,
		LocalBindIP:          bindIP,
		ActiveMode:           pairedCfg.ActiveMode,
		TailcatPublicAddr:    pairedCfg.TailcatPublicAddr,
		TailcatSelfHostAddr:  pairedCfg.TailcatSelfHostAddr,
		SelfHostedDERPMapURL: pairedCfg.SelfHostedDERPMapURL,
		RelayServerHost:      pairedCfg.RelayServerHost,
	}
	replaced := false
	for i := range m.state.Hosts {
		if m.state.Hosts[i].HostID == hostID {
			rec.Alias = m.state.Hosts[i].Alias
			rec.HostOS = m.state.Hosts[i].HostOS
			m.state.Hosts[i] = rec
			replaced = true
			break
		}
	}
	if !replaced {
		m.state.Hosts = append(m.state.Hosts, rec)
	}
	_ = config.SaveJSON(m.path, m.state)
	m.mu.Unlock()

	m.startOneHost(rec)
	return rec, nil
}

// SwitchRoute switches a specific host's active transport mode.
func (m *MultiHostClient) SwitchRoute(hostID string, mode config.RouteMode) error {
	m.mu.Lock()
	eng := m.engines[hostID]
	for i := range m.state.Hosts {
		if m.state.Hosts[i].HostID == hostID {
			m.state.Hosts[i].ActiveMode = mode
		}
	}
	_ = config.SaveJSON(m.path, m.state)
	m.mu.Unlock()

	if eng == nil {
		return fmt.Errorf("主机 %s 未运行", hostID)
	}
	return eng.SwitchRoute(mode)
}

// RenameHost sets a friendly user-defined alias for a bound remote host (e.g. "客厅游戏机").
func (m *MultiHostClient) RenameHost(hostID, alias string) error {
	alias = strings.TrimSpace(alias)
	if len([]rune(alias)) > 40 {
		alias = string([]rune(alias)[:40])
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.state.Hosts {
		if m.state.Hosts[i].HostID == hostID {
			m.state.Hosts[i].Alias = alias
			return config.SaveJSON(m.path, m.state)
		}
	}
	return fmt.Errorf("未找到主机 %s", hostID)
}

// RemoveHost stops and deletes a paired host entry.
func (m *MultiHostClient) RemoveHost(hostID string) {
	m.mu.Lock()
	if eng := m.engines[hostID]; eng != nil {
		eng.Stop()
		delete(m.engines, hostID)
	}
	delete(m.warnings, hostID)
	kept := m.state.Hosts[:0]
	for _, h := range m.state.Hosts {
		if h.HostID != hostID {
			kept = append(kept, h)
		}
	}
	m.state.Hosts = kept
	_ = config.SaveJSON(m.path, m.state)
	m.mu.Unlock()
}

// Views returns live status for all paired hosts sorted by loopback IP.
func (m *MultiHostClient) Views() []HostClientView {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]HostClientView, 0, len(m.state.Hosts))
	for _, rec := range m.state.Hosts {
		display := rec.Alias
		if display == "" {
			display = rec.HostName
		}
		v := HostClientView{
			HostID:      rec.HostID,
			HostName:    rec.HostName,
			Alias:       rec.Alias,
			DisplayName: display,
			HostOS:      rec.HostOS,
			LocalBindIP: rec.LocalBindIP,
			BindWarning: m.warnings[rec.HostID],
		}
		if eng := m.engines[rec.HostID]; eng != nil {
			v.Snapshot = eng.Snapshot()
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].LocalBindIP < out[j].LocalBindIP
	})
	return out
}

// HubURL returns the configured private hub URL.
func (m *MultiHostClient) HubURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state.HubURL
}

// Stop shuts down all host tunnels cleanly.
func (m *MultiHostClient) Stop() {
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	for id, eng := range m.engines {
		eng.Stop()
		delete(m.engines, id)
	}
	m.mu.Unlock()
}

// RegisterHostWithHub lets a host GUI wizard obtain hub_secret & DERP config using only the master password.
func RegisterHostWithHub(ctx context.Context, hubURL, password, hostName string) (hubSecret, derpMapURL, relayHost string, err error) {
	if hubURL == "" {
		hubURL = config.DefaultHubURL
	}
	raw, _ := json.Marshal(map[string]string{
		"password":  password,
		"host_name": hostName,
	})
	endpoint := strings.TrimRight(hubURL, "/") + "/api/register-host"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("连接私有门户失败: %w", err)
	}
	defer resp.Body.Close()

	var res struct {
		HubSecret            string `json:"hub_secret"`
		SelfHostedDERPMapURL string `json:"selfhosted_derp_map_url"`
		RelayServerHost      string `json:"relay_server_host"`
		Error                string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&res)
	if resp.StatusCode != http.StatusOK {
		if res.Error != "" {
			return "", "", "", errors.New(res.Error)
		}
		return "", "", "", fmt.Errorf("门户返回错误 HTTP %d", resp.StatusCode)
	}
	return res.HubSecret, res.SelfHostedDERPMapURL, res.RelayServerHost, nil
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
