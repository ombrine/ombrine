package dtls

import (
	"bytes"
	"crypto"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
)

// directPump runs two connections against each other without a network
// until nothing is left to send (tests and fuzzers).
func directPump(c, s *Conn, now time.Time, rounds int) {
	for i := 0; i < rounds; i++ {
		oc, _ := c.Poll(now)
		os, _ := s.Poll(now)
		if len(oc) == 0 && len(os) == 0 {
			return
		}
		for _, d := range oc {
			s.HandlePacket(now, d)
		}
		for _, d := range os {
			c.HandlePacket(now, d)
		}
	}
}

func connectedPair(t testing.TB) (c, s *Conn, now time.Time) {
	c, s = newPair(t, pairOpts{})
	now = time.Unix(1e6, 0)
	c.Start(now)
	s.Start(now)
	directPump(c, s, now, 20)
	if c.State() != StateConnected || s.State() != StateConnected {
		t.Fatalf("pair not connected: %v %v (%v / %v)", c.State(), s.State(), c.Err(), s.Err())
	}
	return c, s, now
}

// TLS 1.2 PRF test vector (SHA-256) circulated on the IETF TLS list
// (secret, seed and label as below, 100 bytes of output).
func TestPRFVector(t *testing.T) {
	secret, _ := hex.DecodeString("9bbe436ba940f017b17652849a71db35")
	seed, _ := hex.DecodeString("a0ba9f936cda311827a6f796ffd5198c")
	want, _ := hex.DecodeString("e3f229ba727be17b8d122620557cd453c2aab21d07c3d495329b52d4e61edb5a6b301791e90d35c9c9a46b4e14baf9af0fa022f7077def17abfd3797c0564bab4fbc91666e9def9b97fce34f796789baa48082d122ee42c5a72e5a5110fff70187347b66")
	if got := prf12(crypto.SHA256, secret, "test label", seed, 100); !bytes.Equal(got, want) {
		t.Fatalf("PRF = %x\nwant  %x", got, want)
	}
}

// Recorded Chromium 156 ClientHellos (DTLS 1.3 capable, with a
// post-quantum key share, fragmented over two datagrams) are answered
// with a DTLS 1.2 ServerHello, in either fragment order.
func TestRecordedChromiumClientHello(t *testing.T) {
	files, _ := filepath.Glob("testdata/chromium*-clienthello-*.bin")
	if len(files) == 0 {
		t.Fatal("no recorded hellos")
	}
	testCerts(t)
	for _, f := range files {
		blob, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var dgrams [][]byte
		for len(blob) >= 2 {
			n := int(binary.BigEndian.Uint16(blob))
			dgrams = append(dgrams, blob[2:2+n])
			blob = blob[2+n:]
		}
		for _, reverse := range []bool{false, true} {
			s := New(Config{Role: Server, Certificate: ecCert, SRTPProfiles: allSRTP, VerifyPeer: fpCheck(ecCert)})
			now := time.Unix(5, 0)
			s.Start(now)
			order := dgrams
			if reverse {
				order = [][]byte{dgrams[len(dgrams)-1]}
				order = append(order, dgrams[:len(dgrams)-1]...)
			}
			for _, d := range order {
				if _, err := s.HandlePacket(now, append([]byte(nil), d...)); err != nil {
					t.Fatalf("%s: %v", f, err)
				}
			}
			out, _ := s.Poll(now)
			if len(out) == 0 {
				t.Fatalf("%s (reverse %v): no answer, state %v %v", f, reverse, s.State(), s.Err())
			}
			h, body, _, ok := parseRecordHeader(out[0])
			if !ok || h.typ != ctHandshake || body[0] != typeServerHello {
				t.Fatalf("%s: first record is not a ServerHello", f)
			}
			n := int(body[9])<<16 | int(body[10])<<8 | int(body[11])
			sh, a := parseServerHello(body[12:12+n], func(uint16) bool { return true })
			if a != 0 || sh.version != versionDTLS12 {
				t.Fatalf("%s: ServerHello %v alert %d", f, sh, a)
			}
			if !bytes.Contains(s.transcript, []byte{0, 43}) {
				t.Errorf("%s: recorded hello carries no supported_versions (not a 1.3-capable hello?)", f)
			}
			if s.SRTPProfile() == 0 || s.CipherSuite() == 0 {
				t.Errorf("%s: srtp %#x suite %#x", f, s.SRTPProfile(), s.CipherSuite())
			}
		}
	}
	// The parsed hello lists DTLS 1.3 (0xfefc) and 1.2.
	blob, _ := os.ReadFile(files[0])
	var msg []byte
	for len(blob) >= 2 {
		n := int(binary.BigEndian.Uint16(blob))
		d := blob[2 : 2+n]
		blob = blob[2+n:]
		msg = append(msg, d[13+12:]...)
	}
	ch, a := parseClientHello(msg)
	if a != 0 {
		t.Fatalf("parse recorded hello: alert %d", a)
	}
	if !contains(ch.versions, 0xfefc) || !contains(ch.versions, versionDTLS12) {
		t.Errorf("supported_versions %x", ch.versions)
	}
}

