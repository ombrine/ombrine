package turn

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"browser/rtc"
	"browser/rtc/stun"
)

// Errors.
var (
	// ErrNotAllocated: SendTo before the allocation succeeded or after it
	// failed or was closed.
	ErrNotAllocated = errors.New("turn: no allocation")
	// ErrAuth: the server refused the credentials.
	ErrAuth = fmt.Errorf("turn: authentication failed: %w", rtc.ErrPolicy)
	// ErrTimeout: a request went unanswered.
	ErrTimeout = errors.New("turn: request timed out")
	// ErrFamily: the peer's address family differs from the relayed one.
	ErrFamily = errors.New("turn: peer address family mismatch")
)

// Transport is the client-to-server transport.
type Transport int

// Transports.
const (
	UDP Transport = iota
	TCP
	TLS
)

func (t Transport) String() string {
	switch t {
	case TCP:
		return "tcp"
	case TLS:
		return "tls"
	}
	return "udp"
}

// Config configures a Client.
type Config struct {
	Server    netip.AddrPort
	Transport Transport
	// Conn is informational: the client is sans-I/O for every transport
	// and returns wire bytes from Allocate/SendTo/Poll; the owner (rtc/ice)
	// writes them to the UDP socket or to this TCP/TLS connection (stream
	// framing: Framer). Transport decides retransmission and padding.
	Conn                 net.Conn
	Username, Credential string
	Clock                rtc.Clock // unused (time comes as arguments)
	Limits               rtc.Limits
}

// State of the allocation.
type State int

// Allocation states.
const (
	StateIdle State = iota
	StateAllocating
	StateAllocated
	StateFailed
	StateClosed
)

func (s State) String() string {
	switch s {
	case StateAllocating:
		return "allocating"
	case StateAllocated:
		return "allocated"
	case StateFailed:
		return "failed"
	case StateClosed:
		return "closed"
	}
	return "idle"
}

// Protocol timers.
const (
	rtoInitial         = 500 * time.Millisecond
	maxTransmits       = 7  // Rc (UDP)
	finalWaitFactor    = 16 // Rm
	tcpTimeout         = 39500 * time.Millisecond
	permissionLifetime = 300 * time.Second
	permissionRefresh  = 240 * time.Second
	channelLifetime    = 600 * time.Second
	channelRefresh     = 540 * time.Second
	defaultLifetime    = 600 * time.Second
	maxStaleRetries    = 3
	maxQueued          = 256 // wire messages waiting for Poll
	maxTransactions    = 64
	firstChannel       = 0x4000
	lastChannel        = 0x4FFF
)

type txKind int

const (
	txAllocate txKind = iota
	txRefresh
	txPermission
	txChannelBind
)

type transaction struct {
	id       [12]byte
	kind     txKind
	peer     netip.AddrPort // permission (address only) / channel peer
	channel  uint16
	lifetime uint32 // refresh request (0 = delete)
	raw      []byte
	sent     time.Time
	rto      time.Duration
	tries    int
	deadline time.Time // give up at
	retry    time.Time // next retransmission (UDP)
	stale    int       // 438 retries
}

type permission struct {
	confirmed bool
	pending   bool
	refreshAt time.Time
	expires   time.Time
	used      bool // traffic since the last refresh
}

type channel struct {
	num       uint16
	peer      netip.AddrPort
	confirmed bool
	pending   bool
	refreshAt time.Time
	used      bool
}

// Client is one allocation. It is sans-I/O and driven by one goroutine.
type Client struct {
	cfg   Config
	state State
	err   error

	realm, nonce string
	key          []byte
	sha256       bool
	pwAlgs       []byte // PASSWORD-ALGORITHMS value to echo
	authed       bool   // the server challenged us (credentials in use)
	authFailures int

	relayed, mapped netip.AddrPort
	expires         time.Time
	refreshAt       time.Time

	txs   map[[12]byte]*transaction
	perms map[netip.Addr]*permission
	chans map[netip.AddrPort]*channel
	byNum map[uint16]*channel
	next  uint16

	maxPerms, maxChans int
	out                [][]byte
	dropped            uint64
}

// NewClient creates a client.
func NewClient(c Config) *Client {
	l := c.Limits.WithDefaults()
	return &Client{
		cfg:      c,
		txs:      make(map[[12]byte]*transaction),
		perms:    make(map[netip.Addr]*permission),
		chans:    make(map[netip.AddrPort]*channel),
		byNum:    make(map[uint16]*channel),
		next:     firstChannel,
		maxPerms: l.MaxRemoteCandidates,
		maxChans: l.MaxRemoteCandidates,
	}
}

