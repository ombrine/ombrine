// Package vault is the browser's encrypted store for saved passwords,
// "never save" sites and address profiles, kept in one file of the
// profile directory (passwords.vault).
//
// Encryption: the payload is sealed with AES-256-GCM under a random
// 256-bit data key. The data key itself is never written in the clear;
// the file header holds it wrapped in one of three ways (Mode):
//
//   - ModeKeyring: by the OS keyring (a Protector: Secret Service on
//     Linux, DPAPI on Windows, the Keychain on macOS; platform/keyring).
//   - ModePrimary: by a key derived from the user's primary password
//     with PBKDF2-HMAC-SHA256 (crypto/pbkdf2; scrypt/argon2 are not in
//     the standard library). The vault stays locked until Unlock.
//   - ModePlain: only after the user explicitly consented (no keyring,
//     no primary password), like Chromium's "basic" store on Linux: the
//     key is a fixed, public obfuscation key, so the file is protected
//     by its file permissions only. GCM still detects corruption.
//
// Every change of mode or primary password generates a fresh random data
// key and re-encrypts the payload, and leaving keyring mode deletes the
// keyring item, so an older wrapping (the public plaintext key, a keyring
// item, an old password with an old header) never opens a later file.
//
// Mode downgrades: a plaintext-mode file can be forged by anyone who can
// write the profile (its key is public), so Open does not accept one
// while a keyring is available (plaintext mode is only offered without
// one): the vault stays locked with ErrPlainUnverified until the user
// confirms on about:passwords (ProtectPlaintext), which moves the
// content to a fresh keyring key. Without a keyring there is no secret
// to authenticate such a swap with; about:passwords shows the mode.
//
// The header carries a key check value (an HMAC of a constant under the
// data key), so a wrong key from the keyring is reported as
// ErrKeyMismatch (locked, retry) and not as file damage.
//
// Slow work (keyring calls, PBKDF2) never runs with the vault mutex
// held, so other tabs keep reading the vault meanwhile; keyring calls
// are bounded by protectorTimeout.
//
// The header is authenticated as GCM additional data, so a modified
// header or payload fails to open (ErrTampered); the vault then refuses
// every write until the user resets it explicitly (Reset keeps a copy of
// the damaged file in passwords.vault.bad). A corrupt or truncated file
// never panics and never silently replaces the user's data.
//
// Private profiles use OpenMemory with Options.NoSave: nothing is saved
// and nothing touches the disk.
//
// Keys are zeroed when the vault is locked or closed and after use
// (wrapping keys, PBKDF2 output). Passwords are Go strings and cannot
// be zeroed reliably; they live only in the unlocked vault and in the
// UI/engine values that carry them.
package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// FileName is the vault's file name in the profile directory.
const FileName = "passwords.vault"

// Mode says how the data key is protected.
type Mode string

const (
	ModeNone    Mode = ""          // no file yet (or memory only)
	ModeKeyring Mode = "keyring"   // wrapped by the OS keyring
	ModePrimary Mode = "primary"   // wrapped by a primary-password key
	ModePlain   Mode = "plaintext" // fixed obfuscation key (user consented)
)

// State is the vault's availability.
type State int

const (
	// StateOpen: readable and writable.
	StateOpen State = iota
	// StateNeedsSetup: there is no keyring and no file yet; saving needs
	// a primary password (SetPrimaryPassword) or consent to plaintext
	// storage (UsePlaintext). Logins saved meanwhile are kept pending in
	// memory and written once the vault is set up.
	StateNeedsSetup
	// StateLocked: the file exists but its key is not available (primary
	// password not entered yet, or the keyring is unreachable/locked).
	StateLocked
	// StateBroken: the file is corrupt or was modified (GCM
	// authentication failed). Nothing is written until Reset.
	StateBroken
	// StateDisabled: private profile or closed vault: nothing is saved.
	StateDisabled
)

func (s State) String() string {
	switch s {
	case StateOpen:
		return "open"
	case StateNeedsSetup:
		return "needs-setup"
	case StateLocked:
		return "locked"
	case StateBroken:
		return "broken"
	}
	return "disabled"
}

// Errors.
var (
	ErrLocked        = errors.New("vault: locked")
	ErrNeedsSetup    = errors.New("vault: no keyring; set a primary password or allow unencrypted storage")
	ErrBroken        = errors.New("vault: the password store is damaged or was modified")
	ErrTampered      = errors.New("vault: authentication failed (corrupt or modified file)")
	ErrCorrupt       = errors.New("vault: malformed file")
	ErrDisabled      = errors.New("vault: saving is disabled")
	ErrWrongPassword = errors.New("vault: wrong primary password")
	ErrNoKeyring     = errors.New("vault: keyring unavailable")
	ErrTooMany       = errors.New("vault: too many entries")
	ErrInvalid       = errors.New("vault: invalid entry")
	ErrNotFound      = errors.New("vault: no such entry")
	// ErrKeyMismatch: the keyring returned a key that does not belong to
	// this file (a duplicate or restored keyring item, or a forged
	// reply). The file is fine; the vault is locked and Retry may help.
	ErrKeyMismatch = errors.New("vault: the system keyring returned a different key for this password store")
	// ErrPlainUnverified: the file says "not encrypted" although a
	// keyring is available; it may have been replaced. Locked until the
	// user confirms (ProtectPlaintext) or resets.
	ErrPlainUnverified = errors.New("vault: the password file is not encrypted although a system keyring is available; it may have been replaced")
	// ErrChanged: the vault changed (locked, reset, reloaded) while a
	// slow operation ran outside the lock; nothing was changed.
	ErrChanged = errors.New("vault: the password store changed meanwhile; try again")
	// ErrKeyringTimeout: the keyring did not answer within protectorTimeout.
	ErrKeyringTimeout = errors.New("vault: the system keyring did not answer in time")
)

// Limits (untrusted CSV imports and damaged files are bounded by them).
const (
	MaxLogins       = 10000
	MaxNever        = 10000
	MaxAddresses    = 1000
	MaxFileBytes    = 32 << 20
	maxHeaderBytes  = 64 << 10
	MaxOriginLen    = 2048
	MaxUsernameLen  = 1024
	MaxPasswordLen  = 1024
	MaxNoteLen      = 4096
	MaxFieldLen     = 1024
	MinPrimaryLen   = 8
	DefaultIter     = 600000 // OWASP 2023 recommendation for PBKDF2-HMAC-SHA256
	minIter         = 100000
	maxIter         = 10000000
	formatVersion   = 1
	maxBlobBytes    = 16 << 10
	pendingMaxCount = 64
)

var magic = []byte("BGVAULT\x01")

