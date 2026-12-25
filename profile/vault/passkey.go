package vault

import (
	"bytes"
	"crypto/subtle"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Passkeys: WebAuthn credentials of the browser's platform software
// authenticator (webauthn, engine/passkey.go). They are stored in the
// same encrypted payload as the saved passwords, so they share its
// protection (OS keyring, primary password or the consented plaintext
// mode), its tamper detection and its private-profile behaviour (never
// saved). Private keys are PKCS#8 DER; they never leave the vault except
// to sign (PasskeyKey) and are not part of CSV export. The vault knows
// nothing about the protocol: it validates shapes and bounds only.

// Passkey is one stored credential.
type Passkey struct {
	ID           string `json:"id"` // vault identifier (32 hex digits)
	CredentialID []byte `json:"credentialId"`
	RPID         string `json:"rpId"`
	UserHandle   []byte `json:"userHandle"`
	UserName     string `json:"userName"`
	DisplayName  string `json:"displayName,omitempty"`
	// Label is the user's own name for the passkey (about:passkeys
	// rename); shown instead of UserName when set.
	Label      string    `json:"label,omitempty"`
	Alg        int64     `json:"alg"`
	PrivateKey []byte    `json:"privateKey"`
	Created    time.Time `json:"created"`
	LastUsed   time.Time `json:"lastUsed,omitempty"`
	TimesUsed  int       `json:"timesUsed,omitempty"`
	// Hidden: the site reported the credential unknown or no longer
	// accepted (WebAuthn signal methods). It is not offered for sign-in
	// but kept until the user deletes it on about:passkeys.
	Hidden bool `json:"hidden,omitempty"`
	// Container is the container the passkey was created in ("" for
	// ordinary tabs; profile.Profile.ContainerID). Passkeys are offered,
	// excluded, replaced and changed by signals only in their own
	// container: containers keep separate identities.
	Container string `json:"container,omitempty"`
}

// in reports whether k belongs to rpID in container.
func (k *Passkey) in(container, rpID string) bool {
	return k.RPID == rpID && k.Container == container
}

func validContainer(s string) bool {
	if len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// Name returns the name shown for the passkey.
func (p Passkey) Name() string {
	switch {
	case p.Label != "":
		return p.Label
	case p.UserName != "":
		return p.UserName
	case p.DisplayName != "":
		return p.DisplayName
	}
	return "(no name)"
}

// Passkey limits.
const (
	MaxPasskeys          = 2000
	MaxPasskeyIDLen      = 1023 // WebAuthn credential ID limit
	MaxPasskeyUserHandle = 64
	MaxPasskeyName       = 64 // WebAuthn truncation limit for names
	MaxPasskeyLabel      = 128
	maxPasskeyKey        = 512
	maxRPIDLen           = 253
)

// passkey algorithms the authenticator creates (COSE ES256, EdDSA,
// Ed25519).
func validPasskeyAlg(a int64) bool { return a == -7 || a == -8 || a == -19 }

// clean removes control and bidi formatting characters and truncates to
// n bytes on a character boundary.
func cleanPasskeyText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		i := n
		for i > 0 && !utf8.RuneStart(s[i]) {
			i--
		}
		s = s[:i]
	}
	return s
}

func validRPID(s string) bool {
	if s == "" || len(s) > maxRPIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return true
}

// valid reports whether p has a usable shape; names are cleaned.
func (p *Passkey) valid() bool {
	p.UserName = cleanPasskeyText(p.UserName, MaxPasskeyName)
	p.DisplayName = cleanPasskeyText(p.DisplayName, MaxPasskeyName)
	p.Label = cleanPasskeyText(p.Label, MaxPasskeyLabel)
	return len(p.CredentialID) > 0 && len(p.CredentialID) <= MaxPasskeyIDLen &&
		len(p.UserHandle) > 0 && len(p.UserHandle) <= MaxPasskeyUserHandle &&
		validRPID(p.RPID) && validPasskeyAlg(p.Alg) && validContainer(p.Container) &&
		len(p.PrivateKey) > 0 && len(p.PrivateKey) <= maxPasskeyKey
}

// sanitizePasskeys bounds and validates decoded passkeys.
func (p *payload) sanitizePasskeys() {
	var out []Passkey
	seen := map[string]bool{}
	cred := map[string]bool{}
	for i := range p.Passkeys {
		k := p.Passkeys[i]
		if len(out) >= MaxPasskeys || !k.valid() || cred[k.RPID+"\x00"+string(k.CredentialID)] {
			zero(k.PrivateKey)
			continue
		}
		if len(k.ID) != 32 || seen[k.ID] {
			k.ID = newID()
		}
		seen[k.ID] = true
		cred[k.RPID+"\x00"+string(k.CredentialID)] = true
		out = append(out, k)
	}
	p.Passkeys = out
}

