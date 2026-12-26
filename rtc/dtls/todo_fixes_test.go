package dtls

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"testing"
)

// TestGenerateCertificateRSA1024 verifies RSA 1024 certificate generation
// (required for WPT generateCertificate with modulusLength 1024).
func TestGenerateCertificateRSA1024(t *testing.T) {
	cert, err := GenerateCertificate(RSA1024, 0, rand.Reader)
	if err != nil {
		t.Fatalf("GenerateCertificate(RSA1024) failed: %v", err)
	}
	parsed, err := x509.ParseCertificate(cert.DER)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pub, ok := parsed.PublicKey.(*rsa.PublicKey)
	if !ok || pub.N.BitLen() != 1024 {
		t.Fatalf("expected 1024-bit RSA key, got %T", parsed.PublicKey)
	}
}