// Self-interop under loss, reordering, duplication and jitter: the
// handshake completes within the 30 s deadline.
func TestLossMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	for _, loss := range []float64{0, 0.1, 0.2, 0.3} {
		cfg := vnet.LinkConfig{Delay: 20 * time.Millisecond, Jitter: 15 * time.Millisecond, Loss: loss, Duplicate: 0.1, Reorder: 0.2, ReorderDelay: 30 * time.Millisecond}
		seeds := 100
		fails := 0
		var worst, total time.Duration
		for seed := 1; seed <= seeds; seed++ {
			c, s := newPair(t, pairOpts{})
			l := newLink(t, c, s, cfg, cfg, uint64(seed)+uint64(loss*1000))
			took := l.handshake(31 * time.Second)
			if c.State() != StateConnected || s.State() != StateConnected {
				fails++
				continue
			}
			total += took
			worst = max(worst, took)
			// And data flows.
			l.send(c, []byte("x"))
		}
		ok := seeds - fails
		t.Logf("loss %.0f%%: %d/%d connected, mean %v, worst %v", loss*100, ok, seeds, total/time.Duration(max(ok, 1)), worst)
		limit := 0
		if loss >= 0.3 {
			limit = seeds * 5 / 100 // 30% loss each way: at most 5% may miss 30 s
		}
		if fails > limit {
			t.Errorf("loss %.0f%%: %d of %d handshakes failed", loss*100, fails, seeds)
		}
	}
}

// Small MTU and big certificates: every datagram fits, messages are
// fragmented and reassembled, also under loss.
func TestFragmentation(t *testing.T) {
	testCerts(t)
	for _, loss := range []float64{0, 0.1} {
		c, s := newPair(t, pairOpts{clientCert: rsa4096Cert, serverCert: rsa4096Cert, mtu: 256})
		cfg := vnet.LinkConfig{Delay: 10 * time.Millisecond, Loss: loss, MTU: 256}
		l := newLink(t, c, s, cfg, cfg, 9)
		big := 0
		l.tamper = func(from *Conn, d []byte) [][]byte {
			if len(d) > 256 {
				big++
			}
			return [][]byte{d}
		}
		l.handshake(31 * time.Second)
		if c.State() != StateConnected || s.State() != StateConnected {
			t.Fatalf("loss %v: %v %v (%v / %v)", loss, c.State(), s.State(), c.Err(), s.Err())
		}
		if big > 0 {
			t.Fatalf("%d datagrams over the MTU", big)
		}
		if l.sent[s] < 8 {
			t.Errorf("server sent only %d datagrams: no fragmentation?", l.sent[s])
		}
		if c.MaxAppData() != 256-13-24 {
			t.Errorf("MaxAppData %d", c.MaxAppData())
		}
	}
}

