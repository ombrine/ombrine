package sctp

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

var lanLossy = vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: 0.1, Reorder: 0.1, Duplicate: 0.05}

// splitPackets cuts fuzz input into packets: each is a 2-byte length then
// that many bytes (truncated at the end).
func splitPackets(b []byte, max int) [][]byte {
	var out [][]byte
	for len(b) >= 2 && len(out) < max {
		n := int(binary.BigEndian.Uint16(b))
		b = b[2:]
		if n > len(b) {
			n = len(b)
		}
		out = append(out, b[:n])
		b = b[n:]
	}
	return out
}

func joinPackets(ps ...[]byte) []byte {
	var out []byte
	for _, p := range ps {
		out = binary.BigEndian.AppendUint16(out, uint16(len(p)))
		out = append(out, p...)
	}
	return out
}

// fixHeader makes a fuzzed packet pass the port, tag and checksum checks
// of a (mode bits in the first byte of the body choose what to keep).
func fixHeader(a *Association, b []byte) []byte {
	if len(b) < 13 {
		return b
	}
	b = append([]byte(nil), b...)
	mode := b[0]
	binary.BigEndian.PutUint16(b[0:], a.cfg.RemotePort)
	binary.BigEndian.PutUint16(b[2:], a.cfg.LocalPort)
	if mode&1 == 0 {
		binary.BigEndian.PutUint32(b[4:], a.myTag)
	}
	binary.LittleEndian.PutUint32(b[8:], 0)
	if mode&2 != 0 {
		binary.LittleEndian.PutUint32(b[8:], crc32c(b))
	}
	return b
}

func crc32c(b []byte) uint32 {
	w := packetWriter{b: b}
	w.finish(false)
	return binary.LittleEndian.Uint32(b[8:])
}

// fuzzSeeds returns packets recorded from a lossy transfer with stream
// resets and partial reliability (both modes), as fuzz seeds.
func fuzzSeeds(t testing.TB, il bool) [][]byte {
	p := newPair(t, lan, 77, func(side int, c *Config) { c.EnableInterleaving = il })
	var pkts [][]byte
	p.filter = func(from int, b []byte) []byte {
		if from == 1 && len(pkts) < 200 {
			pkts = append(pkts, append([]byte(nil), b...))
		}
		return b
	}
	p.connect(t)
	for i := 0; i < 20; i++ {
		_ = p.B.a.Send(uint16(i%3), 51, payload(uint16(i%3), i, 50+i*300), SendOptions{MaxRetransmits: i % 2, Unordered: i%3 == 0})
	}
	_ = p.B.a.ResetStreams(1)
	p.link.SetConfig(lanLossy)
	_ = p.run(t, nil, 5*time.Second)
	return pkts
}

// recordedSeeds returns the Chromium packets of testdata (see
// recorded_test.go).
func recordedSeeds() [][]byte {
	files, _ := filepath.Glob("testdata/chromium-*.bin")
	var out [][]byte
	for _, fn := range files {
		b, _ := os.ReadFile(fn)
		for len(b) >= 2 {
			n := min(int(binary.BigEndian.Uint16(b)), len(b)-2)
			out = append(out, b[2:2+n])
			b = b[2+n:]
		}
	}
	return out
}

func addSeeds(f *testing.F) {
	for _, b := range recordedSeeds() {
		f.Add(false, joinPackets(b))
	}
	for _, il := range []bool{false, true} {
		pkts := fuzzSeeds(f, il)
		for i := 0; i+3 <= len(pkts); i += 3 {
			f.Add(il, joinPackets(pkts[i:i+3]...))
		}
	}
}

// FuzzSCTPPacket feeds arbitrary packets into an established association
// (tags fixed up so they get past the header checks).
func FuzzSCTPPacket(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, il bool, in []byte) {
		p := newPair(t, lan, 5, func(side int, c *Config) { c.EnableInterleaving = il })
		p.connect(t)
		a := p.A.a
		_ = a.Send(1, 51, make([]byte, 3000), SendOptions{MaxRetransmits: -1})
		_ = a.Send(2, 51, make([]byte, 300), SendOptions{MaxRetransmits: 0, Unordered: true})
		a.Poll(p.clk.Now())
		for _, pk := range splitPackets(in, 64) {
			p.clk.Advance(time.Millisecond)
			a.HandlePacket(p.clk.Now(), fixHeader(a, pk))
			checkInvariants(t, a)
			a.Poll(p.clk.Now())
			checkInvariants(t, a)
			a.Events()
		}
		// Time passing must not misbehave either.
		for i := 0; i < 20; i++ {
			p.clk.Advance(time.Second)
			a.Poll(p.clk.Now())
		}
		checkInvariants(t, a)
	})
}