// State returns the allocation state.
func (c *Client) State() State { return c.state }

// Err returns why the allocation failed (nil otherwise).
func (c *Client) Err() error { return c.err }

// Server returns the server address.
func (c *Client) Server() netip.AddrPort { return c.cfg.Server }

// Transport returns the client-to-server transport.
func (c *Client) Transport() Transport { return c.cfg.Transport }

// Allocate starts the allocation; the result comes through Poll and the
// relayed address through Relayed.
func (c *Client) Allocate(now time.Time) {
	if c.state != StateIdle {
		return
	}
	c.state = StateAllocating
	c.request(now, &transaction{kind: txAllocate})
}

// Relayed returns the relayed transport address once allocated.
func (c *Client) Relayed() (netip.AddrPort, bool) {
	return c.relayed, c.state == StateAllocated && c.relayed.IsValid()
}

// Mapped returns the server-reflexive address the server saw (the
// XOR-MAPPED-ADDRESS of the allocation; a srflx candidate for UDP).
func (c *Client) Mapped() (netip.AddrPort, bool) {
	return c.mapped, c.mapped.IsValid() && (c.state == StateAllocated || c.state == StateClosed)
}

// fail ends the allocation.
func (c *Client) fail(err error) {
	if c.state == StateClosed || c.state == StateFailed {
		return
	}
	c.state = StateFailed
	c.err = err
	clear(c.txs)
}

func (c *Client) queue(b []byte) {
	if len(c.out) >= maxQueued {
		c.dropped++
		return
	}
	c.out = append(c.out, b)
}

// build marshals the request for tx with the current credentials.
func (c *Client) build(tx *transaction) []byte {
	var m *stun.Message
	switch tx.kind {
	case txAllocate:
		m = &stun.Message{Type: stun.NewType(stun.MethodAllocate, stun.ClassRequest)}
		m.AddRequestedTransport(17)
		if !c.authed {
			// First request: no credentials (RFC 8656 7.1); the server
			// answers 401 with REALM and NONCE.
			m.TransactionID = tx.id
			return m.Marshal(nil, nil, true)
		}
		m.AddUint32(stun.AttrLifetime, uint32(defaultLifetime/time.Second))
	case txRefresh:
		m = &stun.Message{Type: stun.NewType(stun.MethodRefresh, stun.ClassRequest)}
		m.AddUint32(stun.AttrLifetime, tx.lifetime)
	case txPermission:
		m = &stun.Message{Type: stun.NewType(stun.MethodCreatePermission, stun.ClassRequest)}
		m.TransactionID = tx.id
		m.AddXORAddr(stun.AttrXORPeerAddress, tx.peer)
	case txChannelBind:
		m = &stun.Message{Type: stun.NewType(stun.MethodChannelBind, stun.ClassRequest)}
		m.TransactionID = tx.id
		m.AddChannelNumber(tx.channel)
		m.AddXORAddr(stun.AttrXORPeerAddress, tx.peer)
	}
	m.TransactionID = tx.id // (XOR addresses above were encoded with it)
	m.AddString(stun.AttrUsername, c.cfg.Username)
	m.AddString(stun.AttrRealm, c.realm)
	m.AddString(stun.AttrNonce, c.nonce)
	if c.pwAlgs != nil {
		m.Add(stun.AttrPasswordAlgorithms, c.pwAlgs)
		if c.sha256 {
			m.AddPasswordAlgorithm(stun.PasswordAlgSHA256)
		} else {
			m.AddPasswordAlgorithm(stun.PasswordAlgMD5)
		}
	}
	return m.MarshalWith(nil, stun.Integrity{Key: c.key, SHA256: c.sha256}, true)
}

// request sends a new transaction (fresh id) and reports whether it was
// accepted into the transaction table. Refreshes may bypass the normal cap
// by one slot so an active allocation is not starved by permission floods.
func (c *Client) request(now time.Time, tx *transaction) bool {
	capLimit := maxTransactions
	if tx.kind == txRefresh {
		capLimit++
	}
	if len(c.txs) >= capLimit {
		c.dropped++
		return false
	}
	tx.id = stun.NewTransactionID()
	c.send(now, tx)
	c.txs[tx.id] = tx
	return true
}

