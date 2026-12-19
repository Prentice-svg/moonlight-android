package bridge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tailscale/tailcat"

	"github.com/prentice/p2p-remote-link/core/config"
	"github.com/prentice/p2p-remote-link/core/telemetry"
)

const udpSocketBufferBytes = 4 * 1024 * 1024 // 4 MB socket buffer prevents Windows keyframe burst drops

var (
	rtspPacketSize1392 = []byte("packetSize:1392")
	rtspPacketSize1024 = []byte("packetSize:1024")
)

func tuneUDPSocket(conn net.Conn) {
	if u, ok := conn.(*net.UDPConn); ok {
		_ = u.SetReadBuffer(udpSocketBufferBytes)
		_ = u.SetWriteBuffer(udpSocketBufferBytes)
	}
}

func rewriteRTSPPacketSize(buf []byte) {
	// Equal-length in-place replacement (15 bytes -> 15 bytes): preserves RTSP Content-Length
	// and lets Sunshine emit single-packet 1024B video datagrams over Tailcat (zero fragmentation).
	// Encrypted RTSP streams do not match this ASCII token and pass through untouched.
	for {
		idx := bytes.Index(buf, rtspPacketSize1392)
		if idx < 0 {
			return
		}
		copy(buf[idx:idx+len(rtspPacketSize1024)], rtspPacketSize1024)
		buf = buf[idx+len(rtspPacketSize1024):]
	}
}

// BackendDialer abstracts how the client opens an upstream TCP or UDP channel
// for whichever route mode (tailcat-public, tailcat-selfhosted, relay-direct) is active.
type BackendDialer interface {
	DialTCP(ctx context.Context, port uint16) (net.Conn, error)
	DialUDP(ctx context.Context, port uint16) (net.Conn, error)
	MaxUDPPayload() int
	UseUDPFraming() bool
	Mode() config.RouteMode
}

// DirectServerDialer forwards directly to a remote server host (e.g. 47.108.251.233 via frp).
type DirectServerDialer struct {
	Host string
}

func (d *DirectServerDialer) DialTCP(ctx context.Context, port uint16) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, "tcp", net.JoinHostPort(d.Host, strconv.Itoa(int(port))))
}

func (d *DirectServerDialer) DialUDP(ctx context.Context, port uint16) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, "udp", net.JoinHostPort(d.Host, strconv.Itoa(int(port))))
}

func (d *DirectServerDialer) MaxUDPPayload() int {
	return 1500
}

func (d *DirectServerDialer) UseUDPFraming() bool {
	return false
}

func (d *DirectServerDialer) Mode() config.RouteMode {
	return config.ModeRelayDirect
}

// TailcatDialer forwards channels through a connected tailcat.Client.
type TailcatDialer struct {
	Client    *tailcat.Client
	RouteMode config.RouteMode
}

func (d *TailcatDialer) DialTCP(ctx context.Context, port uint16) (net.Conn, error) {
	return d.Client.DialTCPPort(ctx, port)
}

func (d *TailcatDialer) DialUDP(ctx context.Context, port uint16) (net.Conn, error) {
	return d.Client.DialUDPPort(ctx, port)
}

func (d *TailcatDialer) MaxUDPPayload() int {
	return tailcat.MaxUDPPayload
}

func (d *TailcatDialer) UseUDPFraming() bool {
	return true
}

func (d *TailcatDialer) Mode() config.RouteMode {
	return d.RouteMode
}

// ProxyToLocal bridges a remote Tailcat connection to a local Sunshine TCP/UDP port on the host.
func ProxyToLocal(ctx context.Context, remote net.Conn, targetIP string, ch config.ChannelSpec, counters *telemetry.Counters) {
	defer remote.Close()
	if counters != nil {
		counters.ActiveFlows.Add(1)
		defer counters.ActiveFlows.Add(-1)
	}

	dialer := net.Dialer{Timeout: 4 * time.Second}
	local, err := dialer.DialContext(ctx, ch.Network, net.JoinHostPort(targetIP, strconv.Itoa(int(ch.Port))))
	if err != nil {
		log.Printf("[bridge/host] dial local %s %s:%d failed: %v", ch.Network, targetIP, ch.Port, err)
		return
	}
	defer local.Close()

	stop := context.AfterFunc(ctx, func() {
		local.Close()
		remote.Close()
	})
	defer stop()

	if ch.Network == "tcp" {
		copyBidirectionalTCP(remote, local, ch.Port == 48010, counters)
		return
	}
	tuneUDPSocket(local)
	copyBidirectionalUDP(remote, local, tailcat.MaxUDPPayload, counters)
}