// FuzzSCTPInit drives fresh associations (closed and cookie-wait) with
// arbitrary packets: INIT, INIT ACK and COOKIE ECHO parsing and the
// handshake state machine.
func FuzzSCTPInit(f *testing.F) {
	a := New(Config{Rand: newRand(1)})
	b := New(Config{Rand: newRand(2)})
	now := time.Unix(1_700_000_000, 0)
	a.Connect(now)
	initA, _ := a.Poll(now)
	b.HandlePacket(now, initA[0])
	initAck, _ := b.Poll(now)
	a.HandlePacket(now, initAck[0])
	echo, _ := a.Poll(now)
	f.Add(false, joinPackets(initA[0]))
	f.Add(true, joinPackets(initAck[0], echo[0]))
	f.Add(false, joinPackets(initA[0], echo[0]))
	f.Fuzz(func(t *testing.T, connect bool, in []byte) {
		x := New(Config{Rand: newRand(1)})
		if connect {
			x.Connect(now)
			x.Poll(now)
		}
		for _, pk := range splitPackets(in, 16) {
			if len(pk) > 12 && pk[12] != ctInit {
				pk = fixHeader(x, pk)
			} else if len(pk) > 12 {
				pk = append([]byte(nil), pk...)
				binary.LittleEndian.PutUint32(pk[8:], crc32c(pk))
			}
			x.HandlePacket(now, pk)
			x.Poll(now)
			checkInvariants(t, x)
		}
		// Direct parser entry points.
		_, _ = parseInit(in)
		_, _ = parseParams(in)
		_, _ = x.openCookie(now, in)
	})
}

// FuzzSCTPReassembly feeds structured DATA/I-DATA chunk sequences (and
// FORWARD-TSNs) into an established receiver and checks its accounting.
// Each 8-byte record: tsn offset (1), stream (1), ssn/mid (1), fsn (1),
// flags (1), length (2), kind (1: bit 0 forward-tsn).
func FuzzSCTPReassembly(f *testing.F) {
	f.Add(false, []byte{0, 1, 0, 0, 3, 0, 10, 0, 1, 1, 0, 0, 1, 0, 10, 0})
	f.Add(true, []byte{0, 1, 0, 0, 2, 0, 10, 0, 1, 1, 0, 1, 1, 0, 10, 0, 2, 1, 1, 0, 3, 0, 5, 0})
	f.Add(false, []byte{1, 1, 0, 0, 3, 0, 10, 0, 3, 0, 0, 0, 0, 0, 0, 1, 0, 1, 1, 0, 3, 0, 4, 0})
	f.Fuzz(func(t *testing.T, il bool, in []byte) {
		p, base := established(t, 6, func(side int, c *Config) {
			c.EnableInterleaving = il
			c.Limits.MaxMessageSize = 4096
			c.Limits.ReceiveWindow = 16384
			c.Limits.MaxReassembly = 32768
		})
		a := p.A.a
		for len(in) >= 8 && a.Connected() {
			r := in[:8]
			in = in[8:]
			tsn := base + uint32(r[0])
			if r[7]&1 != 0 {
				v := make([]byte, 4, 12)
				binary.BigEndian.PutUint32(v, tsn)
				typ := uint8(ctForwardTSN)
				if il {
					typ = ctIForwardTSN
					v = binary.BigEndian.AppendUint16(v, uint16(r[1]%4))
					v = binary.BigEndian.AppendUint16(v, uint16(r[4]&1))
					v = binary.BigEndian.AppendUint32(v, uint32(r[2]))
				} else {
					v = binary.BigEndian.AppendUint16(v, uint16(r[1]%4))
					v = binary.BigEndian.AppendUint16(v, uint16(r[2]))
				}
				p.forge().raw(typ, 0, v).send()
			} else {
				n := 1 + int(binary.BigEndian.Uint16(r[5:]))%2000
				w := p.forge()
				if il {
					v := make([]byte, 16+n)
					binary.BigEndian.PutUint32(v, tsn)
					binary.BigEndian.PutUint16(v[4:], uint16(r[1]%4))
					binary.BigEndian.PutUint32(v[8:], uint32(r[2]))
					fl := r[4] & 7
					if fl&flagBegin != 0 {
						binary.BigEndian.PutUint32(v[12:], 53)
					} else {
						binary.BigEndian.PutUint32(v[12:], 1+uint32(r[3]))
					}
					w.raw(ctIData, fl, v)
				} else {
					w.data(tsn, uint16(r[1]%4), uint16(r[2]), r[4]&7, n)
				}
				w.send()
			}
			checkInvariants(t, a)
			if a.rcv.bytes > a.lim.MaxReassembly {
				t.Fatalf("reassembly %d over cap", a.rcv.bytes)
			}
			a.Events()
		}
	})
}

func FuzzParsePacket(f *testing.F) {
	f.Add([]byte{0x13, 0x88, 0x13, 0x88, 1, 2, 3, 4, 0, 0, 0, 0, 0, 3, 0, 4})
	for _, b := range recordedSeeds() {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := parsePacket(b, nil)
		if err != nil {
			return
		}
		for _, c := range p.chunks {
			switch c.typ {
			case ctData, ctIData:
				_, _ = parseData(c)
			case ctSack:
				_, _ = parseSack(c.value, nil)
			case ctForwardTSN, ctIForwardTSN:
				_, _ = parseForwardTSN(c)
			case ctInit, ctInitAck:
				_, _ = parseInit(c.value)
			case ctAbort, ctError:
				_ = parseCauses(c.value)
			default:
				_, _ = parseParams(c.value)
			}
		}
	})
}
