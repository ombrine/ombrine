package webauthn

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Client data types.
const (
	TypeCreate = "webauthn.create"
	TypeGet    = "webauthn.get"
)

// ClientData is CollectedClientData.
type ClientData struct {
	Type        string
	Challenge   []byte
	Origin      string // serialized caller origin
	CrossOrigin bool
	// TopOrigin is the top-level origin, included when CrossOrigin.
	TopOrigin string
}

// JSON serializes the client data exactly as WebAuthn §5.8.1.1
// specifies (the "limited verification" member order and string
// encoding that relying parties may compare byte for byte; Chromium
// writes the same).
func (cd ClientData) JSON() []byte {
	var b strings.Builder
	b.WriteString(`{"type":`)
	ccdString(&b, cd.Type)
	b.WriteString(`,"challenge":`)
	ccdString(&b, B64URL(cd.Challenge))
	b.WriteString(`,"origin":`)
	ccdString(&b, cd.Origin)
	if cd.CrossOrigin {
		b.WriteString(`,"crossOrigin":true`)
		if cd.TopOrigin != "" {
			b.WriteString(`,"topOrigin":`)
			ccdString(&b, cd.TopOrigin)
		}
	} else {
		b.WriteString(`,"crossOrigin":false`)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

// ccdString is CCDToString: a JSON string with \" and \\ escaped, code
// points below U+0020 written as \u00xx (lower case hex), everything
// else as UTF-8.
func ccdString(b *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			b.WriteString("\ufffd")
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r < 0x20:
			b.WriteString(`\u00`)
			b.WriteByte(hex[r>>4])
			b.WriteByte(hex[r&0xf])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// Hash returns SHA-256 of the client data JSON (clientDataHash).
func Hash(clientDataJSON []byte) []byte {
	h := sha256.Sum256(clientDataJSON)
	return h[:]
}

// ParseClientData parses client data JSON (tests and the relying party
// side of the test vectors). Input is bounded by the caller.
func ParseClientData(b []byte) (ClientData, bool) {
	if len(b) > 64<<10 {
		return ClientData{}, false
	}
	var raw struct {
		Type        string `json:"type"`
		Challenge   string `json:"challenge"`
		Origin      string `json:"origin"`
		CrossOrigin bool   `json:"crossOrigin"`
		TopOrigin   string `json:"topOrigin"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return ClientData{}, false
	}
	ch, ok := ParseB64URL(raw.Challenge)
	if !ok {
		return ClientData{}, false
	}
	return ClientData{Type: raw.Type, Challenge: ch, Origin: raw.Origin, CrossOrigin: raw.CrossOrigin, TopOrigin: raw.TopOrigin}, true
}
