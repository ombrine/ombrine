package webapi

// Web Crypto: dispatch of the operations to the algorithm implementations.
// Everything here is pure Go (no JS values) and runs on worker goroutines.

import (
	"context"
	"crypto"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"hash"
)

func opErr(msg string) error     { return DOMErr("OperationError", msg) }
func dataErr(msg string) error   { return DOMErr("DataError", msg) }
func syntaxErr(msg string) error { return DOMErr("SyntaxError", msg) }
func accessErr(msg string) error { return DOMErr("InvalidAccessError", msg) }
func notSupp(msg string) error   { return DOMErr("NotSupportedError", msg) }

var errKeyType = accessErr("The key is not of the expected type")
var errBadUsages = syntaxErr("Cannot create a key using the specified key usages.")
var errBadFormat = notSupp("Unsupported import key format for algorithm")
var errBadExportFormat = notSupp("Unsupported export key format for algorithm")

// Hash helpers.

func hashNew(name string) func() hash.Hash {
	switch name {
	case algSHA1:
		return sha1.New
	case algSHA256:
		return sha256.New
	case algSHA384:
		return sha512.New384
	case algSHA512:
		return sha512.New
	}
	return sha256.New
}

func cryptoHash(name string) crypto.Hash {
	switch name {
	case algSHA1:
		return crypto.SHA1
	case algSHA384:
		return crypto.SHA384
	case algSHA512:
		return crypto.SHA512
	}
	return crypto.SHA256
}

// hashBlockBits is the block size of the hash in bits (default HMAC key
// length).
func hashBlockBits(name string) int {
	switch name {
	case algSHA384, algSHA512:
		return 1024
	}
	return 512
}

func digestBytes(name string, data []byte) []byte {
	h := hashNew(name)()
	h.Write(data)
	return h.Sum(nil)
}

func doEncrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM:
		return aesEncrypt(p, k, data)
	case algRSAOAEP:
		return rsaOAEPEncrypt(p, k, data)
	}
	return nil, notSupp("Algorithm does not support encrypt")
}

func doDecrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM:
		return aesDecrypt(p, k, data)
	case algRSAOAEP:
		return rsaOAEPDecrypt(p, k, data)
	}
	return nil, notSupp("Algorithm does not support decrypt")
}

// doDigest computes digest(p, data).
func doDigest(p *algParams, data []byte) ([]byte, error) {
	switch p.name {
	case algSHA3_256, algSHA3_384, algSHA3_512, algCSHAKE128, algCSHAKE256:
		return sha3Digest(p, data)
	}
	return digestBytes(p.name, data), nil
}

func doSign(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	switch p.name {
	case algKMAC128, algKMAC256:
		return kmacSign(p, k, data)
	case algMLDSA44, algMLDSA65, algMLDSA87:
		return mldsaSign(p, k, data)
	case algHMAC:
		return hmacSign(k, data), nil
	case algRSASSA, algRSAPSS:
		return rsaSign(p, k, data)
	case algECDSA:
		return ecdsaSign(p, k, data)
	case algEd25519:
		return ed25519Sign(k, data)
	}
	return nil, notSupp("Algorithm does not support sign")
}

func doVerify(p *algParams, k *cryptoKey, sig, data []byte) (bool, error) {
	switch p.name {
	case algKMAC128, algKMAC256:
		return kmacVerify(p, k, sig, data)
	case algMLDSA44, algMLDSA65, algMLDSA87:
		return mldsaVerify(p, k, sig, data)
	case algHMAC:
		return hmacVerify(k, sig, data), nil
	case algRSASSA, algRSAPSS:
		return rsaVerify(p, k, sig, data)
	case algECDSA:
		return ecdsaVerify(p, k, sig, data)
	case algEd25519:
		return ed25519Verify(k, sig, data)
	}
	return false, notSupp("Algorithm does not support verify")
}

func doGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		return aesGenerate(p, extractable, usages)
	case algHMAC:
		return hmacGenerate(p, extractable, usages)
	case algRSASSA, algRSAPSS, algRSAOAEP:
		return rsaGenerate(p, extractable, usages)
	case algECDSA, algECDH:
		return ecGenerate(p, extractable, usages)
	case algEd25519, algX25519:
		return okpGenerate(p, extractable, usages)
	case algKMAC128, algKMAC256:
		return kmacGenerate(p, extractable, usages)
	}
	if pqAlgs[p.name] != nil {
		return pqGenerate(p, extractable, usages)
	}
	return nil, notSupp("Algorithm does not support generateKey")
}

