package webapi

// Web Crypto: HMAC, HKDF and PBKDF2.
//
// Bounds: generated HMAC keys are at most subtleMaxHMACBits; HKDF output
// is limited by RFC 5869 (255 hash lengths); PBKDF2 accepts at most
// subtleMaxPBKDF2Iterations iterations, subtleMaxPBKDF2Bytes of output and
// subtleMaxPBKDF2Work HMAC blocks in total (iterations x output blocks);
// beyond them the operation fails with OperationError. PBKDF2 runs in a
// cancellable loop, so closing the window stops it.

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"hash"
)

const (
	subtleMaxHMACBits         = 1 << 20
	subtleMaxKDFKeyBytes      = 1 << 20
	subtleMaxPBKDF2Iterations = 100_000_000
	subtleMaxPBKDF2Bytes      = 1 << 20
	subtleMaxPBKDF2Work       = 1_000_000_000
)

var hmacJWKAlg = map[string]string{algSHA1: "HS1", algSHA256: "HS256", algSHA384: "HS384", algSHA512: "HS512"}

func hmacGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	if !usages.only(useSign | useVerify) {
		return nil, errBadUsages
	}
	n := hashBlockBits(p.hash)
	if p.hasLength {
		n = p.length
		if n == 0 {
			return nil, opErr("HMAC key length must not be zero")
		}
		if n > subtleMaxHMACBits {
			return nil, opErr("HMAC key length is too large")
		}
	}
	b := make([]byte, (n+7)/8)
	rand.Read(b)
	b = truncateBits(b, n)
	return &cryptoKey{typ: keySecret, extractable: extractable, usages: usages, secret: b,
		alg: keyAlgorithm{name: algHMAC, hash: p.hash, length: n}}, nil
}

func hmacImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	if !usages.only(useSign | useVerify) {
		return nil, errBadUsages
	}
	switch format {
	case "raw", "raw-secret":
	case "jwk":
		if err := j.check("oct", usages, "sig", extractable); err != nil {
			return nil, err
		}
		var err error
		if data, err = j.bytesOf("k"); err != nil {
			return nil, err
		}
		if err := j.checkAlg(hmacJWKAlg[p.hash]); err != nil {
			return nil, err
		}
	default:
		return nil, errBadFormat
	}
	if len(data) > subtleMaxKDFKeyBytes {
		return nil, dataErr("HMAC key data is too large")
	}
	bits := len(data) * 8
	if bits == 0 {
		return nil, dataErr("HMAC key data must not be empty")
	}
	n := bits
	if p.hasLength {
		if p.length > bits || p.length <= bits-8 {
			return nil, dataErr("The optional HMAC key length must be shorter than the key data, and by no more than 7 bits.")
		}
		n = p.length
	}
	return &cryptoKey{typ: keySecret, secret: data, alg: keyAlgorithm{name: algHMAC, hash: p.hash, length: n}}, nil
}

func hmacExport(format string, k *cryptoKey) (any, error) {
	switch format {
	case "raw", "raw-secret":
		return append([]byte{}, k.secret...), nil
	case "jwk":
		return jwkOut(k, map[string]any{"kty": "oct", "k": b64url(k.secret), "alg": hmacJWKAlg[k.alg.hash]})
	}
	return nil, errBadExportFormat
}

func hmacSign(k *cryptoKey, data []byte) []byte {
	m := hmac.New(hashNew(k.alg.hash), k.secret)
	m.Write(data)
	return m.Sum(nil)
}

func hmacVerify(k *cryptoKey, sig, data []byte) bool {
	return hmac.Equal(hmacSign(k, data), sig)
}

// kdfImport imports an HKDF or PBKDF2 key (raw only, never extractable).
func kdfImport(p *algParams, format string, data []byte, extractable bool, usages keyUsages) (*cryptoKey, error) {
	if format != "raw" && format != "raw-secret" {
		return nil, errBadFormat
	}
	if !usages.only(useDeriveKey | useDeriveBits) {
		return nil, errBadUsages
	}
	if extractable {
		return nil, syntaxErr("KDF keys must set extractable=false")
	}
	if len(data) > subtleMaxKDFKeyBytes {
		return nil, dataErr("KDF key data is too large")
	}
	return &cryptoKey{typ: keySecret, secret: data, alg: keyAlgorithm{name: p.name}}, nil
}

func hkdfDerive(p *algParams, k *cryptoKey, length int, hasLength bool) ([]byte, error) {
	if !hasLength {
		return nil, opErr("HKDF requires a length")
	}
	if length%8 != 0 {
		return nil, opErr("The length provided for HKDF is not a multiple of 8 bits.")
	}
	h := hashNew(p.hash)
	if length/8 > 255*h().Size() {
		return nil, opErr("The length provided for HKDF is too large.")
	}
	if length == 0 {
		return []byte{}, nil
	}
	out, err := hkdf.Key(h, k.secret, p.salt, string(p.info), length/8)
	if err != nil {
		return nil, opErr("HKDF failed")
	}
	return out, nil
}

func pbkdf2Derive(ctx context.Context, p *algParams, k *cryptoKey, length int, hasLength bool) ([]byte, error) {
	if !hasLength {
		return nil, opErr("No length was specified for the PBKDF2 Derive Bits operation.")
	}
	if length%8 != 0 {
		return nil, opErr("The length provided for PBKDF2 is not a multiple of 8 bits.")
	}
	if p.iterations == 0 {
		return nil, opErr("PBKDF2 requires iterations > 0")
	}
	if length == 0 {
		return []byte{}, nil
	}
	h := hashNew(p.hash)
	n := length / 8
	blocks := uint64((n + h().Size() - 1) / h().Size())
	if p.iterations > subtleMaxPBKDF2Iterations || n > subtleMaxPBKDF2Bytes || p.iterations*blocks > subtleMaxPBKDF2Work {
		return nil, opErr("PBKDF2 iterations or length exceed the supported maximum")
	}
	return pbkdf2Key(ctx, h, k.secret, p.salt, int(p.iterations), n)
}

// pbkdf2Key is RFC 8018 PBKDF2 with HMAC, checking ctx as it goes.
func pbkdf2Key(ctx context.Context, h func() hash.Hash, pw, salt []byte, iter, keyLen int) ([]byte, error) {
	prf := hmac.New(h, pw)
	hLen := prf.Size()
	nBlocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, nBlocks*hLen)
	var ctr [4]byte
	u := make([]byte, 0, hLen)
	t := make([]byte, hLen)
	for block := 1; block <= nBlocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(ctr[:], uint32(block))
		prf.Write(ctr[:])
		u = prf.Sum(u[:0])
		copy(t, u)
		for i := 2; i <= iter; i++ {
			if i&4095 == 0 && ctx.Err() != nil {
				return nil, opErr("canceled")
			}
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for x := range t {
				t[x] ^= u[x]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen], nil
}
