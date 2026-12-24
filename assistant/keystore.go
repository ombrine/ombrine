package assistant

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// KeyStore keeps the assistant's API keys and MCP tokens the way the
// password manager keeps passwords (profile/vault): one file in the
// profile, AES-256-GCM over the whole JSON payload with a random data
// key, the data key wrapped by the OS keyring (Secret Service, DPAPI,
// Keychain: platform/keyring). Without a keyring keys are kept for the
// session only (memory), unless the user consents to an obfuscated
// plaintext file. Private profiles never write. Keys never enter prefs,
// logs or error messages.

// Protector wraps a data key with the OS keyring (platform/keyring's
// Protector and profile/vault.Protector have this shape).
type Protector interface {
	Name() string
	Protect(id string, key []byte) ([]byte, error)
	Unprotect(id string, blob []byte) ([]byte, error)
}

// KeyMode is how keys are stored.
type KeyMode string

const (
	KeyModeKeyring KeyMode = "keyring" // encrypted, data key in the OS keyring
	KeyModePlain   KeyMode = "plain"   // obfuscated file (user consent)
	KeyModeSession KeyMode = "session" // memory only, forgotten at exit
)

const (
	keyFileName   = "assistant-keys.bin"
	keyFileMagic  = "BGAKEYS1\n"
	maxKeyFile    = 1 << 20
	maxKeys       = 256
	maxKeyLen     = 8 << 10
	keyringTimout = 3 * time.Minute
)

var plainKeyStoreKey = sha256.Sum256([]byte("browser-go assistant key store (no OS keyring; obfuscation only)"))

// ErrKeyStoreBroken: the key file exists but cannot be decrypted (keyring
// item gone, file damaged). It is not overwritten until Reset.
var ErrKeyStoreBroken = errors.New("the saved API keys cannot be read (the OS keyring entry is missing or the file is damaged); reset them in settings")

type keyHeader struct {
	V       int     `json:"v"`
	ID      string  `json:"id"`
	Mode    KeyMode `json:"mode"`
	Backend string  `json:"backend,omitempty"`
	Blob    []byte  `json:"blob,omitempty"`
	Nonce   []byte  `json:"nonce"`
	CT      []byte  `json:"ct"`
}

// KeyStore is goroutine-safe.
type KeyStore struct {
	mu      sync.Mutex
	dir     string // "" = memory only
	prot    Protector
	mode    KeyMode
	id      string
	dataKey []byte
	blob    []byte
	keys    map[string]string
	broken  bool
	err     error
}

// NewMemoryKeyStore returns a store that never writes (private profiles,
// tests).
func NewMemoryKeyStore() *KeyStore {
	return &KeyStore{mode: KeyModeSession, keys: map[string]string{}}
}

// OpenKeyStore opens the store of profile directory dir. prot may be nil
// (no keyring). It may block on the keyring (unlock prompt): call it off
// the UI goroutine.
func OpenKeyStore(dir string, prot Protector) *KeyStore {
	ks := &KeyStore{dir: dir, prot: prot, keys: map[string]string{}}
	ks.mode = KeyModeSession
	if prot != nil {
		ks.mode = KeyModeKeyring
	}
	data, err := readFileMax(ks.path(), maxKeyFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ks
	case err != nil:
		ks.broken, ks.err = true, err
		return ks
	case len(data) > maxKeyFile || !bytes.HasPrefix(data, []byte(keyFileMagic)):
		ks.broken, ks.err = true, ErrKeyStoreBroken
		return ks
	}
	var h keyHeader
	if json.Unmarshal(data[len(keyFileMagic):], &h) != nil || h.V != 1 || !validKeyID(h.ID) {
		ks.broken, ks.err = true, ErrKeyStoreBroken
		return ks
	}
	var key []byte
	switch h.Mode {
	case KeyModePlain:
		key = plainKeyStoreKey[:]
	case KeyModeKeyring:
		if prot == nil {
			ks.broken, ks.err = true, errors.New("the saved API keys are protected by the OS keyring, which is not available now")
			return ks
		}
		key, err = callKeyring(func() ([]byte, error) { return prot.Unprotect(h.ID, h.Blob) })
		if err != nil || len(key) != 32 {
			ks.broken, ks.err = true, ErrKeyStoreBroken
			return ks
		}
	default:
		ks.broken, ks.err = true, ErrKeyStoreBroken
		return ks
	}
	plain, err := keyOpen(key, &h)
	if err != nil {
		ks.broken, ks.err = true, ErrKeyStoreBroken
		return ks
	}
	var m map[string]string
	if json.Unmarshal(plain, &m) != nil || len(m) > maxKeys {
		ks.broken, ks.err = true, ErrKeyStoreBroken
		return ks
	}
	for k, v := range m {
		if len(k) <= 2048 && len(v) <= maxKeyLen {
			ks.keys[k] = v
		}
	}
	ks.mode, ks.id, ks.dataKey, ks.blob = h.Mode, h.ID, key, h.Blob
	return ks
}

func (ks *KeyStore) path() string { return filepath.Join(ks.dir, keyFileName) }

func validKeyID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// callKeyring bounds a keyring call (an unanswered unlock prompt).
func callKeyring(f func() ([]byte, error)) ([]byte, error) {
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- res{nil, fmt.Errorf("keyring: %v", p)}
			}
		}()
		b, err := f()
		ch <- res{b, err}
	}()
	t := time.NewTimer(keyringTimout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-t.C:
		return nil, errors.New("keyring: no answer")
	}
}

