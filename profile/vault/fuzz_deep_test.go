package vault

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// sealVaultFile constructs a structurally valid BGVAULT\x01 file with a real
// AES-256-GCM tag over hdr+payload so fuzzing reaches decryptPayload and
// payload.sanitize (in addition to header/AAD tampering).
func sealVaultFile(mode Mode, hdr header, plainJSON []byte, key []byte, tamper byte) []byte {
	hj, err := json.Marshal(hdr)
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	buf.Write(magic)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(hj)))
	buf.Write(n[:])
	buf.Write(hj)
	aad := append([]byte(nil), buf.Bytes()...)

	g, err := newGCM(key)
	if err != nil {
		return nil
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	ct := g.Seal(nil, nonce, plainJSON, aad)
	buf.Write(nonce)
	buf.Write(ct)
	out := buf.Bytes()
	switch tamper % 4 {
	case 1: // flip a bit in header (AAD mismatch)
		if len(out) > len(magic)+5 {
			out[len(magic)+5] ^= 0x01
		}
	case 2: // flip a bit in ciphertext/tag
		if len(out) > 1 {
			out[len(out)-1] ^= 0x01
		}
	case 3: // truncate ciphertext
		if len(out) > len(magic)+4+len(hj)+4 {
			out = out[:len(out)-4]
		}
	}
	return out
}

// FuzzVaultFileDecode tests vault file parsing, GCM authentication, payload
// JSON decoding, sanitization, and ModePlain / ModeKeyring / ModePrimary paths.
func FuzzVaultFileDecode(f *testing.F) {
	f.Add(uint8(0), []byte(`{"version":1,"logins":[{"id":"0123456789abcdef0123456789abcdef","origin":"https://example.com","username":"u","password":"p"}],"never":["http://bad.test"],"addresses":[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","givenName":"Ada","email":"a@b.c"}]}`), []byte{})
	f.Add(uint8(1), []byte(`{"version":1,"logins":[{"origin":"javascript:alert(1)","password":"x"},{"origin":"https://a.test:443","username":"u","password":"p"}],"addresses":[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","city":"A"},{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","city":"B"}]}`), []byte("extra"))
	f.Add(uint8(2), []byte(`{bad json`), []byte{})
	f.Add(uint8(3), []byte(`{"logins":null,"addresses":[{"email":"\x00\x01\x7f"}]}`), []byte("BGVAULT\x01\x00\x00\x00\x02{}"))

	f.Fuzz(func(t *testing.T, modeByte uint8, payloadJSON, rawFile []byte) {
		if len(payloadJSON) > 1<<18 || len(rawFile) > 1<<18 {
			return
		}
		fuzzcheck.Run(t, func() {
			// 1. Direct raw file parse + Open (arbitrary untrusted bytes).
			if len(rawFile) > 0 {
				_, _, _, _ = parseFile(rawFile)
				d := t.TempDir()
				_ = os.WriteFile(filepath.Join(d, FileName), rawFile, 0o600)
				v := Open(d, Options{Protector: &fakeKeyring{}})
				st, _ := v.State()
				if st == StateOpen {
					checkVaultInvariants(t, v)
				}
			}

			// 2. Structure-aware sealed ModePlain vault (valid and tampered).
			id := "0123456789abcdef0123456789abcdef"
			tamper := modeByte >> 2
			switch modeByte & 3 {
			case 0: // ModePlain valid (tamper=0) or tampered (tamper!=0)
				hdr := header{Version: formatVersion, ID: id, Mode: ModePlain}
				file := sealVaultFile(ModePlain, hdr, payloadJSON, plainKey[:], tamper)
				d := t.TempDir()
				_ = os.WriteFile(filepath.Join(d, FileName), file, 0o600)
				v := Open(d, Options{})
				st, _ := v.State()
				if tamper%4 != 0 && st == StateOpen {
					t.Fatalf("tampered ModePlain vault opened (tamper=%d)", tamper%4)
				}
				if st == StateOpen {
					checkVaultInvariants(t, v)
				}
			case 1: // ModeKeyring valid or tampered
				kr := &fakeKeyring{}
				key := make([]byte, 32)
				for i := range key {
					key[i] = byte(i + 1)
				}
				blob, _ := kr.Protect(id, key)
				hdr := header{Version: formatVersion, ID: id, Mode: ModeKeyring, Backend: kr.Name(), Blob: blob}
				file := sealVaultFile(ModeKeyring, hdr, payloadJSON, key, tamper)
				d := t.TempDir()
				_ = os.WriteFile(filepath.Join(d, FileName), file, 0o600)
				v := Open(d, Options{Protector: kr})
				st, _ := v.State()
				if tamper%4 != 0 && st == StateOpen {
					t.Fatalf("tampered ModeKeyring vault opened (tamper=%d)", tamper%4)
				}
				if st == StateOpen {
					checkVaultInvariants(t, v)
				}
			case 2: // ModePrimary header validation (no expensive PBKDF2 unless valid)
				hdr := header{
					Version: formatVersion,
					ID:      id,
					Mode:    ModePrimary,
					Salt:    make([]byte, 16),
					Iter:    minIter,
					Wrapped: rawFile,
				}
				file := sealVaultFile(ModePrimary, hdr, payloadJSON, plainKey[:], 0)
				d := t.TempDir()
				_ = os.WriteFile(filepath.Join(d, FileName), file, 0o600)
				v := Open(d, Options{})
				if st, _ := v.State(); st == StateOpen {
					t.Fatal("ModePrimary vault opened without Unlock")
				}
			case 3: // Raw header JSON inside valid BGVAULT frame
				var buf bytes.Buffer
				buf.Write(magic)
				var n [4]byte
				binary.BigEndian.PutUint32(n[:], uint32(len(payloadJSON)))
				buf.Write(n[:])
				buf.Write(payloadJSON)
				buf.Write(rawFile)
				_, _, _, _ = parseFile(buf.Bytes())
			}
		}, modeByte, payloadJSON, rawFile)
	})
}

