package dtls

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"time"

	"browser/rtc"
	"browser/rtc/srtp"
)

// recoverPanics turns a panic inside HandlePacket/Poll into a failed
// connection (defence in depth); fuzz tests switch it off.
var recoverPanics = true

// Handshake steps.
const (
	stepIdle = iota
	// client
	stepCWaitServerHello
	stepCWaitCertificate
	stepCWaitKeyExchange
	stepCWaitCertReqOrDone
	stepCWaitDone
	stepCWaitFinished
	// server
	stepSWaitClientHello
	stepSWaitCertificate
	stepSWaitKeyExchange
	stepSWaitVerify
	stepSWaitFinished
	stepDone
)

const (
	maxAhead          = 16 // handshake messages buffered beyond the next expected one
	maxHVR            = 3  // HelloVerifyRequests a client follows
	maxPendingRecords = 16 // epoch-1 records held until the keys exist
	maxPendingBytes   = 32 << 10
	maxExport         = 1024
	minMTU            = 256
	maxMTU            = 16384
	defaultMTU        = 1200
)

// verification state of the peer certificate
const (
	verifyPending = iota
	verifyOK
	verifyDeferred
)

// Stats counts what a connection did.
type Stats struct {
	DatagramsReceived uint64
	RecordsReceived   uint64
	RecordsDropped    uint64 // malformed, unknown type or epoch, or out of window
	Replays           uint64
	DecryptFailures   uint64
	Retransmits       uint64 // flights sent again (timer or peer retransmission)
	AlertsReceived    uint64
	EarlyDataDropped  uint64 // application data over the parked-data cap
}

type flightMsg struct {
	ccs   bool // a ChangeCipherSpec record, not a handshake message
	typ   uint8
	seq   uint16
	body  []byte
	epoch uint16
}

// Conn is a sans-I/O DTLS 1.2 connection. It is driven by one goroutine:
// feed received datagrams to HandlePacket, call Poll after every
// HandlePacket and whenever the deadline Poll returned passes, and send
// what Poll returns.
type Conn struct {
	cfg      Config
	lim      Limits
	rnd      io.Reader
	isClient bool
	mtu      int

	state   State
	failErr error

	// record layer
	read1      *cipherState
	write1     *cipherState
	writeEpoch uint16
	writeSeq   [2]uint64
	window     [2]replayWindow
	pending    [][]byte // epoch-1 records that arrived before the keys
	pendingSz  int

	// handshake
	step       int
	sendSeq    uint16
	recvSeq    uint16
	frags      map[uint16]*fragBuf
	fragBytes  int
	transcript []byte
	maxTrans   int
	flight     []flightMsg
	hvrCount   int
	cookie     []byte
	ecdhKey    *ecdh.PrivateKey
	preMaster  []byte
	peerSigs   []uint16 // signature schemes the peer accepts for our signature
	certReq    bool     // client: server asked for our certificate
	peerRetx   bool     // the peer re-sent an earlier flight during this call
	renegWarn  time.Time

	// negotiated
	cr, sr      [32]byte
	suite       *suite
	ems         bool
	srtpProfile uint16
	master      []byte
	peerCert    []byte
	peerPub     crypto.PublicKey
	verified    int
	hsDone      bool

	// timers
	now          time.Time
	started      bool
	deadline     time.Time // handshake deadline
	rtxAt        time.Time // next retransmission (zero: none)
	rto          time.Duration
	lastFlight   time.Time
	flightDeadln time.Time // server: drop retained final flight after this time
	awaitDeadln  time.Time

	out     [][]byte
	early   [][]byte // application data parked until the peer is verified
	earlySz int
	appOut  [][]byte
	stats   Stats
}

// New creates a connection.
func New(c Config) *Conn {
	cn := &Conn{cfg: c, isClient: c.Role == Client}
	cn.lim = c.Limits.withDefaults()
	cn.rnd = c.Rand
	if cn.rnd == nil {
		cn.rnd = rand.Reader
	}
	cn.mtu = c.MTU
	if cn.mtu <= 0 {
		cn.mtu = defaultMTU
	}
	cn.mtu = min(max(cn.mtu, minMTU), maxMTU)
	cn.frags = make(map[uint16]*fragBuf)
	cn.maxTrans = 2*cn.lim.MaxReassembly + 2*cn.lim.MaxCertificateChain + 16<<10
	for i := range cn.window {
		cn.window[i].size = uint64(min(max(cn.lim.ReplayWindow, 1), 64))
	}
	cn.rto = cn.lim.RetransmitMin
	if c.Certificate == nil || c.Certificate.Key == nil || len(c.Certificate.DER) == 0 {
		cn.state = StateFailed
		cn.failErr = errors.New("dtls: Config.Certificate is required")
	}
	return cn
}

func (l Limits) withDefaults() Limits {
	d := LimitsFrom(rtc.Limits{})
	fi := func(v *int, dv int) {
		if *v <= 0 {
			*v = dv
		}
	}
	fd := func(v *time.Duration, dv time.Duration) {
		if *v <= 0 {
			*v = dv
		}
	}
	fi(&l.MaxHandshakeMessage, d.MaxHandshakeMessage)
	fi(&l.MaxReassembly, d.MaxReassembly)
	fi(&l.MaxCertificateChain, d.MaxCertificateChain)
	fi(&l.MinRSABits, d.MinRSABits)
	fi(&l.MaxRSABits, d.MaxRSABits)
	fd(&l.RetransmitMin, d.RetransmitMin)
	fd(&l.RetransmitMax, d.RetransmitMax)
	fd(&l.HandshakeTimeout, d.HandshakeTimeout)
	fi(&l.ReplayWindow, d.ReplayWindow)
	fi(&l.MaxEarlyData, d.MaxEarlyData)
	fd(&l.AwaitingFingerprintTimeout, d.AwaitingFingerprintTimeout)
	if l.RetransmitMax < l.RetransmitMin {
		l.RetransmitMax = l.RetransmitMin
	}
	return l
}

// Start begins the handshake: a client queues its ClientHello (collect it
// with Poll); a server starts its handshake deadline and waits.
func (c *Conn) Start(now time.Time) {
	if c.state != StateNew {
		return
	}
	c.begin(now)
	if c.isClient {
		if _, err := io.ReadFull(c.rnd, c.cr[:]); err != nil {
			c.fail(alertInternalError, fmt.Errorf("dtls: random: %w", err))
			return
		}
		c.sendClientHello()
	}
}