// plainKey is the public obfuscation key of ModePlain (no secrecy).
var plainKey = sha256.Sum256([]byte("browser-go plaintext password store (no OS keyring; obfuscation only)"))

// Protector wraps the data key with an OS keyring. Implementations live
// in platform/keyring.
type Protector interface {
	// Name identifies the backend ("secret-service", "dpapi", "keychain").
	Name() string
	// Protect stores or wraps key and returns an opaque blob that is
	// kept in the vault header and handed back to Unprotect. id is a
	// stable random identifier of this vault (keyring item label).
	Protect(id string, key []byte) ([]byte, error)
	// Unprotect returns the key protected by Protect.
	Unprotect(id string, blob []byte) ([]byte, error)
}

// deleter is implemented by protectors that keep the key in the keyring
// itself (platform/keyring.Deleter): Delete removes the item of vault id.
type deleter interface {
	Delete(id string) error
}

// protectorTimeout bounds every keyring call made by the vault (an
// unlock prompt included). The call itself is not cancelled (the
// Protector API has no context; platform/keyring bounds its own calls):
// the caller stops waiting, and a late answer is discarded and zeroed.
var protectorTimeout = 2 * time.Minute

type protResult struct {
	b   []byte
	err error
}

// callProtector runs f (a Protect or Unprotect call) with protectorTimeout.
func callProtector(f func() ([]byte, error)) ([]byte, error) {
	ch := make(chan protResult, 1)
	go func() {
		b, err := f()
		ch <- protResult{b, err}
	}()
	t := time.NewTimer(protectorTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-t.C:
		go func() { zero((<-ch).b) }()
		return nil, ErrKeyringTimeout
	}
}

// multiUnprotector is implemented by keyrings that can hold several keys
// for one vault (platform/keyring.MultiUnprotector).
type multiUnprotector interface {
	UnprotectAll(id string, blob []byte) ([][]byte, error)
}

// callProtectorAll is callProtector for UnprotectAll.
func callProtectorAll(f func() ([][]byte, error)) ([][]byte, error) {
	type res struct {
		keys [][]byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		k, err := f()
		ch <- res{k, err}
	}()
	t := time.NewTimer(protectorTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.keys, r.err
	case <-t.C:
		go func() {
			for _, k := range (<-ch).keys {
				zero(k)
			}
		}()
		return nil, ErrKeyringTimeout
	}
}

// deleteKeyringItem removes the keyring item of vault id when the
// protector stores keys in the keyring (best effort, bounded).
func deleteKeyringItem(prot Protector, id string) {
	d, ok := prot.(deleter)
	if !ok || id == "" {
		return
	}
	_, _ = callProtector(func() ([]byte, error) { return nil, d.Delete(id) })
}

var kcvLabel = []byte("browser-go vault key check v1")

// keyCheck is the key check value stored in the header: it reveals
// nothing about a 256-bit random key but tells whether a key is the one
// the file was sealed with.
func keyCheck(key []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(kcvLabel)
	return m.Sum(nil)[:16]
}

// Login is one saved password.
type Login struct {
	ID       string `json:"id"`
	Origin   string `json:"origin"` // scheme://host[:port] (Chromium's signon realm for HTML forms)
	Username string `json:"username"`
	Password string `json:"password"`
	Note     string `json:"note,omitempty"`
	// Generated: the browser generated the password.
	Generated bool      `json:"generated,omitempty"`
	Created   time.Time `json:"created"`
	Changed   time.Time `json:"changed"` // password last changed
	LastUsed  time.Time `json:"lastUsed,omitempty"`
	TimesUsed int       `json:"timesUsed,omitempty"`
}

// payload is the decrypted file content.
type payload struct {
	Version   int       `json:"version"`
	Logins    []Login   `json:"logins"`
	Never     []string  `json:"never"` // origins the user chose "Never" for
	Addresses []Address `json:"addresses"`
	Passkeys  []Passkey `json:"passkeys,omitempty"` // passkey.go
}

// header is the authenticated, unencrypted file header.
type header struct {
	Version int    `json:"v"`
	ID      string `json:"id"` // random vault identifier (keyring item)
	Mode    Mode   `json:"mode"`
	Backend string `json:"backend,omitempty"` // Protector.Name for ModeKeyring
	Blob    []byte `json:"blob,omitempty"`    // keyring blob
	// primary password: wrapped = nonce || GCM(KEK, dataKey)
	Salt    []byte `json:"salt,omitempty"`
	Iter    int    `json:"iter,omitempty"`
	Wrapped []byte `json:"wrapped,omitempty"`
	// KCV is the key check value (keyCheck of the data key): a wrong
	// key from the keyring is told apart from a damaged file.
	KCV []byte `json:"kcv,omitempty"`
}

