package dtls

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/srtp"
)

var lan = vnet.LinkConfig{Delay: 5 * time.Millisecond}

func TestHandshakeBasic(t *testing.T) {
	c, s := newPair(t, pairOpts{})
	l := newLink(t, c, s, lan, lan, 1)
	took := l.handshake(10 * time.Second)
	if c.State() != StateConnected || s.State() != StateConnected {
		t.Fatalf("states %v %v (errs %v / %v)", c.State(), s.State(), c.Err(), s.Err())
	}
	if took > 100*time.Millisecond {
		t.Errorf("handshake took %v on a clean link", took)
	}
	if c.CipherSuite() != suiteECDHE_ECDSA_AES128_GCM_SHA256 || c.CipherSuite() != s.CipherSuite() {
		t.Errorf("suite %s / %s", SuiteName(c.CipherSuite()), SuiteName(s.CipherSuite()))
	}
	if !c.ExtendedMasterSecret() || !s.ExtendedMasterSecret() {
		t.Error("extended master secret not negotiated")
	}
	if c.SRTPProfile() != srtp.AEAD_AES_128_GCM || s.SRTPProfile() != c.SRTPProfile() {
		t.Errorf("srtp %#x / %#x", c.SRTPProfile(), s.SRTPProfile())
	}
	if !bytes.Equal(c.PeerCertificate(), ecCert2.DER) || !bytes.Equal(s.PeerCertificate(), ecCert.DER) {
		t.Error("peer certificates")
	}
	ck, err := c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 56)
	if err != nil {
		t.Fatal(err)
	}
	sk, _ := s.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 56)
	if !bytes.Equal(ck, sk) {
		t.Fatal("exporters differ")
	}
	lk, ls, rk, rs, err := c.SRTPKeyingMaterial()
	if err != nil {
		t.Fatal(err)
	}
	lk2, ls2, rk2, rs2, _ := s.SRTPKeyingMaterial()
	if !bytes.Equal(lk, rk2) || !bytes.Equal(ls, rs2) || !bytes.Equal(rk, lk2) || !bytes.Equal(rs, ls2) || len(lk) != 16 || len(ls) != 12 {
		t.Fatal("SRTP keying material does not mirror")
	}
	// SRTP sessions built from it interoperate.
	cs, err := srtp.NewSession(c.SRTPProfile(), lk, ls, rk, rs, srtp.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ss, _ := srtp.NewSession(s.SRTPProfile(), lk2, ls2, rk2, rs2, srtp.Limits{})
	pkt := []byte{0x80, 111, 0, 1, 0, 0, 0, 1, 0, 0, 0, 9, 1, 2, 3}
	e, _ := cs.ProtectRTP(nil, pkt)
	if d, err := ss.UnprotectRTP(nil, e); err != nil || !bytes.Equal(d, pkt) {
		t.Fatalf("srtp over dtls keys: %v", err)
	}
	// Application data both ways.
	l.send(c, []byte("hello server"))
	l.send(s, []byte("hello client"))
	l.runUntil(20*time.Second, func() bool { return len(l.recv[c]) > 0 && len(l.recv[s]) > 0 })
	if len(l.recv[s]) != 1 || string(l.recv[s][0]) != "hello server" || len(l.recv[c]) != 1 || string(l.recv[c][0]) != "hello client" {
		t.Fatalf("app data: %q / %q", l.recv[s], l.recv[c])
	}
	// close_notify.
	alert := c.Close()
	if alert == nil || c.State() != StateClosed {
		t.Fatal("Close")
	}
	l.ab.Send(len(alert), func() { l.deliver(s, alert) })
	l.runUntil(30*time.Second, func() bool { return s.State() == StateClosed })
	if s.State() != StateClosed || !errors.Is(l.errs[s], rtc.ErrClosed) {
		t.Fatalf("server after close_notify: %v %v", s.State(), l.errs[s])
	}
	if _, err := c.Seal([]byte("x")); err == nil {
		t.Error("Seal after Close")
	}
}

func TestCertificateMatrix(t *testing.T) {
	testCerts(t)
	certs := map[string]*Certificate{"ecdsa": ecCert, "rsa": rsaCert, "ed25519": edCert, "p384": p384Cert}
	for cn, cc := range certs {
		for sn, sc := range certs {
			t.Run(cn+"-"+sn, func(t *testing.T) {
				c, s := newPair(t, pairOpts{clientCert: cc, serverCert: sc})
				l := newLink(t, c, s, lan, lan, 2)
				l.handshake(10 * time.Second)
				if c.State() != StateConnected || s.State() != StateConnected {
					t.Fatalf("states %v %v (errs %v / %v)", c.State(), s.State(), c.Err(), s.Err())
				}
				wantRSA := sn == "rsa"
				if got := !suiteByID(c.CipherSuite()).ecdsa; got != wantRSA {
					t.Errorf("suite %s for a %s server", SuiteName(c.CipherSuite()), sn)
				}
			})
		}
	}
}

