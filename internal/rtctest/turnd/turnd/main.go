// Command turnd runs the STUN/TURN test server on real sockets, for LAN
// tests on a lab host. Test-only; see package browser/internal/rtctest/turnd.
//
//	turnd -udp :3478 -tcp :3478 -tls :5349 -relay-ip 192.0.2.10 \
//	      -user alice:secret -tls-names turn.lan -ca-out ca.pem
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"browser/internal/rtctest/turnd"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func parseAddrPort(s string) (netip.AddrPort, error) {
	if strings.HasPrefix(s, ":") {
		s = "0.0.0.0" + s
	}
	return netip.ParseAddrPort(s)
}

func main() {
	var users multiFlag
	udpAddr := flag.String("udp", ":3478", "UDP listen address (empty: none)")
	tcpAddr := flag.String("tcp", "", "TCP listen address (empty: none)")
	tlsAddr := flag.String("tls", "", "TLS listen address (empty: none)")
	relayIP := flag.String("relay-ip", "", "address relay sockets bind to (required for TURN)")
	externalIP := flag.String("external-ip", "", "address advertised for relays (default: relay-ip)")
	realm := flag.String("realm", "turnd.test", "realm")
	flag.Var(&users, "user", "user:password (repeatable)")
	pwAlgs := flag.Bool("password-algorithms", false, "offer RFC 8489 PASSWORD-ALGORITHMS (MD5, SHA-256)")
	certFile := flag.String("cert", "", "TLS certificate PEM file")
	keyFile := flag.String("key", "", "TLS private key PEM file")
	tlsNames := flag.String("tls-names", "turn.test", "comma-separated names/IPs for a generated certificate")
	caOut := flag.String("ca-out", "", "with a generated certificate, write the CA PEM here")
	nonceLife := flag.Duration("nonce-lifetime", 10*time.Minute, "nonce lifetime")
	loss := flag.Float64("loss", 0, "relay packet loss (0..1)")
	delay := flag.Duration("delay", 0, "relay delay")
	jitter := flag.Duration("jitter", 0, "relay jitter")
	seed := flag.Uint64("seed", 1, "impairment seed")
	misbehave := flag.String("misbehave", "", "comma-separated misbehaviour modes")
	alt := flag.String("alternate", "", "ALTERNATE-SERVER for try-alternate (ip:port)")
	statsEvery := flag.Duration("stats", 0, "print stats this often (0: never)")
	verbose := flag.Bool("v", false, "log diagnostics")
	flag.Parse()

	cfg := turnd.Config{Realm: *realm, Users: map[string]string{}, PasswordAlgorithms: *pwAlgs,
		Software: "browser-go turnd", NonceLifetime: *nonceLife,
		HandshakeTimeout: 10 * time.Second, StreamIdle: 10 * time.Minute}
	for _, u := range users {
		name, pass, ok := strings.Cut(u, ":")
		if !ok || name == "" {
			log.Fatalf("bad -user %q (want user:password)", u)
		}
		cfg.Users[name] = pass
	}
	if *relayIP != "" {
		ip, err := netip.ParseAddr(*relayIP)
		if err != nil {
			log.Fatalf("bad -relay-ip: %v", err)
		}
		cfg.RelayIP, cfg.RelayNet = ip, turnd.SystemRelayNet{}
	}
	if *externalIP != "" {
		ip, err := netip.ParseAddr(*externalIP)
		if err != nil {
			log.Fatalf("bad -external-ip: %v", err)
		}
		cfg.ExternalIP = ip
	}
	if *misbehave != "" {
		m, err := turnd.ParseMisbehaviour(*misbehave)
		if err != nil {
			log.Fatal(err)
		}
		cfg.Misbehave = m
	}
	if *alt != "" {
		ap, err := netip.ParseAddrPort(*alt)
		if err != nil {
			log.Fatalf("bad -alternate: %v", err)
		}
		cfg.AlternateServer = ap
	}
	if *loss > 0 || *delay > 0 || *jitter > 0 {
		cfg.Impair = turnd.RandomImpairment(*seed, *loss, *delay, *jitter)
	}
	if *verbose {
		cfg.Logf = log.Printf
	}
	if *tlsAddr != "" {
		if *certFile != "" {
			cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
			if err != nil {
				log.Fatal(err)
			}
			cfg.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		} else {
			ca, err := turnd.NewTestCA(strings.Split(*tlsNames, ",")...)
			if err != nil {
				log.Fatal(err)
			}
			cfg.TLS = ca.ServerConfig()
			if *caOut != "" {
				if err := os.WriteFile(*caOut, ca.CAPEM, 0o644); err != nil {
					log.Fatal(err)
				}
			}
		}
	}

	srv, err := turnd.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if *udpAddr != "" {
		ap, err := parseAddrPort(*udpAddr)
		if err != nil {
			log.Fatalf("bad -udp: %v", err)
		}
		c, err := turnd.ListenUDP(ap)
		if err != nil {
			log.Fatal(err)
		}
		srv.ServeUDP(c)
		log.Printf("turnd: udp %v", c.LocalAddr())
	}
	for _, l := range []struct {
		addr string
		tls  bool
	}{{*tcpAddr, false}, {*tlsAddr, true}} {
		if l.addr == "" {
			continue
		}
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			log.Fatal(err)
		}
		if l.tls {
			err = srv.ServeTLS(ln)
		} else {
			err = srv.ServeTCP(ln)
		}
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("turnd: tls=%v %v", l.tls, ln.Addr())
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	sweep := time.NewTicker(time.Second)
	defer sweep.Stop()
	var statsC <-chan time.Time
	if *statsEvery > 0 {
		t := time.NewTicker(*statsEvery)
		defer t.Stop()
		statsC = t.C
	}
	for {
		select {
		case <-sig:
			srv.Close()
			return
		case <-sweep.C:
			srv.Sweep()
		case <-statsC:
			st := srv.Stats()
			fmt.Printf("allocs=%d perms=%d chans=%d streams=%d req=%d toPeer=%d toClient=%d drops(noperm=%d impair=%d) errors=%v\n",
				st.Allocations, st.PermsActive, st.ChansActive, st.Streams, st.Requests,
				st.RelayedToPeer, st.RelayedToClient, st.DropNoPermission, st.ImpairDropped, st.ErrorCodes)
		}
	}
}
