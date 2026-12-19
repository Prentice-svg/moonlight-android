package pairing

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// GenerateShortCode produces a cryptographically random 6-digit pairing code (e.g. "839421").
func GenerateShortCode() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	n := binary.BigEndian.Uint32(b[:]) % 1_000_000
	return fmt.Sprintf("%06d", n), nil
}

// NormalizeShortCode strips spaces and hyphens so "839-421" and "839 421" both normalize to "839421".
func NormalizeShortCode(code string) string {
	s := strings.TrimSpace(code)
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// ActiveInvite holds the currently active single-use invite managed by the host.
type ActiveInvite struct {
	ShortCode string    `json:"short_code"`
	URI       string    `json:"uri"`
	QRDataURL string    `json:"qr_data_url,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// EnsureActiveInvite returns the current unredeemed invite if it still has at least minTTL remaining;
// otherwise it automatically rotates to a brand-new 5-minute invite + 6-digit short code.
func (s *Store) EnsureActiveInvite(
	hostName, pubAddr, selfAddr, derpURL, relayHost string,
	minTTL time.Duration,
) (ActiveInvite, bool, error) {
	s.mu.Lock()
	stillValid := s.inviteToken != "" &&
		s.inviteUsedBy == "" &&
		s.activeShortCode != "" &&
		s.activeURI != "" &&
		time.Until(s.inviteExpires) > minTTL
	if stillValid {
		cur := ActiveInvite{
			ShortCode: s.activeShortCode,
			URI:       s.activeURI,
			ExpiresAt: s.inviteExpires,
		}
		s.mu.Unlock()
		return cur, false, nil
	}
	s.mu.Unlock()

	payload, uri, err := s.CreateInvite(hostName, pubAddr, selfAddr, derpURL, relayHost)
	if err != nil {
		return ActiveInvite{}, false, err
	}
	code, err := GenerateShortCode()
	if err != nil {
		return ActiveInvite{}, false, err
	}

	s.mu.Lock()
	s.activeShortCode = code
	s.activeURI = uri
	s.mu.Unlock()

	return ActiveInvite{
		ShortCode: code,
		URI:       uri,
		ExpiresAt: payload.ExpiresAt,
	}, true, nil
}
