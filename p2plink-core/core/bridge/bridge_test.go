package bridge

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

type mockDialer struct {
	tcpAddr string
	udpAddr string
	mode    config.RouteMode
}

func (m *mockDialer) DialTCP(ctx context.Context, _ uint16) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", m.tcpAddr)
}

func (m *mockDialer) DialUDP(ctx context.Context, _ uint16) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "udp", m.udpAddr)
}

func (m *mockDialer) MaxUDPPayload() int   { return 1232 }
func (m *mockDialer) UseUDPFraming() bool  { return false }
func (m *mockDialer) Mode() config.RouteMode { return m.mode }

type cappedPipeConn struct {
	net.Conn
	maxWire int
	ch      chan []byte
}

func newCappedPair(maxWire int) (*cappedPipeConn, *cappedPipeConn) {
	c1, c2 := make(chan []byte, 64), make(chan []byte, 64)
	return &cappedPipeConn{maxWire: maxWire, ch: c1}, &cappedPipeConn{maxWire: maxWire, ch: c2}
}

type mockDatagramConn struct {
	net.Conn
	maxWire int
	tx      chan []byte
	rx      chan []byte
}

func (m *mockDatagramConn) Write(p []byte) (int, error) {
	if len(p) > m.maxWire {
		return 0, net.ErrWriteToConnected
	}
	cp := append([]byte(nil), p...)
	m.tx <- cp
	return len(p), nil
}

func (m *mockDatagramConn) Read(p []byte) (int, error) {
	msg := <-m.rx
	return copy(p, msg), nil
}

func TestRewriteRTSPPacketSize(t *testing.T) {
	sdp := []byte("a=x-nv-video[0].packetSize:1392\r\na=x-nv-vqos[0].bw.maximumBitrateKbps:20000\r\n")
	origLen := len(sdp)
	rewriteRTSPPacketSize(sdp)
	if len(sdp) != origLen {
		t.Fatalf("length changed: %d != %d", len(sdp), origLen)
	}
	if !bytes.Contains(sdp, []byte("a=x-nv-video[0].packetSize:1024\r\n")) {
		t.Fatalf("expected 1024 packetSize, got: %q", string(sdp))
	}
}

func TestUDPFragmentationAndReassembly1392Bytes(t *testing.T) {
	ch := make(chan []byte, 64)
	wire := &mockDatagramConn{maxWire: 1232, tx: ch, rx: ch}
	framer := NewUDPFramer(1232)
	deframer := NewUDPDeframer()

	for _, size := range []int{64, 1024, 1231, 1232, 1392, 1500, 4096} {
		orig := make([]byte, size)
		for i := range orig {
			orig[i] = byte((i*31 + size) & 0xff)
		}
		if _, err := framer.WriteDatagram(wire, orig); err != nil {
			t.Fatalf("WriteDatagram(%dB) failed: %v", size, err)
		}
		var got []byte
		buf := make([]byte, 2048)
		for {
			n, err := wire.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			if n > 1232 {
				t.Fatalf("wire packet exceeded 1232 bytes: %d", n)
			}
			if pkt, ok := deframer.Push(buf[:n]); ok {
				got = pkt
				break
			}
		}
		if !bytes.Equal(got, orig) {
			t.Fatalf("reassembled %dB packet mismatch (got %dB)", size, len(got))
		}
	}
}

func TestLocalForwarderHotSwapTCPAndUDP(t *testing.T) {
	// Start mock TCP echo server
	tcpEcho, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpEcho.Close()
	go func() {
		for {
			c, err := tcpEcho.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 1024)
				n, err := conn.Read(buf)
				if err == nil {
					_, _ = conn.Write(append([]byte("ECHO:"), buf[:n]...))
				}
			}(c)
		}
	}()

	// Start mock UDP echo server
	udpEcho, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpEcho.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := udpEcho.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = udpEcho.WriteTo(append([]byte("UDP:"), buf[:n]...), addr)
		}
	}()

	// Pick free local ports for forwarder
	freeTCP, _ := net.Listen("tcp", "127.0.0.1:0")
	tcpPort := uint16(freeTCP.Addr().(*net.TCPAddr).Port)
	freeTCP.Close()

	freeUDP, _ := net.ListenPacket("udp", "127.0.0.1:0")
	udpPort := uint16(freeUDP.LocalAddr().(*net.UDPAddr).Port)
	freeUDP.Close()

	counters := &telemetry.Counters{}
	fwd, err := NewLocalForwarder("127.0.0.1", []config.ChannelSpec{
		{Name: "test-tcp", Network: "tcp", Port: tcpPort},
		{Name: "test-udp", Network: "udp", Port: udpPort},
	}, counters)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := fwd.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer fwd.Stop()

	fwd.SetDialer(&mockDialer{
		tcpAddr: tcpEcho.Addr().String(),
		udpAddr: udpEcho.LocalAddr().String(),
		mode:    config.ModeTailcatSelfHosted,
	})

	// Test TCP forwarding
	tc, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(tcpPort)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tc.Write([]byte("hello"))
	buf := make([]byte, 64)
	_ = tc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := tc.Read(buf)
	tc.Close()
	if err != nil || !bytes.Equal(buf[:n], []byte("ECHO:hello")) {
		t.Fatalf("unexpected TCP response: %q err=%v", string(buf[:n]), err)
	}

	// Test UDP forwarding
	uc, err := net.DialTimeout("udp", net.JoinHostPort("127.0.0.1", itoa(udpPort)), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	_, _ = uc.Write([]byte("frame1"))
	_ = uc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err = uc.Read(buf)
	if err != nil || !bytes.Equal(buf[:n], []byte("UDP:frame1")) {
		t.Fatalf("unexpected UDP response: %q err=%v", string(buf[:n]), err)
	}

	if counters.TxBytes.Load() == 0 || counters.RxBytes.Load() == 0 {
		t.Fatalf("expected non-zero telemetry bytes, got tx=%d rx=%d", counters.TxBytes.Load(), counters.RxBytes.Load())
	}
}

func itoa(p uint16) string {
	return (&net.TCPAddr{Port: int(p)}).String()[1:]
}