// SavePasskey stores a new passkey and returns it with its vault ID. A
// passkey of the same site and user handle is replaced (an authenticator
// keeps one discoverable credential per account, WebAuthn §6.3.2 step
// 7). Fails with ErrNeedsSetup, ErrLocked, ErrDisabled (private
// profiles) or ErrInvalid like SaveLogin.
func (v *Vault) SavePasskey(k Passkey) (Passkey, error) {
	k.ID = newID()
	k.Hidden = false
	k.CredentialID = bytes.Clone(k.CredentialID)
	k.UserHandle = bytes.Clone(k.UserHandle)
	k.PrivateKey = bytes.Clone(k.PrivateKey)
	if !k.valid() {
		return Passkey{}, ErrInvalid
	}
	err := v.mutate(func(p *payload) error {
		k.Created = v.now()
		keep := p.Passkeys[:0:0]
		var replaced [][]byte
		for _, o := range p.Passkeys {
			if o.in(k.Container, k.RPID) && bytes.Equal(o.UserHandle, k.UserHandle) {
				replaced = append(replaced, o.PrivateKey)
				continue
			}
			if o.RPID == k.RPID && bytes.Equal(o.CredentialID, k.CredentialID) {
				return ErrInvalid // a credential ID collision: never overwrite another account
			}
			keep = append(keep, o)
		}
		if len(keep) >= MaxPasskeys {
			return ErrTooMany
		}
		for _, rk := range replaced {
			zero(rk)
		}
		p.Passkeys = append(keep, k)
		return nil
	})
	if err != nil {
		return Passkey{}, err
	}
	k.PrivateKey = nil
	return k, nil
}

// withoutKey returns a copy of k without its private key.
func withoutKey(k Passkey) Passkey {
	k.PrivateKey = nil
	k.CredentialID = bytes.Clone(k.CredentialID)
	k.UserHandle = bytes.Clone(k.UserHandle)
	return k
}

// Passkeys returns every stored passkey (private keys omitted), sorted
// by site and name.
func (v *Vault) Passkeys() []Passkey {
	v.mu.Lock()
	out := make([]Passkey, 0, len(v.d.Passkeys))
	for _, k := range v.d.Passkeys {
		out = append(out, withoutKey(k))
	}
	v.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		a, b := siteSortKey("https://"+out[i].RPID), siteSortKey("https://"+out[j].RPID)
		if a != b {
			return a < b
		}
		return strings.ToLower(out[i].Name()) < strings.ToLower(out[j].Name())
	})
	return out
}

// PasskeysFor returns the passkeys of rpID in container that may be
// offered (not hidden), most recently used first, private keys omitted.
func (v *Vault) PasskeysFor(container, rpID string) []Passkey {
	v.mu.Lock()
	var out []Passkey
	for _, k := range v.d.Passkeys {
		if k.in(container, rpID) && !k.Hidden {
			out = append(out, withoutKey(k))
		}
	}
	v.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].LastUsed, out[j].LastUsed
		if a.Equal(b) {
			return out[i].Created.After(out[j].Created)
		}
		return a.After(b)
	})
	return out
}

// HasPasskey reports whether a passkey of rpID in container with
// credential ID id is stored (hidden ones included: excludeCredentials).
func (v *Vault) HasPasskey(container, rpID string, id []byte) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, k := range v.d.Passkeys {
		if k.in(container, rpID) && subtle.ConstantTimeCompare(k.CredentialID, id) == 1 {
			return true
		}
	}
	return false
}

// PasskeyKey returns passkey id with its private key, for signing.
func (v *Vault) PasskeyKey(id string) (Passkey, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, k := range v.d.Passkeys {
		if k.ID == id {
			k.PrivateKey = bytes.Clone(k.PrivateKey)
			k.CredentialID = bytes.Clone(k.CredentialID)
			k.UserHandle = bytes.Clone(k.UserHandle)
			return k, true
		}
	}
	return Passkey{}, false
}

// Passkey returns passkey id without its private key.
func (v *Vault) Passkey(id string) (Passkey, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, k := range v.d.Passkeys {
		if k.ID == id {
			return withoutKey(k), true
		}
	}
	return Passkey{}, false
}

// PasskeyCount returns the number of stored passkeys.
func (v *Vault) PasskeyCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.d.Passkeys)
}

func (v *Vault) editPasskey(id string, fn func(k *Passkey)) error {
	return v.mutate(func(p *payload) error {
		for i := range p.Passkeys {
			if p.Passkeys[i].ID == id {
				fn(&p.Passkeys[i])
				return nil
			}
		}
		return ErrNotFound
	})
}

