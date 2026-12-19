package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/tailscale/tailcat"

	"github.com/prentice/p2p-remote-link/core/bridge"
	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/pairing"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

// ClientEngine runs on external Windows / macOS / Android devices.
// It keeps local 127.0.0.1 Sunshine ports bound permanently and hot-swaps among the 3 routes.
type ClientEngine struct {
	mu        sync.RWMutex
	cfg       config.ClientConfig
	cfgPath   string
	identity  pairing.ClientIdentity
	counters  *telemetry.Counters
	forwarder *bridge.LocalForwarder

	activeMode   config.RouteMode
	tcClient     *tailcat.Client
	connected    bool
	pathType     telemetry.PathType
	peerEndpoint string
	latencyMs    float64
	lastErr      string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewClientEngine initializes the client engine and loads persistent keys & config.
func NewClientEngine(cfg config.ClientConfig) (*ClientEngine, error) {
	if err := config.ValidateChannels(cfg.Channels); err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		cfg.StateDir = config.DefaultStateDir()
	}
	if cfg.LocalBindIP == "" {
		cfg.LocalBindIP = "127.0.0.1"
	}
	if !cfg.ActiveMode.Valid() {
		cfg.ActiveMode = config.ModeTailcatPublic
	}

	id, err := pairing.LoadOrCreateClientIdentity(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("load client identity: %w", err)
	}

	counters := &telemetry.Counters{}
	fwd, err := bridge.NewLocalForwarder(cfg.LocalBindIP, cfg.Channels, counters)
	if err != nil {
		return nil, err
	}

	return &ClientEngine{
		cfg:        cfg,
		cfgPath:    filepath.Join(cfg.StateDir, "client_config.json"),
		identity:   id,
		counters:   counters,
		forwarder:  fwd,
		activeMode: cfg.ActiveMode,
		pathType:   telemetry.PathIdle,
	}, nil
}

// Start binds local 127.0.0.1 ports and activates the configured route if ready.
func (c *ClientEngine) Start(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	c.ctx = ctx
	c.cancel = cancel

	if err := c.forwarder.Start(ctx); err != nil {
		cancel()
		return err
	}

	// Best-effort activate saved route (client may not be paired yet).
	if err := c.SwitchRoute(c.cfg.ActiveMode); err != nil {
		log.Printf("[client] initial route %s not active yet: %v", c.cfg.ActiveMode, err)
	}

	// Periodic telemetry & RTT probe loop.
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.probeTelemetry(ctx)
			}
		}
	}()

	return nil
}

