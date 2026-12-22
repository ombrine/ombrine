package webapi

// Web Crypto: AES-CBC, AES-CTR, AES-GCM and AES-KW. As in Chromium,
// 192-bit keys are refused (OperationError).

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"strconv"
)

func aesUsages(name string) keyUsages {
	if name == algAESKW {
		return useWrapKey | useUnwrapKey
	}
	return useEncrypt | useDecrypt | useWrapKey | useUnwrapKey
}

func aesJWKAlg(name string, bits int) string {
	suffix := map[string]string{algAESCBC: "CBC", algAESCTR: "CTR", algAESGCM: "GCM", algAESKW: "KW"}[name]
	return "A" + strconv.Itoa(bits) + suffix
}

func aesGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	if !usages.only(aesUsages(p.name)) {
		return nil, errBadUsages
	}
	if err := aesLengthOK(p.length); err != nil {
		return nil, err
	}
	b := make([]byte, p.length/8)
	rand.Read(b)
	return &cryptoKey{typ: keySecret, extractable: extractable, usages: usages, secret: b,
		alg: keyAlgorithm{name: p.name, length: p.length}}, nil
}

func aesImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	if !usages.only(aesUsages(p.name)) {
		return nil, errBadUsages
	}
	switch format {
	case "raw", "raw-secret":
		if n := len(data); n != 16 && n != 24 && n != 32 {
			return nil, dataErr("AES key data must be 128 or 256 bits")
		}
	case "jwk":
		if err := j.check("oct", usages, "enc", extractable); err != nil {
			return nil, err
		}
		var err error
		if data, err = j.bytesOf("k"); err != nil {
			return nil, err
		}
		if n := len(data); n != 16 && n != 24 && n != 32 {
			return nil, dataErr("The JWK \"k\" member did not include the right length of key data for the given algorithm.")
		}
		if j.has["alg"] && j.Alg != aesJWKAlg(p.name, len(data)*8) {
			for _, n := range []int{128, 192, 256} {
				if j.Alg == aesJWKAlg(p.name, n) {
					return nil, dataErr("The JWK \"k\" member did not include the right length of key data for the given algorithm.")
				}
			}
			return nil, dataErr("The JWK \"alg\" member was not \"" + aesJWKAlg(p.name, len(data)*8) + "\"")
		}
	default:
		return nil, errBadFormat
	}
	if len(data) == 24 {
		return nil, errAES192
	}
	return &cryptoKey{typ: keySecret, secret: data, alg: keyAlgorithm{name: p.name, length: len(data) * 8}}, nil
}

var errAES192 = opErr("192-bit AES keys are not supported")

// aesLengthOK checks a requested AES key length.
func aesLengthOK(n int) error {
	switch n {
	case 128, 256:
		return nil
	case 192:
		return errAES192
	}
	return opErr("AES key length must be 128 or 256 bits")
}

func aesExport(format string, k *cryptoKey) (any, error) {
	switch format {
	case "raw", "raw-secret":
		return append([]byte{}, k.secret...), nil
	case "jwk":
		return jwkOut(k, map[string]any{"kty": "oct", "k": b64url(k.secret), "alg": aesJWKAlg(k.alg.name, len(k.secret)*8)})
	}
	return nil, errBadExportFormat
}

func aesBlock(k *cryptoKey) (cipher.Block, error) {
	b, err := aes.NewCipher(k.secret)
	if err != nil {
		return nil, opErr("invalid AES key")
	}
	return b, nil
}

func validGCMTag(n int) bool {
	switch n {
	case 32, 64, 96, 104, 112, 120, 128:
		return true
	}
	return false
}

func aesEncrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	block, err := aesBlock(k)
	if err != nil {
		return nil, err
	}
	switch p.name {
	case algAESCBC:
		if len(p.iv) != 16 {
			return nil, opErr("The \"iv\" has an unexpected length -- must be 16 bytes")
		}
		pad := 16 - len(data)%16
		buf := make([]byte, len(data)+pad)
		copy(buf, data)
		for i := len(data); i < len(buf); i++ {
			buf[i] = byte(pad)
		}
		cipher.NewCBCEncrypter(block, p.iv).CryptBlocks(buf, buf)
		return buf, nil
	case algAESCTR:
		return aesCTR(block, p, data)
	case algAESGCM:
		tag := 128
		if p.hasTagLength {
			tag = p.tagLength
		}
		if !validGCMTag(tag) {
			return nil, opErr("The tag length is invalid: Must be 32, 64, 96, 104, 112, 120, or 128 bits")
		}
		g, err := gcmFor(block, p.iv)
		if err != nil {
			return nil, err
		}
		out := g.Seal(nil, p.iv, data, p.additionalData)
		return out[:len(data)+tag/8], nil
	}
	return nil, notSupp("unsupported")
}

func aesDecrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	block, err := aesBlock(k)
	if err != nil {
		return nil, err
	}
	switch p.name {
	case algAESCBC:
		if len(p.iv) != 16 {
			return nil, opErr("The \"iv\" has an unexpected length -- must be 16 bytes")
		}
		if len(data) == 0 || len(data)%16 != 0 {
			return nil, opErr("")
		}
		buf := make([]byte, len(data))
		cipher.NewCBCDecrypter(block, p.iv).CryptBlocks(buf, data)
		pad := int(buf[len(buf)-1])
		if pad == 0 || pad > 16 {
			return nil, opErr("")
		}
		var bad byte
		for _, b := range buf[len(buf)-pad:] {
			bad |= b ^ byte(pad)
		}
		if bad != 0 {
			return nil, opErr("")
		}
		return buf[:len(buf)-pad], nil
	case algAESCTR:
		return aesCTR(block, p, data)
	case algAESGCM:
		tag := 128
		if p.hasTagLength {
			tag = p.tagLength
		}
		if !validGCMTag(tag) {
			return nil, opErr("The tag length is invalid: Must be 32, 64, 96, 104, 112, 120, or 128 bits")
		}
		tb := tag / 8
		if len(data) < tb {
			return nil, opErr("The provided data is too small.")
		}
		g, err := gcmFor(block, p.iv)
		if err != nil {
			return nil, err
		}
		if tb == 16 {
			out, err := g.Open(nil, p.iv, data, p.additionalData)
			if err != nil {
				return nil, opErr("")
			}
			if out == nil {
				out = []byte{}
			}
			return out, nil
		}
		// Truncated tag: GCM encryption is CTR mode, so sealing the
		// ciphertext yields the plaintext; sealing that gives the full tag
		// to compare with the truncated one.
		ct := data[:len(data)-tb]
		pt := g.Seal(nil, p.iv, ct, p.additionalData)[:len(ct)]
		full := g.Seal(nil, p.iv, pt, p.additionalData)[len(pt):]
		if subtle.ConstantTimeCompare(full[:tb], data[len(ct):]) != 1 {
			return nil, opErr("")
		}
		return pt, nil
	}
	return nil, notSupp("unsupported")
}

func gcmFor(block cipher.Block, iv []byte) (cipher.AEAD, error) {
	if len(iv) == 0 {
		return nil, opErr("The iv must not be empty")
	}
	var g cipher.AEAD
	var err error
	if len(iv) == 12 {
		g, err = cipher.NewGCM(block)
	} else {
		g, err = cipher.NewGCMWithNonceSize(block, len(iv))
	}
	if err != nil {
		return nil, opErr("AES-GCM setup failed")
	}
	return g, nil
}

