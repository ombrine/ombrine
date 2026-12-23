//go:build interop

// Interop with the openssl command line tool (DTLS 1.2 client and server,
// use_srtp, the RFC 5705 exporter). Lab only:
//
//	go test -tags interop -run OpenSSL -v ./rtc/dtls
//
// Skips when openssl is not installed. Test-only code: os/exec and real
// sockets are fine here.
package dtls

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/rtc/srtp"
)

// udpDriver runs a Conn over a real UDP socket until done or timeout.
type udpDriver struct {
	c    *Conn
	pc   *net.UDPConn
	peer *net.UDPAddr
	got  [][]byte
}

func (d *udpDriver) flush(t *testing.T) time.Time {
	out, next := d.c.Poll(time.Now())
	for _, o := range out {
		if d.peer != nil {
			if _, err := d.pc.WriteToUDP(o, d.peer); err != nil {
				t.Logf("write: %v", err)
			}
		}
	}
	return next
}

func (d *udpDriver) run(t *testing.T, timeout time.Duration, done func() bool) {
	end := time.Now().Add(timeout)
	buf := make([]byte, 65536)
	for !done() && time.Now().Before(end) {
		next := d.flush(t)
		dl := end
		if !next.IsZero() && next.Before(dl) {
			dl = next
		}
		if dl.Sub(time.Now()) > 200*time.Millisecond {
			dl = time.Now().Add(200 * time.Millisecond)
		}
		d.pc.SetReadDeadline(dl)
		n, from, err := d.pc.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		if d.peer == nil {
			d.peer = from
		}
		app, err := d.c.HandlePacket(time.Now(), append([]byte(nil), buf[:n]...))
		for _, a := range app {
			d.got = append(d.got, append([]byte(nil), a...))
		}
		if err != nil {
			t.Logf("HandlePacket: %v", err)
		}
	}
	d.flush(t)
}

func writePEM(t *testing.T, dir string, c *Certificate) (certFile, keyFile string) {
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.DER}), 0o600)
	var der []byte
	var err error
	switch k := c.Key.(type) {
	case *ecdsa.PrivateKey, *rsa.PrivateKey:
		der, err = x509.MarshalPKCS8PrivateKey(k)
	default:
		der, err = x509.MarshalPKCS8PrivateKey(k)
	}
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
	return
}

var keymatRE = regexp.MustCompile(`Keying material: ([0-9A-Fa-f]+)`)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func opensslKeymat(t *testing.T, out string) []byte {
	m := keymatRE.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no keying material in openssl output:\n%s", out)
	}
	b, _ := hex.DecodeString(m[1])
	return b
}

var opensslSRTP = map[uint16]string{
	srtp.AES128_CM_HMAC_SHA1_80: "SRTP_AES128_CM_SHA1_80",
	srtp.AES128_CM_HMAC_SHA1_32: "SRTP_AES128_CM_SHA1_32",
	srtp.AEAD_AES_128_GCM:       "SRTP_AEAD_AES_128_GCM",
	srtp.AEAD_AES_256_GCM:       "SRTP_AEAD_AES_256_GCM",
}

func TestOpenSSLInterop(t *testing.T) {
	bin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl not installed")
	}
	testCerts(t)
	certs := map[string]*Certificate{"ecdsa": ecCert, "rsa": rsaCert}
	for _, ourRole := range []string{"client", "server"} {
		for cn, cert := range certs {
			for _, prof := range []uint16{srtp.AES128_CM_HMAC_SHA1_80, srtp.AEAD_AES_128_GCM, srtp.AEAD_AES_256_GCM} {
				for _, ver := range []string{"-dtls1_2", "-dtls"} {
					name := fmt.Sprintf("%s-%s-%s%s", ourRole, cn, srtp.ProfileName(prof), ver)
					t.Run(name, func(t *testing.T) {
						opensslRun(t, bin, ourRole, cert, prof, ver, nil)
					})
				}
			}
			// SHA-384 suites (PRF, transcript and exporter with SHA-384) and a
			// peer without extended master secret.
			kind := "ECDSA"
			if cn == "rsa" {
				kind = "RSA"
			}
			for _, extra := range [][]string{
				{"-cipher", "ECDHE-" + kind + "-AES256-GCM-SHA384"},
				{"-no_ems"},
				{"-no_ems", "-cipher", "ECDHE-" + kind + "-AES256-GCM-SHA384"},
			} {
				t.Run(fmt.Sprintf("%s-%s%s", ourRole, cn, strings.Join(extra, "")), func(t *testing.T) {
					opensslRun(t, bin, ourRole, cert, srtp.AES128_CM_HMAC_SHA1_80, "-dtls1_2", extra)
				})
			}
		}
	}
}