// Re-fragments every epoch-0 handshake record into small overlapping
// pieces delivered out of order (one datagram each).
func overlapFragments(rng *rand.Rand, d []byte, seq *uint64) [][]byte {
	var out [][]byte
	for len(d) > 0 {
		h, body, rest, ok := parseRecordHeader(d)
		if !ok {
			break
		}
		rec := d[:len(d)-len(rest)]
		d = rest
		if h.epoch != 0 || h.typ != ctHandshake {
			out = append(out, append([]byte(nil), rec...))
			continue
		}
		for len(body) >= 12 {
			typ := body[0]
			length := int(body[1])<<16 | int(body[2])<<8 | int(body[3])
			seq := uint16(body[4])<<8 | uint16(body[5])
			off := int(body[6])<<16 | int(body[7])<<8 | int(body[8])
			flen := int(body[9])<<16 | int(body[10])<<8 | int(body[11])
			frag := body[12 : 12+flen]
			body = body[12+flen:]
			for p := 0; p < flen || (flen == 0 && p == 0); p += 40 {
				end := min(p+70, flen)
				f := appendHandshakeHeader(nil, typ, length, seq, off+p, end-p)
				f = append(f, frag[p:end]...)
				out = append(out, f) // record header added after shuffling
				if flen == 0 {
					break
				}
			}
		}
	}
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	for i, f := range out {
		if f[0] == ctHandshake || f[0] == ctChangeCipherSpec || f[0] == ctAlert || f[0] == ctApplicationData {
			if _, _, _, ok := parseRecordHeader(f); ok && len(f) >= recordHeaderLen && (f[1] == 0xfe) {
				continue // an untouched record (epoch 1 or CCS)
			}
		}
		// Increasing record numbers in delivery order, as a real sender.
		*seq++
		out[i] = append(appendRecordHeader(nil, ctHandshake, 0, 1<<40+*seq, len(f)), f...)
	}
	return out
}

func TestOverlappingReorderedFragments(t *testing.T) {
	c, s := newPair(t, pairOpts{})
	l := newLink(t, c, s, lan, lan, 11)
	rng := rand.New(rand.NewPCG(1, 2))
	seqs := map[*Conn]*uint64{c: new(uint64), s: new(uint64)}
	l.tamper = func(from *Conn, d []byte) [][]byte { return overlapFragments(rng, d, seqs[from]) }
	l.handshake(31 * time.Second)
	if c.State() != StateConnected || s.State() != StateConnected {
		t.Fatalf("%v %v (%v / %v)", c.State(), s.State(), c.Err(), s.Err())
	}
}

// A HelloVerifyRequest (we never send one as a server, but answer one as
// a client): the client re-sends its hello with the cookie and
// message_seq 1; the server follows the client's numbering.
func TestHelloVerifyRequest(t *testing.T) {
	c, s := newPair(t, pairOpts{})
	l := newLink(t, c, s, lan, lan, 12)
	first := true
	var ch2 []byte
	l.tamper = func(from *Conn, d []byte) [][]byte {
		if from != c {
			return [][]byte{d}
		}
		if first {
			first = false
			body := marshalHelloVerifyRequest(versionDTLS12, []byte("cookie!"))
			hvr := appendHandshakeHeader(nil, typeHelloVerifyRequest, len(body), 0, 0, len(body))
			hvr = append(hvr, body...)
			rec := append(appendRecordHeader(nil, ctHandshake, 0, 0, len(hvr)), hvr...)
			l.clk.At(l.clk.Now().Add(5*time.Millisecond), func() { l.deliver(c, rec) })
			return nil
		}
		if ch2 == nil {
			ch2 = append([]byte(nil), d...)
		}
		return [][]byte{d}
	}
	l.handshake(10 * time.Second)
	if c.State() != StateConnected || s.State() != StateConnected {
		t.Fatalf("%v %v (%v / %v)", c.State(), s.State(), c.Err(), s.Err())
	}
	_, body, _, _ := parseRecordHeader(ch2)
	if seq := uint16(body[4])<<8 | uint16(body[5]); seq != 1 {
		t.Errorf("second ClientHello message_seq %d", seq)
	}
	ch, _ := parseClientHello(body[12:])
	if string(ch.cookie) != "cookie!" {
		t.Errorf("cookie %q", ch.cookie)
	}
	// Too many HelloVerifyRequests fail the client.
	c2 := New(Config{Role: Client, Certificate: ecCert, VerifyPeer: fpCheck(ecCert2)})
	now := time.Unix(1, 0)
	c2.Start(now)
	for i := 0; i <= maxHVR; i++ {
		c2.Poll(now)
		body := marshalHelloVerifyRequest(versionDTLS12, []byte{byte(i)})
		hvr := append(appendHandshakeHeader(nil, typeHelloVerifyRequest, len(body), uint16(i), 0, len(body)), body...)
		c2.HandlePacket(now, append(appendRecordHeader(nil, ctHandshake, 0, uint64(i), len(hvr)), hvr...))
	}
	if c2.State() != StateFailed {
		t.Errorf("client followed %d HelloVerifyRequests", maxHVR+1)
	}
}

