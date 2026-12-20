// Package mobile exposes a gomobile-compatible API for building Android (.aar) clients
// that embed the full Multi-Host P2P engine + local dark Web UI directly inside Moonlight Android.
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/engine"
	"github.com/prentice/p2p-remote-link/core/webui"
)

// TunnelController is the top-level object bound into Java/Kotlin via `gomobile bind`.
type TunnelController struct {
	mu     sync.Mutex
	app    *webui.UnifiedApp
	client *engine.MultiHostClient
	cancel context.CancelFunc
}

// NewTunnelController constructs a new Android embedded multi-host controller.
func NewTunnelController() *TunnelController {
	return &TunnelController{}
}

// StartMultiHost starts the embedded multi-host client + local mobile Web UI on uiAddr (e.g. "127.0.0.1:19877").
// On Android, the app always runs in client role (no desktop host role picker needed).
func (c *TunnelController) StartMultiHost(stateDir, uiAddr string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.app != nil {
		return nil
	}
	if uiAddr == "" {
		uiAddr = "127.0.0.1:19877"
	}
	// Pre-write client profile so Android opens straight into the multi-host client dashboard.
	profPath := filepath.Join(stateDir, "app_profile.json")
	_ = config.SaveJSON(profPath, webui.AppProfile{Role: "client"})

	app := webui.NewUnifiedApp(stateDir, uiAddr)
	ctx, cancel := context.WithCancel(context.Background())
	if err := app.Start(ctx); err != nil {
		cancel()
		return err
	}
	c.app = app
	c.cancel = cancel
	return nil
}

// BoundLoopbackIPsCSV returns comma-separated local loopback IPs (e.g. "127.0.0.1,127.0.0.2")
// for all bound hosts so Moonlight Android can automatically add them to its host list.
func (c *TunnelController) BoundLoopbackIPsCSV() string {
	c.mu.Lock()
	app := c.app
	c.mu.Unlock()
	if app == nil {
		return ""
	}
	ips := app.ClientLoopbackIPs()
	return strings.Join(ips, ",")
}

// StatusJSON returns the live multi-host client state as JSON.
func (c *TunnelController) StatusJSON() string {
	c.mu.Lock()
	app := c.app
	c.mu.Unlock()
	if app == nil {
		return `{"hosts":[]}`
	}
	data, _ := json.Marshal(map[string]any{"hosts": app.ClientViews()})
	return string(data)
}

// PairByShortCode redeems a 6-digit short code from the private hub directly from Java if needed.
func (c *TunnelController) PairByShortCode(code string) error {
	c.mu.Lock()
	app := c.app
	c.mu.Unlock()
	if app == nil {
		return errors.New("controller not started")
	}
	return app.PairClientByShortCode(context.Background(), code)
}

// PairByInviteURI redeems a scanned QR code (p2plink://invite/... or 6-digit code)
// and returns JSON {"host_id","host_name","local_bind_ip"} for immediate Moonlight sync.
func (c *TunnelController) PairByInviteURI(uri string) (string, error) {
	c.mu.Lock()
	app := c.app
	c.mu.Unlock()
	if app == nil {
		return "", errors.New("controller not started")
	}
	rec, err := app.PairClientByInviteURI(context.Background(), uri)
	if err != nil {
		return "", err
	}
	data, _ := json.Marshal(rec)
	return string(data), nil
}

// Stop shuts down the embedded multi-host engine cleanly.
func (c *TunnelController) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	if c.app != nil {
		c.app.Stop()
		c.app = nil
	}
	if c.client != nil {
		c.client.Stop()
		c.client = nil
	}
}