func TestSRTPNegotiation(t *testing.T) {
	cases := []struct {
		client, server []uint16
		want           uint16
	}{
		{allSRTP, []uint16{srtp.AES128_CM_HMAC_SHA1_80}, srtp.AES128_CM_HMAC_SHA1_80},
		{[]uint16{srtp.AES128_CM_HMAC_SHA1_80, srtp.AEAD_AES_256_GCM}, allSRTP, srtp.AEAD_AES_256_GCM}, // server preference
		{[]uint16{srtp.AES128_CM_HMAC_SHA1_32}, allSRTP, 0},
		{[]uint16{}, allSRTP, 0},
	}
	for i, cs := range cases {
		o := pairOpts{clientSRTP: cs.client, serverSRTP: cs.server}
		if len(cs.client) == 0 {
			o.clientSRTP = []uint16{}
		}
		c, s := newPair(t, o)
		if len(cs.client) == 0 {
			c.cfg.SRTPProfiles = nil
		}
		l := newLink(t, c, s, lan, lan, 3)
		l.handshake(10 * time.Second)
		if c.State() != StateConnected || c.SRTPProfile() != cs.want || s.SRTPProfile() != cs.want {
			t.Errorf("case %d: %v profile %#x/%#x want %#x", i, c.State(), c.SRTPProfile(), s.SRTPProfile(), cs.want)
		}
		if cs.want == 0 {
			if _, _, _, _, err := c.SRTPKeyingMaterial(); err == nil {
				t.Errorf("case %d: SRTP keys without a profile", i)
			}
		}
	}
}

func TestFingerprintMismatchAbortsBeforeExport(t *testing.T) {
	testCerts(t)
	for _, side := range []string{"client", "server"} {
		t.Run(side, func(t *testing.T) {
			o := pairOpts{}
			wrong := fpCheck(rsaCert)
			if side == "client" {
				o.clientVerify = wrong
			} else {
				o.serverVerify = wrong
			}
			c, s := newPair(t, o)
			l := newLink(t, c, s, lan, lan, 4)
			l.handshake(40 * time.Second)
			bad, other := c, s
			if side == "server" {
				bad, other = s, c
			}
			if bad.State() != StateFailed || !errors.Is(bad.Err(), ErrFingerprintMismatch) {
				t.Fatalf("%s: %v %v", side, bad.State(), bad.Err())
			}
			if other.State() == StateConnected && side == "client" {
				t.Fatalf("server connected although the client rejected it")
			}
			if _, err := bad.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 60); err == nil {
				t.Fatal("keys exported after mismatch")
			}
			if _, err := bad.Seal([]byte("x")); err == nil {
				t.Fatal("Seal after mismatch")
			}
		})
	}
}

func TestAwaitingFingerprint(t *testing.T) {
	testCerts(t)
	for _, outcome := range []string{"confirm", "reject", "timeout"} {
		t.Run(outcome, func(t *testing.T) {
			c, s := newPair(t, pairOpts{clientVerify: func([]byte) error { return ErrVerifyLater }})
			l := newLink(t, c, s, lan, lan, 5)
			l.handshake(10 * time.Second)
			if c.State() != StateAwaitingFingerprint || s.State() != StateConnected {
				t.Fatalf("states %v %v", c.State(), s.State())
			}
			if _, err := c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 60); err == nil {
				t.Fatal("export while awaiting fingerprint")
			}
			if _, err := c.Seal([]byte("x")); err == nil {
				t.Fatal("Seal while awaiting fingerprint")
			}
			l.send(s, []byte("early 1"))
			l.send(s, []byte("early 2"))
			l.runUntil(l.clk.Now().Sub(l.start)+time.Second, func() bool { return false })
			if len(l.recv[c]) != 0 {
				t.Fatal("data delivered before verification")
			}
			switch outcome {
			case "confirm":
				c.ConfirmPeer(VerifyFingerprint(c.PeerCertificate(), "sha-256", mustFP(ecCert2)))
				if c.State() != StateConnected {
					t.Fatalf("after confirm: %v", c.State())
				}
				got := c.DrainEarlyData()
				if len(got) != 2 || string(got[0]) != "early 1" || string(got[1]) != "early 2" {
					t.Fatalf("early data %q", got)
				}
				if _, err := c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 60); err != nil {
					t.Fatal(err)
				}
			case "reject":
				c.ConfirmPeer(VerifyFingerprint(c.PeerCertificate(), "sha-256", mustFP(rsaCert)))
				l.pump(c)
				l.runUntil(l.clk.Now().Sub(l.start)+time.Second, func() bool { return s.State() == StateFailed })
				if c.State() != StateFailed || s.State() != StateFailed {
					t.Fatalf("after reject: %v %v", c.State(), s.State())
				}
			case "timeout":
				l.runUntil(l.clk.Now().Sub(l.start)+40*time.Second, func() bool { return c.State() == StateFailed })
				if c.State() != StateFailed {
					t.Fatalf("no timeout: %v", c.State())
				}
			}
		})
	}
}