func TestRenegotiationRefused(t *testing.T) {
	c, s, now := connectedPair(t)
	for _, attacker := range []*Conn{c, s} {
		victim := s
		typ := typeClientHello
		if attacker == s {
			victim, typ = c, typeHelloRequest
		}
		body := []byte{}
		if typ == typeClientHello {
			body = c.ourClientHello().marshal()
		}
		msg := appendHandshakeHeader(nil, typ, len(body), 9, 0, len(body))
		msg = append(msg, body...)
		rec := attacker.appendRecord(nil, ctHandshake, 1, msg)
		if _, err := victim.HandlePacket(now, rec); err != nil {
			t.Fatal(err)
		}
		out, _ := victim.Poll(now)
		if len(out) != 1 {
			t.Fatalf("expected one no_renegotiation alert, got %d datagrams", len(out))
		}
		h, b, _, _ := parseRecordHeader(out[0])
		pt, ok := attacker.read1.open(h, b)
		if !ok || h.typ != ctAlert || pt[0] != alertLevelWarning || pt[1] != alertNoRenegotiation {
			t.Fatalf("answer %v %x", ok, pt)
		}
		attacker.HandlePacket(now, out[0])
		if victim.State() != StateConnected || attacker.State() != StateConnected {
			t.Fatal("renegotiation attempt broke the connection")
		}
	}
	d, _ := c.Seal([]byte("still here"))
	if app, _ := s.HandlePacket(now, d); len(app) != 1 || string(app[0]) != "still here" {
		t.Fatal("data after refused renegotiation")
	}
}

func TestReplayAndTamperedRecords(t *testing.T) {
	c, s, now := connectedPair(t)
	d, _ := c.Seal([]byte("once"))
	first := append([]byte(nil), d...)
	if app, _ := s.HandlePacket(now, append([]byte(nil), first...)); len(app) != 1 {
		t.Fatal("first delivery")
	}
	if app, _ := s.HandlePacket(now, append([]byte(nil), first...)); len(app) != 0 {
		t.Fatal("replay delivered")
	}
	if s.Stats().Replays != 1 {
		t.Errorf("replays %d", s.Stats().Replays)
	}
	d, _ = c.Seal([]byte("tamper me"))
	for i := range d {
		bad := append([]byte(nil), d...)
		bad[i] ^= 0x20
		if app, err := s.HandlePacket(now, bad); len(app) != 0 || err != nil {
			t.Fatalf("byte %d: tampered record delivered or fatal: %q %v", i, app, err)
		}
	}
	if app, _ := s.HandlePacket(now, d); len(app) != 1 || string(app[0]) != "tamper me" {
		t.Fatal("original after tampered copies")
	}
	// Older than the 64-record window.
	old, _ := c.Seal([]byte("old"))
	for i := 0; i < 70; i++ {
		x, _ := c.Seal([]byte("new"))
		s.HandlePacket(now, x)
	}
	if app, _ := s.HandlePacket(now, old); len(app) != 0 {
		t.Fatal("record older than the window delivered")
	}
	if s.State() != StateConnected {
		t.Fatal(s.Err())
	}
}

