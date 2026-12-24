//go:build !windows && !darwin

package keyring

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"browser/platform/internal/dbus"
)

// Secret Service API (https://specifications.freedesktop.org/secret-service-spec/).
const (
	ssDest       = "org.freedesktop.secrets"
	ssPath       = dbus.ObjectPath("/org/freedesktop/secrets")
	ssService    = "org.freedesktop.Secret.Service"
	ssCollection = "org.freedesktop.Secret.Collection"
	ssItem       = "org.freedesktop.Secret.Item"
	ssPrompt     = "org.freedesktop.Secret.Prompt"
	algDH        = "dh-ietf1024-sha256-aes128-cbc-pkcs7"
	algPlain     = "plain"
	noPrompt     = dbus.ObjectPath("/")
)

// ietf1024Prime is the 1024-bit MODP group of RFC 2409 section 6.2
// (Second Oakley Group), generator 2, as the dh-ietf1024 algorithm uses.
var ietf1024Prime, _ = new(big.Int).SetString(
	"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1"+
		"29024E088A67CC74020BBEA63B139B22514A08798E3404DD"+
		"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245"+
		"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED"+
		"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE65381"+
		"FFFFFFFFFFFFFFFF", 16)

func disabled() bool { return os.Getenv("BROWSER_KEYRING") == "none" }

// secretService is the Secret Service Protector. It connects to the
// session bus for each operation (they are rare: once at start-up and
// when the vault is created).
//
// What it protects against: the item is encrypted at rest by the keyring
// (with the user's login password) and the dh-ietf1024 session hides the
// key from a passive observer of the bus. What it does not: the Secret
// Service gives an unlocked item to any client of the session bus that
// asks, without a prompt (GNOME Keyring and KWallet behave so by
// design), so any program running as the user can read the data key,
// as with DPAPI on Windows. Replies and prompt signals are only accepted
// from the connection that owns org.freedesktop.secrets (see
// platform/internal/dbus), and the key is never sent over a plain session
// to a service that offered DH.
type secretService struct {
	// dial connects to the bus (tests use a fake bus)
	dial func(ctx context.Context) (*dbus.Conn, error)
	// dhSeen is set once the service has negotiated a dh-ietf1024
	// session: from then on a refusal of DH is not taken as a reason to
	// send the key in the clear.
	dhSeen atomic.Bool
}

func open() (Protector, error) {
	s := &secretService{dial: func(ctx context.Context) (*dbus.Conn, error) { return dbus.SessionBus(ctx, nil) }}
	if err := s.probe(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return s, nil
}

// NewSecretService returns a Secret Service protector on the bus at addr
// (tests and alternative buses); it does not probe the service.
func NewSecretService(addr string) Protector {
	return &secretService{dial: func(ctx context.Context) (*dbus.Conn, error) { return dbus.Dial(ctx, addr, nil) }}
}

func (s *secretService) Name() string { return "secret-service" }

// session is an open Secret Service session.
type session struct {
	c    *dbus.Conn
	path dbus.ObjectPath
	key  []byte // AES-128 key (nil for plain)
	// owner is the unique name that answered OpenSession: every later
	// reply and prompt signal of the operation must come from it (the
	// connection already checks replies against the current owner of
	// org.freedesktop.secrets; this pins it for the whole operation).
	owner string
}

// call calls the Secret Service and checks that the reply comes from the
// connection that opened the session.
func (ss *session) call(ctx context.Context, path dbus.ObjectPath, iface, member string, sig dbus.Signature, args ...any) (*dbus.Message, error) {
	r, err := ss.c.Call(ctx, ssDest, path, iface, member, sig, args...)
	if err != nil {
		return nil, err
	}
	if ss.owner != "" && r.Sender != ss.owner {
		return nil, errors.New("secret service: reply from another connection")
	}
	return r, nil
}

func (s *secretService) connect(ctx context.Context) (*session, error) {
	c, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	ss, err := s.openSession(ctx, c)
	if err != nil {
		c.Close()
		return nil, err
	}
	return ss, nil
}

func (ss *session) close() {
	if ss.path != "" && ss.path != noPrompt {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = ss.call(ctx, ss.path, "org.freedesktop.Secret.Session", "Close", "")
		cancel()
	}
	zero(ss.key)
	ss.c.Close()
}

func (s *secretService) probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	ss, err := s.connect(ctx)
	if err != nil {
		return err
	}
	ss.close()
	return nil
}

