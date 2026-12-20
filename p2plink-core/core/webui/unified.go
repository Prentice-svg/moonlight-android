package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/prentice/p2p-remote-link/core/autostart"
	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/engine"
)

//go:embed unified.html
var unifiedHTML []byte

//go:embed assets/icon.jpg
var brandIconJPG []byte

//go:embed assets/banner.jpg
var brandBannerJPG []byte

// AppProfile persists bidirectional capabilities on desktop (Windows/macOS)
// while keeping Android strictly client-only.
type AppProfile struct {
	Role        string `json:"role,omitempty"` // legacy field kept for smooth migration
	HostEnabled bool   `json:"host_enabled"`
	HostName    string `json:"host_name,omitempty"`
}

// UnifiedApp runs MultiHostClient (control other PCs/Macs) AND optionally HostEngine
// (allow this PC/Mac to be controlled) SIMULTANEOUSLY in one process without port conflicts.
type UnifiedApp struct {
	mu       sync.Mutex
	stateDir string
	uiAddr   string
	profile  AppProfile

	ctx     context.Context
	cancel  context.CancelFunc
	host    *engine.HostEngine
	clients *engine.MultiHostClient
	httpSrv *http.Server
}

// NewUnifiedApp creates the bidirectional GUI controller and migrates any legacy profile.
func NewUnifiedApp(stateDir, uiAddr string) *UnifiedApp {
	if stateDir == "" {
		stateDir = config.DefaultStateDir()
	}
	if uiAddr == "" {
		uiAddr = "127.0.0.1:19877"
	}
	var prof AppProfile
	if err := config.LoadJSON(filepath.Join(stateDir, "app_profile.json"), &prof); err == nil {
		if prof.Role == "host" && !prof.HostEnabled {
			prof.HostEnabled = true
		}
	} else {
		// Auto-detect existing host installation on upgrade.
		if _, err := os.Stat(filepath.Join(stateDir, "host_config.json")); err == nil {
			prof.HostEnabled = true
		}
	}
	if runtime.GOOS == "android" {
		prof.HostEnabled = false
	}
	return &UnifiedApp{
		stateDir: stateDir,
		uiAddr:   uiAddr,
		profile:  prof,
	}
}

// Start launches the local Web UI, always starts the MultiHostClient (outbound controller),
// and also starts HostEngine concurrently if HostEnabled is true.
func (a *UnifiedApp) Start(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	a.ctx = ctx
	a.cancel = cancel

	// Always start multi-host client so every desktop/phone can control other hosts.
	if err := a.ensureClientStartedLocked(); err != nil {
		cancel()
		return err
	}

	// Concurrently start host engine if enabled on desktop (Windows/macOS).
	if a.profile.HostEnabled && runtime.GOOS != "android" {
		_ = a.activateSavedHostLocked()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(unifiedHTML)
	})
	mux.HandleFunc("/assets/icon.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(brandIconJPG)
	})
	mux.HandleFunc("/assets/banner.jpg", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(brandBannerJPG)
	})

	mux.HandleFunc("/api/app/state", a.handleState)
	mux.HandleFunc("/api/app/setup-host", a.handleSetupHost)
	mux.HandleFunc("/api/app/stop-host", a.handleStopHost)
	mux.HandleFunc("/api/app/rename-host", a.handleRenameHost)
	mux.HandleFunc("/api/app/autostart", a.handleAutostart)

	// Multi-host client endpoints
	mux.HandleFunc("/api/client/discover", a.handleClientDiscover)
	mux.HandleFunc("/api/client/pair-password", a.handleClientPairPassword)
	mux.HandleFunc("/api/client/pair-code", a.handleClientPairCode)
	mux.HandleFunc("/api/client/pair-uri", a.handleClientPairURI)
	mux.HandleFunc("/api/client/switch", a.handleClientSwitch)
	mux.HandleFunc("/api/client/rename", a.handleClientRename)
	mux.HandleFunc("/api/client/remove", a.handleClientRemove)

	// Host endpoints
	mux.HandleFunc("/api/host/invite", a.handleHostInvite)
	mux.HandleFunc("/api/host/revoke", a.handleHostRevoke)

	a.httpSrv = &http.Server{
		Addr:              a.uiAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = a.httpSrv.ListenAndServe()
	}()
	return nil
}

// Stop shuts down active engines and HTTP UI cleanly.
func (a *UnifiedApp) Stop() {
	if a.cancel != nil {
		a.cancel()
	}
	a.mu.Lock()
	if a.host != nil {
		a.host.Stop()
		a.host = nil
	}
	if a.clients != nil {
		a.clients.Stop()
		a.clients = nil
	}
	srv := a.httpSrv
	a.mu.Unlock()
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(shutCtx)
		cancel()
	}
}