func TestHostilePeer(t *testing.T) {
	testCerts(t)
	t.Run("garbage", func(t *testing.T) {
		c, s, now := connectedPair(t)
		rng := rand.New(rand.NewPCG(3, 4))
		for i := 0; i < 5000; i++ {
			b := make([]byte, rng.IntN(300))
			for j := range b {
				b[j] = byte(rng.Uint32())
			}
			if len(b) > 0 && i%2 == 0 {
				b[0] = byte(20 + rng.IntN(4))
			}
			if len(b) > 3 && i%3 == 0 {
				b[1], b[2] = 0xfe, 0xfd
			}
			c.HandlePacket(now, b)
			s.HandlePacket(now, append([]byte(nil), b...))
		}
		if c.State() != StateConnected || s.State() != StateConnected {
			t.Fatalf("garbage broke the connection: %v %v", c.Err(), s.Err())
		}
		d, _ := c.Seal([]byte("ok"))
		if app, _ := s.HandlePacket(now, d); len(app) != 1 {
			t.Fatal("no data after garbage")
		}
	})
	t.Run("unauthenticated alerts after keys", func(t *testing.T) {
		c, s, now := connectedPair(t)
		for i := 0; i < 1000; i++ {
			a := append(appendRecordHeader(nil, ctAlert, 0, uint64(1000+i), 2), alertLevelFatal, alertHandshakeFailure)
			c.HandlePacket(now, a)
			s.HandlePacket(now, append([]byte(nil), a...))
		}
		if c.State() != StateConnected || s.State() != StateConnected {
			t.Fatal("plaintext fatal alert accepted after the handshake")
		}
	})
	t.Run("authenticated warning spam", func(t *testing.T) {
		c, s, now := connectedPair(t)
		start := time.Now()
		for i := 0; i < 20000; i++ {
			a := c.appendRecord(nil, ctAlert, 1, []byte{alertLevelWarning, alertUserCanceled})
			s.HandlePacket(now, a)
		}
		if s.State() != StateConnected || time.Since(start) > 5*time.Second {
			t.Fatalf("alert spam: %v after %v", s.State(), time.Since(start))
		}
		a := c.appendRecord(nil, ctAlert, 1, []byte{alertLevelFatal, alertInternalError})
		if _, err := s.HandlePacket(now, a); err == nil || s.State() != StateFailed {
			t.Fatal("authenticated fatal alert ignored")
		}
	})
	t.Run("fatal alert during handshake", func(t *testing.T) {
		c := New(Config{Role: Client, Certificate: ecCert, VerifyPeer: fpCheck(ecCert2)})
		now := time.Unix(1, 0)
		c.Start(now)
		a := append(appendRecordHeader(nil, ctAlert, 0, 0, 2), alertLevelFatal, alertHandshakeFailure)
		if _, err := c.HandlePacket(now, a); err == nil || c.State() != StateFailed {
			t.Fatal("handshake fatal alert ignored")
		}
	})
	t.Run("oversized message", func(t *testing.T) {
		s := New(Config{Role: Server, Certificate: ecCert, VerifyPeer: fpCheck(ecCert)})
		now := time.Unix(1, 0)
		s.Start(now)
		f := appendHandshakeHeader(nil, typeClientHello, 1<<24-1, 0, 0, 10)
		f = append(f, make([]byte, 10)...)
		s.HandlePacket(now, append(appendRecordHeader(nil, ctHandshake, 0, 0, len(f)), f...))
		if s.State() != StateFailed || !errors.Is(s.Err(), rtc.ErrTooLarge) {
			t.Fatalf("16 MiB message: %v %v", s.State(), s.Err())
		}
	})
	t.Run("reassembly budget", func(t *testing.T) {
		s := New(Config{Role: Server, Certificate: ecCert, VerifyPeer: fpCheck(ecCert), Limits: Limits{MaxReassembly: 64 << 10}})
		now := time.Unix(1, 0)
		s.Start(now)
		// Partial fragments of many future messages, each just under the
		// per-message cap: the total cap fails the handshake.
		for seq := 0; seq < maxAhead && s.State() == StateHandshaking; seq++ {
			f := appendHandshakeHeader(nil, typeClientHello, 30<<10, uint16(seq+1), 0, 10)
			f = append(f, make([]byte, 10)...)
			s.HandlePacket(now, append(appendRecordHeader(nil, ctHandshake, 0, uint64(seq), len(f)), f...))
		}
		if s.State() != StateFailed || !errors.Is(s.Err(), rtc.ErrTooLarge) {
			t.Fatalf("reassembly cap: %v %v (buffered %d)", s.State(), s.Err(), s.fragBytes)
		}
	})
	t.Run("future epochs and types", func(t *testing.T) {
		c, s, now := connectedPair(t)
		for e := 2; e < 300; e++ {
			r := append(appendRecordHeader(nil, ctApplicationData, uint16(e), 1, 40), make([]byte, 40)...)
			s.HandlePacket(now, r)
			r = append(appendRecordHeader(nil, byte(e), 1, uint64(e), 40), make([]byte, 40)...)
			s.HandlePacket(now, r)
		}
		if s.State() != StateConnected || s.Stats().RecordsDropped+s.Stats().DecryptFailures < 500 {
			t.Fatalf("%v %+v", s.State(), s.Stats())
		}
		_ = c
	})
	t.Run("pending epoch-1 flood", func(t *testing.T) {
		s := New(Config{Role: Server, Certificate: ecCert, VerifyPeer: fpCheck(ecCert)})
		now := time.Unix(1, 0)
		s.Start(now)
		for i := 0; i < 10000; i++ {
			r := append(appendRecordHeader(nil, ctHandshake, 1, uint64(i), 1000), make([]byte, 1000)...)
			s.HandlePacket(now, r)
		}
		if len(s.pending) > maxPendingRecords || s.pendingSz > maxPendingBytes {
			t.Fatalf("pending grew to %d records, %d bytes", len(s.pending), s.pendingSz)
		}
	})
	t.Run("early data cap", func(t *testing.T) {
		c, s := newPair(t, pairOpts{clientVerify: func([]byte) error { return ErrVerifyLater }, limits: Limits{MaxEarlyData: 4096}})
		now := time.Unix(1, 0)
		c.Start(now)
		s.Start(now)
		directPump(c, s, now, 20)
		if c.State() != StateAwaitingFingerprint {
			t.Fatal(c.State())
		}
		for i := 0; i < 100; i++ {
			d, _ := s.Seal(make([]byte, 1000))
			c.HandlePacket(now, d)
		}
		if c.earlySz > 4096 || c.Stats().EarlyDataDropped == 0 {
			t.Fatalf("parked %d bytes, dropped %d", c.earlySz, c.Stats().EarlyDataDropped)
		}
	})
	t.Run("hello flood after connection", func(t *testing.T) {
		c, s, now := connectedPair(t)
		ch := c.ourClientHello().marshal()
		f := appendHandshakeHeader(nil, typeClientHello, len(ch), 0, 0, len(ch))
		f = append(f, ch...)
		out := 0
		for i := 0; i < 1000; i++ {
			s.HandlePacket(now.Add(time.Duration(i)*time.Millisecond), append(appendRecordHeader(nil, ctHandshake, 0, uint64(100+i), len(f)), f...))
			o, _ := s.Poll(now.Add(time.Duration(i) * time.Millisecond))
			out += len(o)
		}
		if s.State() != StateConnected {
			t.Fatal(s.Err())
		}
		// Retransmissions of the final flight are rate limited (250 ms).
		if out > 8 {
			t.Errorf("%d datagrams sent in answer to 1000 old hellos within 1 s", out)
		}
		_ = c
	})
	t.Run("peer certificate limits", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			o    pairOpts
		}{
			{"chain too large", pairOpts{serverCert: rsa4096Cert, limits: Limits{MaxCertificateChain: 600}}},
			{"rsa too large", pairOpts{serverCert: rsa4096Cert, limits: Limits{MaxRSABits: 2048}}},
			{"rsa too small", pairOpts{serverCert: rsaCert, limits: Limits{MinRSABits: 3072}}},
		} {
			c, s := newPair(t, tc.o)
			now := time.Unix(1, 0)
			c.Start(now)
			s.Start(now)
			directPump(c, s, now, 20)
			if c.State() != StateFailed {
				t.Errorf("%s: client %v", tc.name, c.State())
			}
		}
	})
}

