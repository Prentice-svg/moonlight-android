package pairing

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"

	"github.com/prentice/p2p-remote-link/core/config"
)

const (
	// BindingPort is reserved exclusively inside the Tailcat tunnel for device pairing.
	BindingPort    uint16 = 1
	InviteLifetime        = 5 * time.Minute
	InvitePrefix          = "p2plink://invite/"
)

// Device represents an authorized remote client identified by its Tailcat/WireGuard public key.
type Device struct {
	Key     string    `json:"key"`
	Name    string    `json:"name"`
	AddedAt time.Time `json:"added_at"`
	Revoked bool      `json:"revoked"`
}

// HostIdentity persists the host's private keys and authorized client allowlist.
type HostIdentity struct {
	Key     key.NodePrivate      `json:"key"`
	PSK     tailcat.PresharedKey `json:"psk"`
	Devices map[string]Device    `json:"devices"`
}

// ClientIdentity persists the client's WireGuard private key (so revocation/allowlist is stable).
type ClientIdentity struct {
	Key key.NodePrivate `json:"key"`
}

// InvitePayload is encoded into an invite string / QR code (valid for 5 minutes).
// It bundles ALL available routes so the client can switch freely after binding once.
type InvitePayload struct {
	Version              int       `json:"v"`
	HostName             string    `json:"host_name"`
	HostOS               string    `json:"host_os,omitempty"`
	Token                string    `json:"token"`
	ExpiresAt            time.Time `json:"expires_at"`
	TailcatPublicAddr    string    `json:"tailcat_public_addr,omitempty"`
	TailcatSelfHostAddr  string    `json:"tailcat_selfhost_addr,omitempty"`
	SelfHostedDERPMapURL string    `json:"selfhosted_derp_map_url,omitempty"`
	RelayServerHost      string    `json:"relay_server_host,omitempty"`
}

// BindRequest is sent by a client over BindingPort to redeem an invite token.
type BindRequest struct {
	Token      string `json:"token"`
	DeviceName string `json:"device_name"`
}

// BindResponse is returned by the host after validating BindRequest.
type BindResponse struct {
	Status               string `json:"status"` // "ok" or "error"
	Message              string `json:"message,omitempty"`
	HostName             string `json:"host_name,omitempty"`
	TailcatPublicAddr    string `json:"tailcat_public_addr,omitempty"`
	TailcatSelfHostAddr  string `json:"tailcat_selfhost_addr,omitempty"`
	SelfHostedDERPMapURL string `json:"selfhosted_derp_map_url,omitempty"`
	RelayServerHost      string `json:"relay_server_host,omitempty"`
}

// Encode serializes the invite into a copyable URI string.
func (p InvitePayload) Encode() (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return InvitePrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeInvite parses an invite URI string back into an InvitePayload.
func DecodeInvite(uri string) (InvitePayload, error) {
	trimmed := strings.TrimSpace(uri)
	if !strings.HasPrefix(trimmed, InvitePrefix) {
		return InvitePayload{}, errors.New("invalid invite prefix (expected p2plink://invite/...)")
	}
	encoded := strings.TrimPrefix(trimmed, InvitePrefix)
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return InvitePayload{}, fmt.Errorf("decode invite base64: %w", err)
	}
	var payload InvitePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return InvitePayload{}, fmt.Errorf("decode invite json: %w", err)
	}
	if payload.Token == "" {
		return InvitePayload{}, errors.New("invite missing token")
	}
	if payload.TailcatPublicAddr == "" && payload.TailcatSelfHostAddr == "" && payload.RelayServerHost == "" {
		return InvitePayload{}, errors.New("invite contains no reachable route")
	}
	return payload, nil
}