func (a *UnifiedApp) ensureClientStartedLocked() error {
	if a.clients != nil {
		return nil
	}
	mc, err := engine.NewMultiHostClient(a.stateDir, config.DefaultHubURL)
	if err != nil {
		return err
	}
	// Skip 127.0.0.1 for newly bound remote hosts if this computer runs local Apollo/Sunshine
	// or has Host mode enabled (prevents loopback port collision on 47989).
	if a.profile.HostEnabled || checkLocalPort47989() {
		mc.SetSkipPrimaryLoopback(true)
	}
	if err := mc.Start(a.ctx); err != nil {
		return err
	}
	a.clients = mc
	return nil
}

func (a *UnifiedApp) activateSavedHostLocked() error {
	cfg := config.DefaultHostConfig(a.stateDir)
	_ = config.LoadJSON(filepath.Join(a.stateDir, "host_config.json"), &cfg)
	cfg.StateDir = a.stateDir
	return a.startHostWithConfigLocked(cfg)
}

func (a *UnifiedApp) startHostWithConfigLocked(cfg config.HostConfig) error {
	if a.host != nil {
		a.host.Stop()
		a.host = nil
	}
	h, err := engine.NewHostEngine(cfg)
	if err != nil {
		return err
	}
	if err := h.Start(a.ctx); err != nil {
		return err
	}
	a.host = h
	a.profile.HostEnabled = true
	a.profile.HostName = cfg.HostName
	if a.clients != nil {
		a.clients.SetSkipPrimaryLoopback(true)
	}
	_ = config.SaveJSON(filepath.Join(a.stateDir, "host_config.json"), cfg)
	_ = config.SaveJSON(filepath.Join(a.stateDir, "app_profile.json"), a.profile)
	return nil
}

func (a *UnifiedApp) handleState(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	hostEnabled := a.profile.HostEnabled && a.host != nil
	hostName := a.profile.HostName
	host := a.host
	clients := a.clients
	a.mu.Unlock()

	hostname, _ := os.Hostname()
	if hostName == "" {
		hostName = hostname
	}
	allowHost := runtime.GOOS != "android"

	resp := map[string]any{
		"allow_host_mode":  allowHost,
		"host_enabled":     hostEnabled,
		"host_name":        hostName,
		"autostart":        autostart.IsEnabled(),
		"default_hostname": hostname,
		"platform":         runtime.GOOS,
	}
	if clients != nil {
		resp["client_hosts"] = clients.Views()
	}
	if allowHost {
		resp["sunshine_ready"] = checkLocalPort47989()
	}
	if hostEnabled && host != nil {
		resp["host_snapshot"] = host.Snapshot()
		resp["host_devices"] = host.ListDevices()
		var hcfg config.HostConfig
		_ = config.LoadJSON(filepath.Join(a.stateDir, "host_config.json"), &hcfg)
		resp["hub_connected"] = hcfg.HubHostSecret != ""
		if inv, err := host.CurrentInvite(false); err == nil {
			resp["host_invite"] = inv
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *UnifiedApp) handleSetupHost(w http.ResponseWriter, r *http.Request) {
	if runtime.GOOS == "android" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "手机端仅支持控制其他主机"})
		return
	}
	var body struct {
		HostName string `json:"host_name"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.HostName == "" {
		body.HostName, _ = os.Hostname()
	}
	cfg := config.DefaultHostConfig(a.stateDir)
	_ = config.LoadJSON(filepath.Join(a.stateDir, "host_config.json"), &cfg)
	cfg.StateDir = a.stateDir
	cfg.HostName = body.HostName
	if cfg.SelfHostedDERPMapURL == "" {
		cfg.SelfHostedDERPMapURL = config.DefaultChengduDERPMapURL
	}
	pw := strings.TrimSpace(body.Password)
	if pw != "" {
		secret, derpURL, relayHost, err := engine.RegisterHostWithHub(r.Context(), config.DefaultHubURL, pw, body.HostName)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		cfg.HubURL = config.DefaultHubURL
		cfg.HubHostSecret = secret
		if derpURL != "" {
			cfg.SelfHostedDERPMapURL = derpURL
		}
		cfg.RelayServerHost = relayHost
	} else if cfg.HubHostSecret == "" {
		// Standalone QR-only mode on a brand-new host: isolate from 3700X's frp relay IP
		cfg.RelayServerHost = ""
	}

	a.mu.Lock()
	err := a.startHostWithConfigLocked(cfg)
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *UnifiedApp) handleStopHost(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if a.host != nil {
		a.host.Stop()
		a.host = nil
	}
	a.profile.HostEnabled = false
	_ = config.SaveJSON(filepath.Join(a.stateDir, "app_profile.json"), a.profile)
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *UnifiedApp) handleRenameHost(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HostName string `json:"host_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := body.HostName
	if len([]rune(name)) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "设备名称不能为空"})
		return
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}

	a.mu.Lock()
	a.profile.HostName = name
	_ = config.SaveJSON(filepath.Join(a.stateDir, "app_profile.json"), a.profile)
	cfg := config.DefaultHostConfig(a.stateDir)
	_ = config.LoadJSON(filepath.Join(a.stateDir, "host_config.json"), &cfg)
	cfg.HostName = name
	_ = config.SaveJSON(filepath.Join(a.stateDir, "host_config.json"), cfg)
	if a.host != nil {
		a.host.SetHostName(name)
	}
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "host_name": name})
}