// Options configures Open.
type Options struct {
	// Protector is the OS keyring (nil: none available).
	Protector Protector
	// Iterations overrides the PBKDF2 iteration count for new primary
	// passwords (tests); values below the minimum use DefaultIter.
	Iterations int
	// NoSave: private profile; the vault is empty and never saves.
	NoSave bool
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Vault is an open password store. Goroutine-safe. Methods that only
// read return copies.
type Vault struct {
	// opMu serialises the slow operations that change the key or the
	// mode (keyring calls, PBKDF2); it is taken before mu, never while
	// holding it, so readers and ordinary saves are not blocked by them.
	opMu  sync.Mutex
	mu    sync.Mutex
	gen   uint64 // bumped on every change of key, header or state
	path  string // "" for memory vaults
	opts  Options
	state State
	err   error // why the vault is locked or broken
	hdr   header
	key   []byte // data key (nil while locked)
	d     payload
	// pending holds logins saved while the vault needs setup
	pending []Login

	subMu  sync.Mutex
	subs   map[int]func()
	nextID int
}

// OpenMemory returns a vault that never touches the disk. With
// opts.NoSave it is disabled (private profiles); otherwise it is an open,
// empty in-memory store (tests, headless use).
func OpenMemory(opts Options) *Vault {
	v := &Vault{opts: opts}
	if opts.NoSave {
		v.state = StateDisabled
		v.err = ErrDisabled
	}
	return v
}

// Open opens (or prepares to create) the vault in profile directory dir.
// It never fails: problems are reported by State/Err, and a damaged file
// is left untouched. With a keyring it calls the keyring (bounded by
// protectorTimeout): call it off the UI thread.
func Open(dir string, opts Options) *Vault {
	if opts.NoSave || dir == "" {
		return OpenMemory(Options{NoSave: true})
	}
	v := &Vault{path: filepath.Join(dir, FileName), opts: opts}
	data, err := readLimited(v.path, MaxFileBytes)
	switch {
	case err != nil && errors.Is(err, os.ErrNotExist):
		if opts.Protector == nil {
			v.state, v.err = StateNeedsSetup, ErrNeedsSetup
		}
		return v
	case err != nil:
		v.state, v.err = StateBroken, fmt.Errorf("%w: %v", ErrCorrupt, err)
		return v
	}
	hdr, hdrBytes, body, err := parseFile(data)
	if err != nil {
		v.state, v.err = StateBroken, err
		return v
	}
	v.hdr = hdr
	switch hdr.Mode {
	case ModePrimary:
		v.state, v.err = StateLocked, ErrLocked
		return v
	case ModePlain:
		if opts.Protector != nil {
			// plaintext is only offered without a keyring: this file
			// may have been forged (its key is public); ask the user
			v.state, v.err = StateLocked, ErrPlainUnverified
			return v
		}
		key := append([]byte(nil), plainKey[:]...)
		v.openWith(key, hdrBytes, body)
		return v
	case ModeKeyring:
		if opts.Protector == nil || opts.Protector.Name() != hdr.Backend {
			v.state, v.err = StateLocked, fmt.Errorf("%w (%s)", ErrNoKeyring, hdr.Backend)
			return v
		}
		if m, ok := opts.Protector.(multiUnprotector); ok && len(hdr.KCV) > 0 {
			// the keyring may hold several items for this vault (a stray
			// duplicate, a restored keyring): keep the key that belongs
			keys, err := callProtectorAll(func() ([][]byte, error) { return m.UnprotectAll(hdr.ID, hdr.Blob) })
			if errors.Is(err, ErrKeyringTimeout) {
				v.state, v.err = StateLocked, ErrKeyringTimeout
				return v
			}
			if err == nil && len(keys) > 0 {
				var key []byte
				for _, k := range keys {
					if key == nil && len(k) == 32 && hmac.Equal(keyCheck(k), hdr.KCV) {
						key = k
						continue
					}
					zero(k)
				}
				if key == nil {
					v.state, v.err = StateLocked, ErrKeyMismatch
					return v
				}
				v.openWith(key, hdrBytes, body)
				return v
			}
		}
		key, err := callProtector(func() ([]byte, error) { return opts.Protector.Unprotect(hdr.ID, hdr.Blob) })
		if err != nil || len(key) != 32 {
			zero(key)
			if err == nil {
				err = errors.New("bad key length")
			}
			v.state, v.err = StateLocked, fmt.Errorf("%w: %v", ErrNoKeyring, err)
			return v
		}
		v.openWith(key, hdrBytes, body)
		return v
	}
	v.state, v.err = StateBroken, ErrCorrupt
	return v
}

// ErrOpening is the error of a vault from NewPending that has not been
// loaded yet.
var ErrOpening = errors.New("vault: still opening")

// NewPending returns a locked vault for profile directory dir that Load
// opens later (the keyring may take a while, or show an unlock prompt:
// the browser opens it in the background). An empty dir gives a
// disabled vault.
func NewPending(dir string) *Vault {
	if dir == "" {
		return OpenMemory(Options{NoSave: true})
	}
	return &Vault{path: filepath.Join(dir, FileName), state: StateLocked, err: ErrOpening}
}

// Load opens a vault from NewPending with opts (see Open). It does
// nothing for vaults that are not pending.
func (v *Vault) Load(opts Options) {
	v.mu.Lock()
	if v.err != ErrOpening || v.path == "" {
		v.mu.Unlock()
		return
	}
	path := v.path
	v.mu.Unlock()
	o := Open(filepath.Dir(path), opts)
	o.mu.Lock()
	v.mu.Lock()
	adopted := false
	if v.err == ErrOpening {
		v.adoptLocked(o)
		adopted = true
	}
	v.mu.Unlock()
	if !adopted {
		zero(o.key)
		zeroPayload(&o.d)
		o.key = nil
	}
	o.mu.Unlock()
	v.notify()
}

// adoptLocked takes over the state of o, a vault just opened by Open
// (both locks held).
func (v *Vault) adoptLocked(o *Vault) {
	zero(v.key)
	zeroPayload(&v.d)
	v.opts, v.state, v.err, v.hdr, v.key, v.d = o.opts, o.state, o.err, o.hdr, o.key, o.d
	o.key = nil
	o.d = payload{}
	v.gen++
}

// Retry opens again a keyring-mode vault that is locked because the
// keyring failed, timed out or returned a different key
// (ErrKeyMismatch). It calls the keyring (bounded by protectorTimeout)
// without holding the vault lock; call it off the UI thread.
func (v *Vault) Retry() error {
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if v.state != StateLocked || v.path == "" || v.err == ErrOpening || v.hdr.Mode != ModeKeyring {
		st, err := v.state, v.err
		v.mu.Unlock()
		if st == StateOpen {
			return nil
		}
		if err == nil {
			err = ErrLocked
		}
		return err
	}
	opts, gen, path := v.opts, v.gen, v.path
	v.mu.Unlock()
	o := Open(filepath.Dir(path), opts)
	o.mu.Lock()
	v.mu.Lock()
	changed := v.gen != gen
	if !changed {
		v.adoptLocked(o)
	}
	err := v.err
	v.mu.Unlock()
	o.mu.Unlock()
	if changed {
		zero(o.key)
		zeroPayload(&o.d)
		return ErrChanged
	}
	v.notify()
	return err
}

// openWith decrypts body with key and takes ownership of key.
func (v *Vault) openWith(key, hdrBytes, body []byte) {
	if len(v.hdr.KCV) > 0 && !hmac.Equal(keyCheck(key), v.hdr.KCV) {
		zero(key)
		v.state, v.err = StateLocked, ErrKeyMismatch
		return
	}
	p, err := decryptPayload(key, hdrBytes, body)
	if err != nil {
		zero(key)
		v.state, v.err = StateBroken, err
		return
	}
	v.key, v.d = key, p
	v.state, v.err = StateOpen, nil
}

// parseFile splits a vault file into header and sealed body.
func parseFile(data []byte) (header, []byte, []byte, error) {
	var h header
	if len(data) < len(magic)+4 || !bytes.Equal(data[:len(magic)], magic) {
		return h, nil, nil, ErrCorrupt
	}
	n := binary.BigEndian.Uint32(data[len(magic):])
	if n == 0 || n > maxHeaderBytes || uint64(len(magic))+4+uint64(n) > uint64(len(data)) {
		return h, nil, nil, ErrCorrupt
	}
	end := len(magic) + 4 + int(n)
	hdrBytes := data[:end]
	if err := json.Unmarshal(data[len(magic)+4:end], &h); err != nil {
		return h, nil, nil, fmt.Errorf("%w: header: %v", ErrCorrupt, err)
	}
	if h.Version != formatVersion || len(h.ID) != 32 || len(h.Blob) > maxBlobBytes || len(h.Wrapped) > maxBlobBytes || len(h.Salt) > 256 || len(h.KCV) > 64 {
		return h, nil, nil, ErrCorrupt
	}
	if h.Mode == ModePrimary && (h.Iter < minIter || h.Iter > maxIter || len(h.Salt) < 16) {
		return h, nil, nil, ErrCorrupt
	}
	return h, hdrBytes, data[end:], nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func decryptPayload(key, aad, body []byte) (payload, error) {
	var p payload
	g, err := newGCM(key)
	if err != nil {
		return p, err
	}
	if len(body) < g.NonceSize()+g.Overhead() {
		return p, ErrTampered
	}
	plain, err := g.Open(nil, body[:g.NonceSize()], body[g.NonceSize():], aad)
	if err != nil {
		return p, ErrTampered
	}
	defer zero(plain)
	if err := checkPayloadCounts(plain); err != nil {
		return p, err
	}
	if err := json.Unmarshal(plain, &p); err != nil {
		zeroPayload(&p)
		return payload{}, fmt.Errorf("%w: payload: %v", ErrCorrupt, err)
	}
	p.sanitize()
	return p, nil
}

// elemCount accumulates the elements of a JSON array without decoding
// them (json.Unmarshal hands it the raw, already validated array),
// summing across duplicate keys so repeated keys cannot amplify
// allocations in json.Unmarshal.
type elemCount int

func (c *elemCount) UnmarshalJSON(b []byte) error {
	*c += elemCount(countArray(b))
	return nil
}

// countArray returns the number of top-level elements of the valid JSON
// array b (0 for anything else). It allocates nothing.
func countArray(b []byte) int {
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	if i >= len(b) || b[i] != '[' {
		return 0
	}
	depth, n, any, inStr := 0, 0, false, false
	for ; i < len(b); i++ {
		c := b[i]
		if inStr {
			switch c {
			case '\\':
				i++
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
			any = any || depth == 1
		case '[', '{':
			depth++
			any = any || depth == 2
		case ']', '}':
			depth--
			if depth == 0 {
				if any {
					return n + 1
				}
				return 0
			}
		case ',':
			if depth == 1 {
				n++
			}
		case ' ', '\t', '\n', '\r':
		default:
			any = any || depth == 1
		}
	}
	return 0
}

// checkPayloadCounts refuses a payload with more entries than the vault
// ever writes before it is decoded, so the decoder's allocations stay
// proportional to MaxLogins etc. and not to the file size (a forged
// {"logins":[{},{},...]} of 32 MiB would be ten million Login values).
func checkPayloadCounts(plain []byte) error {
	var c struct {
		Logins    elemCount `json:"logins"`
		Never     elemCount `json:"never"`
		Addresses elemCount `json:"addresses"`
		Passkeys  elemCount `json:"passkeys"`
	}
	if err := json.Unmarshal(plain, &c); err != nil {
		return fmt.Errorf("%w: payload: %v", ErrCorrupt, err)
	}
	if int(c.Logins) > MaxLogins || int(c.Never) > MaxNever || int(c.Addresses) > MaxAddresses || int(c.Passkeys) > MaxPasskeys {
		return fmt.Errorf("%w: payload: too many entries", ErrCorrupt)
	}
	return nil
}

// sanitize bounds and validates a decoded payload (the file may come
// from an older version or a CSV import gone wrong).
func (p *payload) sanitize() {
	var logins []Login
	seen := map[string]bool{}
	for _, l := range p.Logins {
		if len(logins) >= MaxLogins {
			break
		}
		o, ok := NormalizeOrigin(l.Origin)
		if !ok || len(l.Username) > MaxUsernameLen || len(l.Password) > MaxPasswordLen || l.Password == "" {
			continue
		}
		l.Origin = o
		l.Note = truncate(l.Note, MaxNoteLen)
		if len(l.ID) != 32 || seen[l.ID] {
			l.ID = newID()
		}
		seen[l.ID] = true
		logins = append(logins, l)
	}
	p.Logins = logins
	var never []string
	nseen := map[string]bool{}
	for _, o := range p.Never {
		if len(never) >= MaxNever {
			break
		}
		if n, ok := NormalizeOrigin(o); ok && !nseen[n] {
			nseen[n] = true
			never = append(never, n)
		}
	}
	p.Never = never
	var addrs []Address
	aseen := map[string]bool{}
	for _, a := range p.Addresses {
		if len(addrs) >= MaxAddresses {
			break
		}
		a.sanitize()
		if a.IsEmpty() {
			continue
		}
		if len(a.ID) != 32 || aseen[a.ID] {
			a.ID = newID()
		}
		aseen[a.ID] = true
		addrs = append(addrs, a)
	}
	p.Addresses = addrs
	p.sanitizePasskeys() // passkey.go
	p.Version = formatVersion
}

// State returns the vault's availability and, when not open, why.
func (v *Vault) State() (State, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.state, v.err
}

// Mode returns how the data key is protected (ModeNone before the first
// save).
func (v *Vault) Mode() Mode {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.hdr.Mode
}

// HasKeyring reports whether an OS keyring protector is configured.
func (v *Vault) HasKeyring() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.opts.Protector != nil
}

// KeyringName returns the keyring backend name ("" without one).
func (v *Vault) KeyringName() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.opts.Protector == nil {
		return ""
	}
	return v.opts.Protector.Name()
}

// Path returns the vault file ("" for memory vaults).
func (v *Vault) Path() string { return v.path }

// Subscribe registers fn to be called (synchronously, outside the lock)
// after every change. It must not block.
func (v *Vault) Subscribe(fn func()) (cancel func()) {
	v.subMu.Lock()
	defer v.subMu.Unlock()
	if v.subs == nil {
		v.subs = map[int]func(){}
	}
	id := v.nextID
	v.nextID++
	v.subs[id] = fn
	return func() {
		v.subMu.Lock()
		delete(v.subs, id)
		v.subMu.Unlock()
	}
}

func (v *Vault) notify() {
	v.subMu.Lock()
	fns := make([]func(), 0, len(v.subs))
	for _, f := range v.subs {
		fns = append(fns, f)
	}
	v.subMu.Unlock()
	for _, f := range fns {
		f()
	}
}

func (v *Vault) now() time.Time {
	if v.opts.Now != nil {
		return v.opts.Now()
	}
	return time.Now()
}

// writable reports whether mutations may proceed (lock held).
func (v *Vault) writableLocked() error {
	switch v.state {
	case StateOpen, StateNeedsSetup:
		return nil
	case StateLocked:
		return ErrLocked
	case StateBroken:
		return ErrBroken
	}
	return ErrDisabled
}

// commitLocked encrypts and writes the payload (lock held). A memory
// vault keeps everything in memory. The data key of a new vault is made
// by ensureKey before the lock is taken.
func (v *Vault) commitLocked() error {
	if v.state != StateOpen {
		return v.writableLocked()
	}
	if v.path == "" {
		return nil
	}
	if v.key == nil {
		if v.opts.Protector == nil {
			v.state, v.err = StateNeedsSetup, ErrNeedsSetup
			v.gen++
			return ErrNeedsSetup
		}
		return ErrChanged // ensureKey's key was dropped meanwhile (Reset)
	}
	return v.writeLocked()
}

func (v *Vault) writeLocked() error {
	v.hdr.KCV = nil
	if v.hdr.Mode != ModePlain {
		v.hdr.KCV = keyCheck(v.key)
	}
	hj, err := json.Marshal(v.hdr)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.Write(magic)
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(hj)))
	buf.Write(n[:])
	buf.Write(hj)
	aad := append([]byte(nil), buf.Bytes()...)
	plain, err := json.Marshal(v.d)
	if err != nil {
		return err
	}
	defer zero(plain)
	g, err := newGCM(v.key)
	if err != nil {
		return err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	buf.Write(nonce)
	buf.Write(g.Seal(nil, nonce, plain, aad))
	if buf.Len() > MaxFileBytes {
		return ErrTooMany
	}
	return writeAtomic(v.path, buf.Bytes())
}