// QRCodeDataURL renders an invite URI into a base64 PNG data URL for web/desktop UIs.
func QRCodeDataURL(uri string) (string, error) {
	png, err := qrcode.Encode(uri, qrcode.Medium, 256)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// QRCodeASCII renders an invite URI into terminal ASCII art for CLI pairing.
func QRCodeASCII(uri string) (string, error) {
	qr, err := qrcode.New(uri, qrcode.Medium)
	if err != nil {
		return "", err
	}
	return qr.ToSmallString(false), nil
}

// Store manages thread-safe host identity, allowlist, and one-time invite redemption.
type Store struct {
	mu       sync.Mutex
	path     string
	identity HostIdentity

	inviteToken     string
	inviteExpires   time.Time
	inviteUsedBy    string
	activeShortCode string
	activeURI       string
}

// LoadOrCreateHostStore opens or initializes host_identity.json inside stateDir.
func LoadOrCreateHostStore(stateDir string) (*Store, error) {
	path := filepath.Join(stateDir, "host_identity.json")
	var id HostIdentity
	err := config.LoadJSON(path, &id)
	if err != nil {
		id = HostIdentity{
			Key:     key.NewNode(),
			PSK:     tailcat.NewPresharedKey(),
			Devices: make(map[string]Device),
		}
		if saveErr := config.SaveJSON(path, id); saveErr != nil {
			return nil, saveErr
		}
	}
	if id.Key.IsZero() || id.PSK.IsZero() {
		return nil, errors.New("corrupted host_identity.json: missing key or psk")
	}
	if id.Devices == nil {
		id.Devices = make(map[string]Device)
	}
	return &Store{path: path, identity: id}, nil
}

// LoadOrCreateClientIdentity opens or initializes client_identity.json inside stateDir.
func LoadOrCreateClientIdentity(stateDir string) (ClientIdentity, error) {
	path := filepath.Join(stateDir, "client_identity.json")
	var id ClientIdentity
	if err := config.LoadJSON(path, &id); err != nil {
		id = ClientIdentity{Key: key.NewNode()}
		if saveErr := config.SaveJSON(path, id); saveErr != nil {
			return ClientIdentity{}, saveErr
		}
	}
	if id.Key.IsZero() {
		return ClientIdentity{}, errors.New("corrupted client_identity.json: missing key")
	}
	return id, nil
}

// NodeKey returns the persistent host WireGuard private key.
func (s *Store) NodeKey() key.NodePrivate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identity.Key
}

// PSK returns the persistent host Tailcat preshared key.
func (s *Store) PSK() tailcat.PresharedKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identity.PSK
}

// CreateInvite generates a fresh 5-minute single-use invite token.
func (s *Store) CreateInvite(hostName, pubAddr, selfAddr, derpURL, relayHost string) (InvitePayload, string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return InvitePayload{}, "", err
	}
	token := hex.EncodeToString(buf)
	expires := time.Now().Add(InviteLifetime)

	s.mu.Lock()
	s.inviteToken = token
	s.inviteExpires = expires
	s.inviteUsedBy = ""
	s.mu.Unlock()

	payload := InvitePayload{
		Version:              1,
		HostName:             hostName,
		HostOS:               runtime.GOOS + "/" + runtime.GOARCH,
		Token:                token,
		ExpiresAt:            expires,
		TailcatPublicAddr:    pubAddr,
		TailcatSelfHostAddr:  selfAddr,
		SelfHostedDERPMapURL: derpURL,
		RelayServerHost:      relayHost,
	}
	uri, err := payload.Encode()
	return payload, uri, err
}

// AllowPeer is passed to tailcat.Server.AllowClient.
// It admits either an already authorized (non-revoked) peer OR a peer arriving while an unredeemed invite is active.
func (s *Store) AllowPeer(peer key.NodePublic) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dev, ok := s.identity.Devices[peer.String()]; ok && !dev.Revoked {
		return true
	}
	return s.inviteToken != "" && s.inviteUsedBy == "" && time.Now().Before(s.inviteExpires)
}

// IsAuthorized checks strictly whether peer is authorized for data channels (not just pairing).
func (s *Store) IsAuthorized(peer key.NodePublic) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	dev, ok := s.identity.Devices[peer.String()]
	return ok && !dev.Revoked
}

// RedeemInvite validates a client's BindRequest and persists the device in the allowlist.
func (s *Store) RedeemInvite(peer key.NodePublic, req BindRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.inviteToken == "" || time.Now().After(s.inviteExpires) {
		return errors.New("invite expired or not created")
	}
	if s.inviteUsedBy != "" && s.inviteUsedBy != peer.String() {
		return errors.New("invite already redeemed by another device")
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.inviteToken)) != 1 {
		return errors.New("invalid invite token")
	}

	name := strings.TrimSpace(req.DeviceName)
	if name == "" {
		name = "unnamed-device"
	}
	if len(name) > 64 {
		name = name[:64]
	}

	s.identity.Devices[peer.String()] = Device{
		Key:     peer.String(),
		Name:    name,
		AddedAt: time.Now(),
		Revoked: false,
	}
	s.inviteUsedBy = peer.String()
	s.inviteToken = ""
	s.activeShortCode = ""
	s.activeURI = ""

	return config.SaveJSON(s.path, s.identity)
}

// ListDevices returns all known devices sorted by AddedAt descending.
func (s *Store) ListDevices() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Device, 0, len(s.identity.Devices))
	for _, d := range s.identity.Devices {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].AddedAt.After(out[j].AddedAt)
	})
	return out
}

// Revoke marks a device revoked and persists the updated state.
func (s *Store) Revoke(peerKey string) (key.NodePublic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dev, ok := s.identity.Devices[peerKey]
	if !ok {
		return key.NodePublic{}, errors.New("device not found")
	}
	dev.Revoked = true
	s.identity.Devices[peerKey] = dev
	if err := config.SaveJSON(s.path, s.identity); err != nil {
		return key.NodePublic{}, err
	}
	var pub key.NodePublic
	_ = pub.UnmarshalText([]byte(peerKey))
	return pub, nil
}
