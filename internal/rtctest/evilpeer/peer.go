package evilpeer

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"net/netip"
	"strings"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc/dtls"
	"browser/rtc/srtp"
)

// Config describes the hostile peer.
type Config struct {
	Host  *vnet.Host
	Clock *vnet.Clock
	// Addr is the address of Host the peer listens on.
	Addr netip.Addr
	// Active makes the peer the DTLS client (a=setup:active); otherwise
	// it is the DTLS server.
	Active bool
	// Certificate (nil: generated).
	Certificate *dtls.Certificate
}

// Stats counts what the peer saw.
type Stats struct {
	STUNRequests  int
	DTLSRecords   int
	SCTPPackets   int
	SCTPData      int
	SCTPAbort     bool
	AbortCause    uint16
	SCTPErrors    int
	RTPIn, RTCPIn int
	SentPackets   int
	SentBytes     int
	DCEPOpens     int
	ResetRequests int
}

// Peer is the hostile remote peer.
type Peer struct {
	cfg   Config
	conn  *vnet.UDPConn
	ufrag string
	pwd   string
	cert  *dtls.Certificate
	dtls  *dtls.Conn
	srtp  *srtp.Session
	off   offer
	timer *vnet.Timer

	remote      netip.AddrPort
	dtlsStarted bool
	// Respond to STUN binding requests (false: consent dies).
	AnswerSTUN bool

	sctp  sctpState
	stats Stats
	buf   []byte
}

// New creates the peer and opens its socket.
func New(cfg Config) (*Peer, error) {
	c, err := cfg.Host.ListenUDPConn(netip.AddrPortFrom(cfg.Addr, 0))
	if err != nil {
		return nil, err
	}
	cert := cfg.Certificate
	if cert == nil {
		if cert, err = dtls.GenerateCertificate(dtls.ECDSAP256, 24*time.Hour, rand.Reader); err != nil {
			return nil, err
		}
	}
	p := &Peer{cfg: cfg, conn: c, ufrag: randHex(8), pwd: randHex(24), cert: cert, AnswerSTUN: true, buf: make([]byte, 1<<16)}
	c.SetNotify(p.readAll)
	return p, nil
}

// Addr is the peer's transport address (its only candidate).
func (p *Peer) Addr() netip.AddrPort { return p.conn.LocalAddr() }

// Stats returns the counters.
func (p *Peer) Stats() Stats { return p.stats }

// Connected reports that DTLS completed.
func (p *Peer) Connected() bool { return p.dtls != nil && p.dtls.State() == dtls.StateConnected }

// SCTPEstablished reports that the victim's association is up.
func (p *Peer) SCTPEstablished() bool { return p.sctp.established }

// Close closes the socket.
func (p *Peer) Close() {
	if p.timer != nil {
		p.timer.Stop()
	}
	p.conn.Close()
}

type offer struct {
	ufrag    string
	pwd      string
	fp       string
	hash     string
	sctpPort uint16
	sections []section
}

type section struct {
	kind  string // audio, video, application
	mid   string
	dir   string
	pt    int // first payload type
	codec string
	lines []string // rtpmap/fmtp/rtcp-fb of pt
}

