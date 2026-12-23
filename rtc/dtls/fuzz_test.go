package dtls

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// Fuzz inputs that carry several datagrams use [len16][datagram]...; an
// input that does not split is taken as one datagram.
func splitDatagrams(data []byte) [][]byte {
	var out [][]byte
	rest := data
	for len(rest) >= 2 {
		n := int(binary.BigEndian.Uint16(rest))
		if n > len(rest)-2 {
			break
		}
		out = append(out, rest[2:2+n])
		rest = rest[2+n:]
	}
	if len(out) == 0 || len(rest) != 0 {
		return [][]byte{data}
	}
	return out
}

func joinDatagrams(ds [][]byte) []byte {
	var b []byte
	for _, d := range ds {
		b = binary.BigEndian.AppendUint16(b, uint16(len(d)))
		b = append(b, d...)
	}
	return b
}

// recorded flights of one real handshake, for seeds.
var (
	flightsOnce            sync.Once
	clientFlights, srvFlts [][]byte // datagrams each side sent, in order
	connectedApp           [][]byte // records sent after the handshake
)

func recordFlights(t testing.TB) {
	testCerts(t)
	flightsOnce.Do(func() {
		c, s := newPair(t, pairOpts{})
		now := time.Unix(1e6, 0)
		c.Start(now)
		s.Start(now)
		for i := 0; i < 20; i++ {
			oc, _ := c.Poll(now)
			osv, _ := s.Poll(now)
			if len(oc)+len(osv) == 0 {
				break
			}
			for _, d := range oc {
				clientFlights = append(clientFlights, append([]byte(nil), d...))
				s.HandlePacket(now, d)
			}
			for _, d := range osv {
				srvFlts = append(srvFlts, append([]byte(nil), d...))
				c.HandlePacket(now, d)
			}
		}
		d, _ := c.Seal([]byte("data"))
		connectedApp = append(connectedApp, d, c.Close())
	})
}

func addSeeds(f *testing.F, ds [][]byte) {
	f.Add(joinDatagrams(ds))
	for _, d := range ds {
		f.Add(d)
	}
	for _, p := range []string{"testdata/chromium*-clienthello-*.bin"} {
		files, _ := filepath.Glob(p)
		for _, fn := range files {
			if b, err := os.ReadFile(fn); err == nil {
				f.Add(b)
			}
		}
	}
}

// FuzzDTLSRecord: arbitrary datagrams into a connected pair never break
// it (nothing unauthenticated can), never panic, and data still flows.
func FuzzDTLSRecord(f *testing.F) {
	recordFlights(f)
	addSeeds(f, append(append([][]byte{}, srvFlts...), connectedApp...))
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			c, s, now := connectedPair(t)
			for _, d := range splitDatagrams(data) {
				c.HandlePacket(now, append([]byte(nil), d...))
				s.HandlePacket(now, append([]byte(nil), d...))
			}
			c.Poll(now)
			s.Poll(now)
			if c.State() != StateConnected || s.State() != StateConnected {
				t.Fatalf("unauthenticated input changed state: %v %v (%v / %v)", c.State(), s.State(), c.Err(), s.Err())
			}
			d, _ := c.Seal([]byte("after"))
			if app, _ := s.HandlePacket(now, d); len(app) != 1 || string(app[0]) != "after" {
				t.Fatal("data no longer flows")
			}
		}, data)
	})
}

// FuzzDTLSHandshakeServer drives a server with arbitrary client flights.
func FuzzDTLSHandshakeServer(f *testing.F) {
	recordFlights(f)
	addSeeds(f, clientFlights)
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			s := New(Config{Role: Server, Certificate: ecCert2, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert)})
			now := time.Unix(1e6, 0)
			s.Start(now)
			for i, d := range splitDatagrams(data) {
				s.HandlePacket(now.Add(time.Duration(i)*time.Second), d)
				s.Poll(now.Add(time.Duration(i) * time.Second))
			}
			if s.State() == StateConnected {
				// The server's random is fresh: no recorded flight can finish.
				t.Fatal("server connected to a replayed/forged client")
			}
		}, data)
	})
}

// FuzzDTLSHandshakeClient drives a started client with arbitrary server
// flights.
func FuzzDTLSHandshakeClient(f *testing.F) {
	recordFlights(f)
	addSeeds(f, srvFlts)
	recoverPanics = false
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			c := New(Config{Role: Client, Certificate: ecCert, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert2)})
			now := time.Unix(1e6, 0)
			c.Start(now)
			c.Poll(now)
			for i, d := range splitDatagrams(data) {
				c.HandlePacket(now.Add(time.Duration(i)*time.Second), d)
				c.Poll(now.Add(time.Duration(i) * time.Second))
			}
			if c.State() == StateConnected {
				t.Fatal("client connected to a replayed/forged server")
			}
		}, data)
	})
}

