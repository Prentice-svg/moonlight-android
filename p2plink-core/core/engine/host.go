package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"github.com/prentice/p2p-remote-link/core/bridge"
	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/pairing"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

type tailcatInstance struct {
	mode      config.RouteMode
	derpURL   string
	server    *tailcat.Server
	addr      tailcat.Addr
	listeners []net.Listener
	lastErr   string
	ready     bool
}

// HostEngine runs on the home Windows PC (192.168.31.60).
// It exposes Sunshine's 7 ports over BOTH enabled Tailcat routes simultaneously
// (public DERP + self-hosted Chengdu DERP) so external clients can switch routes at will.
type HostEngine struct {
	cfg      config.HostConfig
	store    *pairing.Store
	counters *telemetry.Counters

	mu        sync.RWMutex
	instances map[config.RouteMode]*tailcatInstance
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// NewHostEngine initializes the host engine and loads/creates persistent keys and allowlist.
func NewHostEngine(cfg config.HostConfig) (*HostEngine, error) {
	if err := config.ValidateChannels(cfg.Channels); err != nil {
		return nil, err
	}
	if cfg.LocalTargetIP == "" {
		cfg.LocalTargetIP = "127.0.0.1"
	}
	if cfg.StateDir == "" {
		cfg.StateDir = config.DefaultStateDir()
	}
	store, err := pairing.LoadOrCreateHostStore(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("load host identity: %w", err)
	}
	return &HostEngine{
		cfg:       cfg,
		store:     store,
		counters:  &telemetry.Counters{},
		instances: make(map[config.RouteMode]*tailcatInstance),
	}, nil
}

// Start brings up all configured Tailcat listeners concurrently.
func (h *HostEngine) Start(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	h.cancel = cancel

	var startedAny bool
	var errs []error

	if h.cfg.EnableTailcatPublic {
		if err := h.startTailcatRoute(ctx, config.ModeTailcatPublic, ""); err != nil {
			errs = append(errs, fmt.Errorf("tailcat-public: %w", err))
		} else {
			startedAny = true
		}
	}

	if h.cfg.SelfHostedDERPMapURL != "" {
		if err := h.startTailcatRoute(ctx, config.ModeTailcatSelfHosted, h.cfg.SelfHostedDERPMapURL); err != nil {
			errs = append(errs, fmt.Errorf("tailcat-selfhosted: %w", err))
		} else {
			startedAny = true
		}
	}

	if !startedAny && len(errs) > 0 {
		cancel()
		return errors.Join(errs...)
	}
	h.startHubSyncLoop(ctx)
	return nil
}

func (h *HostEngine) startTailcatRoute(ctx context.Context, mode config.RouteMode, derpURL string) error {
	srv := &tailcat.Server{
		Key:          h.store.NodeKey(),
		PresharedKey: h.store.PSK(),
		DERPMapURL:   derpURL,
		AllowClient:  h.store.AllowPeer,
		Logf: func(format string, args ...any) {
			log.Printf("[tailcat/%s] "+format, append([]any{mode}, args...)...)
		},
	}

	inst := &tailcatInstance{
		mode:    mode,
		derpURL: derpURL,
		server:  srv,
	}

	startupCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	// Reserved port 1 for 5-minute invite pairing redemption.
	bindLn, err := srv.Listen(startupCtx, "tcp", ":"+strconv.Itoa(int(pairing.BindingPort)))
	if err != nil {
		inst.lastErr = err.Error()
		h.mu.Lock()
		h.instances[mode] = inst
		h.mu.Unlock()
		srv.Close()
		return err
	}
	inst.listeners = append(inst.listeners, bindLn)
	h.spawnAcceptLoop(ctx, srv, bindLn, config.ChannelSpec{Name: "pairing", Network: "tcp", Port: pairing.BindingPort})

	// Sunshine 7 data channels.
	for _, ch := range h.cfg.Channels {
		ln, err := srv.Listen(startupCtx, ch.Network, ":"+strconv.Itoa(int(ch.Port)))
		if err != nil {
			inst.lastErr = err.Error()
			for _, l := range inst.listeners {
				l.Close()
			}
			srv.Close()
			h.mu.Lock()
			h.instances[mode] = inst
			h.mu.Unlock()
			return fmt.Errorf("listen %s/%d: %w", ch.Network, ch.Port, err)
		}
		inst.listeners = append(inst.listeners, ln)
		h.spawnAcceptLoop(ctx, srv, ln, ch)
	}

	inst.addr = srv.TailcatAddr()
	inst.ready = true

	h.mu.Lock()
	h.instances[mode] = inst
	h.mu.Unlock()

	log.Printf("[host] route %s ready, addr=%s", mode, maskAddr(string(inst.addr)))
	return nil
}

func (h *HostEngine) spawnAcceptLoop(ctx context.Context, srv *tailcat.Server, ln net.Listener, ch config.ChannelSpec) {
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		sem := make(chan struct{}, 32)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case sem <- struct{}{}:
				h.wg.Add(1)
				go func() {
					defer h.wg.Done()
					defer func() { <-sem }()
					h.handleConnection(ctx, srv, conn, ch)
				}()
			default:
				conn.Close()
			}
		}
	}()
}