func opensslRun(t *testing.T, bin, ourRole string, cert *Certificate, prof uint16, ver string, extra []string) {
	dir := t.TempDir()
	// openssl's own certificate: the other test certificate of the same kind.
	theirs := ecCert2
	if _, ok := cert.Key.(*rsa.PrivateKey); ok {
		theirs = rsaCert
	}
	cf, kf := writePEM(t, dir, theirs)
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	common := []string{ver, "-cert", cf, "-key", kf, "-use_srtp", opensslSRTP[prof],
		"-keymatexport", "EXTRACTOR-dtls_srtp", "-keymatexportlen", "64", "-mtu", "1200"}
	common = append(common, extra...)
	var drv *udpDriver
	cfg := Config{Certificate: cert, SRTPProfiles: []uint16{prof}, VerifyPeer: fpCheck(theirs)}
	if ourRole == "client" {
		// openssl server on a free port.
		probe, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		port := probe.LocalAddr().(*net.UDPAddr).Port
		probe.Close()
		args := append([]string{"s_server", "-accept", fmt.Sprintf("127.0.0.1:%d", port), "-verify", "1", "-naccept", "1"}, common...)
		cmd = exec.CommandContext(ctx, bin, args...)
		cfg.Role = Client
		drv = &udpDriver{c: New(cfg), pc: pc, peer: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}}
	} else {
		args := append([]string{"s_client", "-connect", pc.LocalAddr().String()}, common...)
		cmd = exec.CommandContext(ctx, bin, args...)
		cfg.Role = Server
		drv = &udpDriver{c: New(cfg), pc: pc}
	}
	stdin, _ := cmd.StdinPipe()
	out := &lockedBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	if ourRole == "client" {
		// Wait until the server listens.
		for i := 0; i < 50 && !strings.Contains(out.String(), "ACCEPT"); i++ {
			time.Sleep(50 * time.Millisecond)
		}
	}
	drv.c.Start(time.Now())
	drv.run(t, 15*time.Second, func() bool { return drv.c.State() != StateHandshaking })
	if drv.c.State() != StateConnected {
		time.Sleep(300 * time.Millisecond)
		t.Fatalf("state %v err %v\nopenssl:\n%s", drv.c.State(), drv.c.Err(), out.String())
	}
	// openssl prints the exporter output once the handshake is done.
	for i := 0; i < 50 && !keymatRE.MatchString(out.String()); i++ {
		drv.run(t, 100*time.Millisecond, func() bool { return false })
	}
	want := opensslKeymat(t, out.String())
	got, err := drv.c.ExportKeyingMaterial("EXTRACTOR-dtls_srtp", 64)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("exporter mismatch:\n ours   %x\n theirs %x\n%s", got, want, out.String())
	}
	if drv.c.SRTPProfile() != prof {
		t.Fatalf("SRTP profile %#x", drv.c.SRTPProfile())
	}
	// Application data: openssl prints what it receives and sends stdin.
	msg := "ping-from-go-" + ourRole
	d, _ := drv.c.Seal([]byte(msg + "\n"))
	pc.WriteToUDP(d, drv.peer)
	fmt.Fprintf(stdin, "pong-from-openssl\n")
	drv.run(t, 5*time.Second, func() bool {
		return strings.Contains(out.String(), msg) && len(drv.got) > 0
	})
	if !strings.Contains(out.String(), msg) {
		t.Fatalf("openssl did not print our data:\n%s", out.String())
	}
	if len(drv.got) == 0 || !bytes.Contains(bytes.Join(drv.got, nil), []byte("pong-from-openssl")) {
		t.Fatalf("no data from openssl: %q", drv.got)
	}
	sc := bufio.NewScanner(strings.NewReader(out.String()))
	for sc.Scan() {
		if l := sc.Text(); strings.Contains(l, "Protocol") || strings.Contains(l, "Cipher is") || strings.Contains(l, "SRTP Extension") || strings.Contains(l, "Extended master secret") {
			t.Log(strings.TrimSpace(l))
		}
	}
	t.Logf("suite %s, ems %v", SuiteName(drv.c.CipherSuite()), drv.c.ExtendedMasterSecret())
	for i, e := range extra {
		if e == "-no_ems" && drv.c.ExtendedMasterSecret() {
			t.Error("EMS in use although openssl disabled it")
		}
		if e == "-cipher" && !strings.Contains(SuiteName(drv.c.CipherSuite()), "AES_256_GCM_SHA384") {
			t.Errorf("suite %s, want %s", SuiteName(drv.c.CipherSuite()), extra[i+1])
		}
	}
}
