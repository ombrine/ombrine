package webauthn

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// FuzzParseAuthData: hostile authenticator data (later: from security
// keys) never panics, and whatever parses with a credential re-encodes
// to the same bytes.
func FuzzParseAuthData(f *testing.F) {
	c, _ := NewCredential(nil, AlgES256, "example.com", UserEntity{ID: []byte{1}})
	r, _ := Register(c, []byte("{}"), true)
	f.Add(r.AuthenticatorData)
	e, _ := NewCredential(nil, AlgEdDSA, "example.com", UserEntity{ID: []byte{1}})
	r, _ = Register(e, []byte("{}"), false)
	f.Add(r.AuthenticatorData)
	b, _ := hex.DecodeString("bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b51900000000")
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := ParseAuthData(b)
		if err != nil || a.Flags&FlagAT == 0 || a.Flags&FlagED != 0 {
			return
		}
		got := BuildAuthData("", a.Flags, a.SignCount, &AttestedCredential{AAGUID: a.AAGUID, CredentialID: a.CredentialID, PublicKey: a.COSEKey}, nil)
		if !bytes.Equal(got[32:], b[32:]) {
			t.Fatalf("re-encoding differs:\n%x\n%x", got, b)
		}
	})
}

// FuzzAttestationObject: attestation objects and COSE keys never panic.
func FuzzAttestationObject(f *testing.F) {
	c, _ := NewCredential(nil, AlgES256, "example.com", UserEntity{ID: []byte{1}})
	r, _ := Register(c, []byte("{}"), true)
	f.Add(r.AttestationObject)
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, _, ad, err := ParseAttestationObject(b); err == nil {
			ParseAuthData(ad)
		}
		DecodeCOSEKey(b)
	})
}

// FuzzRPID: RP ID validation never panics and never accepts a value
// that is neither the caller's domain nor a dot-separated suffix of it.
func FuzzRPID(f *testing.F) {
	f.Add("login.example.com", "example.com")
	f.Add("a.github.io", "github.io")
	f.Add("xn--bcher-kva.example", "bücher.example")
	f.Fuzz(func(t *testing.T, host, id string) {
		eff, err := CallerDomain("https", host)
		if err != nil {
			return
		}
		got, rerr := ResolveRPID(eff, id, true)
		if rerr != nil {
			return
		}
		if got != eff && !bytes.HasSuffix([]byte(eff), []byte("."+got)) {
			t.Fatalf("ResolveRPID(%q, %q) = %q", eff, id, got)
		}
	})
}
