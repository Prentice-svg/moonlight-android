package pairing

import (
	"testing"

	"tailscale.com/types/key"
)

func TestInviteEncodeDecodeAndRedeem(t *testing.T) {
	dir := t.TempDir()
	store, err := LoadOrCreateHostStore(dir)
	if err != nil {
		t.Fatalf("LoadOrCreateHostStore: %v", err)
	}

	payload, uri, err := store.CreateInvite(
		"home-pc",
		"tcPublicExampleAddr123456",
		"tcSelfHostedExampleAddr789",
		"https://derp.prentice.top/derpmap.json",
		"47.108.251.233",
	)
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}

	decoded, err := DecodeInvite(uri)
	if err != nil {
		t.Fatalf("DecodeInvite: %v", err)
	}
	if decoded.Token != payload.Token || decoded.RelayServerHost != "47.108.251.233" {
		t.Fatalf("decoded mismatch: %+v", decoded)
	}

	peer := key.NewNode().Public()
	if !store.AllowPeer(peer) {
		t.Fatal("expected AllowPeer true while invite active")
	}
	if store.IsAuthorized(peer) {
		t.Fatal("expected IsAuthorized false before redemption")
	}

	// Wrong token must fail
	if err := store.RedeemInvite(peer, BindRequest{Token: "wrong", DeviceName: "laptop"}); err == nil {
		t.Fatal("expected wrong token to fail")
	}

	// Valid token succeeds
	if err := store.RedeemInvite(peer, BindRequest{Token: payload.Token, DeviceName: "macbook"}); err != nil {
		t.Fatalf("RedeemInvite failed: %v", err)
	}
	if !store.IsAuthorized(peer) {
		t.Fatal("expected IsAuthorized true after redemption")
	}

	// Revocation removes authorization
	if _, err := store.Revoke(peer.String()); err != nil {
		t.Fatalf("Revoke failed: %v", err)
	}
	if store.IsAuthorized(peer) {
		t.Fatal("expected IsAuthorized false after revocation")
	}
}

func TestCompressedInviteAndShortCodeExtraction(t *testing.T) {
	if got := ExtractShortCode("p2plink://c/857289"); got != "857289" {
		t.Fatalf("expected 857289 from p2plink://c/, got %q", got)
	}
	if got := ExtractShortCode("857-289"); got != "857289" {
		t.Fatalf("expected 857289 from hyphenated code, got %q", got)
	}
	if got := ExtractShortCode("p2plink://invite/abc"); got != "" {
		t.Fatalf("expected empty for invite uri, got %q", got)
	}

	p := InvitePayload{
		Version:              1,
		HostName:             "DESKTOP-3700X",
		HostOS:               "windows/amd64",
		Token:                "abcdef0123456789abcdef0123456789",
		TailcatPublicAddr:    "tcpGFwWCBoTh5zIF9Al3cJ5wvLrO-g9j4Z5MQf42DHiCBxaLbMTGFrWCDRHat0fOiJPoEXBdWX2VOpAGKSfzXAkgqU4MJ",
		TailcatSelfHostAddr:  "tcpGFwWCBoTh5zIF9Al3cJ5wvLrO-g9j4Z5MQf42DHiCBxaLbMTGFrWCDRHat0fOiJPoEXBdWX2VOpAGKSfzXAkgqU4MJ",
		SelfHostedDERPMapURL: "https://derp.prentice.top/derp-ba19d57b6cd87307.json",
	}
	plain, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	comp, err := p.EncodeCompressed()
	if err != nil {
		t.Fatal(err)
	}
	if len(comp) >= len(plain) {
		t.Fatalf("expected compressed URI (%d) shorter than plain (%d)", len(comp), len(plain))
	}
	dec, err := DecodeInvite(comp)
	if err != nil {
		t.Fatalf("DecodeInvite(compressed): %v", err)
	}
	if dec.HostName != p.HostName || dec.Token != p.Token || dec.HostOS != p.HostOS {
		t.Fatalf("compressed round-trip mismatch: %+v", dec)
	}
}