func (c *Client) send(now time.Time, tx *transaction) {
	tx.raw = c.build(tx)
	tx.sent = now
	tx.tries = 1
	if c.cfg.Transport == UDP {
		tx.rto = rtoInitial
		tx.retry = now.Add(tx.rto)
		total := time.Duration(0)
		r := rtoInitial
		for i := 1; i < maxTransmits; i++ {
			total += r
			r *= 2
		}
		tx.deadline = now.Add(total + finalWaitFactor*rtoInitial)
	} else {
		tx.retry = time.Time{}
		tx.deadline = now.Add(tcpTimeout)
	}
	c.queue(tx.raw)
}

// resend re-sends tx with a new transaction id (after a credential change).
func (c *Client) resend(now time.Time, tx *transaction) {
	delete(c.txs, tx.id)
	stale := tx.stale
	if !c.request(now, tx) {
		c.onFailure(tx, rtc.ErrBudget)
		return
	}
	tx.stale = stale
}

// HandlePacket consumes a datagram (or a framed TCP message) from the
// server; data from a peer is returned with ok. Packets not from the
// server, unknown transactions and unauthenticated success responses are
// dropped. data aliases b.
func (c *Client) HandlePacket(now time.Time, b []byte, from netip.AddrPort) (data []byte, peer netip.AddrPort, ok bool) {
	if c.cfg.Transport == UDP && from != c.cfg.Server {
		return nil, netip.AddrPort{}, false
	}
	if len(b) >= 4 && b[0]&0xc0 == 0x40 {
		return c.handleChannelData(b)
	}
	m, err := stun.Parse(b)
	if err != nil {
		return nil, netip.AddrPort{}, false
	}
	switch m.Type.Class() {
	case stun.ClassIndication:
		if m.Type.Method() != stun.MethodData || c.state != StateAllocated {
			return nil, netip.AddrPort{}, false
		}
		p, okp := m.XORAddr(stun.AttrXORPeerAddress)
		d, okd := m.Get(stun.AttrData)
		if !okp || !okd {
			return nil, netip.AddrPort{}, false
		}
		perm := c.perms[p.Addr()]
		if perm == nil || !perm.confirmed {
			return nil, netip.AddrPort{}, false
		}
		perm.used = true
		// m's attribute values are a private copy; return a slice of it.
		return d, p, true
	case stun.ClassSuccess, stun.ClassError:
		c.handleResponse(now, m, b)
	}
	return nil, netip.AddrPort{}, false
}

func (c *Client) handleChannelData(b []byte) ([]byte, netip.AddrPort, bool) {
	num := binary.BigEndian.Uint16(b)
	n := int(binary.BigEndian.Uint16(b[2:]))
	if n > len(b)-4 {
		return nil, netip.AddrPort{}, false
	}
	ch := c.byNum[num]
	if ch == nil || !ch.confirmed || c.state != StateAllocated {
		return nil, netip.AddrPort{}, false
	}
	ch.used = true
	if p := c.perms[ch.peer.Addr()]; p != nil {
		p.used = true
	}
	return b[4 : 4+n], ch.peer, true
}

func (c *Client) handleResponse(now time.Time, m *stun.Message, raw []byte) {
	tx := c.txs[m.TransactionID]
	if tx == nil || m.Type.Method() != methodOf(tx.kind) {
		return
	}
	if m.Type.Class() == stun.ClassSuccess {
		// Success responses must carry valid MESSAGE-INTEGRITY whenever
		// credentials are configured (prevents auth downgrade on initial Allocate).
		if c.authed || c.cfg.Username != "" || c.cfg.Credential != "" {
			if !c.authed || !m.CheckIntegrity(raw, c.key) {
				return
			}
		}
		delete(c.txs, tx.id)
		c.authFailures = 0
		c.onSuccess(now, tx, m)
		return
	}
	code, _, okc := m.ErrorCode()
	if !okc {
		return
	}
	// Error responses to authenticated requests must carry valid
	// MESSAGE-INTEGRITY except 400, 401 and 438 (RFC 8489 10.2.3); if
	// integrity is present on those codes, verify it too.
	if c.authed {
		exempt := code == stun.CodeBadRequest || code == stun.CodeUnauthorized || code == stun.CodeStaleNonce
		if (!exempt || m.HasIntegrity || m.HasIntegritySHA256) && !m.CheckIntegrity(raw, c.key) {
			return
		}
	}
	switch code {
	case stun.CodeUnauthorized:
		if !c.takeChallenge(m) || (c.authed && c.authFailures > 0) {
			delete(c.txs, tx.id)
			c.onFailure(tx, ErrAuth)
			return
		}
		if c.authed {
			c.authFailures++
		}
		c.authed = true
		c.resend(now, tx)
		return
	case stun.CodeStaleNonce:
		if n, ok := m.String(stun.AttrNonce, stun.MaxNonce); ok && n != "" && tx.stale < maxStaleRetries && c.authed {
			c.nonce = n
			if r, ok := m.String(stun.AttrRealm, stun.MaxRealm); ok && r != "" {
				c.realm = r
				c.deriveKey()
			}
			tx.stale++
			c.resend(now, tx)
			return
		}
	}
	delete(c.txs, tx.id)
	c.onFailure(tx, fmt.Errorf("turn: %v failed with error %d", methodOf(tx.kind), code))
}