func checkVaultInvariants(t *testing.T, v *Vault) {
	t.Helper()
	logins := v.Logins()
	if len(logins) > MaxLogins {
		t.Fatalf("too many logins %d", len(logins))
	}
	seenID := map[string]bool{}
	for _, l := range logins {
		if len(l.ID) != 32 || seenID[l.ID] {
			t.Fatalf("bad or duplicate login ID %q", l.ID)
		}
		seenID[l.ID] = true
		norm, ok := NormalizeOrigin(l.Origin)
		if !ok || norm != l.Origin {
			t.Fatalf("non-normalized login origin %q", l.Origin)
		}
		if l.Password == "" || len(l.Password) > MaxPasswordLen || len(l.Username) > MaxUsernameLen || len(l.Note) > MaxNoteLen {
			t.Fatalf("bad login lengths: %+v", l)
		}
	}
	never := v.NeverList()
	if len(never) > MaxNever {
		t.Fatalf("too many never origins %d", len(never))
	}
	for _, o := range never {
		if norm, ok := NormalizeOrigin(o); !ok || norm != o {
			t.Fatalf("bad never origin %q", o)
		}
	}
	addrs := v.Addresses()
	if len(addrs) > MaxAddresses {
		t.Fatalf("too many addresses %d", len(addrs))
	}
	seenAddrID := map[string]bool{}
	for _, a := range addrs {
		if a.IsEmpty() || len(a.ID) != 32 {
			t.Fatalf("empty or bad-ID address: %+v", a)
		}
		if seenAddrID[a.ID] {
			t.Fatalf("duplicate address ID %q survived payload.sanitize", a.ID)
		}
		seenAddrID[a.ID] = true
		for _, fld := range AddressFields {
			val := a.Get(fld.Key)
			if !utf8.ValidString(val) || len(val) > MaxFieldLen {
				t.Fatalf("bad address field %s: %q", fld.Key, val)
			}
			for _, r := range val {
				if (r < 0x20 && !(r == '\n' && fld.Key == "street-address")) || r == 0x7f {
					t.Fatalf("control char %U in address field %s", r, fld.Key)
				}
			}
		}
		_ = a.Label()
		_ = a.Value("address-line1", 2)
		_ = a.Value("tel-national", 1)
	}
}

