package webui

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"time"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/engine"
)

//go:embed index.html
var indexHTML []byte

// Server exposes the embedded local-only Web GUI on 127.0.0.1 for Host or Client mode.
type Server struct {
	addr   string
	host   *engine.HostEngine
	client *engine.ClientEngine
	srv    *http.Server
}

// NewHostUI creates a local-only Web UI server bound to addr (must be loopback).
func NewHostUI(addr string, host *engine.HostEngine) *Server {
	return &Server{addr: addr, host: host}
}

// NewClientUI creates a local-only Web UI server bound to addr (must be loopback).
func NewClientUI(addr string, client *engine.ClientEngine) *Server {
	return &Server{addr: addr, client: client}
}

// Start launches the HTTP UI server in the background.
func (s *Server) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if s.host != nil {
			writeJSON(w, http.StatusOK, s.host.Snapshot())
			return
		}
		writeJSON(w, http.StatusOK, s.client.Snapshot())
	})

	if s.host != nil {
		// GET returns current auto-rotated invite; POST force-rotates to a brand-new 6-digit code.
		mux.HandleFunc("/api/host/invite", func(w http.ResponseWriter, r *http.Request) {
			force := r.Method == http.MethodPost
			inv, err := s.host.CurrentInvite(force)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, inv)
		})

		mux.HandleFunc("/api/host/devices", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, s.host.ListDevices())
		})

		mux.HandleFunc("/api/host/revoke", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Key string `json:"key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := s.host.RevokeDevice(body.Key); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		})
	}

	if s.client != nil {
		mux.HandleFunc("/api/client/info", func(w http.ResponseWriter, r *http.Request) {
			cfg := s.client.Config()
			paired := cfg.TailcatPublicAddr != "" || cfg.TailcatSelfHostAddr != ""
			hubURL := cfg.HubURL
			if hubURL == "" {
				hubURL = config.DefaultHubURL
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"paired":           paired,
				"paired_host_name": cfg.PairedHostName,
				"hub_url":          hubURL,
				"local_bind_ip":    cfg.LocalBindIP,
			})
		})

		mux.HandleFunc("/api/client/switch", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Mode config.RouteMode `json:"mode"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			if err := s.client.SwitchRoute(body.Mode); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		})

		mux.HandleFunc("/api/client/pair", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Invite string `json:"invite"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			cfg, err := s.client.PairWithInvite(r.Context(), body.Invite)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, cfg)
		})

		mux.HandleFunc("/api/client/pair-code", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			cfg, err := s.client.PairWithShortCode(r.Context(), body.Code)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, cfg)
		})

		mux.HandleFunc("/api/client/pair-password", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Password string `json:"password"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			cfg, err := s.client.PairWithMasterPassword(r.Context(), body.Password)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, cfg)
		})
	}

	s.srv = &http.Server{
		Addr:              s.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		_ = s.srv.ListenAndServe()
	}()
	return nil
}

// Stop gracefully shuts down the local UI server.
func (s *Server) Stop(ctx context.Context) {
	if s.srv != nil {
		_ = s.srv.Shutdown(ctx)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