func TestZeroAllocAppData(t *testing.T) {
	c, s, now := connectedPair(t)
	payload := make([]byte, 1000)
	buf := make([]byte, 0, 1200)
	in := make([]byte, 1200)
	// Warm up internal slices.
	d, _ := c.SealTo(buf, payload)
	s.HandlePacket(now, d)
	allocs := testing.AllocsPerRun(100, func() {
		d, err := c.SealTo(buf, payload)
		if err != nil {
			t.Fatal(err)
		}
		n := copy(in, d)
		if app, _ := s.HandlePacket(now, in[:n]); len(app) != 1 {
			t.Fatal("no data")
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations per record", allocs)
	}
}

func TestPanicGuard(t *testing.T) {
	c, _, now := connectedPair(t)
	c.read1 = nil
	c.window[1] = replayWindow{}
	c.pending = append(c.pending, nil) // corrupt internal state on purpose
	c.read1 = &cipherState{}           // nil AEAD: open panics
	r := append(appendRecordHeader(nil, ctApplicationData, 1, 5, 40), make([]byte, 40)...)
	_, err := c.HandlePacket(now, r)
	if err == nil || c.State() != StateFailed {
		t.Fatalf("panic not contained: %v %v", c.State(), err)
	}
	_ = err.Error()
}