func keyAAD(h *keyHeader) []byte {
	return []byte(fmt.Sprintf("bgakeys|%d|%s|%s|%s", h.V, h.ID, h.Mode, h.Backend))
}

func keyOpen(key []byte, h *keyHeader) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	if len(h.Nonce) != g.NonceSize() {
		return nil, ErrKeyStoreBroken
	}
	return g.Open(nil, h.Nonce, h.CT, keyAAD(h))
}

// Mode reports how keys are stored.
func (ks *KeyStore) Mode() KeyMode {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	return ks.mode
}

// Err is the load error (nil when usable).
func (ks *KeyStore) Err() error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	return ks.err
}

// Backend names the keyring in use ("" if none).
func (ks *KeyStore) Backend() string {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.prot == nil || ks.mode != KeyModeKeyring {
		return ""
	}
	return ks.prot.Name()
}

// BackendLabel is the user-facing name of a keyring backend (Backend;
// the internal names are stored in the key file and must not change).
func BackendLabel(name string) string {
	switch name {
	case "secret-service":
		return "your system keyring (Secret Service)"
	case "keychain":
		return "the macOS Keychain"
	case "dpapi":
		return "Windows (DPAPI)"
	case "":
		return "the system keyring"
	}
	return "the system keyring (" + name + ")"
}

// Get returns the key stored under id.
func (ks *KeyStore) Get(id string) (string, bool) {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	v, ok := ks.keys[id]
	return v, ok
}

// Has reports whether a key is stored under id.
func (ks *KeyStore) Has(id string) bool {
	_, ok := ks.Get(id)
	return ok
}

// IDs lists the stored ids (not the keys).
func (ks *KeyStore) IDs() []string {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	out := make([]string, 0, len(ks.keys))
	for k := range ks.keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Set stores key under id and saves.
func (ks *KeyStore) Set(id, key string) error {
	if id == "" || len(id) > 2048 || len(key) > maxKeyLen {
		return errors.New("the key is too long")
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.broken {
		return ks.err
	}
	if _, ok := ks.keys[id]; !ok && len(ks.keys) >= maxKeys {
		return errors.New("too many saved keys")
	}
	old, had := ks.keys[id]
	ks.keys[id] = key
	if err := ks.saveLocked(); err != nil {
		if had {
			ks.keys[id] = old
		} else {
			delete(ks.keys, id)
		}
		return err
	}
	return nil
}

// Delete removes id and saves.
func (ks *KeyStore) Delete(id string) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.broken {
		return ks.err
	}
	if _, ok := ks.keys[id]; !ok {
		return nil
	}
	old := ks.keys[id]
	delete(ks.keys, id)
	if err := ks.saveLocked(); err != nil {
		ks.keys[id] = old
		return err
	}
	return nil
}

// UsePlaintext switches a store without keyring to an obfuscated file
// (the user consented); the keys entered this session are saved.
func (ks *KeyStore) UsePlaintext() error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.dir == "" {
		return errors.New("this profile is not saved to disk")
	}
	if ks.broken {
		return ks.err
	}
	ks.mode, ks.dataKey, ks.id, ks.blob = KeyModePlain, nil, "", nil
	return ks.saveLocked()
}

// Reset forgets every key and replaces a broken file.
func (ks *KeyStore) Reset() error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	ks.keys = map[string]string{}
	ks.broken, ks.err = false, nil
	ks.dataKey, ks.id, ks.blob = nil, "", nil
	if ks.prot != nil {
		ks.mode = KeyModeKeyring
	} else if ks.mode != KeyModePlain {
		ks.mode = KeyModeSession
	}
	if ks.mode == KeyModeSession && ks.dir != "" {
		// keys in memory only: the old (broken) file must not come
		// back at the next start
		if err := os.Remove(ks.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return ks.saveLocked()
}

// readFileMax reads at most max+1 bytes of path (a longer file is
// reported by its length exceeding max).
func readFileMax(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(max)+1))
}

// saveLocked writes the file (keyring and plain modes).
func (ks *KeyStore) saveLocked() error {
	if ks.dir == "" || ks.mode == KeyModeSession {
		return nil
	}
	h := keyHeader{V: 1, Mode: ks.mode}
	switch ks.mode {
	case KeyModePlain:
		h.ID = ks.id
		if !validKeyID(h.ID) {
			h.ID = randomHex(16)
		}
		ks.id = h.ID
		ks.dataKey = plainKeyStoreKey[:]
	case KeyModeKeyring:
		if ks.dataKey == nil || !validKeyID(ks.id) {
			key := make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return err
			}
			id := randomHex(16)
			prot := ks.prot
			blob, err := callKeyring(func() ([]byte, error) { return prot.Protect(id, key) })
			if err != nil {
				return fmt.Errorf("the OS keyring refused to store the key: %v", oneLineCut(err.Error(), 120))
			}
			ks.dataKey, ks.id, ks.blob = key, id, blob
		}
		h.ID, h.Backend, h.Blob = ks.id, ks.prot.Name(), ks.blob
	}
	plain, err := json.Marshal(ks.keys)
	if err != nil {
		return err
	}
	blk, err := aes.NewCipher(ks.dataKey)
	if err != nil {
		return err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return err
	}
	h.Nonce = make([]byte, g.NonceSize())
	if _, err := rand.Read(h.Nonce); err != nil {
		return err
	}
	h.CT = g.Seal(nil, h.Nonce, plain, keyAAD(&h))
	body, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return writeFileAtomic(ks.path(), append([]byte(keyFileMagic), body...))
}

// writeFileAtomic writes data to a temporary file in the same directory
// (mode 0600) and renames it over path.
func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".assistant-keys-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