func (a *UnifiedApp) handleClientRename(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		HostID string `json:"host_id"`
		Alias  string `json:"alias"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := mc.RenameHost(body.HostID, body.Alias); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *UnifiedApp) handleAutostart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enable bool `json:"enable"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var err error
	if body.Enable {
		err = autostart.Enable("--open-ui=false")
	} else {
		err = autostart.Disable()
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"autostart": autostart.IsEnabled()})
}

func (a *UnifiedApp) handleClientDiscover(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	selfHostName := ""
	if a.profile.HostEnabled {
		selfHostName = a.profile.HostName
	}
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	hosts, err := mc.ListHubHosts(r.Context(), body.Password)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hosts":          hosts,
		"self_host_name": selfHostName,
	})
}

func (a *UnifiedApp) handleClientPairPassword(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		Password string `json:"password"`
		HostID   string `json:"host_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rec, err := mc.PairByMasterPassword(r.Context(), body.Password, body.HostID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (a *UnifiedApp) handleClientPairCode(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rec, err := mc.PairByShortCode(r.Context(), body.Code)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (a *UnifiedApp) handleClientPairURI(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		Invite string `json:"invite"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rec, err := mc.PairByInviteURI(r.Context(), body.Invite)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (a *UnifiedApp) handleClientSwitch(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "client not active"})
		return
	}
	var body struct {
		HostID string           `json:"host_id"`
		Mode   config.RouteMode `json:"mode"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := mc.SwitchRoute(body.HostID, body.Mode); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *UnifiedApp) handleClientRemove(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		return
	}
	var body struct {
		HostID string `json:"host_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	mc.RemoveHost(body.HostID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *UnifiedApp) handleHostInvite(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	h := a.host
	a.mu.Unlock()
	if h == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "本机被控模式未开启"})
		return
	}
	inv, err := h.CurrentInvite(r.Method == http.MethodPost)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

func (a *UnifiedApp) handleHostRevoke(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	h := a.host
	a.mu.Unlock()
	if h == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "本机被控模式未开启"})
		return
	}
	var body struct {
		Key string `json:"key"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := h.RevokeDevice(body.Key); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func checkLocalPort47989() bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:47989", 400*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// ClientLoopbackIPs returns the local loopback IPs of all bound hosts (e.g. ["127.0.0.1", "127.0.0.2"]).
func (a *UnifiedApp) ClientLoopbackIPs() []string {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		return nil
	}
	views := mc.Views()
	out := make([]string, 0, len(views))
	for _, v := range views {
		if v.LocalBindIP != "" {
			out = append(out, v.LocalBindIP)
		}
	}
	return out
}

// ClientViews returns the live multi-host client views for mobile/desktop bindings.
func (a *UnifiedApp) ClientViews() []engine.HostClientView {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		return nil
	}
	return mc.Views()
}

// PairClientByShortCode pairs a host via its 6-digit short code from the private hub.
func (a *UnifiedApp) PairClientByShortCode(ctx context.Context, code string) error {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		return os.ErrInvalid
	}
	_, err := mc.PairByShortCode(ctx, code)
	return err
}

// PairClientByInviteURI pairs a host directly from a scanned QR code (p2plink://invite/... or 6-digit code)
// and returns the newly allocated host record (including its dedicated 127.0.0.X loopback IP).
func (a *UnifiedApp) PairClientByInviteURI(ctx context.Context, uri string) (engine.PairedHostRecord, error) {
	a.mu.Lock()
	mc := a.clients
	a.mu.Unlock()
	if mc == nil {
		return engine.PairedHostRecord{}, os.ErrInvalid
	}
	return mc.PairByInviteURI(ctx, uri)
}