// protection is a freshly made data key with the header that protects
// it, prepared outside the vault lock for a mode change.
type protection struct {
	hdr header
	key []byte
}

// newProtection makes a fresh random data key and a fresh vault id and
// protects the key with the keyring (pw == "") or with primary password
// pw. It runs the slow part (keyring call or PBKDF2) and must be called
// without v.mu held.
func newProtection(prot Protector, pw string, iter int) (protection, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return protection{}, err
	}
	h := header{Version: formatVersion, ID: newID()}
	if pw == "" {
		if prot == nil {
			zero(key)
			return protection{}, ErrNoKeyring
		}
		blob, err := callProtector(func() ([]byte, error) { return prot.Protect(h.ID, key) })
		if err != nil {
			zero(key)
			if errors.Is(err, ErrKeyringTimeout) {
				return protection{}, err
			}
			return protection{}, fmt.Errorf("%w: %v", ErrNoKeyring, err)
		}
		h.Mode, h.Backend, h.Blob = ModeKeyring, prot.Name(), blob
	} else {
		if iter < minIter || iter > maxIter {
			iter = DefaultIter
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			zero(key)
			return protection{}, err
		}
		wrapped, err := wrapKey(pw, salt, iter, key)
		if err != nil {
			zero(key)
			return protection{}, err
		}
		h.Mode, h.Salt, h.Iter, h.Wrapped = ModePrimary, salt, iter, wrapped
	}
	return protection{hdr: h, key: key}, nil
}