// openSession negotiates the transfer encryption: dh-ietf1024 first,
// then plain, but only when the service answers that it does not support
// DH (NotSupported) and has never negotiated DH with us before. The DH
// session only protects against a passive observer of the bus: any
// client of the session bus may read the item itself (see the package
// documentation).
func (s *secretService) openSession(ctx context.Context, c *dbus.Conn) (*session, error) {
	priv, err := rand.Int(rand.Reader, new(big.Int).Sub(ietf1024Prime, big.NewInt(3)))
	if err != nil {
		return nil, err
	}
	priv.Add(priv, big.NewInt(2)) // 2 <= priv <= p-2
	pub := new(big.Int).Exp(big.NewInt(2), priv, ietf1024Prime)
	r, err := c.Call(ctx, ssDest, ssPath, ssService, "OpenSession", "sv", algDH, dbus.Variant{Sig: "ay", Value: pub.Bytes()})
	if err == nil {
		out, path, err := sessionReply(r)
		if err != nil {
			return nil, err
		}
		peer, ok := out.Value.([]byte)
		if !ok || len(peer) == 0 || len(peer) > 256 {
			return nil, errors.New("secret service: bad DH reply")
		}
		y := new(big.Int).SetBytes(peer)
		if y.Cmp(big.NewInt(1)) <= 0 || y.Cmp(new(big.Int).Sub(ietf1024Prime, big.NewInt(1))) >= 0 {
			return nil, errors.New("secret service: invalid DH public key")
		}
		shared := new(big.Int).Exp(y, priv, ietf1024Prime)
		ikm := make([]byte, 128) // big-endian, padded to the prime's length (libsecret)
		shared.FillBytes(ikm)
		key, err := hkdf.Key(sha256.New, ikm, nil, "", 16)
		zero(ikm)
		if err != nil {
			return nil, err
		}
		s.dhSeen.Store(true)
		return &session{c: c, path: path, key: key, owner: r.Sender}, nil
	}
	var de *dbus.Error
	if !errors.As(err, &de) || de.Name != errNotSupported {
		return nil, err // no bus, timeout, service not activatable, other failure
	}
	if s.dhSeen.Load() {
		return nil, errors.New("secret service: the service refused the encrypted session it supported before")
	}
	r, err = c.Call(ctx, ssDest, ssPath, ssService, "OpenSession", "sv", algPlain, dbus.Variant{Sig: "s", Value: ""})
	if err != nil {
		return nil, err
	}
	_, path, err := sessionReply(r)
	if err != nil {
		return nil, err
	}
	return &session{c: c, path: path, owner: r.Sender}, nil
}

const errNotSupported = "org.freedesktop.DBus.Error.NotSupported"

func sessionReply(r *dbus.Message) (dbus.Variant, dbus.ObjectPath, error) {
	if r.Signature != "vo" || len(r.Body) != 2 {
		return dbus.Variant{}, "", errors.New("secret service: bad OpenSession reply")
	}
	v, _ := r.Body[0].(dbus.Variant)
	p, _ := r.Body[1].(dbus.ObjectPath)
	if p == "" || p == noPrompt {
		return v, "", errors.New("secret service: no session")
	}
	return v, p, nil
}