// aesCTR implements AES-CTR with the rightmost p.length bits of the
// counter block as the counter (wrapping modulo 2^length).
func aesCTR(block cipher.Block, p *algParams, data []byte) ([]byte, error) {
	if len(p.counter) != 16 {
		return nil, opErr("The \"counter\" has an unexpected length -- must be 16 bytes")
	}
	n := p.length
	if n == 0 || n > 128 {
		return nil, opErr("The \"length\" member must be >= 1 and <= 128")
	}
	nblocks := (uint64(len(data)) + 15) / 16
	if n < 64 && nblocks > uint64(1)<<n {
		return nil, dataErr("The input is too large for the counter length.")
	}
	hi0 := binary.BigEndian.Uint64(p.counter[:8])
	lo0 := binary.BigEndian.Uint64(p.counter[8:])
	var mhi, mlo uint64 // mask of the counter bits
	switch {
	case n >= 128:
		mhi, mlo = ^uint64(0), ^uint64(0)
	case n > 64:
		mhi, mlo = (uint64(1)<<(n-64))-1, ^uint64(0)
	case n == 64:
		mlo = ^uint64(0)
	default:
		mlo = (uint64(1) << n) - 1
	}
	out := make([]byte, len(data))
	var ctrBlock, ks [16]byte
	chi, clo := hi0&mhi, lo0&mlo
	for off := 0; off < len(data); off += 16 {
		binary.BigEndian.PutUint64(ctrBlock[:8], hi0&^mhi|chi&mhi)
		binary.BigEndian.PutUint64(ctrBlock[8:], lo0&^mlo|clo&mlo)
		block.Encrypt(ks[:], ctrBlock[:])
		end := min(off+16, len(data))
		for i := off; i < end; i++ {
			out[i] = data[i] ^ ks[i-off]
		}
		// 128-bit increment, then wrap within the mask
		clo++
		if clo == 0 {
			chi++
		}
		chi &= mhi
		clo &= mlo
	}
	return out, nil
}

var kwIV = [8]byte{0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6, 0xA6}

// aesKWWrap is RFC 3394 key wrap.
func aesKWWrap(kek, pt []byte) ([]byte, error) {
	if len(pt) < 16 {
		return nil, opErr("The provided data is too small")
	}
	if len(pt)%8 != 0 {
		return nil, dataErr("The AES-KW input data length is invalid: not a multiple of 8 bytes")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, opErr("invalid AES key")
	}
	n := len(pt) / 8
	out := make([]byte, len(pt)+8)
	copy(out[:8], kwIV[:])
	copy(out[8:], pt)
	var b [16]byte
	for j := 0; j < 6; j++ {
		for i := 1; i <= n; i++ {
			copy(b[:8], out[:8])
			copy(b[8:], out[8*i:8*i+8])
			block.Encrypt(b[:], b[:])
			t := uint64(n*j + i)
			binary.BigEndian.PutUint64(out[:8], binary.BigEndian.Uint64(b[:8])^t)
			copy(out[8*i:8*i+8], b[8:])
		}
	}
	return out, nil
}

// aesKWUnwrap is RFC 3394 key unwrap.
func aesKWUnwrap(kek, ct []byte) ([]byte, error) {
	if len(ct) < 24 {
		return nil, opErr("The provided data is too small")
	}
	if len(ct)%8 != 0 {
		return nil, dataErr("The AES-KW input data length is invalid: not a multiple of 8 bytes")
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, opErr("invalid AES key")
	}
	n := len(ct)/8 - 1
	buf := append([]byte{}, ct...)
	var b [16]byte
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			t := uint64(n*j + i)
			binary.BigEndian.PutUint64(b[:8], binary.BigEndian.Uint64(buf[:8])^t)
			copy(b[8:], buf[8*i:8*i+8])
			block.Decrypt(b[:], b[:])
			copy(buf[:8], b[:8])
			copy(buf[8*i:8*i+8], b[8:])
		}
	}
	if subtle.ConstantTimeCompare(buf[:8], kwIV[:]) != 1 {
		return nil, opErr("")
	}
	return buf[8:], nil
}