func copyBidirectionalTCP(remote, local net.Conn, optimizeRTSP bool, counters *telemetry.Counters) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		copyStream(local, remote, optimizeRTSP, func(n int64) {
			if counters != nil {
				counters.RxBytes.Add(n)
			}
		})
	}()
	go func() {
		defer wg.Done()
		copyStream(remote, local, false, func(n int64) {
			if counters != nil {
				counters.TxBytes.Add(n)
			}
		})
	}()
	wg.Wait()
}

func copyStream(dst, src net.Conn, optimizeRTSP bool, onBytes func(int64)) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if optimizeRTSP {
				rewriteRTSPPacketSize(buf[:n])
			}
			if onBytes != nil {
				onBytes(int64(n))
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				dst.Close()
				src.Close()
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				dst.Close()
				src.Close()
				return
			}
			if hc, ok := dst.(interface{ CloseWrite() error }); ok {
				_ = hc.CloseWrite()
			}
			return
		}
	}
}

func copyBidirectionalUDP(remote, local net.Conn, maxRemotePayload int, counters *telemetry.Counters) {
	done := make(chan struct{}, 2)
	framer := NewUDPFramer(maxRemotePayload)
	deframer := NewUDPDeframer()

	// remote (Tailcat framed UDP) -> local (raw Sunshine UDP)
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 65535)
		for {
			n, err := remote.Read(buf)
			if err != nil {
				return
			}
			if counters != nil {
				counters.RxBytes.Add(int64(n))
			}
			pkt, ok := deframer.Push(buf[:n])
			if !ok {
				continue
			}
			if _, err := local.Write(pkt); err != nil {
				return
			}
		}
	}()

	// local (raw Sunshine UDP, e.g. 1392B video frames) -> remote (Tailcat framed UDP <= 1232B)
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 65535)
		for {
			n, err := local.Read(buf)
			if err != nil {
				return
			}
			wn, err := framer.WriteDatagram(remote, buf[:n])
			if err != nil {
				return
			}
			if wn == 0 {
				if counters != nil {
					counters.DroppedPackets.Add(1)
				}
				continue
			}
			if counters != nil {
				counters.TxBytes.Add(int64(wn))
			}
		}
	}()

	<-done
	local.Close()
	remote.Close()
	<-done
}