func methodOf(k txKind) stun.Method {
	switch k {
	case txRefresh:
		return stun.MethodRefresh
	case txPermission:
		return stun.MethodCreatePermission
	case txChannelBind:
		return stun.MethodChannelBind
	}
	return stun.MethodAllocate
}

// takeChallenge records REALM, NONCE and PASSWORD-ALGORITHMS of a 401.
func (c *Client) takeChallenge(m *stun.Message) bool {
	realm, ok1 := m.String(stun.AttrRealm, stun.MaxRealm)
	nonce, ok2 := m.String(stun.AttrNonce, stun.MaxNonce)
	if !ok1 || !ok2 || nonce == "" {
		return false
	}
	c.realm, c.nonce = realm, nonce
	c.pwAlgs, c.sha256 = nil, false
	if algs, ok := m.PasswordAlgorithms(); ok {
		raw, _ := m.Get(stun.AttrPasswordAlgorithms)
		if len(raw) > 256 {
			return false
		}
		md5ok := false
		for _, a := range algs {
			if a == stun.PasswordAlgMD5 {
				md5ok = true
			}
		}
		c.pwAlgs = append([]byte(nil), raw...)
		if !md5ok {
			found := false
			for _, a := range algs {
				if a == stun.PasswordAlgSHA256 {
					found = true
				}
			}
			if !found {
				return false
			}
			c.sha256 = true
		}
	}
	c.deriveKey()
	return true
}

func (c *Client) deriveKey() {
	if c.sha256 {
		c.key = stun.LongTermKeySHA256(c.cfg.Username, c.realm, c.cfg.Credential)
	} else {
		c.key = stun.LongTermKey(c.cfg.Username, c.realm, c.cfg.Credential)
	}
}

func (c *Client) onSuccess(now time.Time, tx *transaction, m *stun.Message) {
	switch tx.kind {
	case txAllocate:
		if c.state != StateAllocating {
			return
		}
		relayed, _ := m.XORAddr(stun.AttrXORRelayedAddress)
		if relayed.IsValid() {
			relayed = netip.AddrPortFrom(relayed.Addr().Unmap(), relayed.Port())
		}
		if !relayed.IsValid() || relayed.Port() == 0 || relayed.Addr().IsUnspecified() ||
			relayed.Addr().IsMulticast() || relayed.Addr().IsLinkLocalMulticast() {
			c.fail(fmt.Errorf("turn: allocation without a valid relayed address: %w", rtc.ErrCorrupt))
			return
		}
		c.relayed = relayed
		mapped, _ := m.XORAddr(stun.AttrXORMappedAddress)
		if mapped.IsValid() {
			mapped = netip.AddrPortFrom(mapped.Addr().Unmap(), mapped.Port())
		}
		c.mapped = mapped
		c.state = StateAllocated
		c.setLifetime(now, m)
	case txRefresh:
		if tx.lifetime == 0 {
			return
		}
		c.setLifetime(now, m)
	case txPermission:
		if p := c.perms[tx.peer.Addr()]; p != nil {
			p.pending = false
			p.confirmed = true
			p.expires = now.Add(permissionLifetime)
			p.refreshAt = now.Add(permissionRefresh)
		}
	case txChannelBind:
		if ch := c.byNum[tx.channel]; ch != nil {
			ch.pending = false
			ch.confirmed = true
			ch.refreshAt = now.Add(channelRefresh)
			// A channel binding also installs/refreshes the permission.
			if p := c.perms[ch.peer.Addr()]; p != nil {
				p.confirmed = true
				p.expires = now.Add(permissionLifetime)
				p.refreshAt = now.Add(permissionRefresh)
			}
		}
	}
}