func (c *Conn) begin(now time.Time) {
	c.started = true
	c.now = now
	c.state = StateHandshaking
	c.deadline = now.Add(c.lim.HandshakeTimeout)
	if c.isClient {
		c.step = stepCWaitServerHello
	} else {
		c.step = stepSWaitClientHello
	}
}

// State returns the connection state.
func (c *Conn) State() State { return c.state }

// Err returns why the connection failed (nil otherwise).
func (c *Conn) Err() error { return c.failErr }

// Stats returns the counters.
func (c *Conn) Stats() Stats { return c.stats }

// PeerCertificate returns the peer's DER certificate once received.
func (c *Conn) PeerCertificate() []byte { return c.peerCert }

// SRTPProfile returns the negotiated SRTP protection profile (0 = none).
func (c *Conn) SRTPProfile() uint16 { return c.srtpProfile }

// CipherSuite returns the negotiated cipher suite (0 before ServerHello).
func (c *Conn) CipherSuite() uint16 {
	if c.suite == nil {
		return 0
	}
	return c.suite.id
}

// ExtendedMasterSecret reports whether RFC 7627 is in use.
func (c *Conn) ExtendedMasterSecret() bool { return c.ems }

// MaxAppData is the largest application data Seal accepts such that the
// datagram fits the MTU.
func (c *Conn) MaxAppData() int {
	return min(c.mtu-recordHeaderLen-aeadOverhead, maxPlaintext)
}

// HandlePacket consumes one datagram (possibly several records) and
// returns the application data it carried, decrypted in place: the slices
// alias datagram and an internal slice reused by the next call. Malformed,
// replayed or unauthenticated records are dropped silently (see Stats). A
// non-nil error means the connection failed or was closed during this
// call. Call Poll afterwards for datagrams to send.
func (c *Conn) HandlePacket(now time.Time, datagram []byte) (appData [][]byte, err error) {
	if c.state == StateFailed {
		return nil, c.failErr
	}
	if c.state == StateClosed {
		return nil, rtc.ErrClosed
	}
	defer c.guard(&err)
	c.now = now
	if !c.started {
		if c.isClient {
			// A DTLS client must only start via Start() so client_random is
			// populated and ClientHello is emitted.
			c.stats.RecordsDropped++
			return nil, nil
		}
		c.begin(now)
	}
	c.appOut = c.appOut[:0]
	c.peerRetx = false
	c.stats.DatagramsReceived++
	if c.state == StateConnected && len(c.early) > 0 {
		c.appOut = append(c.appOut, c.early...)
		c.early, c.earlySz = nil, 0
	}
	for len(datagram) > 0 && c.live() {
		h, body, rest, ok := parseRecordHeader(datagram)
		if !ok {
			c.stats.RecordsDropped++
			break
		}
		datagram = rest
		c.stats.RecordsReceived++
		c.handleRecord(h, body, false)
		c.drainPending()
	}
	if c.hsDone && len(c.flight) > 0 && !c.flightDeadln.IsZero() && !now.Before(c.flightDeadln) {
		c.flight = nil
		c.flightDeadln = time.Time{}
	}
	if c.peerRetx && c.live() && len(c.flight) > 0 && now.Sub(c.lastFlight) >= c.lim.RetransmitMin/4 {
		c.stats.Retransmits++
		c.emitFlight()
	}
	if c.state == StateFailed {
		return nil, c.failErr
	}
	if c.state == StateClosed {
		return c.appOut, rtc.ErrClosed
	}
	return c.appOut, nil
}

func (c *Conn) live() bool {
	return c.state == StateHandshaking || c.state == StateAwaitingFingerprint || c.state == StateConnected
}

func (c *Conn) guard(err *error) {
	if !recoverPanics {
		return
	}
	if r := recover(); r != nil {
		c.state = StateFailed
		c.failErr = fmt.Errorf("dtls: internal error: %v", r)
		*err = c.failErr
	}
}

// drainPending re-runs buffered epoch-1 records once their keys exist.
func (c *Conn) drainPending() {
	for c.read1 != nil && len(c.pending) > 0 && c.live() {
		rec := c.pending[0]
		c.pending[0] = nil
		c.pending = c.pending[1:]
		c.pendingSz -= len(rec)
		h, body, _, ok := parseRecordHeader(rec)
		if ok {
			c.handleRecord(h, body, true)
		}
	}
	if len(c.pending) == 0 {
		c.pending = nil
	}
}

func (c *Conn) handleRecord(h recordHeader, body []byte, fromPending bool) {
	switch h.epoch {
	case 0:
		// Do not gate or advance an unauthenticated replay window on epoch 0:
		// a single spoofed high-seq record would brick the handshake. Epoch-0
		// handshake messages are ordered and deduplicated by message_seq.
		switch h.typ {
		case ctHandshake:
			c.handleHandshake(0, body)
		case ctChangeCipherSpec:
			// The epoch number on later records is what counts; a CCS only
			// has to be well formed.
			if len(body) != 1 || body[0] != 1 {
				c.stats.RecordsDropped++
			}
		case ctAlert:
			if c.read1 != nil {
				// Unauthenticated alerts are ignored once the peer can
				// send protected ones.
				c.stats.RecordsDropped++
				return
			}
			c.handleAlert(body)
		default:
			c.stats.RecordsDropped++
		}
	case 1:
		if c.read1 == nil {
			if fromPending || len(c.pending) >= maxPendingRecords || c.pendingSz+len(body) > maxPendingBytes {
				c.stats.RecordsDropped++
				return
			}
			rec := appendRecordHeader(make([]byte, 0, recordHeaderLen+len(body)), h.typ, h.epoch, h.seq, len(body))
			rec[1], rec[2] = byte(h.version>>8), byte(h.version)
			rec = append(rec, body...)
			c.pending = append(c.pending, rec)
			c.pendingSz += len(rec)
			return
		}
		if !c.window[1].check(h.seq) {
			c.stats.Replays++
			return
		}
		pt, ok := c.read1.open(h, body)
		if !ok {
			c.stats.DecryptFailures++
			return
		}
		c.window[1].accept(h.seq)
		switch h.typ {
		case ctHandshake:
			c.handleHandshake(1, pt)
		case ctAlert:
			c.handleAlert(pt)
		case ctApplicationData:
			if !c.isClient && c.hsDone && len(c.flight) > 0 {
				// Peer sent authenticated epoch-1 application data, proving it
				// received our Finished flight; drop the retained flight so
				// spoofed epoch-0 packets cannot trigger retransmissions.
				c.flight = nil
				c.flightDeadln = time.Time{}
			}
			c.deliver(pt, fromPending)
		default:
			c.stats.RecordsDropped++
		}
	default:
		c.stats.RecordsDropped++
	}
}

