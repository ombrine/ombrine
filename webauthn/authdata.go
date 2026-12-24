package webauthn

import (
	"crypto"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"browser/webauthn/cbor"
)

// Authenticator data (WebAuthn §6.1):
//
//	rpIdHash (32) | flags (1) | signCount (4, big endian)
//	[ attested credential data: aaguid (16) | credentialIdLength (2) |
//	  credentialId | credentialPublicKey (COSE_Key) ]   if AT
//	[ extensions (CBOR map) ]                           if ED

// AttestedCredential is the attested credential data of a registration.
type AttestedCredential struct {
	AAGUID       [16]byte
	CredentialID []byte
	PublicKey    []byte // COSE_Key
}

// RPIDHash returns SHA-256 of the RP ID.
func RPIDHash(rpID string) [32]byte { return sha256.Sum256([]byte(rpID)) }

// BuildAuthData returns authenticator data. The AT flag is set when ac
// is non-nil, ED when ext is non-empty (ext is an encoded CBOR map).
func BuildAuthData(rpID string, flags byte, signCount uint32, ac *AttestedCredential, ext []byte) []byte {
	h := RPIDHash(rpID)
	flags &^= FlagAT | FlagED
	if ac != nil {
		flags |= FlagAT
	}
	if len(ext) > 0 {
		flags |= FlagED
	}
	b := make([]byte, 0, 37+256+len(ext))
	b = append(b, h[:]...)
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, signCount)
	if ac != nil {
		b = append(b, ac.AAGUID[:]...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(ac.CredentialID)))
		b = append(b, ac.CredentialID...)
		b = append(b, ac.PublicKey...)
	}
	return append(b, ext...)
}

// AuthData is parsed authenticator data.
type AuthData struct {
	RPIDHash  [32]byte
	Flags     byte
	SignCount uint32
	// attested credential data (Flags&FlagAT)
	AAGUID       [16]byte
	CredentialID []byte
	PublicKey    crypto.PublicKey
	Alg          int64
	COSEKey      []byte
	// Extensions is the extensions map (Flags&FlagED).
	Extensions *cbor.Value
}

// ErrAuthData reports malformed authenticator data.
var ErrAuthData = errors.New("webauthn: malformed authenticator data")

// maxAuthData bounds parsed authenticator data.
const maxAuthData = 64 << 10

// ParseAuthData parses authenticator data strictly: flags must match the
// content, nothing may follow, and the credential public key must be a
// supported COSE key.
func ParseAuthData(b []byte) (AuthData, error) {
	var a AuthData
	if len(b) < 37 || len(b) > maxAuthData {
		return a, ErrAuthData
	}
	copy(a.RPIDHash[:], b[:32])
	a.Flags = b[32]
	a.SignCount = binary.BigEndian.Uint32(b[33:37])
	rest := b[37:]
	if a.Flags&FlagAT != 0 {
		if len(rest) < 18 {
			return a, ErrAuthData
		}
		copy(a.AAGUID[:], rest[:16])
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if n == 0 || n > MaxCredentialIDLen || n > len(rest) {
			return a, ErrAuthData
		}
		a.CredentialID = append([]byte(nil), rest[:n]...)
		rest = rest[n:]
		pub, alg, after, err := DecodeCOSEKey(rest)
		if err != nil {
			return a, err
		}
		a.PublicKey, a.Alg = pub, alg
		a.COSEKey = append([]byte(nil), rest[:len(rest)-len(after)]...)
		rest = after
	}
	if a.Flags&FlagED != 0 {
		v, after, err := cbor.DecodeFirst(rest, cbor.Limits{MaxDepth: 8, MaxItems: 512, MaxBytes: maxAuthData})
		if err != nil || v.Kind != cbor.KindMap {
			return a, ErrAuthData
		}
		a.Extensions = &v
		rest = after
	}
	if len(rest) != 0 {
		return a, ErrAuthData
	}
	// BS without BE is invalid (§6.1.3)
	if a.Flags&FlagBS != 0 && a.Flags&FlagBE == 0 {
		return a, ErrAuthData
	}
	return a, nil
}

// AttestationObjectNone returns the attestation object of "none"
// attestation: {"fmt": "none", "attStmt": {}, "authData": authData}.
func AttestationObjectNone(authData []byte) ([]byte, error) {
	return cbor.Encode(cbor.Map(
		cbor.Pair{Key: cbor.Text("fmt"), Val: cbor.Text("none")},
		cbor.Pair{Key: cbor.Text("attStmt"), Val: cbor.Map()},
		cbor.Pair{Key: cbor.Text("authData"), Val: cbor.Bytes(authData)},
	))
}

// ParseAttestationObject returns the format, statement and authenticator
// data of an attestation object.
func ParseAttestationObject(b []byte) (fmtName string, attStmt cbor.Value, authData []byte, err error) {
	v, err := cbor.Decode(b, cbor.Limits{MaxDepth: 8, MaxItems: 1024, MaxBytes: 1 << 20})
	if err != nil {
		return "", cbor.Value{}, nil, err
	}
	f, ok1 := v.GetText("fmt")
	st, ok2 := v.GetText("attStmt")
	ad, ok3 := v.GetText("authData")
	if !ok1 || !ok2 || !ok3 || f.Kind != cbor.KindText || st.Kind != cbor.KindMap || ad.Kind != cbor.KindBytes {
		return "", cbor.Value{}, nil, ErrAuthData
	}
	return f.Text, st, ad.Bytes, nil
}
