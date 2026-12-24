package profile

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"browser/netload"
)

func testCAPEM(t *testing.T, cn string) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestTrustedCertificates(t *testing.T) {
	p := OpenInMemory()
	p.NewLoader()
	a, b := testCAPEM(t, "Lab CA"), testCAPEM(t, "Office CA")
	if n, err := p.AddTrustedCertificates(append(append([]byte{}, a...), b...)); n != 2 || err != nil {
		t.Fatalf("add: %d %v", n, err)
	}
	if n, _ := p.AddTrustedCertificates(a); n != 0 {
		t.Fatal("duplicate added")
	}
	if got := p.net.ExtraRoots(); len(got) != 2 {
		t.Fatalf("network state has %d roots", len(got))
	}
	if _, err := p.AddTrustedCertificates([]byte("junk")); err == nil {
		t.Fatal("junk accepted")
	}
	cs := p.TrustedCertificates()
	if err := p.RemoveTrustedCertificate(netload.CertFingerprint(cs[0])); err != nil {
		t.Fatal(err)
	}
	if got := p.net.ExtraRoots(); len(got) != 1 || got[0].Subject.CommonName != "Office CA" {
		t.Fatalf("after remove: %v", got)
	}
	// a private profile inherits them
	q := OpenInMemory()
	q.InheritSecureDNS(p)
	q.NewLoader()
	if got := q.net.ExtraRoots(); len(got) != 1 {
		t.Fatalf("private profile has %d roots", len(got))
	}
}
