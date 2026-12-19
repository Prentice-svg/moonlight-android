package engine

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
)

func TestLiveChengduDERPHandshake(t *testing.T) {
	derpURL := os.Getenv("TEST_DERP_MAP_URL")
	if derpURL == "" {
		t.Skip("set TEST_DERP_MAP_URL to run live DERP verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv := &tailcat.Server{DERPMapURL: derpURL}
	if err := srv.StartContext(ctx); err != nil {
		t.Fatalf("tailcat.Server.StartContext failed: %v", err)
	}
	defer srv.Close()

	addr := srv.TailcatAddr()
	t.Logf("Server ready on Chengdu DERP, addr=%s", maskAddr(string(addr)))

	cli := &tailcat.Client{Server: addr, DERPMapURL: derpURL}
	defer cli.Close()

	res, err := cli.Ping(ctx)
	if err != nil {
		t.Fatalf("tailcat.Client.Ping failed: %v", err)
	}
	reg := cli.DERPRegion()
	t.Logf("DERP Ping OK: latency=%v region=%d (%s)", res.Latency, reg.RegionID, reg.RegionName)

	dres, err := cli.DiscoPing(ctx)
	if err != nil {
		t.Fatalf("tailcat.Client.DiscoPing failed: %v", err)
	}
	t.Logf("DiscoPing OK: endpoint=%q derpRegion=%d (%s) latency=%.2fms",
		dres.Endpoint, dres.DERPRegionID, dres.DERPRegionCode, dres.LatencySeconds*1000)
}