// LocalForwarder binds all configured TCP/UDP ports on 127.0.0.1 on the client device
// and forwards traffic through whichever BackendDialer is currently active.
type LocalForwarder struct {
	bindIP   string
	channels []config.ChannelSpec
	counters *telemetry.Counters

	mu           sync.RWMutex
	dialer       BackendDialer
	tcpListeners []net.Listener
	udpListeners []*net.UDPConn
	udpFlows     map[string]*udpFlowEntry
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

type udpFlowEntry struct {
	remote   net.Conn
	framed   bool
	framer   *UDPFramer
	lastSeen atomic.Int64
	cancel   context.CancelFunc
}

// NewLocalForwarder creates a forwarder bound to bindIP (normally "127.0.0.1").
func NewLocalForwarder(bindIP string, channels []config.ChannelSpec, counters *telemetry.Counters) (*LocalForwarder, error) {
	if err := config.ValidateChannels(channels); err != nil {
		return nil, err
	}
	if bindIP == "" {
		bindIP = "127.0.0.1"
	}
	return &LocalForwarder{
		bindIP:   bindIP,
		channels: channels,
		counters: counters,
		udpFlows: make(map[string]*udpFlowEntry),
	}, nil
}

// SetDialer hot-swaps the active upstream route while keeping 127.0.0.1 listeners open.
func (f *LocalForwarder) SetDialer(d BackendDialer) {
	f.mu.Lock()
	f.dialer = d
	// Close stale UDP flow bindings so subsequent packets re-dial via the new route.
	for k, flow := range f.udpFlows {
		flow.cancel()
		flow.remote.Close()
		delete(f.udpFlows, k)
	}
	f.mu.Unlock()
}

func (f *LocalForwarder) currentDialer() BackendDialer {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.dialer
}

// Start binds all TCP and UDP ports locally and starts serving until Stop is called.
func (f *LocalForwarder) Start(parentCtx context.Context) error {
	ctx, cancel := context.WithCancel(parentCtx)
	f.cancel = cancel

	for _, ch := range f.channels {
		addr := net.JoinHostPort(f.bindIP, strconv.Itoa(int(ch.Port)))
		if ch.Network == "tcp" {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				f.Stop()
				return fmt.Errorf("bind local tcp %s: %w", addr, err)
			}
			f.tcpListeners = append(f.tcpListeners, ln)
			chCopy := ch
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.acceptTCP(ctx, ln, chCopy)
			}()
		} else {
			udpAddr, err := net.ResolveUDPAddr("udp", addr)
			if err != nil {
				f.Stop()
				return fmt.Errorf("resolve local udp %s: %w", addr, err)
			}
			conn, err := net.ListenUDP("udp", udpAddr)
			if err != nil {
				f.Stop()
				return fmt.Errorf("bind local udp %s: %w", addr, err)
			}
			tuneUDPSocket(conn)
			f.udpListeners = append(f.udpListeners, conn)
			chCopy := ch
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.serveUDP(ctx, conn, chCopy)
			}()
		}
	}

	// Reap idle UDP flows every 30s.
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				f.reapIdleUDPFlows(2 * time.Minute)
			}
		}
	}()

	return nil
}

// Stop closes all local listeners and active flows.
func (f *LocalForwarder) Stop() {
	if f.cancel != nil {
		f.cancel()
	}
	for _, ln := range f.tcpListeners {
		ln.Close()
	}
	for _, conn := range f.udpListeners {
		conn.Close()
	}
	f.mu.Lock()
	for k, flow := range f.udpFlows {
		flow.cancel()
		flow.remote.Close()
		delete(f.udpFlows, k)
	}
	f.mu.Unlock()
	f.wg.Wait()
}

func (f *LocalForwarder) acceptTCP(ctx context.Context, ln net.Listener, ch config.ChannelSpec) {
	for {
		localConn, err := ln.Accept()
		if err != nil {
			return
		}
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer localConn.Close()
			d := f.currentDialer()
			if d == nil {
				return
			}
			dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			remoteConn, err := d.DialTCP(dialCtx, ch.Port)
			cancel()
			if err != nil {
				log.Printf("[bridge/client] dial tcp/%d via %s failed: %v", ch.Port, d.Mode(), err)
				return
			}
			defer remoteConn.Close()
			if f.counters != nil {
				f.counters.ActiveFlows.Add(1)
				defer f.counters.ActiveFlows.Add(-1)
			}
			stop := context.AfterFunc(ctx, func() {
				localConn.Close()
				remoteConn.Close()
			})
			defer stop()
			copyBidirectionalTCP(remoteConn, localConn, false, f.counters)
		}()
	}
}