func (h *HostEngine) handleConnection(ctx context.Context, srv *tailcat.Server, conn net.Conn, ch config.ChannelSpec) {
	peerKey, ok := srv.PeerKey(conn.RemoteAddr())
	if !ok {
		conn.Close()
		return
	}

	if ch.Port == pairing.BindingPort {
		h.handlePairing(conn, peerKey)
		return
	}

	if !h.store.IsAuthorized(peerKey) {
		conn.Close()
		return
	}

	bridge.ProxyToLocal(ctx, conn, h.cfg.LocalTargetIP, ch, h.counters)
}

func (h *HostEngine) handlePairing(conn net.Conn, peerKey key.NodePublic) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	var req pairing.BindRequest
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(pairing.BindResponse{Status: "error", Message: "invalid request"})
		return
	}

	if err := h.store.RedeemInvite(peerKey, req); err != nil {
		_ = json.NewEncoder(conn).Encode(pairing.BindResponse{Status: "error", Message: err.Error()})
		return
	}

	pubAddr, selfAddr := h.routeAddrs()
	resp := pairing.BindResponse{
		Status:               "ok",
		HostName:             h.cfg.HostName,
		TailcatPublicAddr:    pubAddr,
		TailcatSelfHostAddr:  selfAddr,
		SelfHostedDERPMapURL: h.cfg.SelfHostedDERPMapURL,
		RelayServerHost:      h.cfg.RelayServerHost,
	}
	_ = json.NewEncoder(conn).Encode(resp)
	log.Printf("[host] paired new device %q (%s)", req.DeviceName, peerKey.ShortString())
}

func (h *HostEngine) routeAddrs() (pubAddr, selfAddr string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if inst := h.instances[config.ModeTailcatPublic]; inst != nil && inst.ready {
		pubAddr = string(inst.addr)
	}
	if inst := h.instances[config.ModeTailcatSelfHosted]; inst != nil && inst.ready {
		selfAddr = string(inst.addr)
	}
	return pubAddr, selfAddr
}

// CreateInvite creates a 5-minute pairing invite bundling all ready routes + QR PNG data URL.
func (h *HostEngine) CreateInvite() (pairing.InvitePayload, string, string, error) {
	pubAddr, selfAddr := h.routeAddrs()
	payload, uri, err := h.store.CreateInvite(
		h.HostName(),
		pubAddr,
		selfAddr,
		h.cfg.SelfHostedDERPMapURL,
		h.cfg.RelayServerHost,
	)
	if err != nil {
		return pairing.InvitePayload{}, "", "", err
	}
	qrDataURL, err := pairing.QRCodeDataURL(uri)
	return payload, uri, qrDataURL, err
}