// encode builds a Secret struct (oayays) for value.
func (ss *session) encode(value []byte) (dbus.Struct, error) {
	if ss.key == nil {
		return dbus.Struct{ss.path, []byte{}, append([]byte(nil), value...), "application/octet-stream"}, nil
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(ss.key)
	if err != nil {
		return nil, err
	}
	pad := aes.BlockSize - len(value)%aes.BlockSize
	plain := make([]byte, len(value)+pad)
	copy(plain, value)
	for i := len(value); i < len(plain); i++ {
		plain[i] = byte(pad)
	}
	ct := make([]byte, len(plain))
	cipher.NewCBCEncrypter(b, iv).CryptBlocks(ct, plain)
	zero(plain)
	return dbus.Struct{ss.path, iv, ct, "application/octet-stream"}, nil
}

// decode extracts the value of a Secret struct.
func (ss *session) decode(v any) ([]byte, error) {
	st, ok := v.(dbus.Struct)
	if !ok || len(st) != 4 {
		return nil, errors.New("secret service: bad secret")
	}
	params, _ := st[1].([]byte)
	value, ok := st[2].([]byte)
	if !ok || len(value) > maxKeyBytes+aes.BlockSize {
		return nil, errors.New("secret service: bad secret value")
	}
	if ss.key == nil {
		return append([]byte(nil), value...), nil
	}
	if len(params) != aes.BlockSize || len(value) == 0 || len(value)%aes.BlockSize != 0 {
		return nil, errors.New("secret service: bad encrypted secret")
	}
	b, err := aes.NewCipher(ss.key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(value))
	cipher.NewCBCDecrypter(b, params).CryptBlocks(plain, value)
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(plain) {
		zero(plain)
		return nil, errors.New("secret service: bad padding")
	}
	for _, c := range plain[len(plain)-pad:] {
		if int(c) != pad {
			zero(plain)
			return nil, errors.New("secret service: bad padding")
		}
	}
	out := append([]byte(nil), plain[:len(plain)-pad]...)
	zero(plain)
	return out, nil
}

func attrs(id string) map[string]string {
	return map[string]string{"application": appName, vaultAttr: id}
}

// legacyAttrs are the attributes of items stored by versions released
// before the rename.
func legacyAttrs(id string) map[string]string {
	return map[string]string{"application": legacyAppName, legacyVaultAttr: id}
}

func objectPaths(v any) []dbus.ObjectPath {
	arr, _ := v.([]any)
	var out []dbus.ObjectPath
	for _, x := range arr {
		if p, ok := x.(dbus.ObjectPath); ok && len(out) < 64 {
			out = append(out, p)
		}
	}
	return out
}

// unlock unlocks objects, running the keyring's prompt if it asks for
// one, and returns the unlocked paths.
func (ss *session) unlock(ctx context.Context, objs []dbus.ObjectPath) ([]dbus.ObjectPath, error) {
	r, err := ss.call(ctx, ssPath, ssService, "Unlock", "ao", objs)
	if err != nil {
		return nil, err
	}
	if r.Signature != "aoo" || len(r.Body) != 2 {
		return nil, errors.New("secret service: bad Unlock reply")
	}
	done := objectPaths(r.Body[0])
	prompt, _ := r.Body[1].(dbus.ObjectPath)
	if prompt == "" || prompt == noPrompt {
		return done, nil
	}
	res, err := ss.prompt(ctx, prompt)
	if err != nil {
		return nil, err
	}
	return objectPaths(res.Value), nil
}

// prompt runs a Secret Service prompt and waits for Completed, from the
// service that opened the session and on the prompt's path. It is bounded
// by promptTimeout and by ctx (the whole operation's deadline: several
// prompts in one operation share it).
func (ss *session) prompt(ctx context.Context, p dbus.ObjectPath) (dbus.Variant, error) {
	ctx, cancel := context.WithTimeout(ctx, promptTimeout)
	defer cancel()
	sender := ss.owner
	if sender == "" {
		sender = ssDest
	}
	sub, err := ss.c.Subscribe(ctx, dbus.MatchRule{Sender: sender, Path: p, Interface: ssPrompt, Member: "Completed"})
	if err != nil {
		return dbus.Variant{}, err
	}
	defer sub.Close()
	if _, err := ss.call(ctx, p, ssPrompt, "Prompt", "s", ""); err != nil {
		return dbus.Variant{}, err
	}
	for {
		select {
		case m, ok := <-sub.C():
			if !ok {
				return dbus.Variant{}, errors.New("secret service: connection closed during prompt")
			}
			if m.Path != p || (ss.owner != "" && m.Sender != ss.owner) || m.Signature != "bv" || len(m.Body) != 2 {
				continue
			}
			if dismissed, _ := m.Body[0].(bool); dismissed {
				return dbus.Variant{}, errors.New("secret service: the unlock prompt was dismissed")
			}
			v, _ := m.Body[1].(dbus.Variant)
			return v, nil
		case <-ctx.Done():
			dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = ss.call(dctx, p, ssPrompt, "Dismiss", "")
			dcancel()
			return dbus.Variant{}, errors.New("secret service: unlock prompt timed out")
		}
	}
}

// findItems returns unlocked items with the vault's attributes,
// unlocking locked ones.
func (ss *session) findItems(ctx context.Context, id string) ([]dbus.ObjectPath, error) {
	return ss.findItemsWith(ctx, attrs(id))
}

// findItemsWith returns unlocked items with attributes a, unlocking
// locked ones.
func (ss *session) findItemsWith(ctx context.Context, a map[string]string) ([]dbus.ObjectPath, error) {
	r, err := ss.call(ctx, ssPath, ssService, "SearchItems", "a{ss}", a)
	if err != nil {
		return nil, err
	}
	if r.Signature != "aoao" || len(r.Body) != 2 {
		return nil, errors.New("secret service: bad SearchItems reply")
	}
	unlocked := objectPaths(r.Body[0])
	locked := objectPaths(r.Body[1])
	if len(unlocked) == 0 && len(locked) > 0 {
		if _, err := ss.unlock(ctx, locked); err != nil {
			return nil, err
		}
		// search again: what the prompt reports may include collections
		r, err := ss.call(ctx, ssPath, ssService, "SearchItems", "a{ss}", a)
		if err != nil {
			return nil, err
		}
		if r.Signature != "aoao" || len(r.Body) != 2 {
			return nil, errors.New("secret service: bad SearchItems reply")
		}
		unlocked = objectPaths(r.Body[0])
		if len(unlocked) == 0 {
			return nil, errors.New("secret service: the keyring stays locked")
		}
	}
	return unlocked, nil
}

func (s *secretService) Unprotect(id string, blob []byte) ([]byte, error) {
	keys, err := s.unprotect(id, blob, 1)
	if err != nil {
		return nil, err
	}
	return keys[0], nil
}

// UnprotectAll returns the secrets of every item the keyring holds for
// the vault (up to maxCandidates, distinct values, in the keyring's
// order): there can be several when another program created an item with
// the same attributes or an old keyring was restored. The caller tries
// each against the vault.
func (s *secretService) UnprotectAll(id string, blob []byte) ([][]byte, error) {
	return s.unprotect(id, blob, maxCandidates)
}

// maxCandidates bounds the items UnprotectAll reads.
const maxCandidates = 8

func (s *secretService) unprotect(id string, blob []byte, max int) ([][]byte, error) {
	if !validID(id) || string(blob) != "ss:"+id {
		return nil, errors.New("keyring: blob does not belong to this keyring")
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+promptTimeout)
	defer cancel()
	ss, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	items, err := ss.findItems(ctx, id)
	if err != nil {
		return nil, err
	}
	legacy := false
	if len(items) == 0 {
		// an item of an older version (keyring.go)
		if items, err = ss.findItemsWith(ctx, legacyAttrs(id)); err != nil {
			return nil, err
		}
		legacy = true
	}
	if len(items) == 0 {
		return nil, ErrNotFound
	}
	var keys [][]byte
	var firstErr error
	for _, it := range items {
		if len(keys) >= max {
			break
		}
		key, err := ss.getSecret(ctx, it)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		dup := false
		for _, k := range keys {
			if bytes.Equal(k, key) {
				dup = true
			}
		}
		if dup {
			zero(key)
			continue
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, firstErr
	}
	if legacy && len(keys) == 1 && len(items) == 1 {
		// copy the old item to a current one (best effort: the old item
		// stays, so a failure loses nothing). Several old items are left
		// as they are: only the vault knows which one opens it.
		_ = ss.createItem(ctx, id, keys[0])
	}
	return keys, nil
}

// getSecret reads the secret of item over the session.
func (ss *session) getSecret(ctx context.Context, item dbus.ObjectPath) ([]byte, error) {
	r, err := ss.call(ctx, item, ssItem, "GetSecret", "o", ss.path)
	if err != nil {
		return nil, err
	}
	if len(r.Body) != 1 {
		return nil, errors.New("secret service: bad GetSecret reply")
	}
	return ss.decode(r.Body[0])
}

// defaultCollection returns the default collection (alias "default",
// else the "login" collection), unlocked.
func (ss *session) defaultCollection(ctx context.Context) (dbus.ObjectPath, error) {
	col := noPrompt
	r, err := ss.call(ctx, ssPath, ssService, "ReadAlias", "s", "default")
	if err == nil && len(r.Body) == 1 {
		col, _ = r.Body[0].(dbus.ObjectPath)
	}
	if col == "" || col == noPrompt {
		col = "/org/freedesktop/secrets/aliases/default"
		if _, err := ss.call(ctx, col, "org.freedesktop.DBus.Peer", "Ping", ""); err != nil {
			col = "/org/freedesktop/secrets/collection/login"
		}
	}
	r, err = ss.call(ctx, col, "org.freedesktop.DBus.Properties", "Get", "ss", ssCollection, "Locked")
	if err != nil {
		return "", err
	}
	v, ok := dbus.Variant{}, false
	if len(r.Body) == 1 {
		v, ok = r.Body[0].(dbus.Variant)
	}
	if !ok {
		return "", errors.New("secret service: bad Properties.Get reply")
	}
	if locked, _ := v.Value.(bool); locked {
		got, err := ss.unlock(ctx, []dbus.ObjectPath{col})
		if err != nil {
			return "", err
		}
		if len(got) == 0 {
			return "", errors.New("secret service: the keyring stays locked")
		}
	}
	return col, nil
}

func (s *secretService) Protect(id string, key []byte) ([]byte, error) {
	if !validID(id) || len(key) == 0 || len(key) > maxKeyBytes {
		return nil, errors.New("keyring: bad arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+promptTimeout)
	defer cancel()
	ss, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	if err := ss.createItem(ctx, id, key); err != nil {
		return nil, err
	}
	// read it back: a keyring that silently drops items must not leave
	// the vault with an unrecoverable key
	items, err := ss.findItems(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("secret service: the item was not stored")
	}
	got, err := ss.getSecret(ctx, items[0])
	if err != nil {
		return nil, err
	}
	ok := bytes.Equal(got, key)
	zero(got)
	if !ok {
		return nil, errors.New("secret service: stored secret does not match")
	}
	return []byte("ss:" + id), nil
}

// createItem stores key as the vault's item in the default collection
// (replacing an item with the same attributes).
func (ss *session) createItem(ctx context.Context, id string, key []byte) error {
	col, err := ss.defaultCollection(ctx)
	if err != nil {
		return err
	}
	secret, err := ss.encode(key)
	if err != nil {
		return err
	}
	props := map[string]dbus.Variant{
		ssItem + ".Label":      {Sig: "s", Value: itemLabel},
		ssItem + ".Attributes": {Sig: "a{ss}", Value: attrs(id)},
	}
	r, err := ss.call(ctx, col, ssCollection, "CreateItem", "a{sv}(oayays)b", props, secret, true)
	if err != nil {
		return err
	}
	if r.Signature != "oo" || len(r.Body) != 2 {
		return errors.New("secret service: bad CreateItem reply")
	}
	item, _ := r.Body[0].(dbus.ObjectPath)
	prompt, _ := r.Body[1].(dbus.ObjectPath)
	if (item == "" || item == noPrompt) && prompt != "" && prompt != noPrompt {
		if _, err := ss.prompt(ctx, prompt); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes the vault's items (current and older versions').
func (s *secretService) Delete(id string) error {
	if !validID(id) {
		return errors.New("keyring: bad id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+promptTimeout)
	defer cancel()
	ss, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer ss.close()
	items, err := ss.findItems(ctx, id)
	if err != nil {
		return err
	}
	old, err := ss.findItemsWith(ctx, legacyAttrs(id))
	if err != nil {
		return err
	}
	for _, it := range append(items, old...) {
		if !strings.HasPrefix(string(it), "/org/freedesktop/secrets/") {
			continue
		}
		r, err := ss.call(ctx, it, ssItem, "Delete", "")
		if err != nil {
			return err
		}
		if len(r.Body) == 1 {
			if p, _ := r.Body[0].(dbus.ObjectPath); p != "" && p != noPrompt {
				if _, err := ss.prompt(ctx, p); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
