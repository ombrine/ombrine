package turnd

import (
	"crypto/tls"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"strings"
	"sync"
	"time"

	"browser/rtc"
)

// RelayNet opens relay sockets. vnet's *Host and SystemRelayNet satisfy it.
type RelayNet interface {
	ListenUDP(local netip.AddrPort) (rtc.PacketConn, error)
}

// Direction of a relayed packet, for impairment hooks.
type Direction int

// Directions.
const (
	ToPeer   Direction = iota // client -> relay -> peer
	ToClient                  // peer -> relay -> client
)

func (d Direction) String() string {
	if d == ToPeer {
		return "to-peer"
	}
	return "to-client"
}

// ImpairFunc decides the fate of one relayed packet: drop it, or deliver
// it after delay (0: now). peer is the peer transport address, size the
// payload length. It is called with the server lock held: it must not
// call back into the Server.
type ImpairFunc func(dir Direction, peer netip.AddrPort, size int) (drop bool, delay time.Duration)

// RandomImpairment returns an ImpairFunc with independent loss (0..1) and
// a delay of delay plus a uniform jitter in [0, jitter), from a seeded
// generator (deterministic for a given sequence of packets).
func RandomImpairment(seed uint64, loss float64, delay, jitter time.Duration) ImpairFunc {
	var mu sync.Mutex
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	return func(Direction, netip.AddrPort, int) (bool, time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if loss > 0 && r.Float64() < loss {
			return true, 0
		}
		d := delay
		if jitter > 0 {
			d += time.Duration(r.Int64N(int64(jitter)))
		}
		return false, d
	}
}

// Misbehaviour is a set of deliberate protocol violations for negative
// client tests.
type Misbehaviour uint32

// Misbehaviour modes.
const (
	// NeverRespond drops every request without answering or acting on it.
	NeverRespond Misbehaviour = 1 << iota
	// Always401 answers every TURN request with 401 and a fresh nonce,
	// even with valid credentials.
	Always401
	// AlwaysStaleNonce answers 438 to requests with valid credentials.
	AlwaysStaleNonce
	// BadIntegrity corrupts MESSAGE-INTEGRITY(-SHA256) of responses
	// (FINGERPRINT stays valid).
	BadIntegrity
	// WrongTransactionID answers with a different transaction ID.
	WrongTransactionID
	// ShortLifetimes grants Config.ShortLifetime to every allocation and
	// refresh instead of the computed lifetime.
	ShortLifetimes
	// RefusePermissions answers CreatePermission with 403.
	RefusePermissions
	// RefuseChannelBind answers ChannelBind with 403.
	RefuseChannelBind
	// TryAlternate answers authenticated Allocate requests with 300 and
	// ALTERNATE-SERVER (Config.AlternateServer; ALTERNATE-DOMAIN over TLS).
	TryAlternate
	// DropChannelData drops ChannelData in both directions (Send and Data
	// indications still work, but peer data for a bound channel is lost).
	DropChannelData
	// TruncateResponses sends only the first half of every response (the
	// header length still claims the whole message).
	TruncateResponses
	// OversizeResponses pads responses with a Config.OversizeBytes
	// comprehension-optional attribute.
	OversizeResponses
)

var misbehaviourNames = []struct {
	m    Misbehaviour
	name string
}{
	{NeverRespond, "never-respond"},
	{Always401, "always-401"},
	{AlwaysStaleNonce, "always-stale-nonce"},
	{BadIntegrity, "bad-integrity"},
	{WrongTransactionID, "wrong-tid"},
	{ShortLifetimes, "short-lifetimes"},
	{RefusePermissions, "refuse-permissions"},
	{RefuseChannelBind, "refuse-channel-bind"},
	{TryAlternate, "try-alternate"},
	{DropChannelData, "drop-channel-data"},
	{TruncateResponses, "truncate-responses"},
	{OversizeResponses, "oversize-responses"},
}

func (m Misbehaviour) String() string {
	var parts []string
	for _, n := range misbehaviourNames {
		if m&n.m != 0 {
			parts = append(parts, n.name)
		}
	}
	return strings.Join(parts, ",")
}

// ParseMisbehaviour parses a comma-separated list of mode names (as
// printed by Misbehaviour.String).
func ParseMisbehaviour(s string) (Misbehaviour, error) {
	var m Misbehaviour
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		found := false
		for _, n := range misbehaviourNames {
			if n.name == p {
				m |= n.m
				found = true
			}
		}
		if !found {
			return 0, fmt.Errorf("turnd: unknown misbehaviour %q", p)
		}
	}
	return m, nil
}

