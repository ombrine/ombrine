package webapi

// Web Crypto (Modern Algorithms draft): SHA3-256/384/512 and
// cSHAKE128/256 digests, and KMAC128/256 (NIST SP 800-185), all on
// crypto/sha3. KMAC is the SP 800-185 construction over cSHAKE (as HMAC
// is over a hash); no Keccak code lives here.
//
// Lengths are in bits. Only whole bytes are supported: an outputLength or
// key length that is not a multiple of 8 fails with NotSupportedError, as
// the draft suggests for byte-oriented implementations. Outputs are capped
// at subtleMaxXOFBytes and KMAC keys at subtleMaxHMACBits
// (OperationError beyond).

import (
	"crypto/rand"
	"crypto/sha3"
	"crypto/subtle"
	"encoding/binary"
)

const subtleMaxXOFBytes = 16 << 20

var errNotByteLength = notSupp("Lengths that are not a multiple of 8 bits are not supported")

// xofLength checks an outputLength in bits and returns it in bytes.
func xofLength(bits int) (int, error) {
	if bits%8 != 0 {
		return 0, errNotByteLength
	}
	if bits/8 > subtleMaxXOFBytes {
		return 0, opErr("The requested output length is too large")
	}
	return bits / 8, nil
}

func sha3Digest(p *algParams, data []byte) ([]byte, error) {
	switch p.name {
	case algSHA3_256:
		h := sha3.Sum256(data)
		return h[:], nil
	case algSHA3_384:
		h := sha3.Sum384(data)
		return h[:], nil
	case algSHA3_512:
		h := sha3.Sum512(data)
		return h[:], nil
	}
	n, err := xofLength(p.outputLength)
	if err != nil {
		return nil, err
	}
	var x *sha3.SHAKE
	if p.name == algCSHAKE128 {
		x = sha3.NewCSHAKE128(p.functionName, p.customization)
	} else {
		x = sha3.NewCSHAKE256(p.functionName, p.customization)
	}
	x.Write(data)
	out := make([]byte, n)
	x.Read(out)
	return out, nil
}

// ---------------------------------------------------------------------------
// KMAC

func kmacDefaultBits(name string) int {
	if name == algKMAC128 {
		return 128
	}
	return 256
}

func kmacJWKAlg(name string) string {
	if name == algKMAC128 {
		return "K128"
	}
	return "K256"
}

func kmacGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	if !usages.only(useSign | useVerify) {
		return nil, errBadUsages
	}
	n := kmacDefaultBits(p.name)
	if p.hasLength {
		n = p.length
	}
	if n == 0 {
		return nil, opErr("KMAC key length must not be zero")
	}
	if n%8 != 0 {
		return nil, errNotByteLength
	}
	if n > subtleMaxHMACBits {
		return nil, opErr("KMAC key length is too large")
	}
	b := make([]byte, n/8)
	rand.Read(b)
	return &cryptoKey{typ: keySecret, extractable: extractable, usages: usages, secret: b,
		alg: keyAlgorithm{name: p.name, length: n}}, nil
}

func kmacImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	if !usages.only(useSign | useVerify) {
		return nil, errBadUsages
	}
	switch format {
	case "raw-secret":
	case "jwk":
		if err := j.check("oct", usages, "sig", extractable); err != nil {
			return nil, err
		}
		var err error
		if data, err = j.bytesOf("k"); err != nil {
			return nil, err
		}
		if err := j.checkAlg(kmacJWKAlg(p.name)); err != nil {
			return nil, err
		}
	default:
		return nil, errBadFormat
	}
	bits := len(data) * 8
	if bits == 0 {
		return nil, dataErr("KMAC key data must not be empty")
	}
	if bits > subtleMaxHMACBits {
		return nil, dataErr("KMAC key data is too large")
	}
	n := bits
	if p.hasLength {
		if p.length > bits || p.length <= bits-8 {
			return nil, dataErr("The optional KMAC key length must be shorter than the key data, and by no more than 7 bits.")
		}
		if p.length%8 != 0 {
			return nil, errNotByteLength
		}
		n = p.length
	}
	return &cryptoKey{typ: keySecret, secret: data, alg: keyAlgorithm{name: p.name, length: n}}, nil
}

func kmacExport(format string, k *cryptoKey) (any, error) {
	switch format {
	case "raw-secret":
		return append([]byte{}, k.secret...), nil
	case "jwk":
		return jwkOut(k, map[string]any{"kty": "oct", "k": b64url(k.secret), "alg": kmacJWKAlg(k.alg.name)})
	}
	return nil, errBadExportFormat
}

// leftEncode and rightEncode are the SP 800-185 integer encodings.
func leftEncode(x uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], x)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return append([]byte{byte(8 - i)}, b[i:]...)
}

func rightEncode(x uint64) []byte {
	l := leftEncode(x)
	return append(l[1:], l[0])
}

// kmac computes KMAC128 or KMAC256 of data under key with an output of
// n bytes and customization string s.
func kmac(name string, key, data []byte, n int, s []byte) []byte {
	var x *sha3.SHAKE
	rate := 168
	if name == algKMAC128 {
		x = sha3.NewCSHAKE128([]byte("KMAC"), s)
	} else {
		x = sha3.NewCSHAKE256([]byte("KMAC"), s)
		rate = 136
	}
	// bytepad(encode_string(K), rate)
	pad := leftEncode(uint64(rate))
	pad = append(pad, leftEncode(uint64(len(key))*8)...)
	pad = append(pad, key...)
	if r := len(pad) % rate; r != 0 {
		pad = append(pad, make([]byte, rate-r)...)
	}
	x.Write(pad)
	x.Write(data)
	x.Write(rightEncode(uint64(n) * 8))
	out := make([]byte, n)
	x.Read(out)
	return out
}

func kmacSign(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	n, err := xofLength(p.outputLength)
	if err != nil {
		return nil, err
	}
	return kmac(p.name, k.secret, data, n, p.customization), nil
}

func kmacVerify(p *algParams, k *cryptoKey, sig, data []byte) (bool, error) {
	n, err := xofLength(p.outputLength)
	if err != nil {
		return false, err
	}
	mac := kmac(p.name, k.secret, data, n, p.customization)
	return subtle.ConstantTimeCompare(mac, sig) == 1, nil
}