func (c *Client) setLifetime(now time.Time, m *stun.Message) {
	lt := defaultLifetime
	if v, ok := m.Uint32(stun.AttrLifetime); ok {
		lt = time.Duration(v) * time.Second
	}
	if lt < 10*time.Second {
		lt = 10 * time.Second
	}
	if lt > 3600*time.Second {
		lt = 3600 * time.Second
	}
	c.expires = now.Add(lt)
	if lt >= 120*time.Second {
		c.refreshAt = c.expires.Add(-60 * time.Second)
	} else {
		c.refreshAt = now.Add(lt / 2)
	}
}

func (c *Client) onFailure(tx *transaction, err error) {
	switch tx.kind {
	case txAllocate, txRefresh:
		if tx.kind == txRefresh && tx.lifetime == 0 {
			return
		}
		c.fail(err)
	case txPermission:
		if p := c.perms[tx.peer.Addr()]; p != nil {
			p.pending = false
			if !p.confirmed {
				delete(c.perms, tx.peer.Addr())
			}
		}
	case txChannelBind:
		if ch := c.byNum[tx.channel]; ch != nil {
			ch.pending = false
			if !ch.confirmed {
				delete(c.byNum, ch.num)
				delete(c.chans, ch.peer)
			}
		}
	}
}

// Permit creates (or keeps) a permission for peer's address so the server
// relays its traffic to us (ICE calls it for every remote candidate).
func (c *Client) Permit(now time.Time, peer netip.Addr) error {
	if c.state != StateAllocated {
		return ErrNotAllocated
	}
	if !peer.IsValid() {
		return fmt.Errorf("turn: invalid peer address: %w", rtc.ErrPolicy)
	}
	peer = peer.Unmap()
	if peer.Is4() != c.relayed.Addr().Is4() {
		return ErrFamily
	}
	p := c.perms[peer]
	if p != nil {
		p.used = true
		return nil
	}
	if len(c.perms) >= c.maxPerms {
		return fmt.Errorf("turn: %d permissions: %w", len(c.perms), rtc.ErrBudget)
	}
	if !c.request(now, &transaction{kind: txPermission, peer: netip.AddrPortFrom(peer, 0)}) {
		return fmt.Errorf("turn: transaction table full: %w", rtc.ErrBudget)
	}
	p = &permission{pending: true, used: true}
	c.perms[peer] = p
	return nil
}

// maxSendData bounds payload size so STUN Send indications and ChannelData
// never wrap the 16-bit framing length.
const maxSendData = 65480

// SendTo wraps b for peer (Send indication or ChannelData), creating the
// permission or channel as needed. While the permission is not yet
// confirmed the indication is queued behind the CreatePermission request
// and wire is nil: send what Poll returns.
func (c *Client) SendTo(now time.Time, b []byte, peer netip.AddrPort) (wire []byte, err error) {
	if c.state != StateAllocated {
		return nil, ErrNotAllocated
	}
	if len(b) > maxSendData {
		return nil, fmt.Errorf("turn: payload of %d bytes: %w", len(b), rtc.ErrTooLarge)
	}
	peer = netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port())
	if !peer.IsValid() || peer.Port() == 0 {
		return nil, fmt.Errorf("turn: bad peer %v: %w", peer, rtc.ErrPolicy)
	}
	if err := c.Permit(now, peer.Addr()); err != nil {
		return nil, err
	}
	ch := c.chans[peer]
	if ch == nil && len(c.chans) < c.maxChans && c.next <= lastChannel {
		num := c.next
		if c.request(now, &transaction{kind: txChannelBind, peer: peer, channel: num}) {
			c.next++
			ch = &channel{num: num, peer: peer, pending: true, used: true}
			c.chans[peer] = ch
			c.byNum[ch.num] = ch
		}
	}
	if ch != nil {
		ch.used = true
		if ch.confirmed {
			return AppendChannelData(nil, ch.num, b, c.cfg.Transport != UDP), nil
		}
	}
	m := &stun.Message{Type: stun.NewType(stun.MethodSend, stun.ClassIndication), TransactionID: stun.NewTransactionID()}
	m.AddXORAddr(stun.AttrXORPeerAddress, peer)
	m.Add(stun.AttrData, b)
	wire = m.Marshal(nil, nil, false)
	if p := c.perms[peer.Addr()]; p != nil && !p.confirmed {
		// The server drops indications for peers without a permission:
		// send this one behind the CreatePermission request (Poll).
		c.queue(wire)
		return nil, nil
	}
	return wire, nil
}