func (c *Conn) deliver(pt []byte, copyIt bool) {
	if len(pt) == 0 {
		return
	}
	if c.state == StateConnected {
		if copyIt {
			pt = append([]byte(nil), pt...)
		}
		c.appOut = append(c.appOut, pt)
		return
	}
	// Not verified (or the handshake is not finished yet): park a copy.
	if c.earlySz+len(pt) > c.lim.MaxEarlyData {
		c.stats.EarlyDataDropped++
		return
	}
	c.early = append(c.early, append([]byte(nil), pt...))
	c.earlySz += len(pt)
}

// DrainEarlyData returns application data parked while the handshake
// finished or the peer was AwaitingFingerprint, once the connection is
// Connected (HandlePacket also returns it first on its next call).
func (c *Conn) DrainEarlyData() [][]byte {
	if c.state != StateConnected || len(c.early) == 0 {
		return nil
	}
	e := c.early
	c.early, c.earlySz = nil, 0
	return e
}

func (c *Conn) handleAlert(b []byte) {
	c.stats.AlertsReceived++
	if len(b) != 2 {
		return
	}
	level, desc := b[0], b[1]
	if desc == alertCloseNotify {
		c.state = StateClosed
		c.clearTimers()
		return
	}
	if level == alertLevelFatal {
		c.state = StateFailed
		c.failErr = fmt.Errorf("dtls: peer sent fatal alert %s: %w", alertName(desc), rtc.ErrClosed)
		c.clearTimers()
	}
	// Warnings (no_renegotiation, user_canceled, ...) are ignored.
}

func (c *Conn) handleHandshake(epoch uint16, b []byte) {
	for len(b) > 0 && c.live() {
		if len(b) < handshakeHeaderLen {
			c.stats.RecordsDropped++
			return
		}
		typ := b[0]
		length := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
		seq := uint16(b[4])<<8 | uint16(b[5])
		off := int(b[6])<<16 | int(b[7])<<8 | int(b[8])
		flen := int(b[9])<<16 | int(b[10])<<8 | int(b[11])
		if handshakeHeaderLen+flen > len(b) {
			c.stats.RecordsDropped++
			return
		}
		frag := b[handshakeHeaderLen : handshakeHeaderLen+flen]
		b = b[handshakeHeaderLen+flen:]
		c.handleFragment(epoch, typ, length, seq, off, frag)
	}
}

func (c *Conn) handleFragment(epoch uint16, typ uint8, length int, seq uint16, off int, frag []byte) {
	if off+len(frag) > length {
		c.stats.RecordsDropped++
		return
	}
	// A server learns the client's message_seq from its first ClientHello
	// (it is 1 after a HelloVerifyRequest from a stateless front end).
	if !c.isClient && c.step == stepSWaitClientHello && typ == typeClientHello && seq > c.recvSeq && seq < 8 && len(c.frags) == 0 {
		c.recvSeq = seq
		c.sendSeq = seq
	}
	if c.hsDone {
		if epoch == 1 && ((!c.isClient && typ == typeClientHello) || (c.isClient && typ == typeHelloRequest)) {
			c.refuseRenegotiation()
			return
		}
		if seq < c.recvSeq && len(c.flight) > 0 {
			c.peerRetx = true
		}
		return
	}
	if seq < c.recvSeq {
		c.peerRetx = true // an earlier flight again: our answer was lost
		return
	}
	if epoch == 0 && (c.step == stepCWaitFinished || c.step == stepSWaitFinished) {
		// Only epoch-1 Finished is valid in these states; ignore unauthenticated
		// epoch-0 handshake fragments rather than buffering or failing.
		c.stats.RecordsDropped++
		return
	}
	if int(seq) >= int(c.recvSeq)+maxAhead {
		c.stats.RecordsDropped++
		return
	}
	if length > c.lim.MaxHandshakeMessage {
		c.fail(alertHandshakeFailure, fmt.Errorf("dtls: handshake message of %d bytes: %w", length, rtc.ErrTooLarge))
		return
	}
	f := c.frags[seq]
	if f == nil {
		if c.fragBytes+length > c.lim.MaxReassembly {
			c.fail(alertHandshakeFailure, fmt.Errorf("dtls: handshake reassembly over %d bytes: %w", c.lim.MaxReassembly, rtc.ErrTooLarge))
			return
		}
		f = newFragBuf(typ, length, epoch)
		c.frags[seq] = f
		c.fragBytes += length
	} else if f.typ != typ || f.length != length || f.epoch != epoch {
		c.stats.RecordsDropped++
		return
	}
	f.add(off, frag)
	for c.live() && !c.hsDone {
		f := c.frags[c.recvSeq]
		if f == nil || !f.complete() {
			break
		}
		delete(c.frags, c.recvSeq)
		c.fragBytes -= f.length
		mseq := c.recvSeq
		c.recvSeq++
		c.dispatch(f.typ, mseq, f.data, f.epoch)
	}
	if c.hsDone {
		clear(c.frags)
		c.fragBytes = 0
	}
}

func (c *Conn) refuseRenegotiation() {
	if !c.renegWarn.IsZero() && c.now.Sub(c.renegWarn) < time.Second {
		return
	}
	c.renegWarn = c.now
	c.queueAlert(alertLevelWarning, alertNoRenegotiation)
}

// addTranscript appends a message in its unfragmented DTLS form (RFC 6347
// section 4.2.6).
func (c *Conn) addTranscript(typ uint8, seq uint16, body []byte) bool {
	if len(c.transcript)+handshakeHeaderLen+len(body) > c.maxTrans {
		c.fail(alertInternalError, fmt.Errorf("dtls: transcript too large: %w", rtc.ErrTooLarge))
		return false
	}
	c.transcript = appendHandshakeHeader(c.transcript, typ, len(body), seq, 0, len(body))
	c.transcript = append(c.transcript, body...)
	return true
}

