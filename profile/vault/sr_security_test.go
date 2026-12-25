package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// STG-15: Importing passkeys in Merge mode must keep containers separate (must
// not let a passkey in container "work" overwrite a passkey in container "").
func TestSRImportPasskeysPreservesContainerIsolation(t *testing.T) {
	v := OpenMemory(Options{})
	kDefault := Passkey{
		CredentialID: []byte{1, 1, 1, 1},
		RPID:         "example.com",
		UserHandle:   []byte("uid-1"),
		UserName:     "alice-default",
		Alg:          -7,
		PrivateKey:   []byte{9, 9, 9, 9},
		Container:    "",
	}
	if _, err := v.SavePasskey(kDefault); err != nil {
		t.Fatal(err)
	}
	kWork := Passkey{
		CredentialID: []byte{2, 2, 2, 2},
		RPID:         "example.com",
		UserHandle:   []byte("uid-1"),
		UserName:     "alice-work",
		Alg:          -7,
		PrivateKey:   []byte{8, 8, 8, 8},
		Container:    "work",
		Created:      time.Now().Add(time.Hour),
	}
	res, err := v.Import(Data{Passkeys: []Passkey{kWork}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.PasskeysAdded != 1 || res.PasskeysUpdated != 0 {
		t.Fatalf("work container passkey overwrote default container passkey: %+v", res)
	}
	if got := v.PasskeysFor("", "example.com"); len(got) != 1 || got[0].UserName != "alice-default" {
		t.Fatalf("default container passkey damaged: %+v", got)
	}
	if got := v.PasskeysFor("work", "example.com"); len(got) != 1 || got[0].UserName != "alice-work" {
		t.Fatalf("work container passkey missing: %+v", got)
	}
}

// STG-16: Hostile passwordrules with a 1-character alphabet must not generate a
// 0-entropy constant password like "aaaaaaaaaaaaaaa".
func TestSRPasswordRulesRejectsZeroEntropy(t *testing.T) {
	p1 := GeneratePassword(GenerateOptions{Rules: "allowed: [a]; minlength: 15;"})
	if strings.Trim(p1, "a") == "" {
		t.Fatalf("GeneratePassword produced 0-entropy constant password %q", p1)
	}
	p2 := GeneratePassword(GenerateOptions{Rules: "required: [z]; minlength: 12;"})
	if strings.Trim(p2, "z") == "" {
		t.Fatalf("GeneratePassword produced 0-entropy constant password %q", p2)
	}
	// Repeated 1-char required rules filling length must not bypass the check.
	p3 := GeneratePassword(GenerateOptions{Rules: strings.Repeat("required: [a]; ", 15) + "allowed: [b]; minlength: 15; maxlength: 15;"})
	if strings.Trim(p3, "a") == "" {
		t.Fatalf("GeneratePassword produced 0-entropy constant password %q from repeated required rules", p3)
	}
	p4 := GeneratePassword(GenerateOptions{Rules: strings.Repeat("required: [2]; ", 15) + "allowed: digit; minlength: 15; maxlength: 15;"})
	if strings.Trim(p4, "2") == "" {
		t.Fatalf("GeneratePassword produced 0-entropy constant password %q from repeated digit required rules", p4)
	}
}

// STG-17: NormalizeOrigin must not collapse trailing-dot origins to MatchExact,
// must reject malformed bracketed hosts and bidi overrides, and must canonicalize IDN.
func TestSRNormalizeOriginSecurity(t *testing.T) {
	// 1) Trailing dot is NOT same-origin with non-trailing-dot in WHATWG URL.
	v := OpenMemory(Options{})
	if err := v.SaveLogin("https://example.com", "alice", "secret", false); err != nil {
		t.Fatal(err)
	}
	for _, m := range v.Matches("https://example.com.") {
		if m.Kind == MatchExact {
			t.Fatal("trailing-dot origin https://example.com. matched https://example.com as MatchExact")
		}
	}

	// 2) Invalid bracketed colon-host must be rejected.
	if o, ok := NormalizeOrigin("https://[not:an:ip]"); ok {
		t.Fatalf("NormalizeOrigin accepted invalid IPv6 host: %q", o)
	}

	// 3) Bidi override U+202E in host must be rejected.
	if o, ok := NormalizeOrigin("https://evil\u202ebank.example"); ok {
		t.Fatalf("NormalizeOrigin accepted bidi override in host: %q", o)
	}

	// 4) IDN Unicode host must canonicalize to punycode matching WHATWG origins.
	o1, ok1 := NormalizeOrigin("https://münchen.de")
	o2, ok2 := NormalizeOrigin("https://xn--mnchen-3ya.de")
	if !ok1 || !ok2 || o1 != o2 {
		t.Fatalf("IDN canonicalization mismatch: %q (%v) vs %q (%v)", o1, ok1, o2, ok2)
	}
}

// STG-18: Passkey PrivateKey byte slices must be zeroed on Lock(), Close(),
// and DeletePasskey().
func TestSRPasskeyPrivateKeysZeroed(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{Iterations: testIter})
	if err := v.SetPrimaryPassword("", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	k := Passkey{
		CredentialID: []byte{1, 2, 3, 4},
		RPID:         "example.com",
		UserHandle:   []byte("u1"),
		UserName:     "alice",
		Alg:          -7,
		PrivateKey:   bytes.Repeat([]byte{0x5A}, 64),
	}
	if _, err := v.SavePasskey(k); err != nil {
		t.Fatal(err)
	}
	// Hold a reference to the vault's internal PrivateKey backing array to verify zeroing.
	v.mu.Lock()
	internalKey := v.d.Passkeys[0].PrivateKey
	v.mu.Unlock()

	v.Lock()
	for i, b := range internalKey {
		if b != 0 {
			t.Fatalf("Passkey.PrivateKey byte %d not zeroed after Lock(): 0x%02x", i, b)
		}
	}

	if err := v.Unlock("correct horse battery"); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	internalKey2 := v.d.Passkeys[0].PrivateKey
	id := v.d.Passkeys[0].ID
	v.mu.Unlock()
	if err := v.DeletePasskey(id); err != nil {
		t.Fatal(err)
	}
	for i, b := range internalKey2 {
		if b != 0 {
			t.Fatalf("Passkey.PrivateKey byte %d not zeroed after DeletePasskey(): 0x%02x", i, b)
		}
	}
}

// STG-31: UsePlaintext must refuse when a keyring is configured, and unwrapKey
// must fail fast on malformed short wrapped blobs without running PBKDF2.
func TestSRVaultUsePlaintextAndUnwrapFastFail(t *testing.T) {
	v := Open(t.TempDir(), Options{Protector: &fakeKeyring{}})
	if err := v.UsePlaintext(); err == nil {
		t.Fatal("UsePlaintext succeeded even though an OS keyring Protector is configured")
	}

	// Short wrapped blob must fail immediately with ErrCorrupt without running 10M PBKDF2 iterations.
	t0 := time.Now()
	_, err := unwrapKey("password", make([]byte, 16), maxIter, []byte{1, 2, 3})
	elapsed := time.Since(t0)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected ErrCorrupt, got %v", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("unwrapKey ran PBKDF2 (%v) before validating wrapped blob length", elapsed)
	}
}

// Vault.Import(..., replace=true) must zero the replaced passkeys' PrivateKey slices.
func TestSRImportReplaceZeroesOldPasskeyPrivateKeys(t *testing.T) {
	v := OpenMemory(Options{})
	k := Passkey{
		CredentialID: []byte{1, 2, 3, 4},
		RPID:         "example.com",
		UserHandle:   []byte("u1"),
		UserName:     "alice",
		Alg:          -7,
		PrivateKey:   bytes.Repeat([]byte{0x5A}, 64),
	}
	if _, err := v.SavePasskey(k); err != nil {
		t.Fatal(err)
	}
	v.mu.Lock()
	oldKey := v.d.Passkeys[0].PrivateKey
	v.mu.Unlock()

	replacement := Passkey{
		CredentialID: []byte{5, 6, 7, 8},
		RPID:         "other.example",
		UserHandle:   []byte("u2"),
		UserName:     "bob",
		Alg:          -7,
		PrivateKey:   bytes.Repeat([]byte{0x3C}, 64),
	}
	if _, err := v.Import(Data{Passkeys: []Passkey{replacement}}, true); err != nil {
		t.Fatal(err)
	}
	for i, b := range oldKey {
		if b != 0 {
			t.Fatalf("replaced Passkey.PrivateKey byte %d not zeroed after Import(replace=true): 0x%02x", i, b)
		}
	}
}

// ProtectPlaintext must zero decrypted passkey private keys when newProtection
// fails (e.g. keyring unavailable or timeout), and sanitizePasskeys must zero
// dropped passkeys.
func TestSRProtectPlaintextNewProtectionErrorZeroesPayload(t *testing.T) {
	dir := t.TempDir()
	// Create a plaintext vault containing a passkey.
	vPlain := Open(dir, Options{})
	if err := vPlain.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if _, err := vPlain.SavePasskey(Passkey{
		CredentialID: []byte{1, 2, 3, 4},
		RPID:         "example.com",
		UserHandle:   []byte("u1"),
		UserName:     "alice",
		Alg:          -7,
		PrivateKey:   bytes.Repeat([]byte{0x5A}, 64),
	}); err != nil {
		t.Fatal(err)
	}
	vPlain.Close()

	// Reopen with a failing keyring: ProtectPlaintext must fail cleanly and
	// leave the vault locked as ErrPlainUnverified.
	kr := &fakeKeyring{fail: true}
	v := Open(dir, Options{Protector: kr})
	if st, err := v.State(); st != StateLocked || !errors.Is(err, ErrPlainUnverified) {
		t.Fatalf("expected StateLocked/ErrPlainUnverified, got %v / %v", st, err)
	}
	if err := v.ProtectPlaintext(); !errors.Is(err, ErrNoKeyring) {
		t.Fatalf("ProtectPlaintext: expected ErrNoKeyring, got %v", err)
	}
	if st, err := v.State(); st != StateLocked || !errors.Is(err, ErrPlainUnverified) {
		t.Fatalf("after failed ProtectPlaintext: expected StateLocked/ErrPlainUnverified, got %v / %v", st, err)
	}

	// Verify the decrypted payload's Passkey.PrivateKey slice is zeroed when
	// newProtection returns an error.
	keyBuf := bytes.Repeat([]byte{0x5A}, 64)
	p := payload{
		Version: formatVersion,
		Passkeys: []Passkey{{
			CredentialID: []byte{1, 2, 3, 4},
			RPID:         "example.com",
			UserHandle:   []byte("u1"),
			UserName:     "alice",
			Alg:          -7,
			PrivateKey:   keyBuf,
		}},
	}
	v.mu.Lock()
	gen := v.gen
	v.mu.Unlock()
	if err := v.installProtectedPlaintext(kr, gen, p); !errors.Is(err, ErrNoKeyring) {
		t.Fatalf("installProtectedPlaintext: expected ErrNoKeyring, got %v", err)
	}
	for i, b := range keyBuf {
		if b != 0 {
			t.Fatalf("Passkey.PrivateKey byte %d not zeroed on newProtection error: 0x%02x", i, b)
		}
	}

	// Verify sanitizePasskeys zeroes dropped invalid/duplicate passkeys.
	badKey := bytes.Repeat([]byte{0x7E}, 32)
	dupKey := bytes.Repeat([]byte{0x6D}, 32)
	sp := payload{
		Passkeys: []Passkey{
			{CredentialID: []byte{1}, RPID: "example.com", UserHandle: []byte("u1"), Alg: -7, PrivateKey: bytes.Repeat([]byte{0x11}, 32)},
			{CredentialID: []byte{1}, RPID: "example.com", UserHandle: []byte("u1"), Alg: -7, PrivateKey: dupKey},
			{CredentialID: []byte{2}, RPID: "bad rpid!", UserHandle: []byte("u2"), Alg: -7, PrivateKey: badKey},
		},
	}
	sp.sanitizePasskeys()
	for i, b := range dupKey {
		if b != 0 {
			t.Fatalf("duplicate passkey byte %d not zeroed: 0x%02x", i, b)
		}
	}
	for i, b := range badKey {
		if b != 0 {
			t.Fatalf("invalid passkey byte %d not zeroed: 0x%02x", i, b)
		}
	}
}

// checkPayloadCounts must sum across duplicate JSON keys (including
// case-insensitive matches) so repeated in-limit arrays cannot amplify
// allocations during json.Unmarshal.
func TestSRCheckPayloadCountsSumsDuplicateKeys(t *testing.T) {
	repeatObj := func(n int) string {
		if n <= 0 {
			return ""
		}
		return strings.Repeat("{},", n-1) + "{}"
	}
	repeatStr := func(n int) string {
		if n <= 0 {
			return ""
		}
		return strings.Repeat(`"",`, n-1) + `""`
	}

	cases := []struct {
		name  string
		plain string
	}{
		{
			name:  "duplicate logins",
			plain: `{"logins":[` + repeatObj(MaxLogins/2+1) + `],"logins":[` + repeatObj(MaxLogins/2+1) + `]}`,
		},
		{
			name:  "case-folded logins",
			plain: `{"logins":[` + repeatObj(MaxLogins/2+1) + `],"Logins":[` + repeatObj(MaxLogins/2+1) + `]}`,
		},
		{
			name:  "duplicate never",
			plain: `{"never":[` + repeatStr(MaxNever/2+1) + `],"never":[` + repeatStr(MaxNever/2+1) + `]}`,
		},
		{
			name:  "duplicate addresses",
			plain: `{"addresses":[` + repeatObj(MaxAddresses/2+1) + `],"addresses":[` + repeatObj(MaxAddresses/2+1) + `]}`,
		},
		{
			name:  "duplicate passkeys",
			plain: `{"passkeys":[` + repeatObj(MaxPasskeys/2+1) + `],"passkeys":[` + repeatObj(MaxPasskeys/2+1) + `]}`,
		},
	}
	for _, tc := range cases {
		if err := checkPayloadCounts([]byte(tc.plain)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: expected ErrCorrupt, got %v", tc.name, err)
		}
	}

	// Valid payload whose duplicate keys sum within the limit is still accepted.
	okPlain := `{"addresses":[` + repeatObj(MaxAddresses/2) + `],"addresses":[` + repeatObj(MaxAddresses/2) + `]}`
	if err := checkPayloadCounts([]byte(okPlain)); err != nil {
		t.Fatalf("within-limit duplicate keys rejected: %v", err)
	}

	// End-to-end: a forged plaintext vault with many repeated MaxLogins arrays
	// must be rejected as StateBroken/ErrCorrupt before allocating Login slices.
	var buf bytes.Buffer
	chunk := `"logins":[` + repeatObj(MaxLogins) + `]`
	buf.WriteByte('{')
	for i := range 20 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(chunk)
	}
	buf.WriteByte('}')
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), sealPlainFile(strings.Repeat("ab", 16), buf.Bytes()), 0o600); err != nil {
		t.Fatal(err)
	}
	buf = bytes.Buffer{}

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	v := Open(dir, Options{})
	runtime.ReadMemStats(&m1)
	st, err := v.State()
	if st != StateBroken || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("repeated logins vault: state=%v err=%v, want StateBroken/ErrCorrupt", st, err)
	}
	if allocMiB := (m1.TotalAlloc - m0.TotalAlloc) >> 20; allocMiB > 20 {
		t.Fatalf("repeated logins vault allocated %d MiB (should reject before decoding)", allocMiB)
	}
}
