package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/prentice/p2p-remote-link/core/pairing"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

type hubSyncBody struct {
	HostID   string                `json:"host_id,omitempty"`
	HostName string                `json:"host_name"`
	HostOS   string                `json:"host_os,omitempty"`
	Snapshot telemetry.Snapshot    `json:"snapshot"`
	Devices  []pairing.Device      `json:"devices"`
	Invite   *pairing.ActiveInvite `json:"invite,omitempty"`
}

type hubSyncResp struct {
	RefreshInvite bool     `json:"refresh_invite,omitempty"`
	RevokeKeys    []string `json:"revoke_keys,omitempty"`
}

// CurrentInvite returns the currently active auto-rotated invite (with 6-digit short code & QR).
// If forceRotate is true, a brand-new code is created immediately.
func (h *HostEngine) CurrentInvite(forceRotate bool) (pairing.ActiveInvite, error) {
	pubAddr, selfAddr := h.routeAddrs()
	minTTL := 60 * time.Second
	if forceRotate {
		minTTL = 24 * time.Hour // guarantees immediate rotation
	}
	inv, _, err := h.store.EnsureActiveInvite(
		h.HostName(),
		pubAddr,
		selfAddr,
		h.cfg.SelfHostedDERPMapURL,
		h.cfg.RelayServerHost,
		minTTL,
	)
	if err != nil {
		return pairing.ActiveInvite{}, err
	}
	// Use ultra-sparse 18-char QR ("p2plink://c/857289") when Hub sync is active so phones scan in 0.1s;
	// for standalone offline hosts without Hub, use deflate-compressed "p2plink://z/..." QR.
	qrContent := inv.URI
	if h.cfg.HubURL != "" && h.cfg.HubHostSecret != "" && inv.ShortCode != "" {
		qrContent = pairing.ShortCodeQRPrefix + inv.ShortCode
	} else if payload, decErr := pairing.DecodeInvite(inv.URI); decErr == nil {
		if comp, compErr := payload.EncodeCompressed(); compErr == nil && len(comp) < len(inv.URI) {
			qrContent = comp
		}
	}
	inv.QRDataURL, _ = pairing.QRCodeDataURL(qrContent)
	return inv, nil
}

// startHubSyncLoop keeps an active 6-digit invite auto-rotated and pushes status/invite
// to the private pairing hub over outbound HTTPS (zero inbound ports needed at home).
func (h *HostEngine) startHubSyncLoop(ctx context.Context) {
	// Always keep a fresh local invite rotated even if Hub is not configured.
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		httpClient := &http.Client{Timeout: 8 * time.Second}
		forceRotate := false

		syncOnce := func() {
			inv, err := h.CurrentInvite(forceRotate)
			forceRotate = false
			if err != nil {
				log.Printf("[host/auto-invite] rotate failed: %v", err)
				return
			}
			if h.cfg.HubURL == "" || h.cfg.HubHostSecret == "" {
				return
			}
			// Omit large QR PNG bytes during periodic heartbeat; Hub generates QR on demand.
			invPush := inv
			invPush.QRDataURL = ""

			h.mu.RLock()
			curName := h.cfg.HostName
			h.mu.RUnlock()
			body := hubSyncBody{
				HostID:   curName,
				HostName: curName,
				HostOS:   runtime.GOOS + "/" + runtime.GOARCH,
				Snapshot: h.Snapshot(),
				Devices:  h.ListDevices(),
				Invite:   &invPush,
			}
			raw, err := json.Marshal(body)
			if err != nil {
				return
			}
			endpoint := strings.TrimRight(h.cfg.HubURL, "/") + "/api/host/sync"
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+h.cfg.HubHostSecret)

			resp, err := httpClient.Do(req)
			if err != nil {
				log.Printf("[host/hub-sync] failed: %v", err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				log.Printf("[host/hub-sync] unexpected HTTP %d", resp.StatusCode)
				return
			}
			var reply hubSyncResp
			if json.NewDecoder(resp.Body).Decode(&reply) == nil {
				for _, k := range reply.RevokeKeys {
					_ = h.RevokeDevice(k)
				}
				if reply.RefreshInvite {
					forceRotate = true
				}
			}
		}

		syncOnce()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncOnce()
				if forceRotate {
					syncOnce()
				}
			}
		}
	}()
}