func (f *LocalForwarder) serveUDP(ctx context.Context, localConn *net.UDPConn, ch config.ChannelSpec) {
	buf := make([]byte, 65535)
	for {
		n, clientAddr, err := localConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		d := f.currentDialer()
		if d == nil {
			continue
		}

		flowKey := fmt.Sprintf("%d/%s", ch.Port, clientAddr.String())
		flow, err := f.getOrDialUDPFlow(ctx, flowKey, localConn, clientAddr, ch.Port, d)
		if err != nil {
			log.Printf("[bridge/client] dial udp/%d via %s failed: %v", ch.Port, d.Mode(), err)
			continue
		}
		flow.lastSeen.Store(time.Now().UnixNano())
		if flow.framed {
			wn, werr := flow.framer.WriteDatagram(flow.remote, buf[:n])
			if werr != nil {
				f.removeUDPFlow(flowKey, flow)
				continue
			}
			if f.counters != nil {
				f.counters.TxBytes.Add(int64(wn))
			}
		} else {
			if maxPayload := d.MaxUDPPayload(); maxPayload > 0 && n > maxPayload {
				if f.counters != nil {
					f.counters.DroppedPackets.Add(1)
				}
				continue
			}
			if f.counters != nil {
				f.counters.TxBytes.Add(int64(n))
			}
			if _, err := flow.remote.Write(buf[:n]); err != nil {
				f.removeUDPFlow(flowKey, flow)
			}
		}
	}
}

func (f *LocalForwarder) getOrDialUDPFlow(
	ctx context.Context,
	flowKey string,
	localConn *net.UDPConn,
	clientAddr *net.UDPAddr,
	port uint16,
	d BackendDialer,
) (*udpFlowEntry, error) {
	f.mu.RLock()
	existing := f.udpFlows[flowKey]
	f.mu.RUnlock()
	if existing != nil {
		return existing, nil
	}

	dialCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	remoteConn, err := d.DialUDP(dialCtx, port)
	cancel()
	if err != nil {
		return nil, err
	}

	flowCtx, flowCancel := context.WithCancel(ctx)
	framed := d.UseUDPFraming()
	var framer *UDPFramer
	if framed {
		framer = NewUDPFramer(d.MaxUDPPayload())
	}
	entry := &udpFlowEntry{
		remote: remoteConn,
		framed: framed,
		framer: framer,
		cancel: flowCancel,
	}
	entry.lastSeen.Store(time.Now().UnixNano())

	f.mu.Lock()
	if prev := f.udpFlows[flowKey]; prev != nil {
		f.mu.Unlock()
		flowCancel()
		remoteConn.Close()
		return prev, nil
	}
	f.udpFlows[flowKey] = entry
	f.mu.Unlock()

	if f.counters != nil {
		f.counters.ActiveFlows.Add(1)
	}

	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		defer func() {
			if f.counters != nil {
				f.counters.ActiveFlows.Add(-1)
			}
			f.removeUDPFlow(flowKey, entry)
		}()
		stop := context.AfterFunc(flowCtx, func() { remoteConn.Close() })
		defer stop()
		deframer := NewUDPDeframer()
		rbuf := make([]byte, 65535)
		for {
			rn, rerr := remoteConn.Read(rbuf)
			if rerr != nil {
				return
			}
			entry.lastSeen.Store(time.Now().UnixNano())
			if f.counters != nil {
				f.counters.RxBytes.Add(int64(rn))
			}
			payload := rbuf[:rn]
			if entry.framed {
				var ok bool
				payload, ok = deframer.Push(payload)
				if !ok {
					continue
				}
			}
			if _, werr := localConn.WriteToUDP(payload, clientAddr); werr != nil {
				return
			}
		}
	}()

	return entry, nil
}

func (f *LocalForwarder) removeUDPFlow(flowKey string, target *udpFlowEntry) {
	f.mu.Lock()
	if cur := f.udpFlows[flowKey]; cur == target {
		delete(f.udpFlows, flowKey)
	}
	f.mu.Unlock()
	target.cancel()
	target.remote.Close()
}

func (f *LocalForwarder) reapIdleUDPFlows(idleLimit time.Duration) {
	cutoff := time.Now().Add(-idleLimit).UnixNano()
	var stale []*udpFlowEntry
	f.mu.Lock()
	for k, flow := range f.udpFlows {
		if flow.lastSeen.Load() < cutoff {
			delete(f.udpFlows, k)
			stale = append(stale, flow)
		}
	}
	f.mu.Unlock()
	for _, flow := range stale {
		flow.cancel()
		flow.remote.Close()
	}
}