// discard drops a protection that was not installed: the key is zeroed
// and a keyring item made for it is deleted. No lock held.
func (np protection) discard(prot Protector) {
	zero(np.key)
	if np.hdr.Mode == ModeKeyring && prot != nil {
		deleteKeyringItem(prot, np.hdr.ID)
	}
}

// installLocked switches the vault to np and p (the payload to keep),
// writes the file, and on failure restores the previous state (lock
// held). On success it returns the previous header and key: the caller
// zeroes the key and removes a previous keyring item once unlocked.
func (v *Vault) installLocked(np protection, p payload, flushPending bool) (header, []byte, error) {
	oldHdr, oldKey, oldState, oldErr, oldD, oldPending := v.hdr, v.key, v.state, v.err, v.d.clone(), v.pending
	origD := v.d
	v.hdr, v.key, v.d, v.state, v.err = np.hdr, np.key, p, StateOpen, nil
	if flushPending {
		v.flushPendingLocked()
	}
	if err := v.writeLocked(); err != nil {
		v.hdr, v.key, v.state, v.err, v.d, v.pending = oldHdr, oldKey, oldState, oldErr, oldD, oldPending
		zeroPayload(&origD)
		return header{}, nil, err
	}
	zeroPayload(&oldD)
	if len(origD.Passkeys) > 0 && (len(v.d.Passkeys) == 0 || &origD.Passkeys[0] != &v.d.Passkeys[0]) {
		zeroPayload(&origD)
	}
	v.gen++
	return oldHdr, oldKey, nil
}

// retire zeroes a replaced data key and removes the keyring item of a
// replaced keyring-mode header (no lock held).
func retire(prot Protector, oldHdr header, oldKey []byte, newID string) {
	zero(oldKey)
	if oldHdr.Mode == ModeKeyring && oldHdr.ID != "" && oldHdr.ID != newID && prot != nil {
		deleteKeyringItem(prot, oldHdr.ID)
	}
}

// ensureKey creates the data key of a new keyring-mode vault (first
// save) and writes the empty vault. The keyring call runs without v.mu.
func (v *Vault) ensureKey() error {
	need := func() bool { return v.state == StateOpen && v.path != "" && v.key == nil }
	v.mu.Lock()
	n := need()
	v.mu.Unlock()
	if !n {
		return nil
	}
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if !need() {
		v.mu.Unlock()
		return nil
	}
	prot, gen := v.opts.Protector, v.gen
	if prot == nil {
		v.state, v.err = StateNeedsSetup, ErrNeedsSetup
		v.gen++
		v.mu.Unlock()
		v.notify()
		return ErrNeedsSetup
	}
	v.mu.Unlock()
	np, err := newProtection(prot, "", 0)
	if err != nil {
		return err
	}
	v.mu.Lock()
	if v.gen != gen || !need() {
		v.mu.Unlock()
		np.discard(prot)
		return nil // the caller sees the new state
	}
	_, _, err = v.installLocked(np, v.d, false)
	v.mu.Unlock()
	if err != nil {
		np.discard(prot)
	}
	return err
}