// doImport imports raw/spki/pkcs8 data or a JWK (jwk non-nil iff format
// is "jwk").
func doImport(p *algParams, format string, data []byte, jwk *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	if format == "jwk" && jwk == nil {
		return nil, dataErr("Invalid JWK")
	}
	if (format == "raw-private" || format == "raw-seed") && pqAlgs[p.name] == nil {
		return nil, errBadFormat
	}
	var k *cryptoKey
	var err error
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		k, err = aesImport(p, format, data, jwk, extractable, usages)
	case algHMAC:
		k, err = hmacImport(p, format, data, jwk, extractable, usages)
	case algHKDF, algPBKDF2:
		k, err = kdfImport(p, format, data, extractable, usages)
	case algRSASSA, algRSAPSS, algRSAOAEP:
		k, err = rsaImport(p, format, data, jwk, extractable, usages)
	case algECDSA, algECDH:
		k, err = ecImport(p, format, data, jwk, extractable, usages)
	case algEd25519, algX25519:
		k, err = okpImport(p, format, data, jwk, extractable, usages)
	case algKMAC128, algKMAC256:
		k, err = kmacImport(p, format, data, jwk, extractable, usages)
	case algMLKEM768, algMLKEM1024, algMLKEM768P, algMLKEM768X, algMLKEM1024P, algMLDSA44, algMLDSA65, algMLDSA87:
		k, err = pqImport(p, format, data, jwk, extractable, usages)
	default:
		return nil, notSupp("Algorithm does not support importKey")
	}
	if err != nil {
		return nil, err
	}
	k.extractable = extractable
	k.usages = usages
	return k, nil
}

// doExport returns []byte or jwkJSON.
func doExport(format string, k *cryptoKey) (any, error) {
	if k.pq != nil {
		return pqExport(format, k)
	}
	switch format {
	case "raw-private", "raw-seed":
		return nil, errBadExportFormat
	case "raw-secret":
		if k.typ != keySecret {
			return nil, errBadExportFormat
		}
	case "raw-public":
		if k.typ == keySecret {
			return nil, errBadExportFormat
		}
	}
	switch k.alg.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		return aesExport(format, k)
	case algHMAC:
		return hmacExport(format, k)
	case algRSASSA, algRSAPSS, algRSAOAEP:
		return rsaExport(format, k)
	case algECDSA, algECDH:
		return ecExport(format, k)
	case algEd25519, algX25519:
		return okpExport(format, k)
	case algKMAC128, algKMAC256:
		return kmacExport(format, k)
	}
	return nil, notSupp("Algorithm does not support exportKey")
}

func doDeriveBits(ctx context.Context, p *algParams, k *cryptoKey, length int, hasLength bool) ([]byte, error) {
	switch p.name {
	case algHKDF:
		return hkdfDerive(p, k, length, hasLength)
	case algPBKDF2:
		return pbkdf2Derive(ctx, p, k, length, hasLength)
	case algECDH:
		return ecdhDerive(p, k, length, hasLength)
	case algX25519:
		return x25519Derive(p, k, length, hasLength)
	}
	return nil, notSupp("Algorithm does not support deriveBits")
}

// keyLength is "get key length" (hasLength false: null).
func keyLength(p *algParams) (int, bool, error) {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		if err := aesLengthOK(p.length); err != nil {
			return 0, false, err
		}
		return p.length, true, nil
	case algHMAC:
		if !p.hasLength {
			return hashBlockBits(p.hash), true, nil
		}
		if p.length == 0 {
			return 0, false, TypeErr("HMAC key length must not be zero")
		}
		return p.length, true, nil
	case algHKDF, algPBKDF2:
		return 0, false, nil
	case algKMAC128, algKMAC256:
		if p.hasLength {
			return p.length, true, nil
		}
		return kmacDefaultBits(p.name), true, nil
	}
	return 0, false, notSupp("Algorithm does not support get key length")
}

// truncateBits returns the first n bits of b (n <= 8*len(b)), with the
// unused low bits of the last byte cleared.
func truncateBits(b []byte, n int) []byte {
	out := append([]byte{}, b[:(n+7)/8]...)
	if r := n % 8; r != 0 {
		out[len(out)-1] &= byte(0xff << (8 - r))
	}
	return out
}

// splitUsages computes the usages of a generated key pair.
func splitUsages(usages, pubMask, privMask keyUsages) (pub, priv keyUsages) {
	return usages & pubMask, usages & privMask
}