func appendHandshakeHeader(b []byte, typ uint8, length int, seq uint16, off, flen int) []byte {
	b = append(b, typ)
	b = app24(b, uint32(length))
	b = app16(b, seq)
	b = app24(b, uint32(off))
	return app24(b, uint32(flen))
}

func (c *Conn) transcriptHash(t []byte) []byte {
	return digest(c.suite.hash, t)
}

// dispatch handles one complete handshake message in order.
func (c *Conn) dispatch(typ uint8, seq uint16, body []byte, epoch uint16) {
	before := c.transcript
	if typ == typeFinished {
		if epoch != 1 {
			c.fail(alertUnexpectedMessage, errors.New("dtls: unprotected Finished"))
			return
		}
	} else if epoch != 0 {
		c.fail(alertUnexpectedMessage, fmt.Errorf("dtls: handshake message %d after ChangeCipherSpec", typ))
		return
	}
	if typ != typeHelloVerifyRequest {
		if !c.addTranscript(typ, seq, body) {
			return
		}
	}
	switch c.step {
	case stepCWaitServerHello:
		switch typ {
		case typeHelloVerifyRequest:
			c.onHelloVerifyRequest(body)
		case typeServerHello:
			c.onServerHello(body)
		default:
			c.unexpected(typ)
		}
	case stepCWaitCertificate:
		c.expect(typ, typeCertificate, func() { c.onServerCertificate(body) })
	case stepCWaitKeyExchange:
		c.expect(typ, typeServerKeyExchange, func() { c.onServerKeyExchange(body) })
	case stepCWaitCertReqOrDone:
		switch typ {
		case typeCertificateRequest:
			c.onCertificateRequest(body)
		case typeServerHelloDone:
			c.onServerHelloDone(body)
		default:
			c.unexpected(typ)
		}
	case stepCWaitDone:
		c.expect(typ, typeServerHelloDone, func() { c.onServerHelloDone(body) })
	case stepCWaitFinished:
		c.expect(typ, typeFinished, func() { c.onServerFinished(body, before) })
	case stepSWaitClientHello:
		c.expect(typ, typeClientHello, func() { c.onClientHello(body) })
	case stepSWaitCertificate:
		c.expect(typ, typeCertificate, func() { c.onClientCertificate(body) })
	case stepSWaitKeyExchange:
		c.expect(typ, typeClientKeyExchange, func() { c.onClientKeyExchange(body) })
	case stepSWaitVerify:
		c.expect(typ, typeCertificateVerify, func() { c.onCertificateVerify(body, before) })
	case stepSWaitFinished:
		c.expect(typ, typeFinished, func() { c.onClientFinished(body, before) })
	default:
		c.unexpected(typ)
	}
}

func (c *Conn) expect(got, want uint8, fn func()) {
	if got != want {
		c.unexpected(got)
		return
	}
	fn()
}

func (c *Conn) unexpected(typ uint8) {
	c.fail(alertUnexpectedMessage, fmt.Errorf("dtls: unexpected handshake message %d in step %d", typ, c.step))
}

// ---- client ----

func (c *Conn) ourClientHello() *clientHello {
	ch := &clientHello{
		version: versionDTLS12, random: c.cr, cookie: c.cookie,
		suites:      []uint16{suiteECDHE_ECDSA_AES128_GCM_SHA256, suiteECDHE_ECDSA_AES256_GCM_SHA384, suiteECDHE_RSA_AES128_GCM_SHA256, suiteECDHE_RSA_AES256_GCM_SHA384},
		compression: []byte{0},
		hasGroups:   true, groups: groupPref,
		hasPoints: true, pointFormats: []byte{0},
		hasSigs: true, sigSchemes: sigSchemes,
		ems: true, reneg: true,
	}
	if len(c.cfg.SRTPProfiles) > 0 {
		ch.hasSRTP, ch.srtp = true, c.cfg.SRTPProfiles
	}
	return ch
}

func (c *Conn) clientOffered(ext uint16) bool {
	switch ext {
	case extSupportedGroups, extECPointFormats, extSignatureAlgorithms, extExtendedMasterSecret, extRenegotiationInfo:
		return true
	case extUseSRTP:
		return len(c.cfg.SRTPProfiles) > 0
	}
	return false
}

func (c *Conn) sendClientHello() {
	body := c.ourClientHello().marshal()
	seq := c.nextSeq()
	c.transcript = c.transcript[:0]
	if !c.addTranscript(typeClientHello, seq, body) {
		return
	}
	c.sendFlight([]flightMsg{{typ: typeClientHello, seq: seq, body: body}}, true)
}

func (c *Conn) nextSeq() uint16 {
	s := c.sendSeq
	c.sendSeq++
	return s
}

func (c *Conn) onHelloVerifyRequest(body []byte) {
	_, cookie, ok := parseHelloVerifyRequest(body)
	if !ok || len(cookie) > maxCookie {
		c.fail(alertDecodeError, errors.New("dtls: malformed HelloVerifyRequest"))
		return
	}
	c.hvrCount++
	if c.hvrCount > maxHVR {
		c.fail(alertHandshakeFailure, errors.New("dtls: too many HelloVerifyRequests"))
		return
	}
	c.cookie = append([]byte(nil), cookie...)
	// RFC 6347 section 4.2.1: the first ClientHello and the
	// HelloVerifyRequest are not part of the transcript.
	c.sendClientHello()
}

func (c *Conn) onServerHello(body []byte) {
	sh, a := parseServerHello(body, c.clientOffered)
	if a != 0 {
		c.fail(a, errors.New("dtls: malformed ServerHello"))
		return
	}
	if sh.version != versionDTLS12 {
		c.fail(alertProtocolVersion, fmt.Errorf("dtls: server chose version %#04x", sh.version))
		return
	}
	s := suiteByID(sh.suite)
	if s == nil {
		c.fail(alertIllegalParameter, fmt.Errorf("dtls: server chose cipher suite %#04x", sh.suite))
		return
	}
	if sh.compression != 0 {
		c.fail(alertIllegalParameter, errors.New("dtls: server chose compression"))
		return
	}
	if sh.reneg && len(sh.renegData) != 0 {
		c.fail(alertHandshakeFailure, errors.New("dtls: bad renegotiation_info"))
		return
	}
	if sh.hasPoints && !containsByte(sh.points, 0) {
		c.fail(alertIllegalParameter, errors.New("dtls: no uncompressed point format"))
		return
	}
	if sh.hasSRTP {
		if !contains(c.cfg.SRTPProfiles, sh.srtp) || len(sh.srtpMKI) != 0 {
			c.fail(alertIllegalParameter, fmt.Errorf("dtls: server chose SRTP profile %#04x", sh.srtp))
			return
		}
		c.srtpProfile = sh.srtp
	}
	c.suite = s
	c.sr = sh.random
	c.ems = sh.ems
	c.step = stepCWaitCertificate
}