// mutate runs fn on the payload and saves. If saving fails the change is
// rolled back so memory and disk agree.
func (v *Vault) mutate(fn func(p *payload) error) error {
	if err := v.ensureKey(); err != nil {
		return err
	}
	v.mu.Lock()
	if err := v.writableLocked(); err != nil {
		v.mu.Unlock()
		return err
	}
	if v.state == StateNeedsSetup {
		v.mu.Unlock()
		return ErrNeedsSetup
	}
	old := v.d.clone()
	if err := fn(&v.d); err != nil {
		zeroPayload(&v.d)
		v.d = old
		v.mu.Unlock()
		return err
	}
	if err := v.commitLocked(); err != nil {
		zeroPayload(&v.d)
		v.d = old
		v.mu.Unlock()
		return err
	}
	zeroPayload(&old)
	v.mu.Unlock()
	v.notify()
	return nil
}

func (p payload) clone() payload {
	q := p
	q.Logins = append([]Login(nil), p.Logins...)
	q.Never = append([]string(nil), p.Never...)
	q.Addresses = append([]Address(nil), p.Addresses...)
	q.Passkeys = clonePasskeys(p.Passkeys) // passkey.go: deep (keys)
	return q
}

// --- setup, lock, primary password -------------------------------------

// SetPrimaryPassword protects the vault with a primary password (creating
// it if needed). old must be the current primary password when one is set
// (the vault must be unlocked anyway). An empty pw removes the primary
// password, switching back to the keyring if there is one (or failing
// with ErrNoKeyring).
//
// Every call makes a fresh data key and re-encrypts the vault with it,
// and a keyring item of the previous key is deleted, so no earlier
// wrapping (plaintext key, keyring, old password) opens the new file.
// PBKDF2 and the keyring run without the vault lock.
func (v *Vault) SetPrimaryPassword(old, pw string) error {
	if pw != "" && utf8.RuneCountInString(pw) < MinPrimaryLen {
		return fmt.Errorf("vault: the primary password needs at least %d characters", MinPrimaryLen)
	}
	if len(pw) > MaxPasswordLen {
		return ErrInvalid
	}
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	switch v.state {
	case StateOpen, StateNeedsSetup:
	case StateLocked:
		v.mu.Unlock()
		return ErrLocked
	case StateBroken:
		v.mu.Unlock()
		return ErrBroken
	default:
		v.mu.Unlock()
		return ErrDisabled
	}
	if v.path == "" {
		v.mu.Unlock()
		return ErrDisabled
	}
	hdr, prot, iter, gen := v.hdr, v.opts.Protector, v.opts.Iterations, v.gen
	v.mu.Unlock()

	if hdr.Mode == ModePrimary {
		if err := checkPrimary(hdr, old); err != nil {
			return err
		}
	}
	if pw == "" && prot == nil {
		return ErrNoKeyring
	}
	np, err := newProtection(prot, pw, iter)
	if err != nil {
		return err
	}
	v.mu.Lock()
	if v.gen != gen {
		v.mu.Unlock()
		np.discard(prot)
		return ErrChanged
	}
	oldHdr, oldKey, err := v.installLocked(np, v.d, true)
	v.mu.Unlock()
	if err != nil {
		np.discard(prot)
		return err
	}
	retire(prot, oldHdr, oldKey, np.hdr.ID)
	v.notify()
	return nil
}

// UsePlaintext records the user's explicit consent to store passwords
// without encryption (no keyring, no primary password) and creates the
// vault in ModePlain.
func (v *Vault) UsePlaintext() error {
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if v.opts.Protector != nil {
		v.mu.Unlock()
		return errors.New("vault: cannot use unencrypted storage while a system keyring is available")
	}
	if v.state != StateNeedsSetup && !(v.state == StateOpen && v.hdr.Mode == ModeNone) {
		var err error
		if v.state == StateOpen {
			err = errors.New("vault: already set up")
		} else {
			err = v.writableLocked()
		}
		v.mu.Unlock()
		return err
	}
	if v.path == "" {
		v.mu.Unlock()
		return ErrDisabled
	}
	np := protection{hdr: header{Version: formatVersion, ID: newID(), Mode: ModePlain}, key: append([]byte(nil), plainKey[:]...)}
	_, oldKey, err := v.installLocked(np, v.d, true)
	v.mu.Unlock()
	if err != nil {
		zero(np.key)
		return err
	}
	zero(oldKey)
	v.notify()
	return nil
}

// ProtectPlaintext opens a plaintext-mode file that Open did not accept
// because a keyring is available (ErrPlainUnverified), after the user
// confirmed that it is theirs, and moves its content to a fresh data key
// protected by the keyring. The keyring call runs without the vault lock.
func (v *Vault) ProtectPlaintext() error {
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if v.state != StateLocked || v.err != ErrPlainUnverified || v.path == "" {
		v.mu.Unlock()
		return errors.New("vault: there is no unencrypted file to protect")
	}
	prot, gen, id, path := v.opts.Protector, v.gen, v.hdr.ID, v.path
	v.mu.Unlock()
	if prot == nil {
		return ErrNoKeyring
	}
	data, err := readLimited(path, MaxFileBytes)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	hdr, hdrBytes, body, err := parseFile(data)
	if err != nil || hdr.Mode != ModePlain || hdr.ID != id {
		return ErrChanged
	}
	p, err := decryptPayload(append([]byte(nil), plainKey[:]...), hdrBytes, body)
	if err != nil {
		v.mu.Lock()
		if v.gen == gen {
			v.state, v.err = StateBroken, err
			v.gen++
		}
		v.mu.Unlock()
		v.notify()
		return ErrBroken
	}
	return v.installProtectedPlaintext(prot, gen, p)
}

func (v *Vault) installProtectedPlaintext(prot Protector, gen uint64, p payload) error {
	np, err := newProtection(prot, "", 0)
	if err != nil {
		zeroPayload(&p)
		return err
	}
	v.mu.Lock()
	if v.gen != gen {
		v.mu.Unlock()
		zeroPayload(&p)
		np.discard(prot)
		return ErrChanged
	}
	_, oldKey, err := v.installLocked(np, p, true)
	v.mu.Unlock()
	if err != nil {
		zeroPayload(&p)
		np.discard(prot)
		return err
	}
	zero(oldKey)
	v.notify()
	return nil
}

func (v *Vault) flushPendingLocked() {
	for _, l := range v.pending {
		v.d.upsert(l)
	}
	v.pending = nil
}