func parseOffer(sdp string) (offer, error) {
	o := offer{sctpPort: 5000}
	var cur *section
	for _, ln := range strings.Split(strings.ReplaceAll(sdp, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(ln, "m="):
			f := strings.Fields(ln[2:])
			if len(f) < 3 {
				return o, errors.New("evilpeer: bad m-line")
			}
			o.sections = append(o.sections, section{kind: f[0], dir: "sendrecv", pt: -1})
			cur = &o.sections[len(o.sections)-1]
			if len(f) > 3 && f[0] != "application" {
				fmt.Sscan(f[3], &cur.pt)
			}
		case strings.HasPrefix(ln, "a=fingerprint:"):
			f := strings.Fields(ln[len("a=fingerprint:"):])
			if len(f) == 2 && o.fp == "" {
				o.hash, o.fp = f[0], f[1]
			}
		case strings.HasPrefix(ln, "a=ice-ufrag:") && o.ufrag == "":
			o.ufrag = ln[len("a=ice-ufrag:"):]
		case strings.HasPrefix(ln, "a=ice-pwd:") && o.pwd == "":
			o.pwd = ln[len("a=ice-pwd:"):]
		case cur == nil:
		case strings.HasPrefix(ln, "a=mid:"):
			cur.mid = ln[6:]
		case ln == "a=sendrecv" || ln == "a=sendonly" || ln == "a=recvonly" || ln == "a=inactive":
			cur.dir = ln[2:]
		case strings.HasPrefix(ln, "a=sctp-port:"):
			var v int
			fmt.Sscan(ln[len("a=sctp-port:"):], &v)
			o.sctpPort = uint16(v)
		case cur.pt >= 0 && (strings.HasPrefix(ln, fmt.Sprintf("a=rtpmap:%d ", cur.pt)) ||
			strings.HasPrefix(ln, fmt.Sprintf("a=fmtp:%d ", cur.pt)) || strings.HasPrefix(ln, fmt.Sprintf("a=rtcp-fb:%d ", cur.pt))):
			cur.lines = append(cur.lines, ln)
			if strings.HasPrefix(ln, "a=rtpmap:") {
				f := strings.Fields(ln)
				if len(f) == 2 {
					cur.codec, _, _ = strings.Cut(f[1], "/")
				}
			}
		}
	}
	if o.fp == "" {
		return o, errors.New("evilpeer: offer has no fingerprint")
	}
	return o, nil
}

// Answer parses the victim's offer, prepares DTLS and returns the answer:
// ICE-lite, one host candidate, every section accepted with the first
// offered codec.
func (p *Peer) Answer(offerSDP string) (string, error) {
	o, err := parseOffer(offerSDP)
	if err != nil {
		return "", err
	}
	p.off = o
	role := dtls.Server
	setup := "passive"
	if p.cfg.Active {
		role, setup = dtls.Client, "active"
	}
	p.dtls = dtls.New(dtls.Config{Role: role, Certificate: p.cert,
		SRTPProfiles: []uint16{srtp.AEAD_AES_128_GCM, srtp.AES128_CM_HMAC_SHA1_80},
		VerifyPeer:   func(der []byte) error { return dtls.VerifyFingerprint(der, o.hash, o.fp) }})
	fp, err := dtls.Fingerprint(p.cert.DER, "sha-256")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\r\n", a...) }
	w("v=0")
	w("o=- 1 2 IN IP4 %s", p.cfg.Addr)
	w("s=-")
	w("t=0 0")
	w("a=ice-lite")
	var mids []string
	for _, s := range o.sections {
		mids = append(mids, s.mid)
	}
	w("a=group:BUNDLE %s", strings.Join(mids, " "))
	w("a=msid-semantic: WMS evil")
	for i, s := range o.sections {
		if s.kind == "application" {
			w("m=application 9 UDP/DTLS/SCTP webrtc-datachannel")
		} else {
			w("m=%s 9 UDP/TLS/RTP/SAVPF %d", s.kind, s.pt)
		}
		w("c=IN IP4 0.0.0.0")
		w("a=mid:%s", s.mid)
		w("a=ice-ufrag:%s", p.ufrag)
		w("a=ice-pwd:%s", p.pwd)
		w("a=fingerprint:sha-256 %s", fp)
		w("a=setup:%s", setup)
		if i == 0 {
			w("a=candidate:1 1 udp 2130706431 %s %d typ host", p.Addr().Addr(), p.Addr().Port())
			w("a=end-of-candidates")
		}
		if s.kind == "application" {
			w("a=sctp-port:5000")
			w("a=max-message-size:262144")
			continue
		}
		w("a=rtcp-mux")
		w("a=%s", map[string]string{"sendrecv": "sendrecv", "recvonly": "sendonly", "sendonly": "recvonly", "inactive": "inactive"}[s.dir])
		w("a=msid:evil t%d", i)
		for _, l := range s.lines {
			w("%s", l)
		}
	}
	return b.String(), nil
}

