package webauthn

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"browser/webauthn/cbor"
)

type vector struct {
	name      string
	reg, auth map[string][]byte
}

func loadVectors(t *testing.T) []vector {
	f, err := os.Open("testdata/w3c-vectors.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []vector
	var cur map[string][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "#") || line == "":
		case strings.HasPrefix(line, "====="):
			out = append(out, vector{name: strings.Trim(strings.TrimPrefix(line, "===== "), `"`), reg: map[string][]byte{}, auth: map[string][]byte{}})
			cur = out[len(out)-1].reg
		case line == "--auth":
			cur = out[len(out)-1].auth
		default:
			k, v, _ := strings.Cut(line, " ")
			b, err := hex.DecodeString(v)
			if err != nil {
				t.Fatalf("%s: %v", k, err)
			}
			cur[k] = b
		}
	}
	if len(out) < 4 {
		t.Fatalf("only %d vectors", len(out))
	}
	return out
}

// TestW3CVectors checks the codecs against the specification's test
// vectors: the attestation object and authenticator data parse, the
// embedded COSE key is the one of the credential private key and our
// encoder writes it byte for byte, the client data parses, and the
// assertion signatures verify. For "none" attestation the
// authenticator data we build is identical.
func TestW3CVectors(t *testing.T) {
	rpHash := RPIDHash("example.org")
	for _, v := range loadVectors(t) {
		t.Run(v.name, func(t *testing.T) {
			fmtName, _, ad, err := ParseAttestationObject(v.reg["attestationObject"])
			if err != nil {
				t.Fatal(err)
			}
			a, err := ParseAuthData(ad)
			if err != nil {
				t.Fatal(err)
			}
			if a.RPIDHash != rpHash || !bytes.Equal(a.CredentialID, v.reg["credential_id"]) || !bytes.Equal(a.AAGUID[:], v.reg["aaguid"]) || a.Flags&FlagUP == 0 {
				t.Fatalf("auth data %+v", a)
			}
			var c Credential
			c.ID, c.RPID = a.CredentialID, "example.org"
			if k := v.reg["credential_private_key"]; k != nil {
				priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), k)
				if err != nil {
					t.Fatal(err)
				}
				c.Alg = AlgES256
				c.PrivateKey, _ = x509.MarshalPKCS8PrivateKey(priv)
			} else {
				c.Alg = AlgEdDSA
				c.PrivateKey, _ = x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(v.reg["private_key"]))
			}
			if a.Alg != c.Alg {
				t.Fatalf("alg %d", a.Alg)
			}
			pub, err := c.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			cose, err := EncodeCOSEKey(pub, c.Alg)
			if err != nil || !bytes.Equal(cose, a.COSEKey) {
				t.Fatalf("COSE key\n got %x\nwant %x", cose, a.COSEKey)
			}
			if fmtName == "none" {
				var aaguid [16]byte
				copy(aaguid[:], v.reg["aaguid"])
				got := BuildAuthData("example.org", a.Flags, 0, &AttestedCredential{AAGUID: aaguid, CredentialID: c.ID, PublicKey: cose}, nil)
				if !bytes.Equal(got, ad) {
					t.Fatalf("authData\n got %x\nwant %x", got, ad)
				}
				att, _ := AttestationObjectNone(ad)
				if !bytes.Equal(att, v.reg["attestationObject"]) {
					t.Fatalf("attestation object\n got %x\nwant %x", att, v.reg["attestationObject"])
				}
			}
			cd, ok := ParseClientData(v.reg["clientDataJSON"])
			if !ok || cd.Type != TypeCreate || !bytes.Equal(cd.Challenge, v.reg["challenge"]) || cd.Origin != "https://example.org" {
				t.Fatalf("client data %+v", cd)
			}
			// authentication
			aad, err := ParseAuthData(v.auth["authenticatorData"])
			if err != nil || aad.RPIDHash != rpHash || aad.Flags&FlagAT != 0 {
				t.Fatalf("assertion auth data %+v %v", aad, err)
			}
			if err := VerifySignature(pub, c.Alg, v.auth["authenticatorData"], v.auth["clientDataJSON"], v.auth["signature"]); err != nil {
				t.Fatal(err)
			}
			bad := bytes.Clone(v.auth["clientDataJSON"])
			bad[len(bad)-2] ^= 1
			if VerifySignature(pub, c.Alg, v.auth["authenticatorData"], bad, v.auth["signature"]) == nil {
				t.Fatal("signature verified over modified client data")
			}
			gcd, ok := ParseClientData(v.auth["clientDataJSON"])
			if !ok || gcd.Type != TypeGet || !bytes.Equal(gcd.Challenge, v.auth["challenge"]) {
				t.Fatalf("assertion client data %+v", gcd)
			}
			// our serializer writes the spec's bytes when there is no
			// extraData member
			if !bytes.Contains(v.auth["clientDataJSON"], []byte("extraData")) {
				if got := gcd.JSON(); !bytes.Equal(got, v.auth["clientDataJSON"]) {
					t.Fatalf("client data JSON\n got %s\nwant %s", got, v.auth["clientDataJSON"])
				}
			}
		})
	}
}