func containsByte(l []byte, v byte) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// onPeerCertificate stores the peer's leaf certificate.
func (c *Conn) onPeerCertificate(body []byte) bool {
	chain, a := parseCertificate(body, c.lim.MaxCertificateChain)
	if a != 0 {
		c.fail(a, errors.New("dtls: malformed Certificate"))
		return false
	}
	if len(chain) == 0 {
		c.fail(alertHandshakeFailure, errors.New("dtls: peer sent no certificate"))
		return false
	}
	pub, err := parsePeerCertificate(chain[0], c.lim)
	if err != nil {
		c.fail(alertBadCertificate, err)
		return false
	}
	c.peerCert = append([]byte(nil), chain[0]...)
	c.peerPub = pub
	return true
}

func (c *Conn) onServerCertificate(body []byte) {
	if !c.onPeerCertificate(body) {
		return
	}
	// The suite fixes the server's key type (Ed25519 rides on ECDSA suites).
	switch c.peerPub.(type) {
	case *ecdsa.PublicKey, ed25519.PublicKey:
		if !c.suite.ecdsa {
			c.fail(alertUnsupportedCert, errors.New("dtls: ECDSA certificate with an RSA suite"))
			return
		}
	case *rsa.PublicKey:
		if c.suite.ecdsa {
			c.fail(alertUnsupportedCert, errors.New("dtls: RSA certificate with an ECDSA suite"))
			return
		}
	}
	c.step = stepCWaitKeyExchange
}

func (c *Conn) onServerKeyExchange(body []byte) {
	params, group, pub, scheme, sig, ok := parseServerKeyExchange(body)
	if !ok {
		c.fail(alertDecodeError, errors.New("dtls: malformed ServerKeyExchange"))
		return
	}
	curve := curveFor(group)
	if curve == nil || !contains(groupPref, group) {
		c.fail(alertIllegalParameter, fmt.Errorf("dtls: server chose group %#04x", group))
		return
	}
	signed := make([]byte, 0, 64+len(params))
	signed = append(append(append(signed, c.cr[:]...), c.sr[:]...), params...)
	if !verify(c.peerPub, scheme, signed, sig) {
		c.fail(alertDecryptError, errors.New("dtls: bad ServerKeyExchange signature"))
		return
	}
	peerKey, err := curve.NewPublicKey(pub)
	if err != nil {
		c.fail(alertIllegalParameter, errors.New("dtls: bad server key share"))
		return
	}
	priv, err := curve.GenerateKey(c.rnd)
	if err != nil {
		c.fail(alertInternalError, err)
		return
	}
	shared, err := priv.ECDH(peerKey)
	if err != nil {
		c.fail(alertIllegalParameter, errors.New("dtls: bad server key share"))
		return
	}
	c.ecdhKey, c.preMaster = priv, shared
	if !c.verifyPeer() {
		return
	}
	c.step = stepCWaitCertReqOrDone
}

func (c *Conn) onCertificateRequest(body []byte) {
	_, schemes, ok := parseCertificateRequest(body)
	if !ok {
		c.fail(alertDecodeError, errors.New("dtls: malformed CertificateRequest"))
		return
	}
	c.certReq = true
	c.peerSigs = schemes
	c.step = stepCWaitDone
}

func (c *Conn) onServerHelloDone(body []byte) {
	if len(body) != 0 {
		c.fail(alertDecodeError, errors.New("dtls: malformed ServerHelloDone"))
		return
	}
	var msgs []flightMsg
	if c.certReq {
		body := marshalCertificate([][]byte{c.cfg.Certificate.DER})
		seq := c.nextSeq()
		if !c.addTranscript(typeCertificate, seq, body) {
			return
		}
		msgs = append(msgs, flightMsg{typ: typeCertificate, seq: seq, body: body})
	}
	cke := appVec8(nil, c.ecdhKey.PublicKey().Bytes())
	seq := c.nextSeq()
	if !c.addTranscript(typeClientKeyExchange, seq, cke) {
		return
	}
	msgs = append(msgs, flightMsg{typ: typeClientKeyExchange, seq: seq, body: cke})
	if !c.deriveKeys() {
		return
	}
	if c.certReq {
		scheme, ok := pickScheme(c.cfg.Certificate.Key, c.peerSigs)
		if !ok {
			c.fail(alertHandshakeFailure, errors.New("dtls: no common signature scheme for our certificate"))
			return
		}
		sig, err := sign(c.rnd, c.cfg.Certificate.Key, scheme, c.transcript)
		if err != nil {
			c.fail(alertInternalError, err)
			return
		}
		cv := marshalDigitallySigned(scheme, sig)
		seq := c.nextSeq()
		if !c.addTranscript(typeCertificateVerify, seq, cv) {
			return
		}
		msgs = append(msgs, flightMsg{typ: typeCertificateVerify, seq: seq, body: cv})
	}
	fin := finishedVerify(c.suite.hash, c.master, labelClientFin, c.transcriptHash(c.transcript))
	seq = c.nextSeq()
	if !c.addTranscript(typeFinished, seq, fin) {
		return
	}
	msgs = append(msgs, flightMsg{ccs: true}, flightMsg{typ: typeFinished, seq: seq, body: fin, epoch: 1})
	c.step = stepCWaitFinished
	c.sendFlight(msgs, true)
}

func (c *Conn) onServerFinished(body, before []byte) {
	want := finishedVerify(c.suite.hash, c.master, labelServerFin, c.transcriptHash(before))
	if subtle.ConstantTimeCompare(body, want) != 1 {
		c.fail(alertDecryptError, errors.New("dtls: bad server Finished"))
		return
	}
	c.flight = nil
	c.handshakeDone()
}

