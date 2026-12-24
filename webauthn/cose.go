package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"errors"
	"fmt"

	"browser/webauthn/cbor"
)

// COSE_Key labels and values (RFC 9052, RFC 9053).
const (
	coseKty    = 1
	coseAlg    = 3
	coseCrv    = -1
	coseX      = -2
	coseY      = -3
	ktyOKP     = 1
	ktyEC2     = 2
	crvP256    = 1
	crvEd25519 = 6
)

// ErrKey reports an unsupported or malformed key.
var ErrKey = errors.New("webauthn: unsupported or malformed key")

// Supported reports whether alg is one the authenticator can create.
func Supported(alg int64) bool {
	return alg == AlgES256 || alg == AlgEdDSA || alg == AlgEd25519
}

// EncodeCOSEKey returns the COSE_Key of a public key for alg.
func EncodeCOSEKey(pub crypto.PublicKey, alg int64) ([]byte, error) {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if alg != AlgES256 || k.Curve != elliptic.P256() {
			return nil, ErrKey
		}
		raw, err := k.Bytes() // 0x04 || X || Y
		if err != nil || len(raw) != 65 {
			return nil, ErrKey
		}
		return cbor.Encode(cbor.Map(
			cbor.Pair{Key: cbor.Int(coseKty), Val: cbor.Int(ktyEC2)},
			cbor.Pair{Key: cbor.Int(coseAlg), Val: cbor.Int(alg)},
			cbor.Pair{Key: cbor.Int(coseCrv), Val: cbor.Int(crvP256)},
			cbor.Pair{Key: cbor.Int(coseX), Val: cbor.Bytes(raw[1:33])},
			cbor.Pair{Key: cbor.Int(coseY), Val: cbor.Bytes(raw[33:])},
		))
	case ed25519.PublicKey:
		if alg != AlgEdDSA && alg != AlgEd25519 || len(k) != ed25519.PublicKeySize {
			return nil, ErrKey
		}
		return cbor.Encode(cbor.Map(
			cbor.Pair{Key: cbor.Int(coseKty), Val: cbor.Int(ktyOKP)},
			cbor.Pair{Key: cbor.Int(coseAlg), Val: cbor.Int(alg)},
			cbor.Pair{Key: cbor.Int(coseCrv), Val: cbor.Int(crvEd25519)},
			cbor.Pair{Key: cbor.Int(coseX), Val: cbor.Bytes(k)},
		))
	}
	return nil, ErrKey
}

// coseLimits bound a COSE key decode.
var coseLimits = cbor.Limits{MaxDepth: 4, MaxItems: 64, MaxBytes: 4096}

// DecodeCOSEKey parses a COSE_Key for ES256, EdDSA or Ed25519 and
// returns the public key and its algorithm. rest is what follows the key
// (authenticator data extensions).
func DecodeCOSEKey(b []byte) (pub crypto.PublicKey, alg int64, rest []byte, err error) {
	// the key is at most coseLimits.MaxBytes long; what follows it
	// (extensions) may be longer
	head := b[:min(len(b), coseLimits.MaxBytes)]
	v, after, err := cbor.DecodeFirst(head, coseLimits)
	if err == nil {
		rest = b[len(head)-len(after):]
	}
	if err != nil {
		return nil, 0, nil, fmt.Errorf("%w: %v", ErrKey, err)
	}
	if v.Kind != cbor.KindMap {
		return nil, 0, nil, ErrKey
	}
	geti := func(k int64) (int64, bool) {
		x, ok := v.Get(k)
		if !ok {
			return 0, false
		}
		return x.Int64()
	}
	getb := func(k int64) []byte {
		x, ok := v.Get(k)
		if !ok || x.Kind != cbor.KindBytes {
			return nil
		}
		return x.Bytes
	}
	kty, ok1 := geti(coseKty)
	alg, ok2 := geti(coseAlg)
	crv, ok3 := geti(coseCrv)
	if !ok1 || !ok2 || !ok3 {
		return nil, 0, nil, ErrKey
	}
	switch {
	case kty == ktyEC2 && alg == AlgES256 && crv == crvP256:
		x, y := getb(coseX), getb(coseY)
		if len(x) != 32 || len(y) != 32 {
			return nil, 0, nil, ErrKey
		}
		raw := append(append([]byte{4}, x...), y...)
		k, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw) // checks the point
		if err != nil {
			return nil, 0, nil, ErrKey
		}
		return k, alg, rest, nil
	case kty == ktyOKP && (alg == AlgEdDSA || alg == AlgEd25519) && crv == crvEd25519:
		x := getb(coseX)
		if len(x) != ed25519.PublicKeySize {
			return nil, 0, nil, ErrKey
		}
		return ed25519.PublicKey(append([]byte(nil), x...)), alg, rest, nil
	}
	return nil, 0, nil, ErrKey
}