// RenamePasskey sets the user's label of passkey id ("" restores the
// site's user name).
func (v *Vault) RenamePasskey(id, label string) error {
	label = strings.TrimSpace(cleanPasskeyText(label, MaxPasskeyLabel))
	return v.editPasskey(id, func(k *Passkey) { k.Label = label })
}

// SetPasskeyHidden hides or shows passkey id.
func (v *Vault) SetPasskeyHidden(id string, hidden bool) error {
	return v.editPasskey(id, func(k *Passkey) { k.Hidden = hidden })
}

// DeletePasskey removes passkey id.
func (v *Vault) DeletePasskey(id string) error {
	return v.mutate(func(p *payload) error {
		for i := range p.Passkeys {
			if p.Passkeys[i].ID == id {
				zero(p.Passkeys[i].PrivateKey)
				p.Passkeys = append(p.Passkeys[:i:i], p.Passkeys[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	})
}

// MarkPasskeyUsed records a sign-in with passkey id.
func (v *Vault) MarkPasskeyUsed(id string) {
	_ = v.editPasskey(id, func(k *Passkey) {
		k.LastUsed = v.now()
		k.TimesUsed++
	})
}

// HideUnknownPasskey hides the passkey of rpID with credential ID id
// (PublicKeyCredential.signalUnknownCredential). Nothing happens when
// there is none; the result is never reported to the page.
func (v *Vault) HideUnknownPasskey(container, rpID string, id []byte) {
	_ = v.mutateIf(func(p *payload) bool {
		for i := range p.Passkeys {
			k := &p.Passkeys[i]
			if k.in(container, rpID) && bytes.Equal(k.CredentialID, id) && !k.Hidden {
				k.Hidden = true
				return true
			}
		}
		return false
	})
}

// SyncAcceptedPasskeys hides the passkeys of rpID and user handle user
// whose credential IDs are not in accepted, and shows hidden ones that
// are (signalAllAcceptedCredentials).
func (v *Vault) SyncAcceptedPasskeys(container, rpID string, user []byte, accepted [][]byte) {
	_ = v.mutateIf(func(p *payload) bool {
		changed := false
		for i := range p.Passkeys {
			k := &p.Passkeys[i]
			if !k.in(container, rpID) || !bytes.Equal(k.UserHandle, user) {
				continue
			}
			in := false
			for _, a := range accepted {
				if bytes.Equal(a, k.CredentialID) {
					in = true
					break
				}
			}
			if k.Hidden == in {
				k.Hidden = !in
				changed = true
			}
		}
		return changed
	})
}

// UpdatePasskeyUser sets the user name and display name of the passkeys
// of rpID and user handle user (signalCurrentUserDetails). The user's
// own label is kept.
func (v *Vault) UpdatePasskeyUser(container, rpID string, user []byte, name, display string) {
	name = cleanPasskeyText(name, MaxPasskeyName)
	display = cleanPasskeyText(display, MaxPasskeyName)
	_ = v.mutateIf(func(p *payload) bool {
		changed := false
		for i := range p.Passkeys {
			k := &p.Passkeys[i]
			if k.in(container, rpID) && bytes.Equal(k.UserHandle, user) && (k.UserName != name || k.DisplayName != display) {
				k.UserName, k.DisplayName = name, display
				changed = true
			}
		}
		return changed
	})
}

// errUnchanged makes mutate skip the write.
var errUnchanged = &unchangedErr{}

type unchangedErr struct{}

func (*unchangedErr) Error() string { return "vault: unchanged" }

// mutateIf is mutate for changes that may turn out to be no-ops: fn
// reports whether it changed anything; nothing is written otherwise.
func (v *Vault) mutateIf(fn func(p *payload) bool) error {
	err := v.mutate(func(p *payload) error {
		if !fn(p) {
			return errUnchanged
		}
		return nil
	})
	if err == errUnchanged {
		return nil
	}
	return err
}

// clonePasskeys copies ks with their byte slices (private keys must
// never alias the vault's).
func clonePasskeys(ks []Passkey) []Passkey {
	if ks == nil {
		return nil
	}
	out := make([]Passkey, len(ks))
	for i, k := range ks {
		k.CredentialID = bytes.Clone(k.CredentialID)
		k.UserHandle = bytes.Clone(k.UserHandle)
		k.PrivateKey = bytes.Clone(k.PrivateKey)
		out[i] = k
	}
	return out
}

// VerifyPrimaryPassword checks pw against the primary password. Unlike
// CheckPrimaryPassword it fails (ErrWrongPassword) when the vault has no
// primary password, and unlike Unlock it verifies pw when the vault is
// already open: user verification must never succeed without a check.
func (v *Vault) VerifyPrimaryPassword(pw string) error {
	v.mu.Lock()
	hdr := v.hdr
	v.mu.Unlock()
	if hdr.Mode != ModePrimary {
		return ErrWrongPassword
	}
	return checkPrimary(hdr, pw)
}