func mustFP(c *Certificate) string {
	fp, _ := Fingerprint(c.DER, "sha-256")
	return fp
}

func TestVerifyFingerprint(t *testing.T) {
	testCerts(t)
	for _, h := range []string{"sha-256", "SHA-384", "sha-512"} {
		fp, err := Fingerprint(ecCert.DER, h)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyFingerprint(ecCert.DER, h, fp); err != nil {
			t.Errorf("%s: %v", h, err)
		}
		if err := VerifyFingerprint(ecCert.DER, h, bytes.NewBufferString(fp).String()[:3]+"00"+fp[5:]); err == nil && fp[3:5] != "00" {
			t.Errorf("%s: altered fingerprint accepted", h)
		}
		if err := VerifyFingerprint(rsaCert.DER, h, fp); !errors.Is(err, ErrFingerprintMismatch) {
			t.Errorf("%s: other cert: %v", h, err)
		}
	}
	lower, _ := Fingerprint(ecCert.DER, "sha-256")
	if err := VerifyFingerprint(ecCert.DER, "sha-256", " "+string(bytes.ToLower([]byte(lower)))+" "); err != nil {
		t.Errorf("lower case: %v", err)
	}
	for _, h := range []string{"sha-1", "md5", "sha-224", ""} {
		if err := VerifyFingerprint(ecCert.DER, h, "AA"); err == nil {
			t.Errorf("hash %q accepted", h)
		}
	}
	for _, fp := range []string{"", "AB", lower[:len(lower)-3], lower + ":00", "zz" + lower[2:], lower[:2] + "-" + lower[3:]} {
		if err := VerifyFingerprint(ecCert.DER, "sha-256", fp); err == nil {
			t.Errorf("malformed fingerprint %q accepted", fp)
		}
	}
}

func TestHandshakeTimeoutAndBackoff(t *testing.T) {
	testCerts(t)
	c := New(Config{Role: Client, Certificate: ecCert, VerifyPeer: fpCheck(ecCert2)})
	t0 := time.Unix(1000, 0)
	c.Start(t0)
	out, next := c.Poll(t0)
	if len(out) != 1 || !next.Equal(t0.Add(time.Second)) {
		t.Fatalf("first flight: %d datagrams, next %v", len(out), next.Sub(t0))
	}
	var sends []time.Duration
	for now := t0; c.State() == StateHandshaking; {
		now = next
		out, next = c.Poll(now)
		if len(out) > 0 && c.State() == StateHandshaking {
			sends = append(sends, now.Sub(t0))
		}
		if next.IsZero() {
			break
		}
	}
	want := []time.Duration{1 * time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second}
	if len(sends) != len(want) {
		t.Fatalf("retransmissions at %v, want %v", sends, want)
	}
	for i := range want {
		if sends[i] != want[i] {
			t.Fatalf("retransmissions at %v, want %v", sends, want)
		}
	}
	if c.State() != StateFailed || !errors.Is(c.Err(), rtc.ErrClosed) {
		t.Fatalf("after 30 s: %v %v", c.State(), c.Err())
	}
}

func TestMissingCertificate(t *testing.T) {
	c := New(Config{Role: Client})
	c.Start(time.Now())
	if c.State() != StateFailed {
		t.Fatal("no certificate accepted")
	}
	if _, err := c.HandlePacket(time.Now(), []byte{22}); err == nil {
		t.Fatal("HandlePacket on failed conn")
	}
}

func TestGenerateCertificate(t *testing.T) {
	for _, alg := range []KeyAlg{ECDSAP256, RSA2048} {
		c, err := GenerateCertificate(alg, time.Hour, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parsePeerCertificate(c.DER, Limits{}.withDefaults()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := GenerateCertificate(KeyAlg(9), 0, rand.Reader); err == nil {
		t.Fatal("bad alg")
	}
}