// PairWithInvite redeems a 5-minute p2plink://invite/... string from the host,
// saves all 3 route addresses, and switches to the best available route.
func (c *ClientEngine) PairWithInvite(ctx context.Context, inviteURI string) (config.ClientConfig, error) {
	payload, err := pairing.DecodeInvite(inviteURI)
	if err != nil {
		return config.ClientConfig{}, err
	}

	// Pick a Tailcat address to execute the BindingPort handshake (prefer self-hosted if present).
	var pairAddr, derpURL string
	var preferredMode config.RouteMode
	if payload.TailcatSelfHostAddr != "" {
		pairAddr = payload.TailcatSelfHostAddr
		derpURL = payload.SelfHostedDERPMapURL
		preferredMode = config.ModeTailcatSelfHosted
	} else if payload.TailcatPublicAddr != "" {
		pairAddr = payload.TailcatPublicAddr
		preferredMode = config.ModeTailcatPublic
	}

	if pairAddr != "" {
		tc := &tailcat.Client{
			Server:     tailcat.Addr(pairAddr),
			Key:        c.identity.Key,
			DERPMapURL: derpURL,
		}
		defer tc.Close()

		pairCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()

		conn, err := tc.DialTCPPort(pairCtx, pairing.BindingPort)
		if err != nil {
			return config.ClientConfig{}, fmt.Errorf("connect host for pairing: %w", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

		c.mu.RLock()
		devName := c.cfg.DeviceName
		c.mu.RUnlock()

		if err := json.NewEncoder(conn).Encode(pairing.BindRequest{
			Token:      payload.Token,
			DeviceName: devName,
		}); err != nil {
			return config.ClientConfig{}, fmt.Errorf("send bind request: %w", err)
		}

		var resp pairing.BindResponse
		if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&resp); err != nil {
			return config.ClientConfig{}, fmt.Errorf("read bind response: %w", err)
		}
		if resp.Status != "ok" {
			return config.ClientConfig{}, fmt.Errorf("host rejected pairing: %s", resp.Message)
		}

		c.mu.Lock()
		c.cfg.PairedHostName = resp.HostName
		c.cfg.TailcatPublicAddr = resp.TailcatPublicAddr
		c.cfg.TailcatSelfHostAddr = resp.TailcatSelfHostAddr
		c.cfg.SelfHostedDERPMapURL = resp.SelfHostedDERPMapURL
		if resp.RelayServerHost != "" {
			c.cfg.RelayServerHost = resp.RelayServerHost
		}
		c.cfg.ActiveMode = preferredMode
		cfgCopy := c.cfg
		c.mu.Unlock()

		_ = config.SaveJSON(c.cfgPath, cfgCopy)
		if err := c.SwitchRoute(preferredMode); err != nil {
			return cfgCopy, err
		}
		return cfgCopy, nil
	}

	// Relay-only invite fallback.
	c.mu.Lock()
	c.cfg.PairedHostName = payload.HostName
	c.cfg.RelayServerHost = payload.RelayServerHost
	c.cfg.ActiveMode = config.ModeRelayDirect
	cfgCopy := c.cfg
	c.mu.Unlock()
	_ = config.SaveJSON(c.cfgPath, cfgCopy)
	if err := c.SwitchRoute(config.ModeRelayDirect); err != nil {
		return cfgCopy, err
	}
	return cfgCopy, nil
}

// SwitchRoute hot-swaps the active transport route without closing local 127.0.0.1 listeners.
func (c *ClientEngine) SwitchRoute(mode config.RouteMode) error {
	if !mode.Valid() {
		return fmt.Errorf("unsupported route mode: %s", mode)
	}

	c.mu.Lock()
	oldTC := c.tcClient
	c.tcClient = nil
	c.activeMode = mode
	c.cfg.ActiveMode = mode
	c.connected = false
	c.pathType = telemetry.PathConnecting
	c.peerEndpoint = ""
	c.latencyMs = 0
	c.lastErr = ""
	cfgSnap := c.cfg
	c.mu.Unlock()

	if oldTC != nil {
		oldTC.Close()
	}

	switch mode {
	case config.ModeRelayDirect:
		if cfgSnap.RelayServerHost == "" {
			c.setError("未配置自建中转服务器地址")
			return errors.New("relay_server_host is empty")
		}
		c.forwarder.SetDialer(&bridge.DirectServerDialer{Host: cfgSnap.RelayServerHost})
		c.mu.Lock()
		c.connected = true
		c.pathType = telemetry.PathSelfHostedRelay
		c.peerEndpoint = cfgSnap.RelayServerHost
		c.mu.Unlock()
		_ = config.SaveJSON(c.cfgPath, cfgSnap)
		return nil

	case config.ModeTailcatPublic, config.ModeTailcatSelfHosted:
		var targetAddr, derpURL string
		if mode == config.ModeTailcatPublic {
			targetAddr = cfgSnap.TailcatPublicAddr
		} else {
			targetAddr = cfgSnap.TailcatSelfHostAddr
			derpURL = cfgSnap.SelfHostedDERPMapURL
		}
		if targetAddr == "" {
			msg := fmt.Sprintf("线路 %s 尚未绑定主机地址，请先扫码/粘贴邀请码配对", mode.Label())
			c.setError(msg)
			return errors.New(msg)
		}

		tc := &tailcat.Client{
			Server:     tailcat.Addr(targetAddr),
			Key:        c.identity.Key,
			DERPMapURL: derpURL,
			Logf: func(format string, args ...any) {
				log.Printf("[tailcat-client/%s] "+format, append([]any{mode}, args...)...)
			},
		}

		c.forwarder.SetDialer(&bridge.TailcatDialer{
			Client:    tc,
			RouteMode: mode,
		})

		c.mu.Lock()
		c.tcClient = tc
		c.mu.Unlock()
		_ = config.SaveJSON(c.cfgPath, cfgSnap)

		// Trigger async initial handshake & ping so UI updates promptly.
		go c.probeTelemetry(c.ctx)
		return nil
	}

	return nil
}

func (c *ClientEngine) setError(msg string) {
	c.mu.Lock()
	c.connected = false
	c.pathType = telemetry.PathError
	c.lastErr = msg
	c.mu.Unlock()
}

func (c *ClientEngine) probeTelemetry(parentCtx context.Context) {
	if parentCtx == nil {
		return
	}
	c.mu.RLock()
	mode := c.activeMode
	tc := c.tcClient
	relayHost := c.cfg.RelayServerHost
	c.mu.RUnlock()

	probeCtx, cancel := context.WithTimeout(parentCtx, 4*time.Second)
	defer cancel()

	if mode == config.ModeRelayDirect {
		if relayHost == "" {
			return
		}
		start := time.Now()
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, err := d.DialContext(probeCtx, "tcp", net.JoinHostPort(relayHost, "47989"))
		if err != nil {
			c.setError("无法连接自建中转服务器: " + err.Error())
			return
		}
		conn.Close()
		rtt := float64(time.Since(start).Microseconds()) / 1000.0
		c.mu.Lock()
		c.connected = true
		c.pathType = telemetry.PathSelfHostedRelay
		c.peerEndpoint = relayHost + " (frp 中转)"
		c.latencyMs = rtt
		c.lastErr = ""
		c.mu.Unlock()
		return
	}

	if tc == nil {
		return
	}

	// Prefer DiscoPing: triggers NAT traversal & reports real P2P direct endpoint vs DERP relay.
	if dres, derr := tc.DiscoPing(probeCtx); derr == nil && dres != nil {
		pathType := telemetry.PathDERPRelay
		endpoint := "DERP Relay"
		if dres.Endpoint != "" {
			pathType = telemetry.PathP2PDirect
			endpoint = dres.Endpoint
		} else if dres.DERPRegionCode != "" {
			endpoint = fmt.Sprintf("DERP #%d (%s)", dres.DERPRegionID, dres.DERPRegionCode)
		} else if reg := tc.DERPRegion(); reg != nil {
			endpoint = fmt.Sprintf("DERP #%d (%s)", reg.RegionID, reg.RegionName)
		}

		c.mu.Lock()
		c.connected = true
		c.pathType = pathType
		c.peerEndpoint = endpoint
		c.latencyMs = dres.LatencySeconds * 1000.0
		c.lastErr = ""
		c.mu.Unlock()
		return
	}

	res, err := tc.Ping(probeCtx)
	if err != nil {
		c.setError("Tailcat 连接中/不可达: " + err.Error())
		return
	}

	pathType := telemetry.PathDERPRelay
	endpoint := "DERP Relay"
	if reg := tc.DERPRegion(); reg != nil {
		endpoint = fmt.Sprintf("DERP #%d (%s)", reg.RegionID, reg.RegionName)
	}

	c.mu.Lock()
	c.connected = true
	c.pathType = pathType
	c.peerEndpoint = endpoint
	c.latencyMs = float64(res.Latency.Microseconds()) / 1000.0
	c.lastErr = ""
	c.mu.Unlock()
}

// Config returns a copy of current client configuration.
func (c *ClientEngine) Config() config.ClientConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfg
}