// deriveKeys computes the master secret and record keys after the
// ClientKeyExchange is in the transcript.
func (c *Conn) deriveKeys() bool {
	h := c.suite.hash
	c.master = masterSecret(h, c.preMaster, c.ems, c.transcriptHash(c.transcript), &c.cr, &c.sr)
	clear(c.preMaster)
	c.preMaster = nil
	ck, sk, civ, siv := keyBlock(h, c.master, &c.cr, &c.sr, c.suite.keyLen)
	cw, err1 := newCipherState(ck, civ)
	sw, err2 := newCipherState(sk, siv)
	if err1 != nil || err2 != nil {
		c.fail(alertInternalError, errors.New("dtls: key setup"))
		return false
	}
	if c.isClient {
		c.write1, c.read1 = cw, sw
	} else {
		c.write1, c.read1 = sw, cw
	}
	return true
}

// ---- server ----

func (c *Conn) onClientHello(body []byte) {
	ch, a := parseClientHello(body)
	if a != 0 {
		c.fail(a, errors.New("dtls: malformed ClientHello"))
		return
	}
	// DTLS versions count down: 0xfefd (1.2) < 0xfeff (1.0). DTLS
	// 1.3-capable clients put 1.2 here and list 1.3 in supported_versions,
	// which a 1.2 server ignores (and it sets no downgrade sentinel).
	if ch.version > versionDTLS12 || ch.version < 0xfe00 {
		c.fail(alertProtocolVersion, fmt.Errorf("dtls: client version %#04x", ch.version))
		return
	}
	if !containsByte(ch.compression, 0) {
		c.fail(alertIllegalParameter, errors.New("dtls: client offers no null compression"))
		return
	}
	if ch.hasPoints && !containsByte(ch.pointFormats, 0) {
		c.fail(alertIllegalParameter, errors.New("dtls: client lacks uncompressed points"))
		return
	}
	if ch.reneg && len(ch.renegData) != 0 {
		c.fail(alertHandshakeFailure, errors.New("dtls: renegotiation_info in an initial handshake"))
		return
	}
	key := c.cfg.Certificate.Key
	_, rsaKey := key.Public().(*rsa.PublicKey)
	for _, id := range []uint16{suiteECDHE_ECDSA_AES128_GCM_SHA256, suiteECDHE_ECDSA_AES256_GCM_SHA384, suiteECDHE_RSA_AES128_GCM_SHA256, suiteECDHE_RSA_AES256_GCM_SHA384} {
		s := suiteByID(id)
		if s.ecdsa == rsaKey || !contains(ch.suites, id) {
			continue
		}
		c.suite = s
		break
	}
	if c.suite == nil {
		c.fail(alertHandshakeFailure, errors.New("dtls: no common cipher suite"))
		return
	}
	group := groupP256
	if ch.hasGroups {
		group = 0
		for _, g := range groupPref {
			if contains(ch.groups, g) {
				group = g
				break
			}
		}
		if group == 0 {
			c.fail(alertHandshakeFailure, errors.New("dtls: no common group"))
			return
		}
	}
	var peerSigs []uint16
	if ch.hasSigs {
		peerSigs = ch.sigSchemes
	}
	scheme, ok := pickScheme(key, peerSigs)
	if !ok {
		c.fail(alertHandshakeFailure, errors.New("dtls: no common signature scheme"))
		return
	}
	if len(c.cfg.SRTPProfiles) > 0 && ch.hasSRTP {
		for _, p := range c.cfg.SRTPProfiles {
			if contains(ch.srtp, p) {
				c.srtpProfile = p
				break
			}
		}
	}
	c.cr = ch.random
	c.ems = ch.ems
	if _, err := io.ReadFull(c.rnd, c.sr[:]); err != nil {
		c.fail(alertInternalError, err)
		return
	}
	priv, err := curveFor(group).GenerateKey(c.rnd)
	if err != nil {
		c.fail(alertInternalError, err)
		return
	}
	c.ecdhKey = priv

	sh := &serverHello{version: versionDTLS12, random: c.sr, suite: c.suite.id}
	sh.reneg = ch.reneg || contains(ch.suites, scsvEmptyRenegotiation)
	sh.ems = c.ems
	if ch.hasPoints {
		sh.hasPoints, sh.points = true, []byte{0}
	}
	if c.srtpProfile != 0 {
		sh.hasSRTP, sh.srtp = true, c.srtpProfile
	}
	params := marshalECDHEParams(group, priv.PublicKey().Bytes())
	signed := make([]byte, 0, 64+len(params))
	signed = append(append(append(signed, c.cr[:]...), c.sr[:]...), params...)
	sig, err := sign(c.rnd, key, scheme, signed)
	if err != nil {
		c.fail(alertInternalError, err)
		return
	}
	var msgs []flightMsg
	add := func(typ uint8, body []byte) bool {
		seq := c.nextSeq()
		if !c.addTranscript(typ, seq, body) {
			return false
		}
		msgs = append(msgs, flightMsg{typ: typ, seq: seq, body: body})
		return true
	}
	if !add(typeServerHello, sh.marshal()) ||
		!add(typeCertificate, marshalCertificate([][]byte{c.cfg.Certificate.DER})) ||
		!add(typeServerKeyExchange, marshalServerKeyExchange(params, scheme, sig)) ||
		!add(typeCertificateRequest, marshalCertificateRequest(sigSchemes)) ||
		!add(typeServerHelloDone, nil) {
		return
	}
	c.step = stepSWaitCertificate
	c.sendFlight(msgs, true)
}

func (c *Conn) onClientCertificate(body []byte) {
	if !c.onPeerCertificate(body) {
		return
	}
	c.step = stepSWaitKeyExchange
}

func (c *Conn) onClientKeyExchange(body []byte) {
	pub, ok := parseClientKeyExchange(body)
	if !ok {
		c.fail(alertDecodeError, errors.New("dtls: malformed ClientKeyExchange"))
		return
	}
	peerKey, err := c.ecdhKey.Curve().NewPublicKey(pub)
	if err != nil {
		c.fail(alertIllegalParameter, errors.New("dtls: bad client key share"))
		return
	}
	shared, err := c.ecdhKey.ECDH(peerKey)
	if err != nil {
		c.fail(alertIllegalParameter, errors.New("dtls: bad client key share"))
		return
	}
	c.preMaster = shared
	if !c.deriveKeys() {
		return
	}
	c.step = stepSWaitVerify
}