// FuzzDTLSHandshakeMITM runs a real client and server and lets the fuzzer
// rewrite the datagrams between them (flip, truncate, drop, duplicate,
// swap). Whatever happens, nothing panics, and if both sides connect
// their keys agree and data flows (an on-path change that is not
// detected would break this).
func FuzzDTLSHandshakeMITM(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 5, 0x40, 1, 30, 0, 2, 3, 0})
	f.Add([]byte{3, 0, 0, 4, 1, 1, 2, 2, 2})
	recoverPanics = false
	testCerts(f)
	f.Fuzz(func(t *testing.T, ops []byte) {
		fuzzcheck.Run(t, func() {
			c, s := newPair(t, pairOpts{})
			now := time.Unix(1e6, 0)
			c.Start(now)
			s.Start(now)
			op := 0
			next := func() byte {
				if op >= len(ops) {
					return 0xff
				}
				op++
				return ops[op-1]
			}
			mutate := func(d []byte) [][]byte {
				switch k := next(); k % 8 {
				case 0: // flip a byte
					pos, bit := int(next())<<4|int(next()), next()
					if len(d) > 0 {
						d[pos%len(d)] ^= 1 << (bit % 8)
					}
				case 1: // truncate
					if n := int(next()) << 2; n < len(d) {
						d = d[:n]
					}
				case 2: // drop
					return nil
				case 3: // duplicate
					return [][]byte{d, append([]byte(nil), d...)}
				}
				return [][]byte{d}
			}
			for round := 0; round < 40; round++ {
				t2 := now.Add(time.Duration(round) * 700 * time.Millisecond)
				oc, _ := c.Poll(t2)
				osv, _ := s.Poll(t2)
				for _, d := range oc {
					for _, m := range mutate(d) {
						s.HandlePacket(t2, m)
					}
				}
				for _, d := range osv {
					for _, m := range mutate(d) {
						c.HandlePacket(t2, m)
					}
				}
				if (c.State() == StateConnected || c.State() == StateFailed) && (s.State() == StateConnected || s.State() == StateFailed) {
					break
				}
			}
			if c.State() == StateConnected && s.State() == StateConnected {
				a, _ := c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 60)
				b, _ := s.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 60)
				if !bytes.Equal(a, b) {
					t.Fatal("both connected with different keys")
				}
				d, _ := c.Seal([]byte("x"))
				if app, _ := s.HandlePacket(now, d); len(app) != 1 {
					t.Fatal("connected but data does not flow")
				}
			}
		}, ops)
	})
}

// FuzzDTLSReassembly feeds a real ClientHello to a server as fragments
// chosen by the fuzzer (offset, length, optional corruption), plus
// arbitrary extra fragments.
func FuzzDTLSReassembly(f *testing.F) {
	recordFlights(f)
	f.Add([]byte{0, 0, 0xff, 0xff})
	f.Add([]byte{0, 50, 0, 50, 0, 0, 0, 60, 0, 100, 1, 0})
	recoverPanics = false
	f.Fuzz(func(t *testing.T, plan []byte) {
		fuzzcheck.Run(t, func() {
			_, body, _, ok := parseRecordHeader(clientFlights[0])
			if !ok {
				t.Fatal("seed")
			}
			msg := body[12:]
			s := New(Config{Role: Server, Certificate: ecCert2, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert), Limits: Limits{MaxReassembly: 8 << 10, MaxHandshakeMessage: 4 << 10}})
			now := time.Unix(1, 0)
			s.Start(now)
			rseq := uint64(0)
			for len(plan) >= 4 {
				off := int(plan[0])<<8 | int(plan[1])
				n := int(plan[2])<<8 | int(plan[3])
				plan = plan[4:]
				var flags byte
				if len(plan) > 0 {
					flags, plan = plan[0], plan[1:]
				}
				length, seq, typ := len(msg), uint16(0), typeClientHello
				if flags&1 != 0 {
					length = off + n + int(flags) // inconsistent length
				}
				if flags&2 != 0 {
					seq = uint16(flags >> 4)
				}
				if flags&4 != 0 {
					typ = flags
				}
				var frag []byte
				if off <= len(msg) {
					frag = msg[off:min(off+n, len(msg))]
				}
				if flags&8 != 0 {
					frag = bytes.Repeat([]byte{flags}, n%2000)
				}
				h := appendHandshakeHeader(nil, typ, length, seq, off, len(frag))
				rec := appendRecordHeader(nil, ctHandshake, 0, rseq, len(h)+len(frag))
				rseq++
				s.HandlePacket(now, append(append(rec, h...), frag...))
			}
			s.Poll(now)
			if s.fragBytes > 8<<10 {
				t.Fatalf("reassembly holds %d bytes", s.fragBytes)
			}
		}, plan)
	})
}

// FuzzDTLSMessages runs every handshake message parser on arbitrary bytes.
func FuzzDTLSMessages(f *testing.F) {
	recordFlights(f)
	for _, d := range append(append([][]byte{}, clientFlights...), srvFlts...) {
		for len(d) > recordHeaderLen {
			h, body, rest, ok := parseRecordHeader(d)
			if !ok {
				break
			}
			if h.typ == ctHandshake && h.epoch == 0 && len(body) > 12 {
				f.Add(body[12:])
			}
			d = rest
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if ch, a := parseClientHello(b); a == 0 {
				// Re-marshal what we understood: it must parse again.
				if _, a := parseClientHello(ch.marshal()); a != 0 {
					t.Fatalf("re-marshalled ClientHello does not parse")
				}
			}
			if sh, a := parseServerHello(b, func(uint16) bool { return true }); a == 0 {
				if _, a := parseServerHello(sh.marshal(), func(uint16) bool { return true }); a != 0 {
					t.Fatalf("re-marshalled ServerHello does not parse")
				}
			}
			parseHelloVerifyRequest(b)
			if chain, a := parseCertificate(b, 16<<10); a == 0 {
				for _, c := range chain {
					parsePeerCertificate(c, Limits{}.withDefaults())
				}
			}
			parseServerKeyExchange(b)
			parseCertificateRequest(b)
			parseDigitallySigned(b)
			parseClientKeyExchange(b)
			parseRecordHeader(b)
		}, b)
	})
}
