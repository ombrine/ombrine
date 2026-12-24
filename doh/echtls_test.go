package doh

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"
)

// testP256Key is a valid uncompressed P-256 public key.
func testP256Key(t testing.TB) []byte {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey().Bytes()
}

// errHelloWritten stops a probe handshake once crypto/tls sends its
// ClientHello: it accepted the ECH configuration.
var errHelloWritten = errors.New("ClientHello written")

type helloConn struct{ net.Conn }

func (helloConn) Write([]byte) (int, error)        { return 0, errHelloWritten }
func (helloConn) Read([]byte) (int, error)         { return 0, errHelloWritten }
func (helloConn) Close() error                     { return nil }
func (helloConn) SetDeadline(time.Time) error      { return nil }
func (helloConn) SetReadDeadline(time.Time) error  { return nil }
func (helloConn) SetWriteDeadline(time.Time) error { return nil }

// tlsAcceptsECH reports whether crypto/tls gets as far as sending a
// ClientHello with list as its ECH configuration.
func tlsAcceptsECH(list []byte) bool {
	c := tls.Client(helloConn{}, &tls.Config{
		ServerName:                     "inner.example.com",
		MinVersion:                     tls.VersionTLS13,
		EncryptedClientHelloConfigList: list,
	})
	return errors.Is(c.Handshake(), errHelloWritten)
}

// ValidECHConfigList must agree with crypto/tls: a list it accepts but
// crypto/tls refuses fails the whole connection instead of going without
// ECH (external TLS fuzzing finding doh-ech-validation-mismatch).
func TestValidECHConfigListMatchesTLS(t *testing.T) {
	x := make([]byte, 32)
	x[0] = 9
	cases := []struct {
		name string
		list []byte
		want bool
	}{
		{"x25519", testECHListKey(0x0020, x, "public.example.com", nil), true},
		{"p256", testECHListKey(0x0010, testP256Key(t), "public.example.com", nil), true},
		{"p256 zero point", testECHListKey(0x0010, make([]byte, 65), "public.example.com", nil), false},
		{"p384 zero point", testECHListKey(0x0011, make([]byte, 97), "public.example.com", nil), false},
		{"p521 zero point", testECHListKey(0x0012, make([]byte, 133), "public.example.com", nil), false},
		{"x25519 zero key (low order)", testECHListKey(0x0020, make([]byte, 32), "public.example.com", nil), false},
		{"mlkem768x25519 zero key", testECHListKey(0x647a, make([]byte, 1184+32), "public.example.com", nil), false},
		{"underscore name", testECHListKey(0x0020, x, "_ech.example.com", nil), false},
		{"leading hyphen", testECHListKey(0x0020, x, "-bad.example.com", nil), false},
		{"trailing hyphen", testECHListKey(0x0020, x, "bad-.example.com", nil), false},
		{"single label", testECHListKey(0x0020, x, "localhost", nil), false},
		{"empty label", testECHListKey(0x0020, x, "a..example", nil), false},
		{"trailing dot", testECHListKey(0x0020, x, "public.example.", nil), false},
		{"mandatory extension", testECHListKey(0x0020, x, "public.example.com", []byte{0x80, 1, 0, 0}), false},
		{"unknown KEM", testECHListKey(0x0099, x, "public.example.com", nil), false},
	}
	for _, c := range cases {
		got, tlsOK := ValidECHConfigList(c.list), tlsAcceptsECH(c.list)
		if got != c.want {
			t.Errorf("%s: ValidECHConfigList = %v, want %v", c.name, got, c.want)
		}
		if got != tlsOK {
			t.Errorf("%s: ValidECHConfigList = %v but crypto/tls accepts = %v", c.name, got, tlsOK)
		}
	}
	// crypto/tls uses the first configuration it can pick and fails if
	// the HPKE setup with it fails: an unusable first one is skipped, a
	// low-order key in the picked one fails the list
	good := testECHListKey(0x0020, x, "public.example.com", nil)[2:]
	skip := testECHListKey(0x0020, x, "localhost", nil)[2:]
	bad := testECHListKey(0x0020, make([]byte, 32), "public.example.com", nil)[2:]
	join := func(cs ...[]byte) []byte {
		b := bytes.Join(cs, nil)
		return append([]byte{byte(len(b) >> 8), byte(len(b))}, b...)
	}
	for _, c := range []struct {
		name string
		list []byte
	}{{"skip then good", join(skip, good)}, {"bad then good", join(bad, good)}, {"good then bad", join(good, bad)}} {
		if got, tlsOK := ValidECHConfigList(c.list), tlsAcceptsECH(c.list); got != tlsOK {
			t.Errorf("%s: ValidECHConfigList = %v but crypto/tls accepts = %v", c.name, got, tlsOK)
		}
	}
}
