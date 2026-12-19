package telemetry

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/prentice/p2p-remote-link/core/config"
)

// PathType describes how traffic is currently flowing.
type PathType string

const (
	PathIdle            PathType = "idle"
	PathConnecting      PathType = "connecting"
	PathP2PDirect       PathType = "p2p-direct"
	PathDERPRelay       PathType = "derp-relay"
	PathSelfHostedRelay PathType = "selfhosted-relay"
	PathError           PathType = "error"
)

// RouteStatus represents the live health of one available route on the host or client.
type RouteStatus struct {
	Mode         config.RouteMode `json:"mode"`
	Label        string           `json:"label"`
	Enabled      bool             `json:"enabled"`
	Ready        bool             `json:"ready"`
	AddressHint  string           `json:"address_hint,omitempty"`
	DERPRegion   string           `json:"derp_region,omitempty"`
	Error        string           `json:"error,omitempty"`
}

// Snapshot is the JSON payload exposed to desktop/mobile UIs.
type Snapshot struct {
	Role           string           `json:"role"` // "host" or "client"
	ActiveMode     config.RouteMode `json:"active_mode"`
	ActiveLabel    string           `json:"active_label"`
	Connected      bool             `json:"connected"`
	PathType       PathType         `json:"path_type"`
	PeerEndpoint   string           `json:"peer_endpoint"`
	LatencyMs      float64          `json:"latency_ms"`
	TxBytes        int64            `json:"tx_bytes"`
	RxBytes        int64            `json:"rx_bytes"`
	TxMbps         float64          `json:"tx_mbps"`
	RxMbps         float64          `json:"rx_mbps"`
	ActiveFlows    int64            `json:"active_flows"`
	DroppedPackets int64            `json:"dropped_packets"`
	LastError      string           `json:"last_error,omitempty"`
	UpdatedAt      time.Time        `json:"updated_at"`
	Routes         []RouteStatus    `json:"routes,omitempty"`
}

// Counters tracks lock-free traffic and flow statistics across all bridges.
type Counters struct {
	TxBytes        atomic.Int64
	RxBytes        atomic.Int64
	ActiveFlows    atomic.Int64
	DroppedPackets atomic.Int64

	rateMu     sync.Mutex
	lastSample time.Time
	lastTx     int64
	lastRx     int64
	txMbps     float64
	rxMbps     float64
}

// SampleRates calculates instantaneous throughput in Mbps since the last call.
func (c *Counters) SampleRates() (txMbps, rxMbps float64) {
	now := time.Now()
	tx := c.TxBytes.Load()
	rx := c.RxBytes.Load()

	c.rateMu.Lock()
	defer c.rateMu.Unlock()

	if !c.lastSample.IsZero() {
		dt := now.Sub(c.lastSample).Seconds()
		if dt >= 0.25 {
			c.txMbps = float64(tx-c.lastTx) * 8.0 / (dt * 1_000_000.0)
			c.rxMbps = float64(rx-c.lastRx) * 8.0 / (dt * 1_000_000.0)
			c.lastSample = now
			c.lastTx = tx
			c.lastRx = rx
		}
	} else {
		c.lastSample = now
		c.lastTx = tx
		c.lastRx = rx
	}
	return c.txMbps, c.rxMbps
}