func (c *Conn) onCertificateVerify(body, before []byte) {
	scheme, sig, ok := parseDigitallySigned(body)
	if !ok {
		c.fail(alertDecodeError, errors.New("dtls: malformed CertificateVerify"))
		return
	}
	if !verify(c.peerPub, scheme, before, sig) {
		c.fail(alertDecryptError, errors.New("dtls: bad CertificateVerify signature"))
		return
	}
	if !c.verifyPeer() {
		return
	}
	c.step = stepSWaitFinished
}

func (c *Conn) onClientFinished(body, before []byte) {
	want := finishedVerify(c.suite.hash, c.master, labelClientFin, c.transcriptHash(before))
	if subtle.ConstantTimeCompare(body, want) != 1 {
		c.fail(alertDecryptError, errors.New("dtls: bad client Finished"))
		return
	}
	fin := finishedVerify(c.suite.hash, c.master, labelServerFin, c.transcriptHash(c.transcript))
	seq := c.nextSeq()
	if !c.addTranscript(typeFinished, seq, fin) {
		return
	}
	// The final flight has no timer: it is re-sent when the client
	// re-sends its flight (RFC 6347 section 4.2.4).
	c.sendFlight([]flightMsg{{ccs: true}, {typ: typeFinished, seq: seq, body: fin, epoch: 1}}, false)
	c.handshakeDone()
}

// verifyPeer runs Config.VerifyPeer on the peer certificate (after its
// possession was proven by a signature).
func (c *Conn) verifyPeer() bool {
	var err error
	if c.cfg.VerifyPeer == nil {
		err = ErrVerifyLater
	} else {
		err = c.cfg.VerifyPeer(c.peerCert)
	}
	switch {
	case err == nil:
		c.verified = verifyOK
	case errors.Is(err, ErrVerifyLater):
		c.verified = verifyDeferred
		c.awaitDeadln = c.now.Add(c.lim.AwaitingFingerprintTimeout)
	default:
		c.fail(alertBadCertificate, fmt.Errorf("dtls: peer certificate rejected: %w", err))
		return false
	}
	return true
}

func (c *Conn) handshakeDone() {
	c.hsDone = true
	c.step = stepDone
	c.rtxAt = time.Time{}
	c.ecdhKey = nil
	if !c.isClient && len(c.flight) > 0 {
		// Bound how long a media-only server retains its final flight when no
		// epoch-1 application data arrives.
		c.flightDeadln = c.now.Add(c.lim.HandshakeTimeout)
	}
	switch c.verified {
	case verifyOK:
		c.state = StateConnected
		// Data that overtook the Finished goes out first, in order.
		c.appOut = append(c.appOut, c.early...)
		c.early, c.earlySz = nil, 0
	case verifyDeferred:
		c.state = StateAwaitingFingerprint
	default:
		c.fail(alertInternalError, errors.New("dtls: handshake finished without peer verification"))
	}
}

// ConfirmPeer completes a handshake held in AwaitingFingerprint (nil) or
// fails it (the peer gets a bad_certificate alert from the next Poll). It
// does nothing unless VerifyPeer deferred the decision.
func (c *Conn) ConfirmPeer(err error) {
	if c.verified != verifyDeferred || !c.live() {
		return
	}
	if err != nil {
		c.fail(alertBadCertificate, fmt.Errorf("dtls: peer certificate rejected: %w", err))
		return
	}
	c.verified = verifyOK
	c.awaitDeadln = time.Time{}
	if c.hsDone {
		c.state = StateConnected
	}
}

// ---- flights and output ----

// sendFlight replaces the current flight and transmits it; timer arms the
// retransmission timer (not for a server's final flight).
func (c *Conn) sendFlight(msgs []flightMsg, timer bool) {
	c.flight = msgs
	c.rto = c.lim.RetransmitMin
	c.emitFlight()
	if timer {
		c.rtxAt = c.now.Add(c.rto)
	} else {
		c.rtxAt = time.Time{}
	}
}

// emitFlight serializes the current flight into datagrams of at most MTU
// bytes, fragmenting handshake messages as needed. Records get fresh
// sequence numbers on every transmission.
func (c *Conn) emitFlight() {
	c.lastFlight = c.now
	var cur []byte
	flush := func() {
		if len(cur) > 0 {
			c.out = append(c.out, cur)
			cur = nil
		}
	}
	epoch := uint16(0)
	for _, m := range c.flight {
		if m.ccs {
			if len(cur)+recordHeaderLen+1 > c.mtu {
				flush()
			}
			cur = c.appendRecord(cur, ctChangeCipherSpec, 0, []byte{1})
			epoch = 1
			if c.writeEpoch == 0 {
				c.writeEpoch = 1
			}
			continue
		}
		epoch = m.epoch
		over := recordHeaderLen + handshakeHeaderLen
		if epoch > 0 {
			over += aeadOverhead
		}
		off := 0
		for {
			space := c.mtu - len(cur) - over
			if space < 64 && len(cur) > 0 && space < len(m.body)-off {
				flush()
				continue
			}
			n := min(max(space, 0), len(m.body)-off)
			frag := appendHandshakeHeader(make([]byte, 0, handshakeHeaderLen+n), m.typ, len(m.body), m.seq, off, n)
			frag = append(frag, m.body[off:off+n]...)
			cur = c.appendRecord(cur, ctHandshake, epoch, frag)
			off += n
			if off >= len(m.body) {
				break
			}
		}
	}
	flush()
}

// appendRecord appends one record of the given epoch to b.
func (c *Conn) appendRecord(b []byte, typ uint8, epoch uint16, payload []byte) []byte {
	seq := c.writeSeq[epoch]
	if seq > maxSeq {
		return b
	}
	c.writeSeq[epoch]++
	if epoch == 0 {
		b = appendRecordHeader(b, typ, 0, seq, len(payload))
		return append(b, payload...)
	}
	return c.write1.seal(b, typ, epoch, seq, payload)
}

func (c *Conn) queueAlert(level, desc uint8) {
	if c.writeEpoch == 1 && c.write1 == nil {
		return
	}
	c.out = append(c.out, c.appendRecord(nil, ctAlert, c.writeEpoch, []byte{level, desc}))
}