// Config configures a Server. Zero fields take the defaults noted.
type Config struct {
	// Realm of the long-term credentials (default "turnd.test").
	Realm string
	// Users maps user names to passwords. Without users every TURN
	// request fails authentication; Binding needs no credentials.
	Users map[string]string
	// PasswordAlgorithms enables RFC 8489 password algorithm negotiation:
	// nonces carry the security-feature cookie and 401/438 responses list
	// MD5 and SHA-256 in PASSWORD-ALGORITHMS.
	PasswordAlgorithms bool
	// Software, when set, is sent in SOFTWARE on responses.
	Software string

	// RelayNet opens relay sockets; nil disables Allocate (508).
	RelayNet RelayNet
	// RelayIP is the address relay sockets bind to (required with
	// RelayNet).
	RelayIP netip.Addr
	// ExternalIP, when valid, is advertised in XOR-RELAYED-ADDRESS instead
	// of the bound address (a server behind a 1:1 NAT).
	ExternalIP netip.Addr

	// Clock drives lifetimes, nonce expiry and permission expiry (default
	// rtc.SystemClock; vnet's *Clock for virtual time).
	Clock rtc.Clock
	// Scheduler runs delayed relay packets (default rtc.SystemScheduler;
	// vnet Clock.Scheduler() for virtual time).
	Scheduler rtc.Scheduler
	// TLS is the server configuration of ServeTLS (certificates).
	TLS *tls.Config

	NonceLifetime      time.Duration // default 10 min
	DefaultLifetime    time.Duration // allocation lifetime, default 10 min
	MaxLifetime        time.Duration // default 1 h
	PermissionLifetime time.Duration // default 5 min (RFC 8656)
	ChannelLifetime    time.Duration // default 10 min (RFC 8656)
	ShortLifetime      time.Duration // ShortLifetimes mode, default 30 s

	// HandshakeTimeout bounds the TLS handshake (0: none). StreamIdle
	// closes TCP/TLS connections idle that long (0: never). Both run on
	// Clock time (vnet deadlines are virtual); keep them 0 in tests that
	// drive the clock with StepUntil.
	HandshakeTimeout time.Duration
	StreamIdle       time.Duration

	MaxAllocations int // default 128 (508 beyond)
	UserQuota      int // allocations per user, default 16 (486 beyond)
	MaxPermissions int // per allocation, default 32 (508 beyond)
	MaxChannels    int // per allocation, default 32 (508 beyond)
	MaxMessageSize int // datagram / frame bytes, default 8192, max 65555
	MaxStreamConns int // concurrent TCP+TLS connections, default 128
	StreamQueue    int // queued outgoing frames per connection, default 256
	MaxDelayed     int // relay packets held by delays, default 4096

	// Impair, when set, decides drop/delay for every relayed packet.
	Impair ImpairFunc
	// PeerFilter, when set, must return true for peer addresses that may
	// be used in CreatePermission/ChannelBind (others get 403).
	PeerFilter func(netip.AddrPort) bool

	// Misbehave selects misbehaviour modes (changeable with
	// Server.SetMisbehaviour).
	Misbehave       Misbehaviour
	AlternateServer netip.AddrPort // TryAlternate target
	AlternateDomain string         // TryAlternate ALTERNATE-DOMAIN (TLS)
	OversizeBytes   int            // OversizeResponses filler, default 65000

	// Logf, when set, receives diagnostics.
	Logf func(format string, args ...any)
}

const maxFrame = headerLen + 65535

func (c *Config) defaults() {
	if c.Realm == "" {
		c.Realm = "turnd.test"
	}
	if c.Clock == nil {
		c.Clock = rtc.SystemClock
	}
	if c.Scheduler == nil {
		c.Scheduler = rtc.SystemScheduler
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&c.NonceLifetime, 10*time.Minute)
	def(&c.DefaultLifetime, 10*time.Minute)
	def(&c.MaxLifetime, time.Hour)
	if c.MaxLifetime < c.DefaultLifetime {
		c.MaxLifetime = c.DefaultLifetime
	}
	def(&c.PermissionLifetime, 5*time.Minute)
	def(&c.ChannelLifetime, 10*time.Minute)
	def(&c.ShortLifetime, 30*time.Second)
	defi := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	defi(&c.MaxAllocations, 128)
	defi(&c.UserQuota, 16)
	defi(&c.MaxPermissions, 32)
	defi(&c.MaxChannels, 32)
	defi(&c.MaxMessageSize, 8192)
	c.MaxMessageSize = max(min(c.MaxMessageSize, maxFrame), 256)
	defi(&c.MaxStreamConns, 128)
	defi(&c.StreamQueue, 256)
	defi(&c.MaxDelayed, 4096)
	defi(&c.OversizeBytes, 65000)
	c.OversizeBytes = min(c.OversizeBytes, 65000)
}