// Section returns the payload type and codec accepted for the i-th media
// section of the given kind, or -1.
func (p *Peer) Section(kind string) (pt int, codec string) {
	for _, s := range p.off.sections {
		if s.kind == kind {
			return s.pt, s.codec
		}
	}
	return -1, ""
}

func (p *Peer) now() time.Time { return p.cfg.Clock.Now() }

func (p *Peer) readAll() {
	for {
		n, from, ok := p.conn.TryReadFrom(p.buf)
		if !ok {
			break
		}
		p.handle(p.buf[:n], from)
	}
	p.pump()
}

func (p *Peer) handle(pkt []byte, from netip.AddrPort) {
	if len(pkt) == 0 {
		return
	}
	switch b := pkt[0]; {
	case b < 4:
		p.stats.STUNRequests++
		if !p.AnswerSTUN {
			return
		}
		if resp, ok := stunResponse(pkt, from, p.ufrag, p.pwd); ok {
			p.write(resp, from)
			if !p.remote.IsValid() {
				p.remote = from
			}
			if !p.dtlsStarted && p.dtls != nil {
				p.dtlsStarted = true
				p.dtls.Start(p.now())
			}
		}
	case b >= 20 && b <= 63:
		if p.dtls == nil || from != p.remote {
			return
		}
		p.stats.DTLSRecords++
		if !p.dtlsStarted {
			p.dtlsStarted = true
			p.dtls.Start(p.now())
		}
		app, err := p.dtls.HandlePacket(p.now(), pkt)
		if err != nil {
			return
		}
		if p.srtp == nil && p.dtls.State() == dtls.StateConnected && p.dtls.SRTPProfile() != 0 {
			lk, ls, rk, rs, err := p.dtls.SRTPKeyingMaterial()
			if err == nil {
				// Hostile tests flood tens of thousands of distinct SSRCs; raise
				// the peer's own TX table ceiling instead of weakening rtc/srtp's
				// no-eviction AEAD nonce-reuse guard.
				p.srtp, _ = srtp.NewSession(p.dtls.SRTPProfile(), lk, ls, rk, rs, srtp.Limits{MaxSSRCs: 1 << 16})
			}
		}
		for _, a := range app {
			p.handleSCTP(a)
		}
	case b >= 128 && b <= 191:
		if len(pkt) > 1 && pkt[1] >= 192 && pkt[1] <= 223 {
			p.stats.RTCPIn++
		} else {
			p.stats.RTPIn++
		}
	}
}

// pump sends DTLS output and arms the retransmission timer.
func (p *Peer) pump() {
	if p.dtls == nil {
		return
	}
	out, next := p.dtls.Poll(p.now())
	for _, d := range out {
		p.write(d, p.remote)
	}
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	if !next.IsZero() {
		p.timer = p.cfg.Clock.At(next, p.pump)
	}
}

func (p *Peer) write(b []byte, to netip.AddrPort) {
	if !to.IsValid() {
		return
	}
	p.stats.SentPackets++
	p.stats.SentBytes += len(b)
	p.conn.WriteTo(b, to)
}

// SendRaw sends a datagram to the victim as is.
func (p *Peer) SendRaw(b []byte) { p.write(b, p.remote) }

// SendDTLS seals application data (an SCTP packet) and sends it.
func (p *Peer) SendDTLS(b []byte) {
	if !p.Connected() {
		return
	}
	if d, err := p.dtls.Seal(b); err == nil {
		p.write(d, p.remote)
	}
}

// SendRTP protects an RTP packet with SRTP and sends it.
func (p *Peer) SendRTP(pkt []byte) error {
	if p.srtp == nil {
		return errors.New("evilpeer: no SRTP")
	}
	out, err := p.srtp.ProtectRTP(nil, pkt)
	if err != nil {
		return err
	}
	p.write(out, p.remote)
	return nil
}

// SendRTCP protects a (compound) RTCP packet and sends it.
func (p *Peer) SendRTCP(pkt []byte) error {
	if p.srtp == nil {
		return errors.New("evilpeer: no SRTP")
	}
	out, err := p.srtp.ProtectRTCP(nil, pkt)
	if err != nil {
		return err
	}
	p.write(out, p.remote)
	return nil
}