// HostName returns the current host display name.
func (h *HostEngine) HostName() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cfg.HostName
}

// SetHostName updates the host display name live so the next hub heartbeat reflects it immediately.
func (h *HostEngine) SetHostName(name string) {
	h.mu.Lock()
	h.cfg.HostName = name
	h.mu.Unlock()
}

// ListDevices returns all bound devices.
func (h *HostEngine) ListDevices() []pairing.Device {
	return h.store.ListDevices()
}

// RevokeDevice revokes authorization and immediately disconnects the peer from all active routes.
func (h *HostEngine) RevokeDevice(peerKey string) error {
	pub, err := h.store.Revoke(peerKey)
	if err != nil {
		return err
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, inst := range h.instances {
		if inst.server != nil && !pub.IsZero() {
			inst.server.DisconnectClient(pub)
		}
	}
	return nil
}

// Snapshot returns live telemetry for the host UI.
func (h *HostEngine) Snapshot() telemetry.Snapshot {
	txMbps, rxMbps := h.counters.SampleRates()
	h.mu.RLock()
	defer h.mu.RUnlock()

	routes := make([]telemetry.RouteStatus, 0, 3)
	for _, m := range []config.RouteMode{config.ModeTailcatSelfHosted, config.ModeTailcatPublic} {
		inst := h.instances[m]
		rs := telemetry.RouteStatus{
			Mode:  m,
			Label: m.Label(),
		}
		if inst != nil {
			rs.Enabled = true
			rs.Ready = inst.ready
			rs.AddressHint = maskAddr(string(inst.addr))
			rs.Error = inst.lastErr
		}
		routes = append(routes, rs)
	}
	routes = append(routes, telemetry.RouteStatus{
		Mode:        config.ModeRelayDirect,
		Label:       config.ModeRelayDirect.Label(),
		Enabled:     h.cfg.RelayServerHost != "",
		Ready:       h.cfg.RelayServerHost != "",
		AddressHint: h.cfg.RelayServerHost,
	})

	var pathType = telemetry.PathIdle
	var peerEndpoint string
	connected := false
	for _, inst := range h.instances {
		if inst == nil || inst.server == nil {
			continue
		}
		if st := inst.server.Status(); st != nil {
			for _, p := range st.Peer {
				if p.Active {
					connected = true
					if p.CurAddr != "" {
						pathType = telemetry.PathP2PDirect
						peerEndpoint = p.CurAddr
					} else if p.Relay != "" {
						pathType = telemetry.PathDERPRelay
						peerEndpoint = "DERP:" + p.Relay
					}
					break
				}
			}
		}
	}

	return telemetry.Snapshot{
		Role:           "host",
		ActiveMode:     config.ModeTailcatSelfHosted,
		ActiveLabel:    "多线路并行监听中",
		Connected:      connected,
		PathType:       pathType,
		PeerEndpoint:   peerEndpoint,
		TxBytes:        h.counters.TxBytes.Load(),
		RxBytes:        h.counters.RxBytes.Load(),
		TxMbps:         txMbps,
		RxMbps:         rxMbps,
		ActiveFlows:    h.counters.ActiveFlows.Load(),
		DroppedPackets: h.counters.DroppedPackets.Load(),
		UpdatedAt:      time.Now(),
		Routes:         routes,
	}
}

// Stop shuts down all Tailcat listeners cleanly.
func (h *HostEngine) Stop() {
	if h.cancel != nil {
		h.cancel()
	}
	h.mu.Lock()
	for _, inst := range h.instances {
		for _, ln := range inst.listeners {
			ln.Close()
		}
		if inst.server != nil {
			inst.server.Close()
		}
	}
	h.mu.Unlock()
	h.wg.Wait()
}

func maskAddr(addr string) string {
	if len(addr) <= 14 {
		return addr
	}
	return addr[:8] + "..." + addr[len(addr)-6:]
}