// Unlock opens a ModePrimary vault with its primary password. PBKDF2 and
// the decryption run without the vault lock.
func (v *Vault) Unlock(pw string) error {
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if v.state == StateOpen {
		v.mu.Unlock()
		return nil
	}
	if v.state != StateLocked || v.hdr.Mode != ModePrimary {
		err := v.err
		v.mu.Unlock()
		if err == nil {
			err = ErrLocked
		}
		return err
	}
	id, gen, path := v.hdr.ID, v.gen, v.path
	v.mu.Unlock()
	broken := func(err error) error {
		v.mu.Lock()
		if v.gen == gen {
			v.state, v.err = StateBroken, err
			v.gen++
		}
		v.mu.Unlock()
		v.notify()
		return ErrBroken
	}
	data, err := readLimited(path, MaxFileBytes)
	if err != nil {
		return err
	}
	hdr, hdrBytes, body, err := parseFile(data)
	if err != nil || hdr.ID != id || hdr.Mode != ModePrimary {
		return broken(ErrCorrupt)
	}
	key, err := unwrapKey(pw, hdr.Salt, hdr.Iter, hdr.Wrapped)
	if err != nil {
		return err
	}
	if len(hdr.KCV) > 0 && !hmac.Equal(keyCheck(key), hdr.KCV) {
		zero(key)
		return broken(ErrTampered)
	}
	p, err := decryptPayload(key, hdrBytes, body)
	if err != nil {
		zero(key)
		return broken(err)
	}
	v.mu.Lock()
	if v.gen != gen {
		v.mu.Unlock()
		zero(key)
		zeroPayload(&p)
		return ErrChanged
	}
	zeroPayload(&v.d)
	v.hdr, v.key, v.d, v.state, v.err = hdr, key, p, StateOpen, nil
	v.gen++
	v.mu.Unlock()
	v.notify()
	return nil
}

// CheckPrimaryPassword verifies pw against a ModePrimary vault (used to
// reauthenticate before passwords are shown). Vaults without a primary
// password accept anything. PBKDF2 runs without the vault lock.
func (v *Vault) CheckPrimaryPassword(pw string) error {
	v.mu.Lock()
	hdr := v.hdr
	v.mu.Unlock()
	if hdr.Mode != ModePrimary {
		return nil
	}
	return checkPrimary(hdr, pw)
}

func checkPrimary(hdr header, pw string) error {
	k, err := unwrapKey(pw, hdr.Salt, hdr.Iter, hdr.Wrapped)
	zero(k)
	return err
}

// HasPrimaryPassword reports whether the vault uses a primary password.
func (v *Vault) HasPrimaryPassword() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.hdr.Mode == ModePrimary
}

// Lock forgets the data key of a ModePrimary vault (other modes stay
// open: their key comes back from the keyring without user input).
func (v *Vault) Lock() {
	v.mu.Lock()
	if v.hdr.Mode == ModePrimary && v.state == StateOpen {
		zero(v.key)
		v.key = nil
		zeroPayload(&v.d)
		v.d = payload{}
		v.state, v.err = StateLocked, ErrLocked
		v.gen++
	}
	v.mu.Unlock()
	v.notify()
}

// Close zeroes the key and disables the vault.
func (v *Vault) Close() {
	v.mu.Lock()
	zero(v.key)
	v.key = nil
	zeroPayload(&v.d)
	v.d = payload{}
	v.pending = nil
	v.state, v.err = StateDisabled, ErrDisabled
	v.gen++
	v.mu.Unlock()
}

// Reset discards a damaged (or locked, forgotten-password) vault: the old
// file is copied to passwords.vault.bad and a new empty vault starts. The
// keyring item of a keyring-mode vault is deleted.
func (v *Vault) Reset() error {
	v.opMu.Lock()
	defer v.opMu.Unlock()
	v.mu.Lock()
	if v.state == StateDisabled {
		v.mu.Unlock()
		return ErrDisabled
	}
	if v.path != "" {
		if data, err := readLimited(v.path, MaxFileBytes*2); err == nil && len(data) > 0 {
			if err := writeAtomic(v.path+".bad", data); err != nil {
				v.mu.Unlock()
				return err
			}
		}
		// an empty placeholder: the next save creates a fresh vault
		if err := writeAtomic(v.path, nil); err != nil {
			v.mu.Unlock()
			return err
		}
	}
	// the keyring item is deleted only when the header is authentic (the
	// vault was open): a forged header could name another vault's item
	oldHdr, prot, authentic := v.hdr, v.opts.Protector, v.key != nil
	zero(v.key)
	zeroPayload(&v.d)
	v.key, v.d, v.hdr, v.pending = nil, payload{}, header{}, nil
	if v.opts.Protector == nil && v.path != "" {
		v.state, v.err = StateNeedsSetup, ErrNeedsSetup
	} else {
		v.state, v.err = StateOpen, nil
	}
	v.gen++
	v.mu.Unlock()
	if v.path != "" && authentic {
		retire(prot, oldHdr, nil, "")
	}
	v.notify()
	return nil
}

// --- key wrapping -------------------------------------------------------

func deriveKEK(pw string, salt []byte, iter int) ([]byte, error) {
	if iter < minIter || iter > maxIter {
		return nil, ErrCorrupt
	}
	return pbkdf2.Key(sha256.New, pw, salt, iter, 32)
}

var wrapAAD = []byte("browser-go vault key wrap v1")

func wrapKey(pw string, salt []byte, iter int, key []byte) ([]byte, error) {
	kek, err := deriveKEK(pw, salt, iter)
	if err != nil {
		return nil, err
	}
	defer zero(kek)
	g, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, key, wrapAAD), nil
}

func unwrapKey(pw string, salt []byte, iter int, wrapped []byte) ([]byte, error) {
	// AES-GCM standard 12-byte nonce + 16-byte tag: fail fast before running PBKDF2.
	if len(wrapped) < 12+16 {
		return nil, ErrCorrupt
	}
	kek, err := deriveKEK(pw, salt, iter)
	if err != nil {
		return nil, err
	}
	defer zero(kek)
	g, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	if len(wrapped) < g.NonceSize()+g.Overhead() {
		return nil, ErrCorrupt
	}
	key, err := g.Open(nil, wrapped[:g.NonceSize()], wrapped[g.NonceSize():], wrapAAD)
	if err != nil || len(key) != 32 {
		zero(key)
		return nil, ErrWrongPassword
	}
	return key, nil
}

// --- logins ---------------------------------------------------------------

func (p *payload) upsert(l Login) {
	for i := range p.Logins {
		if p.Logins[i].Origin == l.Origin && p.Logins[i].Username == l.Username {
			if p.Logins[i].Password != l.Password {
				p.Logins[i].Password = l.Password
				p.Logins[i].Changed = l.Changed
				p.Logins[i].Generated = l.Generated
			}
			return
		}
	}
	if len(p.Logins) < MaxLogins {
		p.Logins = append(p.Logins, l)
	}
}

func validLogin(origin, username, password string) (string, error) {
	o, ok := NormalizeOrigin(origin)
	if !ok || password == "" || len(password) > MaxPasswordLen || len(username) > MaxUsernameLen ||
		!utf8.ValidString(username) || !utf8.ValidString(password) {
		return "", ErrInvalid
	}
	return o, nil
}