// DTLSClose sends a close_notify alert.
func (p *Peer) DTLSClose() {
	if p.dtls != nil {
		if a := p.dtls.Close(); a != nil {
			p.write(a, p.remote)
		}
	}
}

// ICE-lite STUN binding response (RFC 8489, short-term credentials).
func stunResponse(req []byte, from netip.AddrPort, ufrag, pwd string) ([]byte, bool) {
	if len(req) < 20 || binary.BigEndian.Uint16(req) != 0x0001 || binary.BigEndian.Uint32(req[4:]) != 0x2112a442 {
		return nil, false
	}
	okUser, okMI := false, false
	for off := 20; off+4 <= len(req); {
		typ := binary.BigEndian.Uint16(req[off:])
		n := int(binary.BigEndian.Uint16(req[off+2:]))
		if off+4+n > len(req) {
			break
		}
		v := req[off+4 : off+4+n]
		switch typ {
		case 0x0006:
			okUser = strings.HasPrefix(string(v), ufrag+":")
		case 0x0008:
			m := append([]byte(nil), req[:off]...)
			binary.BigEndian.PutUint16(m[2:], uint16(off-20+24))
			mac := hmac.New(sha1.New, []byte(pwd))
			mac.Write(m)
			okMI = hmac.Equal(mac.Sum(nil), v)
		}
		off += 4 + (n+3)&^3
	}
	if !okUser || !okMI || !from.Addr().Is4() {
		return nil, false
	}
	return stunSuccess(req[8:20], from, pwd), true
}

func stunSuccess(txid []byte, from netip.AddrPort, pwd string) []byte {
	resp := make([]byte, 20, 80)
	binary.BigEndian.PutUint16(resp, 0x0101)
	binary.BigEndian.PutUint32(resp[4:], 0x2112a442)
	copy(resp[8:20], txid)
	ip := from.Addr().As4()
	xa := []byte{0, 0x20, 0, 8, 0, 1, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(xa[6:], from.Port()^0x2112)
	for i := 0; i < 4; i++ {
		xa[8+i] = ip[i] ^ resp[4+i]
	}
	resp = append(resp, xa...)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+24))
	mac := hmac.New(sha1.New, []byte(pwd))
	mac.Write(resp)
	resp = append(resp, 0, 0x08, 0, 20)
	resp = mac.Sum(resp)
	binary.BigEndian.PutUint16(resp[2:], uint16(len(resp)-20+8))
	crc := crc32.ChecksumIEEE(resp) ^ 0x5354554e
	return append(resp, 0x80, 0x28, 0, 4, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

// STUNRequest builds a binding request to the victim. valid false spoils
// the MESSAGE-INTEGRITY.
func (p *Peer) STUNRequest(txid [12]byte, valid bool) []byte {
	b := make([]byte, 20, 128)
	binary.BigEndian.PutUint16(b, 0x0001)
	binary.BigEndian.PutUint32(b[4:], 0x2112a442)
	copy(b[8:], txid[:])
	attr := func(t uint16, v []byte) {
		b = binary.BigEndian.AppendUint16(b, t)
		b = binary.BigEndian.AppendUint16(b, uint16(len(v)))
		b = append(b, v...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	attr(0x0006, []byte(p.off.ufrag+":"+p.ufrag))
	attr(0x0024, []byte{0x6e, 0, 0x1e, 0xff})    // PRIORITY
	attr(0x8029, []byte{1, 2, 3, 4, 5, 6, 7, 8}) // ICE-CONTROLLED
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-20+24))
	mac := hmac.New(sha1.New, []byte(p.off.pwd))
	mac.Write(b)
	sum := mac.Sum(nil)
	if !valid {
		sum[0] ^= 1
	}
	b = append(b, 0, 0x08, 0, 20)
	b = append(b, sum...)
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-20+8))
	crc := crc32.ChecksumIEEE(b) ^ 0x5354554e
	return append(b, 0x80, 0x28, 0, 4, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
}

// Victim is the victim's transport address (learnt from its checks).
func (p *Peer) Victim() netip.AddrPort { return p.remote }
