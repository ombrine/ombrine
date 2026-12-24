package netload

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testCAPEM(t *testing.T, cn string) []byte {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Android's CA directory format (<hash>.0: PEM then a text dump) loads;
// oversized, foreign and non-regular files are skipped.
func TestLoadCADir(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "aaaa.0"), append(testCAPEM(t, "A"), "Certificate:\n    Data: ...\n"...), 0o644)
	os.WriteFile(filepath.Join(d, "bbbb.0"), testCAPEM(t, "B"), 0o644)
	os.WriteFile(filepath.Join(d, "big.0"), append(testCAPEM(t, "C"), bytes.Repeat([]byte("x"), maxCAFileBytes)...), 0o644)
	os.WriteFile(filepath.Join(d, "junk.0"), []byte("not a certificate"), 0o644)
	os.Mkdir(filepath.Join(d, "sub.0"), 0o755)
	os.Symlink(filepath.Join(d, "bbbb.0"), filepath.Join(d, "link.0"))
	pool, n := loadCADir(d)
	if n != 3 || pool == nil { // A, B and B again through the link
		t.Fatalf("loaded %d certificates", n)
	}
	if _, n := loadCADir(filepath.Join(d, "missing")); n != 0 {
		t.Fatal("missing directory loaded")
	}
	if androidRootPool() != nil || androidAnchors() != nil {
		t.Fatal("Android roots used off Android")
	}
}