func TestClientDataJSON(t *testing.T) {
	cd := ClientData{Type: TypeCreate, Challenge: []byte{0xfb, 0xff, 0x00}, Origin: "https://ex\"am\\ple\x01.com"}
	want := `{"type":"webauthn.create","challenge":"-_8A","origin":"https://ex\"am\\ple\u0001.com","crossOrigin":false}`
	if got := string(cd.JSON()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	cd = ClientData{Type: TypeGet, Challenge: []byte("x"), Origin: "https://a.example", CrossOrigin: true, TopOrigin: "https://top.example"}
	want = `{"type":"webauthn.get","challenge":"eA","origin":"https://a.example","crossOrigin":true,"topOrigin":"https://top.example"}`
	if got := string(cd.JSON()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestRPID(t *testing.T) {
	dom := func(scheme, host string) string {
		d, err := CallerDomain(scheme, host)
		if err != nil {
			return err.Name
		}
		return d
	}
	for _, c := range [][3]string{
		{"https", "login.example.com", "login.example.com"},
		{"https", "LOGIN.Example.com", "login.example.com"},
		{"http", "localhost", "localhost"},
		{"http", "app.localhost", "app.localhost"},
		{"http", "example.com", "SecurityError"},
		{"https", "127.0.0.1", "SecurityError"},
		{"https", "[::1]", "SecurityError"},
		{"http", "127.0.0.1", "SecurityError"},
		{"file", "", "SecurityError"},
		{"https", "bad_host!.com", "SecurityError"},
	} {
		if got := dom(c[0], c[1]); got != c[2] {
			t.Errorf("CallerDomain(%s, %s) = %s, want %s", c[0], c[1], got, c[2])
		}
	}
	rp := func(eff, id string, set bool) string {
		r, err := ResolveRPID(eff, id, set)
		if err != nil {
			return err.Name
		}
		return r
	}
	for _, c := range []struct {
		eff, id string
		set     bool
		want    string
	}{
		{"login.example.com", "", false, "login.example.com"},
		{"login.example.com", "example.com", true, "example.com"},
		{"login.example.com", "EXAMPLE.com", true, "SecurityError"},
		{"login.example.com", "%65xample.com", true, "SecurityError"},
		{"localhost", "%6cocalhost", true, "SecurityError"},
		{"login.example.com", "login.example.com", true, "login.example.com"},
		{"login.example.com", "other.com", true, "SecurityError"},
		{"login.example.com", "ample.com", true, "SecurityError"},
		{"login.example.com", "com", true, "SecurityError"},
		{"login.example.com", "", true, "SecurityError"},
		{"login.example.com", "sub.login.example.com", true, "SecurityError"},
		{"a.b.example.co.uk", "example.co.uk", true, "example.co.uk"},
		{"a.b.example.co.uk", "co.uk", true, "SecurityError"},
		{"alice.github.io", "github.io", true, "SecurityError"}, // private PSL section
		{"alice.github.io", "alice.github.io", true, "alice.github.io"},
		{"localhost", "localhost", true, "localhost"},
		{"app.localhost", "localhost", true, "SecurityError"},
		{"example.com", "127.0.0.1", true, "SecurityError"},
		{"bücher.example", "xn--bcher-kva.example", true, "SecurityError"}, // the caller is canonical
		{"xn--bcher-kva.example", "bücher.example", true, "SecurityError"}, // U-labels are not canonical
		{"xn--bcher-kva.example", "xn--bcher-kva.example", true, "xn--bcher-kva.example"},
		{"example.com", "example.com.", true, "SecurityError"},
		{"example.com", strings.Repeat("a.", 200) + "example.com", true, "SecurityError"},
	} {
		if got := rp(c.eff, c.id, c.set); got != c.want {
			t.Errorf("ResolveRPID(%q, %q) = %s, want %s", c.eff, c.id, got, c.want)
		}
	}
}

func TestB64URL(t *testing.T) {
	for in, want := range map[string]string{"": "", "AQ": "\x01", "-_8": "\xfb\xff"} {
		b, ok := ParseB64URL(in)
		if !ok || string(b) != want {
			t.Errorf("ParseB64URL(%q) = %x, %v", in, b, ok)
		}
	}
	for _, in := range []string{"+/8", "AQ=", "AQ==", "-_8=", "A", "AQ===", "A Q", "AQ\n", "=AQ"} {
		if _, ok := ParseB64URL(in); ok {
			t.Errorf("ParseB64URL(%q) accepted", in)
		}
	}
}

func TestTruncateName(t *testing.T) {
	s := strings.Repeat("a", 63) + "é" // 65 bytes: é would be split
	if got := TruncateName(s); got != strings.Repeat("a", 63) {
		t.Errorf("got %q", got)
	}
	if TruncateName("short") != "short" {
		t.Error("short")
	}
}

func TestChooseAlg(t *testing.T) {
	if a, ok := ChooseAlg([]CredParam{{"public-key", AlgRS256}, {"public-key", AlgEdDSA}, {"public-key", AlgES256}}); !ok || a != AlgEdDSA {
		t.Errorf("got %d %v", a, ok)
	}
	if _, ok := ChooseAlg([]CredParam{{"public-key", AlgRS256}, {"other", AlgES256}}); ok {
		t.Error("unsupported accepted")
	}
}

func TestRegisterAndAssert(t *testing.T) {
	for _, alg := range []int64{AlgES256, AlgEdDSA, AlgEd25519} {
		user := UserEntity{ID: []byte{1, 2, 3}, Name: "alice@example.com", DisplayName: "Alice"}
		c, err := NewCredential(nil, alg, "example.com", user)
		if err != nil || !c.Valid() || len(c.ID) != CredentialIDLen {
			t.Fatalf("alg %d: %v", alg, err)
		}
		cdj := ClientData{Type: TypeCreate, Challenge: []byte("challenge"), Origin: "https://example.com"}.JSON()
		r, err := Register(c, cdj, true)
		if err != nil {
			t.Fatal(err)
		}
		fmtName, st, ad, err := ParseAttestationObject(r.AttestationObject)
		if err != nil || fmtName != "none" || len(st.Map) != 0 || !bytes.Equal(ad, r.AuthenticatorData) {
			t.Fatalf("attestation: %v %s", err, fmtName)
		}
		a, err := ParseAuthData(ad)
		if err != nil {
			t.Fatal(err)
		}
		if a.Flags != FlagUP|FlagUV|FlagBE|FlagAT || a.SignCount != 0 || a.Alg != alg || a.AAGUID != [16]byte{} || !bytes.Equal(a.CredentialID, c.ID) {
			t.Fatalf("flags %#x count %d alg %d", a.Flags, a.SignCount, a.Alg)
		}
		spki, err := x509.ParsePKIXPublicKey(r.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		gcd := ClientData{Type: TypeGet, Challenge: []byte("c2"), Origin: "https://example.com"}.JSON()
		g, err := Assert(nil, c, gcd, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifySignature(spki, alg, g.AuthenticatorData, gcd, g.Signature); err != nil {
			t.Fatalf("alg %d: %v", alg, err)
		}
		if err := VerifySignature(a.PublicKey, alg, g.AuthenticatorData, gcd, g.Signature); err != nil {
			t.Fatalf("alg %d (COSE key): %v", alg, err)
		}
		ga, _ := ParseAuthData(g.AuthenticatorData)
		if ga.Flags != FlagUP|FlagBE || !bytes.Equal(g.UserHandle, user.ID) {
			t.Fatalf("assertion flags %#x", ga.Flags)
		}
	}
	// a credential whose key does not match its algorithm is refused
	c, _ := NewCredential(nil, AlgES256, "example.com", UserEntity{ID: []byte{1}})
	c.Alg = AlgEdDSA
	if c.Valid() {
		t.Error("mismatched alg valid")
	}
	if _, err := Assert(nil, c, nil, false); err == nil {
		t.Error("mismatched alg signed")
	}
}

func TestParseAuthDataRejects(t *testing.T) {
	c, _ := NewCredential(nil, AlgES256, "example.com", UserEntity{ID: []byte{1}})
	r, _ := Register(c, []byte("{}"), false)
	ad := r.AuthenticatorData
	cases := map[string][]byte{
		"short":    ad[:36],
		"trailing": append(bytes.Clone(ad), 0),
		"no AT":    append(append(bytes.Clone(ad[:32]), ad[32]&^FlagAT), ad[33:]...),
		"BS no BE": append(append(bytes.Clone(ad[:32]), ad[32]&^FlagBE|FlagBS), ad[33:]...),
		"ED empty": append(append(bytes.Clone(ad[:32]), ad[32]|FlagED), ad[33:]...),
		"id len":   append(append(bytes.Clone(ad[:53]), 0xff, 0xff), ad[55:]...),
	}
	for name, b := range cases {
		if _, err := ParseAuthData(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// extensions
	ext, _ := cbor.Encode(cbor.Map(cbor.Pair{Key: cbor.Text("credProtect"), Val: cbor.Uint(1)}))
	b := BuildAuthData("example.com", FlagUP, 7, nil, ext)
	a, err := ParseAuthData(b)
	if err != nil || a.Extensions == nil || a.SignCount != 7 || a.Flags != FlagUP|FlagED {
		t.Errorf("extensions: %+v %v", a, err)
	}
}

func TestClampTimeout(t *testing.T) {
	if ClampTimeout(0, false) != DefaultTimeoutMS || ClampTimeout(1, true) != MinTimeoutMS || ClampTimeout(1<<31, true) != MaxTimeoutMS || ClampTimeout(60000, true) != 60000 {
		t.Error("clamp")
	}
}

// TestNeonCOSEWithLargeExtensions: authenticator data whose extensions
// are larger than the COSE key limit still parses.
func TestNeonCOSEWithLargeExtensions(t *testing.T) {
	c, err := NewCredential(nil, AlgES256, "example.com", UserEntity{ID: []byte("u"), Name: "a", DisplayName: "a"})
	if err != nil {
		t.Fatal(err)
	}
	pub, _ := c.PublicKey()
	key, _ := EncodeCOSEKey(pub, AlgES256)
	ext, err := cbor.Encode(cbor.Map(cbor.Pair{Key: cbor.Text("x"), Val: cbor.Bytes(make([]byte, 5000))}))
	if err != nil {
		t.Fatal(err)
	}
	ad := BuildAuthData("example.com", FlagUP, 0, &AttestedCredential{CredentialID: c.ID, PublicKey: key}, ext)
	if _, err := ParseAuthData(ad); err != nil {
		t.Fatalf("%d bytes of authenticator data: %v", len(ad), err)
	}
}
