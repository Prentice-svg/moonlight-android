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