// Poll returns datagrams to send to the server (requests, refreshes,
// retransmissions) and the next deadline.
func (c *Client) Poll(now time.Time) (out [][]byte, next time.Time) {
	soon := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	for _, tx := range c.txs {
		if !now.Before(tx.deadline) {
			delete(c.txs, tx.id)
			c.onFailure(tx, ErrTimeout)
			continue
		}
		if !tx.retry.IsZero() && !now.Before(tx.retry) {
			if tx.tries < maxTransmits {
				tx.tries++
				tx.rto *= 2
				tx.retry = now.Add(tx.rto)
				c.queue(tx.raw)
				if tx.tries == maxTransmits {
					tx.retry = time.Time{}
				}
			} else {
				tx.retry = time.Time{}
			}
		}
		soon(tx.retry)
		soon(tx.deadline)
	}
	if c.state == StateAllocated {
		if !now.Before(c.expires) {
			c.fail(fmt.Errorf("turn: allocation expired: %w", ErrTimeout))
		} else {
			if !now.Before(c.refreshAt) && !c.hasTx(txRefresh) {
				if c.request(now, &transaction{kind: txRefresh, lifetime: uint32(defaultLifetime / time.Second)}) {
					c.refreshAt = now.Add(30 * time.Second) // until the response moves it
				} else {
					c.refreshAt = now.Add(time.Second)
				}
			}
			soon(c.refreshAt)
			soon(c.expires)
			for addr, p := range c.perms {
				if p.confirmed && !now.Before(p.expires) {
					delete(c.perms, addr)
					continue
				}
				if p.confirmed && !p.pending && !now.Before(p.refreshAt) {
					if p.used {
						if c.request(now, &transaction{kind: txPermission, peer: netip.AddrPortFrom(addr, 0)}) {
							p.used = false
							p.pending = true
							p.refreshAt = p.expires
						} else if retry := now.Add(time.Second); retry.Before(p.expires) {
							p.refreshAt = retry
						} else {
							p.refreshAt = p.expires
						}
					} else {
						p.refreshAt = p.expires
					}
				}
				soon(p.refreshAt)
			}
			for _, ch := range c.chans {
				if ch.confirmed && !ch.pending && !now.Before(ch.refreshAt) {
					if ch.used {
						if c.request(now, &transaction{kind: txChannelBind, peer: ch.peer, channel: ch.num}) {
							ch.used = false
							ch.pending = true
							ch.refreshAt = now.Add(channelLifetime - channelRefresh)
						} else {
							ch.refreshAt = now.Add(time.Second)
						}
					} else {
						// Unused channel: let it lapse; Send indications
						// take over (and a new SendTo re-binds it).
						delete(c.chans, ch.peer)
						delete(c.byNum, ch.num)
						continue
					}
				}
				soon(ch.refreshAt)
			}
		}
	}
	out, c.out = c.out, nil
	return out, next
}

func (c *Client) hasTx(k txKind) bool {
	for _, tx := range c.txs {
		if tx.kind == k {
			return true
		}
	}
	return false
}

// Close releases the allocation (a Refresh with lifetime 0 comes out of
// the next Poll).
func (c *Client) Close() {
	if c.state == StateClosed {
		return
	}
	was := c.state
	c.state = StateClosed
	clear(c.txs)
	if was == StateAllocated {
		tx := &transaction{kind: txRefresh, lifetime: 0, id: stun.NewTransactionID()}
		tx.raw = c.build(tx)
		c.queue(tx.raw)
	}
}

// Dropped counts messages dropped because a queue was full.
func (c *Client) Dropped() uint64 { return c.dropped }

// AppendChannelData appends a ChannelData message (padded to 4 bytes when
// pad: TCP and TLS).
func AppendChannelData(dst []byte, ch uint16, data []byte, pad bool) []byte {
	if len(data) > 0xffff {
		data = data[:0xffff]
	}
	dst = binary.BigEndian.AppendUint16(dst, ch)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(data)))
	dst = append(dst, data...)
	if pad {
		for i := len(data); i%4 != 0; i++ {
			dst = append(dst, 0)
		}
	}
	return dst
}

// IsChannelData reports whether b starts like a ChannelData message
// (first two bits 01, RFC 7983 range 64-79).
func IsChannelData(b []byte) bool { return len(b) >= 4 && b[0] >= 0x40 && b[0] <= 0x4f }