// FuzzVaultCSVAndMatch fuzzes CSV import (with replace/conflict handling),
// ExportCSV round-trip, and Matches security invariants (https never offered
// to http, non-http(s) never matched).
func FuzzVaultCSVAndMatch(f *testing.F) {
	f.Add([]byte("name,url,username,password,note\nexample,https://example.com/,alice,pw1,n\nexample,http://example.com/,bob,pw2,n2\n"), "http://example.com", true)
	f.Add([]byte("login_uri,login_username,login_password\nhttps://sub.example.co.uk:8443/a,u,p\njavascript:alert(1),u,p\n"), "https://other.example.co.uk:8443", false)

	f.Fuzz(func(t *testing.T, csvData []byte, pageOrigin string, replace bool) {
		if len(csvData) > 1<<18 || len(pageOrigin) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() {
			v := OpenMemory(Options{})
			_ = v.SaveLogin("https://example.com", "alice", "existing-pw", false)
			res, err := v.ImportCSV(csvData, replace)
			if err != nil {
				return
			}
			checkVaultInvariants(t, v)
			if len(res.Errors) > maxImportErrors {
				t.Fatalf("too many import errors %d", len(res.Errors))
			}

			// Security invariant on Matches:
			// 1. Never return matches for non-http(s) pageOrigin.
			// 2. Never return an https login for an http pageOrigin.
			normPage, pageOK := NormalizeOrigin(pageOrigin)
			ms := v.Matches(pageOrigin)
			if !pageOK && len(ms) != 0 {
				t.Fatalf("Matches(%q) returned %d results for invalid origin", pageOrigin, len(ms))
			}
			if pageOK {
				ps, ph, _ := splitOrigin(normPage)
				for _, m := range ms {
					ls, lh, _ := splitOrigin(m.Origin)
					if ps == "http" && ls == "https" {
						t.Fatalf("SECURITY: https login %q offered to http page %q", m.Origin, normPage)
					}
					if m.Kind == MatchExact && m.Origin != normPage {
						t.Fatalf("MatchExact origin mismatch: %q vs %q", m.Origin, normPage)
					}
					if m.Kind == MatchUpgrade && !(ls == "http" && ps == "https" && lh == ph) {
						t.Fatalf("invalid MatchUpgrade %q for %q", m.Origin, normPage)
					}
				}
			}

			// Round-trip CSV export -> fresh import.
			var buf bytes.Buffer
			nExp, err := v.ExportCSV(&buf)
			if err != nil {
				t.Fatalf("ExportCSV: %v", err)
			}
			if nExp != v.Count() {
				t.Fatalf("ExportCSV count %d != %d", nExp, v.Count())
			}
			v2 := OpenMemory(Options{})
			res2, err := v2.ImportCSV(buf.Bytes(), false)
			if err != nil {
				t.Fatalf("re-import ExportCSV: %v", err)
			}
			if res2.Added != v.Count() || v2.Count() != v.Count() {
				t.Fatalf("CSV round-trip count %d -> %d (res2=%+v)", v.Count(), v2.Count(), res2)
			}
		}, csvData, pageOrigin, replace)
	})
}

// FuzzPasswordRulesDeep fuzzes ParsePasswordRules and GeneratePassword with
// length/bounds/termination checks.
func FuzzPasswordRulesDeep(f *testing.F) {
	f.Add("required: upper; required: digit; allowed: lower; max-consecutive: 2; minlength: 12; maxlength: 20;", 12, 20)
	f.Add("required: [a-z]; max-consecutive: 1; allowed: [a]; minlength: 10", 0, 100)
	f.Add("required: []-]; allowed: ascii-printable; maxlength: 8", -10, 5000)

	f.Fuzz(func(t *testing.T, rules string, minL, maxL int) {
		if len(rules) > 8192 {
			return
		}
		fuzzcheck.Run(t, func() {
			p := GeneratePassword(GenerateOptions{Rules: rules, MinLength: minL, MaxLength: maxL})
			if len(p) == 0 || len(p) > MaxGenLength {
				t.Fatalf("bad generated password len=%d", len(p))
			}
			if strings.ContainsAny(p, "\x00\r\n") {
				t.Fatalf("control char in generated password %q", p)
			}
		}, rules, minL, maxL)
	})
}
