package bridge

import (
	"encoding/binary"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	udpFrameSingle   byte = 0x00
	udpFrameFragment byte = 0x01
	fragHeaderSize        = 5 // [type(1), msgID(2), idx(1), total(1)]
	maxFragCount          = 60
	fragMaxAge            = 250 * time.Millisecond
)

// UDPFramer transparently splits UDP datagrams exceeding maxWirePayload (e.g. Sunshine's
// 1392-byte LAN video packets over Tailcat's 1232-byte limit) using a reusable scratch buffer
// to avoid per-packet heap allocations during high-bitrate video streaming.
type UDPFramer struct {
	maxWire int
	nextID  atomic.Uint32

	writeMu sync.Mutex
	scratch []byte
}

// NewUDPFramer creates a framer targeting maxWire bytes per wire datagram.
func NewUDPFramer(maxWire int) *UDPFramer {
	if maxWire < fragHeaderSize+64 {
		maxWire = 1232
	}
	return &UDPFramer{
		maxWire: maxWire,
		scratch: make([]byte, maxWire),
	}
}

// WriteDatagram writes payload to dst, splitting into fragments only if needed.
func (f *UDPFramer) WriteDatagram(dst net.Conn, payload []byte) (int, error) {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()

	if len(payload)+1 <= f.maxWire {
		f.scratch[0] = udpFrameSingle
		copy(f.scratch[1:], payload)
		n := 1 + len(payload)
		if _, err := dst.Write(f.scratch[:n]); err != nil {
			return 0, err
		}
		return n, nil
	}

	chunkSize := f.maxWire - fragHeaderSize
	total := (len(payload) + chunkSize - 1) / chunkSize
	if total > maxFragCount {
		return 0, nil
	}

	msgID := uint16(f.nextID.Add(1))
	writtenWire := 0
	for i := 0; i < total; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		chunk := payload[start:end]
		f.scratch[0] = udpFrameFragment
		binary.BigEndian.PutUint16(f.scratch[1:3], msgID)
		f.scratch[3] = byte(i)
		f.scratch[4] = byte(total)
		copy(f.scratch[fragHeaderSize:], chunk)
		n := fragHeaderSize + len(chunk)
		if _, err := dst.Write(f.scratch[:n]); err != nil {
			return writtenWire, err
		}
		writtenWire += n
	}
	return writtenWire, nil
}

type fragAssembly struct {
	created time.Time
	total   int
	got     int
	parts   [][]byte
}

// UDPDeframer reassembles framed wire datagrams back into original full-size UDP payloads.
type UDPDeframer struct {
	mu      sync.Mutex
	pending map[uint16]*fragAssembly
	ops     int
}

// NewUDPDeframer constructs a reassembly buffer for one UDP flow.
func NewUDPDeframer() *UDPDeframer {
	return &UDPDeframer{
		pending: make(map[uint16]*fragAssembly, 16),
	}
}

// Push feeds one wire packet. Single-packet frames return a zero-copy subslice of wire;
// multi-fragment frames return a freshly assembled slice once all chunks arrive.
func (d *UDPDeframer) Push(wire []byte) ([]byte, bool) {
	if len(wire) == 0 {
		return nil, false
	}
	switch wire[0] {
	case udpFrameSingle:
		return wire[1:], true

	case udpFrameFragment:
		if len(wire) < fragHeaderSize {
			return nil, false
		}
		msgID := binary.BigEndian.Uint16(wire[1:3])
		idx := int(wire[3])
		total := int(wire[4])
		if total <= 1 || total > maxFragCount || idx >= total {
			return nil, false
		}
		chunk := make([]byte, len(wire)-fragHeaderSize)
		copy(chunk, wire[fragHeaderSize:])

		now := time.Now()
		d.mu.Lock()
		defer d.mu.Unlock()

		d.ops++
		if d.ops%64 == 0 {
			for k, a := range d.pending {
				if now.Sub(a.created) > fragMaxAge {
					delete(d.pending, k)
				}
			}
		}

		asm := d.pending[msgID]
		if asm == nil || asm.total != total || now.Sub(asm.created) > fragMaxAge {
			asm = &fragAssembly{
				created: now,
				total:   total,
				parts:   make([][]byte, total),
			}
			d.pending[msgID] = asm
		}
		if asm.parts[idx] == nil {
			asm.parts[idx] = chunk
			asm.got++
		}
		if asm.got < asm.total {
			return nil, false
		}
		delete(d.pending, msgID)

		totalLen := 0
		for _, p := range asm.parts {
			totalLen += len(p)
		}
		full := make([]byte, 0, totalLen)
		for _, p := range asm.parts {
			full = append(full, p...)
		}
		return full, true

	default:
		// Backward-compatible fallback for unframed raw UDP packets.
		return wire, true
	}
}