// fail sends a fatal alert (desc 0: none) and fails the connection.
func (c *Conn) fail(desc uint8, err error) {
	if !c.live() && c.state != StateNew {
		return
	}
	if desc != 0 {
		c.queueAlert(alertLevelFatal, desc)
	}
	c.state = StateFailed
	c.failErr = err
	c.clearTimers()
	clear(c.preMaster)
	c.preMaster = nil
	clear(c.master[:])
	c.early, c.earlySz = nil, 0
}

func (c *Conn) clearTimers() {
	c.rtxAt = time.Time{}
	c.awaitDeadln = time.Time{}
	c.flightDeadln = time.Time{}
	c.flight = nil
}

// Poll returns the datagrams to send (flights, retransmissions, alerts)
// and the next time Poll must be called (zero: no timer pending).
func (c *Conn) Poll(now time.Time) (out [][]byte, next time.Time) {
	defer func() {
		if !recoverPanics {
			return
		}
		if r := recover(); r != nil {
			c.state = StateFailed
			c.failErr = fmt.Errorf("dtls: internal error: %v", r)
			out, next = nil, time.Time{}
		}
	}()
	c.now = now
	if c.state == StateHandshaking && !c.hsDone && c.started && !now.Before(c.deadline) {
		c.fail(alertHandshakeFailure, fmt.Errorf("dtls: handshake timed out after %v: %w", c.lim.HandshakeTimeout, rtc.ErrClosed))
	}
	if c.verified == verifyDeferred && !c.awaitDeadln.IsZero() && !now.Before(c.awaitDeadln) && c.live() {
		c.fail(alertCertificateUnknown, fmt.Errorf("dtls: remote fingerprint not supplied within %v: %w", c.lim.AwaitingFingerprintTimeout, rtc.ErrClosed))
	}
	if c.hsDone && len(c.flight) > 0 && !c.flightDeadln.IsZero() && !now.Before(c.flightDeadln) {
		c.flight = nil
		c.flightDeadln = time.Time{}
	}
	if c.live() && !c.rtxAt.IsZero() && !now.Before(c.rtxAt) && len(c.flight) > 0 {
		c.stats.Retransmits++
		c.emitFlight()
		c.rto = min(2*c.rto, c.lim.RetransmitMax)
		c.rtxAt = now.Add(c.rto)
	}
	out, c.out = c.out, nil
	if c.live() {
		next = earliest(next, c.rtxAt)
		if !c.hsDone && c.state == StateHandshaking {
			next = earliest(next, c.deadline)
		}
		if c.hsDone && len(c.flight) > 0 && !c.flightDeadln.IsZero() {
			next = earliest(next, c.flightDeadln)
		}
		if c.verified == verifyDeferred {
			next = earliest(next, c.awaitDeadln)
		}
	}
	return out, next
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// Seal encrypts application data (SCTP) into a datagram. Only allowed
// once Connected (peer verified).
func (c *Conn) Seal(appData []byte) ([]byte, error) { return c.SealTo(nil, appData) }

// SealTo appends the protected record to dst and returns it.
func (c *Conn) SealTo(dst, appData []byte) ([]byte, error) {
	switch c.state {
	case StateConnected:
	case StateClosed:
		return nil, rtc.ErrClosed
	case StateFailed:
		return nil, c.failErr
	default:
		return nil, fmt.Errorf("dtls: not connected: %w", rtc.ErrClosed)
	}
	if len(appData) > maxPlaintext {
		return nil, fmt.Errorf("dtls: %d bytes of application data: %w", len(appData), rtc.ErrTooLarge)
	}
	if c.writeSeq[1] >= maxSeq {
		c.fail(0, fmt.Errorf("dtls: record sequence exhausted: %w", rtc.ErrUnsupported))
		return nil, c.failErr
	}
	return c.appendRecord(dst, ctApplicationData, 1, appData), nil
}

// ExportKeyingMaterial is the RFC 5705 exporter (no context), available
// once Connected (peer verified).
func (c *Conn) ExportKeyingMaterial(label string, n int) ([]byte, error) {
	if c.state != StateConnected {
		return nil, fmt.Errorf("dtls: keying material before the peer is verified: %w", rtc.ErrPolicy)
	}
	if n <= 0 || n > maxExport {
		return nil, fmt.Errorf("dtls: exporter length %d: %w", n, rtc.ErrTooLarge)
	}
	switch label {
	case labelMaster, labelExtMaster, labelKeyExp, labelClientFin, labelServerFin:
		return nil, fmt.Errorf("dtls: reserved exporter label %q: %w", label, rtc.ErrPolicy)
	}
	return exporter(c.suite.hash, c.master, label, &c.cr, &c.sr, n), nil
}

// SRTPKeyingMaterial exports the DTLS-SRTP keys (RFC 5764 section 4.2)
// for the negotiated profile, split into our (local) and the peer's
// (remote) master key and salt, ready for srtp.NewSession.
func (c *Conn) SRTPKeyingMaterial() (localKey, localSalt, remoteKey, remoteSalt []byte, err error) {
	kl, sl := srtp.KeyLen(c.srtpProfile)
	if kl == 0 {
		return nil, nil, nil, nil, fmt.Errorf("dtls: no SRTP profile negotiated: %w", rtc.ErrUnsupported)
	}
	km, err := c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 2*(kl+sl))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ck, sk := km[:kl], km[kl:2*kl]
	cs, ss := km[2*kl:2*kl+sl], km[2*kl+sl:]
	if c.isClient {
		return ck, cs, sk, ss, nil
	}
	return sk, ss, ck, cs, nil
}

// Close returns a close_notify alert to send (nil if already closed or
// failed) and closes the connection.
func (c *Conn) Close() (alert []byte) {
	if !c.live() {
		if c.state == StateNew {
			c.state = StateClosed
		}
		return nil
	}
	var b []byte
	if c.writeEpoch == 0 || c.write1 != nil {
		b = c.appendRecord(nil, ctAlert, c.writeEpoch, []byte{alertLevelWarning, alertCloseNotify})
	}
	c.state = StateClosed
	c.clearTimers()
	clear(c.preMaster)
	c.preMaster = nil
	clear(c.master[:])
	c.early, c.earlySz = nil, 0
	return b
}
