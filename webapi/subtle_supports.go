package webapi

// Web Crypto (Modern Algorithms draft): SubtleCrypto.supports(operation,
// algorithm, lengthOrAdditionalAlgorithm). It normalizes the algorithm
// like the operation would, refuses dictionary members the algorithm does
// not know, and then runs the parameter checks the operation makes before
// it needs a key or data (determineSupport); usages count as empty.

import (
	"errors"

	"browser/js"
)

// dictMembers lists the members (besides name) of each parameter
// dictionary, for checkUnknownParams.
var dictMembers = map[string][]string{
	"":                      nil,
	"AesCbcParams":          {"iv"},
	"AesCtrParams":          {"counter", "length"},
	"AesGcmParams":          {"additionalData", "iv", "tagLength"},
	"AesKeyGenParams":       {"length"},
	"AesDerivedKeyParams":   {"length"},
	"HmacImportParams":      {"hash", "length"},
	"HmacKeyGenParams":      {"hash", "length"},
	"RsaHashedKeyGenParams": {"hash", "modulusLength", "publicExponent"},
	"RsaHashedImportParams": {"hash"},
	"EcdsaParams":           {"hash"},
	"RsaPssParams":          {"saltLength"},
	"RsaOaepParams":         {"label"},
	"EcKeyGenParams":        {"namedCurve"},
	"EcKeyImportParams":     {"namedCurve"},
	"EcdhKeyDeriveParams":   {"public"},
	"HkdfParams":            {"hash", "info", "salt"},
	"Pbkdf2Params":          {"hash", "iterations", "salt"},
	"CShakeParams":          {"customization", "functionName", "outputLength"},
	"KmacKeyGenParams":      {"length"},
	"KmacImportParams":      {"length"},
	"KmacParams":            {"customization", "outputLength"},
	"ContextParams":         {"context"},
}

var supportedOps = map[string]string{
	"encrypt": opEncrypt, "decrypt": opDecrypt, "sign": opSign, "verify": opVerify, "digest": opDigest,
	"generateKey": opGenerate, "deriveKey": opDerive, "deriveBits": opDerive, "importKey": opImport,
	"exportKey": opExport, "wrapKey": opWrap, "unwrapKey": opUnwrap,
	"encapsulateKey": opEncap, "encapsulateBits": opEncap, "decapsulateKey": opDecap, "decapsulateBits": opDecap,
	"getPublicKey": "getPublicKey",
}

// optLen is a nullable length argument.
type optLen struct {
	n   int
	has bool
}

func (s *subtleState) supports(c *Call) js.Value {
	s.method = "supports"
	s.need(c, 2)
	op := c.Str(0)
	alg := c.Arg(1)
	third := c.Arg(2)
	var length optLen
	var additional js.Value = js.Undefined
	switch {
	case third.IsNullish():
	case third.IsObject() || third.IsString():
		additional = third
	default:
		length = optLen{int(s.enforceRangeArg(third, "length")), true}
	}
	if _, ok := supportedOps[op]; !ok {
		return Bool(false)
	}
	if !additional.IsUndefined() {
		switch op {
		case "deriveKey":
			ip, ok := s.tryNormalize(c, additional, opImport)
			if !ok || !s.determineSupport(opImport, ip, optLen{}) {
				return Bool(false)
			}
			if !s.checkSupport(c, opKeyLength, additional, optLen{}) {
				return Bool(false)
			}
			kp, ok := s.tryNormalize(c, additional, opKeyLength)
			if !ok {
				return Bool(false)
			}
			n, has, err := keyLength(kp)
			if err != nil {
				return Bool(false)
			}
			length = optLen{n, has}
			op = "deriveBits"
		case "unwrapKey":
			if !s.checkSupport(c, opImport, additional, optLen{}) {
				return Bool(false)
			}
		case "wrapKey":
			if !s.checkSupport(c, opExport, additional, optLen{}) {
				return Bool(false)
			}
		case "encapsulateKey", "decapsulateKey":
			if _, ok := s.tryNormalize(c, alg, opSharedLen); !ok {
				return Bool(false)
			}
			ip, ok := s.tryNormalize(c, additional, opImport)
			if !ok || !s.unknownParamsOK(c, additional, ip) || !s.determineSupport(opImport, ip, optLen{}) ||
				!rawSecretImportOK(ip, 256) {
				return Bool(false)
			}
		}
	}
	return Bool(s.checkSupport(c, supportedOps[op], alg, length))
}

// tryNormalize normalizes alg for op, reporting failure instead of
// throwing (a JS exception from a getter also counts as failure).
func (s *subtleState) tryNormalize(c *Call, alg js.Value, op string) (p *algParams, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			ts, isThrow := r.(throwSignal)
			var ie *js.InterruptedError
			if !isThrow || errors.As(ts.err, &ie) {
				panic(r)
			}
			p, ok = nil, false
		}
	}()
	return s.normalize(c, alg, op), true
}

// checkSupport is the draft's checkSupport(op, alg, length).
func (s *subtleState) checkSupport(c *Call, op string, alg js.Value, length optLen) bool {
	if op == "getPublicKey" {
		p, ok := s.tryNormalize(c, alg, opExport)
		return ok && s.unknownParamsOK(c, alg, p) && canDerivePublic(p.name)
	}
	p, ok := s.tryNormalize(c, alg, op)
	if !ok {
		switch op {
		case opWrap:
			return s.checkSupport(c, opEncrypt, alg, length)
		case opUnwrap:
			return s.checkSupport(c, opDecrypt, alg, length)
		}
		return false
	}
	return s.unknownParamsOK(c, alg, p) && s.determineSupport(op, p, length)
}

