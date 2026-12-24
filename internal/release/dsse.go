package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
)

// PublicKey is a trusted release key.
type PublicKey struct {
	ID  string // KeyID of Key
	Key ed25519.PublicKey
}

// KeyID names a public key: the first 8 bytes of its SHA-256, in hex.
func KeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return hex.EncodeToString(h[:8])
}

// FormatPublicKey renders pub as cmd/release-sign prints and reads it
// ("ed25519:<base64>").
func FormatPublicKey(pub ed25519.PublicKey) string {
	return "ed25519:" + base64.StdEncoding.EncodeToString(pub)
}

// maxTrustedKeys bounds the keys one -pub list holds.
const maxTrustedKeys = 8

// ParsePublicKeys parses a comma-separated list of "ed25519:<base64>"
// keys (the -pub flag of cmd/release-sign).
func ParsePublicKeys(s string) ([]PublicKey, error) {
	var keys []PublicKey
	seen := map[string]bool{}
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if len(keys) >= maxTrustedKeys {
			return nil, errors.New("release: too many public keys")
		}
		b64, ok := strings.CutPrefix(f, "ed25519:")
		if !ok {
			return nil, errors.New("release: public key must start with \"ed25519:\"")
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, errors.New("release: malformed ed25519 public key")
		}
		pk := PublicKey{ID: KeyID(raw), Key: ed25519.PublicKey(raw)}
		if !seen[pk.ID] {
			seen[pk.ID] = true
			keys = append(keys, pk)
		}
	}
	return keys, nil
}

const maxURLLen = 2048

// checkHTTPSURL accepts absolute https URLs with a host and without
// credentials or a fragment.
func checkHTTPSURL(s string) error {
	if len(s) > maxURLLen || strings.ContainsAny(s, " \t\r\n\x00") {
		return errors.New("release: invalid URL")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("release: not an https URL: %q", truncate(s, 80))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Envelope is a DSSE envelope.
type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"`
	Signatures  []Signature `json:"signatures"`
}

// Signature is one DSSE signature.
type Signature struct {
	KeyID string `json:"keyid,omitempty"`
	Sig   string `json:"sig"`
}

// maxSignatures bounds the signatures an envelope may carry.
const maxSignatures = 8

// PAE is DSSE's pre-authentication encoding of a payload and its type:
// the bytes that are signed.
func PAE(payloadType string, payload []byte) []byte {
	var b bytes.Buffer
	b.Grow(len(payloadType) + len(payload) + 32)
	b.WriteString("DSSEv1 ")
	b.WriteString(strconv.Itoa(len(payloadType)))
	b.WriteByte(' ')
	b.WriteString(payloadType)
	b.WriteByte(' ')
	b.WriteString(strconv.Itoa(len(payload)))
	b.WriteByte(' ')
	b.Write(payload)
	return b.Bytes()
}

// Sign wraps payload in a DSSE envelope signed by each of keys and
// returns its JSON.
func Sign(payloadType string, payload []byte, keys ...ed25519.PrivateKey) ([]byte, error) {
	if len(keys) == 0 || len(keys) > maxSignatures {
		return nil, errors.New("release: need 1 to 8 signing keys")
	}
	env := Envelope{PayloadType: payloadType, Payload: base64.StdEncoding.EncodeToString(payload)}
	pae := PAE(payloadType, payload)
	for _, k := range keys {
		if len(k) != ed25519.PrivateKeySize {
			return nil, errors.New("release: malformed private key")
		}
		pub := k.Public().(ed25519.PublicKey)
		env.Signatures = append(env.Signatures, Signature{KeyID: KeyID(pub), Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(k, pae))})
	}
	out, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// Errors of Open.
var (
	ErrBadEnvelope  = errors.New("release: malformed signed file")
	ErrWrongType    = errors.New("release: signed file has the wrong payload type")
	ErrBadSignature = errors.New("release: no valid signature from a trusted key")
)

// Open verifies a DSSE envelope of at most maxSize bytes: its payload
// type must be payloadType and at least one signature must verify with
// one of keys. It returns the payload and the ID of the key that signed
// it.
func Open(envelope []byte, payloadType string, keys []PublicKey, maxSize int) (payload []byte, keyID string, err error) {
	if len(envelope) == 0 || len(envelope) > maxSize {
		return nil, "", ErrBadEnvelope
	}
	var env Envelope
	if err := decodeStrict(envelope, &env); err != nil {
		return nil, "", ErrBadEnvelope
	}
	if lt := legacyType(payloadType); env.PayloadType != payloadType && (lt == "" || env.PayloadType != lt) {
		return nil, "", ErrWrongType
	}
	if len(env.Signatures) == 0 || len(env.Signatures) > maxSignatures {
		return nil, "", ErrBadEnvelope
	}
	payload, err = decodeB64(env.Payload, maxSize)
	if err != nil {
		return nil, "", ErrBadEnvelope
	}
	pae := PAE(env.PayloadType, payload)
	for _, s := range env.Signatures {
		if len(s.Sig) > 128 || len(s.KeyID) > 64 {
			continue
		}
		sig, err := decodeB64(s.Sig, 128)
		if err != nil || len(sig) != ed25519.SignatureSize {
			continue
		}
		for _, k := range keys {
			if len(k.Key) != ed25519.PublicKeySize || (s.KeyID != "" && s.KeyID != k.ID) {
				continue // a malformed key never verifies (ed25519.Verify would panic)
			}
			if ed25519.Verify(k.Key, pae, sig) {
				return payload, k.ID, nil
			}
		}
	}
	return nil, "", ErrBadSignature
}

// decodeB64 decodes standard or URL-safe base64, padded or not (DSSE
// allows either alphabet).
func decodeB64(s string, max int) ([]byte, error) {
	if len(s) > max/3*4+8 {
		return nil, errors.New("too long")
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.Strict().DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("bad base64")
}

// decodeStrict decodes one JSON value into v, refusing unknown fields and
// trailing data.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}