// Snapshot returns live telemetry for the client UI.
func (c *ClientEngine) Snapshot() telemetry.Snapshot {
	txMbps, rxMbps := c.counters.SampleRates()
	c.mu.RLock()
	defer c.mu.RUnlock()

	routes := []telemetry.RouteStatus{
		{
			Mode:        config.ModeTailcatSelfHosted,
			Label:       config.ModeTailcatSelfHosted.Label(),
			Enabled:     c.cfg.TailcatSelfHostAddr != "",
			Ready:       c.cfg.TailcatSelfHostAddr != "",
			AddressHint: maskAddr(c.cfg.TailcatSelfHostAddr),
		},
		{
			Mode:        config.ModeTailcatPublic,
			Label:       config.ModeTailcatPublic.Label(),
			Enabled:     c.cfg.TailcatPublicAddr != "",
			Ready:       c.cfg.TailcatPublicAddr != "",
			AddressHint: maskAddr(c.cfg.TailcatPublicAddr),
		},
		{
			Mode:        config.ModeRelayDirect,
			Label:       config.ModeRelayDirect.Label(),
			Enabled:     c.cfg.RelayServerHost != "",
			Ready:       c.cfg.RelayServerHost != "",
			AddressHint: c.cfg.RelayServerHost,
		},
	}

	return telemetry.Snapshot{
		Role:           "client",
		ActiveMode:     c.activeMode,
		ActiveLabel:    c.activeMode.Label(),
		Connected:      c.connected,
		PathType:       c.pathType,
		PeerEndpoint:   c.peerEndpoint,
		LatencyMs:      c.latencyMs,
		TxBytes:        c.counters.TxBytes.Load(),
		RxBytes:        c.counters.RxBytes.Load(),
		TxMbps:         txMbps,
		RxMbps:         rxMbps,
		ActiveFlows:    c.counters.ActiveFlows.Load(),
		DroppedPackets: c.counters.DroppedPackets.Load(),
		LastError:      c.lastErr,
		UpdatedAt:      time.Now(),
		Routes:         routes,
	}
}

// Stop tears down local listeners and the active Tailcat client.
func (c *ClientEngine) Stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.forwarder.Stop()
	c.mu.Lock()
	if c.tcClient != nil {
		c.tcClient.Close()
		c.tcClient = nil
	}
	c.mu.Unlock()
	c.wg.Wait()
}