// SaveLogin saves (or updates the password of) the login for origin and
// username. In StateNeedsSetup the login is kept pending in memory and
// ErrNeedsSetup is returned: it is written once the user sets up the
// vault (SetPrimaryPassword or UsePlaintext).
func (v *Vault) SaveLogin(origin, username, password string, generated bool) error {
	o, err := validLogin(origin, username, password)
	if err != nil {
		return err
	}
	now := v.now()
	l := Login{ID: newID(), Origin: o, Username: username, Password: password, Generated: generated, Created: now, Changed: now}
	v.mu.Lock()
	if v.state == StateNeedsSetup {
		// kept in memory until the user sets the vault up; never dropped
		// silently: a login of the same origin and user is replaced, and
		// a full list is an error the caller shows
		for i := range v.pending {
			if p := &v.pending[i]; p.Origin == o && p.Username == username {
				l.ID, l.Created = p.ID, p.Created
				*p = l
				v.mu.Unlock()
				return ErrNeedsSetup
			}
		}
		if len(v.pending) >= pendingMaxCount {
			v.mu.Unlock()
			return ErrTooMany
		}
		v.pending = append(v.pending, l)
		v.mu.Unlock()
		return ErrNeedsSetup
	}
	v.mu.Unlock()
	return v.mutate(func(p *payload) error {
		if len(p.Logins) >= MaxLogins {
			return ErrTooMany
		}
		p.upsert(l)
		p.unblock(o)
		return nil
	})
}

// HasPending reports whether logins wait for the vault to be set up.
func (v *Vault) HasPending() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.pending) > 0
}

// UpdateLogin changes the username and/or password of the login id.
func (v *Vault) UpdateLogin(id, username, password string) error {
	return v.mutate(func(p *payload) error {
		for i := range p.Logins {
			l := &p.Logins[i]
			if l.ID != id {
				continue
			}
			if _, err := validLogin(l.Origin, username, password); err != nil {
				return err
			}
			for j := range p.Logins {
				if j != i && p.Logins[j].Origin == l.Origin && p.Logins[j].Username == username {
					return fmt.Errorf("vault: a login for %q already exists", username)
				}
			}
			if l.Password != password {
				l.Changed = v.now()
				l.Generated = false
			}
			l.Username, l.Password = username, password
			return nil
		}
		return ErrNotFound
	})
}

// DeleteLogin removes the login id.
func (v *Vault) DeleteLogin(id string) error {
	return v.mutate(func(p *payload) error {
		for i := range p.Logins {
			if p.Logins[i].ID == id {
				p.Logins = append(p.Logins[:i], p.Logins[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	})
}

// MarkUsed records that the login id was filled.
func (v *Vault) MarkUsed(id string) {
	_ = v.mutate(func(p *payload) error {
		for i := range p.Logins {
			if p.Logins[i].ID == id {
				p.Logins[i].LastUsed = v.now()
				p.Logins[i].TimesUsed++
				return nil
			}
		}
		return ErrNotFound
	})
}

// Logins returns every saved login sorted by origin, then username.
func (v *Vault) Logins() []Login {
	v.mu.Lock()
	out := append([]Login(nil), v.d.Logins...)
	v.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		a, b := siteSortKey(out[i].Origin), siteSortKey(out[j].Origin)
		if a != b {
			return a < b
		}
		if out[i].Origin != out[j].Origin {
			return out[i].Origin < out[j].Origin
		}
		return out[i].Username < out[j].Username
	})
	return out
}

// Login returns the login id.
func (v *Vault) Login(id string) (Login, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, l := range v.d.Logins {
		if l.ID == id {
			return l, true
		}
	}
	return Login{}, false
}

// Count returns the number of saved logins.
func (v *Vault) Count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.d.Logins)
}

// --- never-save list ---------------------------------------------------------

func (p *payload) unblock(o string) {
	for i, x := range p.Never {
		if x == o {
			p.Never = append(p.Never[:i], p.Never[i+1:]...)
			return
		}
	}
}

// Never records "Never save passwords for this site" for origin.
func (v *Vault) Never(origin string) error {
	o, ok := NormalizeOrigin(origin)
	if !ok {
		return ErrInvalid
	}
	return v.mutate(func(p *payload) error {
		for _, x := range p.Never {
			if x == o {
				return nil
			}
		}
		if len(p.Never) >= MaxNever {
			return ErrTooMany
		}
		p.Never = append(p.Never, o)
		return nil
	})
}

// Unblock removes origin from the never-save list.
func (v *Vault) Unblock(origin string) error {
	o, ok := NormalizeOrigin(origin)
	if !ok {
		return ErrInvalid
	}
	return v.mutate(func(p *payload) error { p.unblock(o); return nil })
}

// IsNever reports whether the user chose "Never" for origin.
func (v *Vault) IsNever(origin string) bool {
	o, ok := NormalizeOrigin(origin)
	if !ok {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, x := range v.d.Never {
		if x == o {
			return true
		}
	}
	return false
}

// NeverList returns the never-save origins, sorted.
func (v *Vault) NeverList() []string {
	v.mu.Lock()
	out := append([]string(nil), v.d.Never...)
	v.mu.Unlock()
	sort.Strings(out)
	return out
}

// --- helpers ----------------------------------------------------------------

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func zeroPayload(p *payload) {
	for i := range p.Passkeys {
		zero(p.Passkeys[i].PrivateKey)
		p.Passkeys[i].PrivateKey = nil
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func siteSortKey(origin string) string {
	_, host, _ := splitOrigin(origin)
	host = strings.TrimPrefix(host, "www.")
	return host
}

func readLimited(path string, limit int64) ([]byte, error) {
	// stat first: opening a FIFO or device would block or have effects
	if st, err := os.Stat(path); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if st.Size() > limit {
		return nil, errors.New("file too large")
	}
	// exactly the file size plus one byte to see growth; no doubling
	buf := make([]byte, st.Size()+1)
	n := 0
	for n < len(buf) {
		m, err := f.Read(buf[n:])
		n += m
		if err == io.EOF || (m == 0 && err == nil) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if int64(n) > st.Size() || int64(n) > limit {
		return nil, errors.New("file too large or growing")
	}
	if n == 0 {
		return nil, os.ErrNotExist // an empty placeholder (Reset) counts as missing
	}
	return buf[:n], nil
}

// writeAtomic writes data to path through a temporary file, fsync and
// rename (0600), so a crash leaves the old or the new file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	ok = true
	return nil
}