// unknownParamsOK is checkUnknownParams: every own enumerable string key
// of an algorithm object must be a member of its dictionary.
func (s *subtleState) unknownParamsOK(c *Call, alg js.Value, p *algParams) bool {
	o := alg.Object()
	if o == nil {
		return true
	}
	dict := algDict(p)
	keys, err := o.Keys(s.w.rt)
	if err != nil {
		return false
	}
	members := dictMembers[dict]
	for _, k := range keys {
		if k == "name" {
			continue
		}
		known := false
		for _, m := range members {
			if m == k {
				known = true
				break
			}
		}
		if !known {
			return false
		}
		if k == "hash" {
			hv := c.Get(o, "hash")
			if ho := hv.Object(); ho != nil {
				hk, err := ho.Keys(s.w.rt)
				if err != nil {
					return false
				}
				for _, x := range hk {
					if x != "name" {
						return false
					}
				}
			}
		}
	}
	return true
}

// algDict is the parameter dictionary p was normalized with.
func algDict(p *algParams) string {
	return p.dict
}

// determineSupport runs the checks op makes before it needs a key, data
// or usages.
func (s *subtleState) determineSupport(op string, p *algParams, length optLen) bool {
	switch op {
	case opEncrypt, opDecrypt:
		switch p.name {
		case algAESCBC:
			return len(p.iv) == 16
		case algAESCTR:
			return len(p.counter) == 16 && p.length >= 1 && p.length <= 128
		case algAESGCM:
			return len(p.iv) > 0 && (!p.hasTagLength || validGCMTag(p.tagLength))
		}
		return true
	case opSign, opVerify:
		switch p.name {
		case algKMAC128, algKMAC256:
			_, err := xofLength(p.outputLength)
			return err == nil
		case algMLDSA44, algMLDSA65, algMLDSA87:
			return len(p.context) <= 255
		}
		return true
	case opDigest:
		if p.name == algCSHAKE128 || p.name == algCSHAKE256 {
			_, err := xofLength(p.outputLength)
			return err == nil
		}
		return true
	case opGenerate:
		return generateParamsOK(p)
	case opImport:
		switch p.name {
		case algHMAC:
			return !p.hasLength || p.length > 0
		case algKMAC128, algKMAC256:
			return !p.hasLength || (p.length > 0 && p.length%8 == 0)
		}
		return true
	case opDerive:
		return deriveParamsOK(p, length)
	case opKeyLength:
		_, _, err := keyLength(p)
		return err == nil
	}
	// exportKey, wrapKey and unwrapKey (AES-KW), encapsulate, decapsulate
	return true
}

func generateParamsOK(p *algParams) bool {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		return aesLengthOK(p.length) == nil
	case algHMAC:
		return !p.hasLength || (p.length > 0 && p.length <= subtleMaxHMACBits)
	case algKMAC128, algKMAC256:
		n := kmacDefaultBits(p.name)
		if p.hasLength {
			n = p.length
		}
		return n > 0 && n%8 == 0 && n <= subtleMaxHMACBits
	case algRSASSA, algRSAPSS, algRSAOAEP:
		bits := p.modulusLength
		if bits < 256 || bits > rsaMaxGenBits || bits%8 != 0 || bits&^127 < rsaMinGoBits {
			return false
		}
		e := p.publicExponent
		for len(e) > 0 && e[0] == 0 {
			e = e[1:]
		}
		return (len(e) == 1 && e[0] == 3) || (len(e) == 3 && e[0] == 1 && e[1] == 0 && e[2] == 1)
	}
	return true
}

func deriveParamsOK(p *algParams, length optLen) bool {
	switch p.name {
	case algHKDF:
		return length.has && length.n%8 == 0 && length.n/8 <= 255*hashNew(p.hash)().Size()
	case algPBKDF2:
		if !length.has || length.n%8 != 0 || p.iterations == 0 {
			return false
		}
		h := hashNew(p.hash)().Size()
		n := length.n / 8
		blocks := uint64((n + h - 1) / h)
		return p.iterations <= subtleMaxPBKDF2Iterations && n <= subtleMaxPBKDF2Bytes && p.iterations*blocks <= subtleMaxPBKDF2Work
	case algECDH, algX25519:
		pk := p.public
		if pk == nil || pk.typ != keyPublic || pk.alg.name != p.name {
			return false
		}
		max := 256
		if p.name == algECDH {
			_, size, ok := ecCurve(pk.alg.namedCurve)
			if !ok {
				return false
			}
			max = 8 * size
		}
		return !length.has || length.n <= max
	}
	return false
}

// rawSecretImportOK reports whether importing bits of raw-secret key data
// with p can succeed (encapsulateKey and decapsulateKey).
func rawSecretImportOK(p *algParams, bits int) bool {
	switch p.name {
	case algAESCBC, algAESCTR, algAESGCM, algAESKW:
		return bits == 128 || bits == 192 || bits == 256
	case algHMAC:
		return !p.hasLength || (p.length <= bits && p.length > bits-8)
	case algKMAC128, algKMAC256:
		return !p.hasLength || (p.length <= bits && p.length > bits-8 && p.length%8 == 0)
	case algHKDF, algPBKDF2:
		return true
	}
	return false
}
