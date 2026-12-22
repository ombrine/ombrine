package webapi

// Web Crypto: algorithm registry and "normalize an algorithm" (WebIDL
// dictionary conversion of the per-operation parameter dictionaries).

import (
	"math"

	"browser/js"
)

// Canonical algorithm names.
const (
	algRSASSA  = "RSASSA-PKCS1-v1_5"
	algRSAPSS  = "RSA-PSS"
	algRSAOAEP = "RSA-OAEP"
	algECDSA   = "ECDSA"
	algECDH    = "ECDH"
	algAESCTR  = "AES-CTR"
	algAESCBC  = "AES-CBC"
	algAESGCM  = "AES-GCM"
	algAESKW   = "AES-KW"
	algHMAC    = "HMAC"
	algSHA1    = "SHA-1"
	algSHA256  = "SHA-256"
	algSHA384  = "SHA-384"
	algSHA512  = "SHA-512"
	algHKDF    = "HKDF"
	algPBKDF2  = "PBKDF2"
	algEd25519 = "Ed25519"
	algX25519  = "X25519"
)

var algNames = []string{algRSASSA, algRSAPSS, algRSAOAEP, algECDSA, algECDH, algAESCTR, algAESCBC, algAESGCM, algAESKW,
	algHMAC, algSHA1, algSHA256, algSHA384, algSHA512, algHKDF, algPBKDF2, algEd25519, algX25519}

// Operation names used for normalization.
const (
	opEncrypt   = "encrypt"
	opDecrypt   = "decrypt"
	opSign      = "sign"
	opVerify    = "verify"
	opDigest    = "digest"
	opGenerate  = "generateKey"
	opDerive    = "deriveBits"
	opImport    = "importKey"
	opWrap      = "wrapKey"
	opUnwrap    = "unwrapKey"
	opKeyLength = "get key length"
)

// algRegistry maps operation -> canonical name -> parameter dictionary.
var algRegistry = func() map[string]map[string]string {
	cipher := map[string]string{algRSAOAEP: "RsaOaepParams", algAESCTR: "AesCtrParams", algAESCBC: "AesCbcParams", algAESGCM: "AesGcmParams"}
	sig := map[string]string{algRSASSA: "", algRSAPSS: "RsaPssParams", algECDSA: "EcdsaParams", algEd25519: "", algHMAC: ""}
	return map[string]map[string]string{
		opEncrypt: cipher,
		opDecrypt: cipher,
		opSign:    sig,
		opVerify:  sig,
		opDigest:  {algSHA1: "", algSHA256: "", algSHA384: "", algSHA512: ""},
		opGenerate: {algRSASSA: "RsaHashedKeyGenParams", algRSAPSS: "RsaHashedKeyGenParams", algRSAOAEP: "RsaHashedKeyGenParams",
			algECDSA: "EcKeyGenParams", algECDH: "EcKeyGenParams", algEd25519: "", algX25519: "",
			algAESCTR: "AesKeyGenParams", algAESCBC: "AesKeyGenParams", algAESGCM: "AesKeyGenParams", algAESKW: "AesKeyGenParams",
			algHMAC: "HmacKeyGenParams"},
		opDerive: {algECDH: "EcdhKeyDeriveParams", algX25519: "EcdhKeyDeriveParams", algHKDF: "HkdfParams", algPBKDF2: "Pbkdf2Params"},
		opImport: {algRSASSA: "RsaHashedImportParams", algRSAPSS: "RsaHashedImportParams", algRSAOAEP: "RsaHashedImportParams",
			algECDSA: "EcKeyImportParams", algECDH: "EcKeyImportParams", algEd25519: "", algX25519: "",
			algAESCTR: "", algAESCBC: "", algAESGCM: "", algAESKW: "", algHMAC: "HmacImportParams", algHKDF: "", algPBKDF2: ""},
		opWrap:   {algAESKW: ""},
		opUnwrap: {algAESKW: ""},
		opKeyLength: {algAESCTR: "AesDerivedKeyParams", algAESCBC: "AesDerivedKeyParams", algAESGCM: "AesDerivedKeyParams",
			algAESKW: "AesDerivedKeyParams", algHMAC: "HmacImportParams", algHKDF: "", algPBKDF2: ""},
	}
}()

// algParams is a normalized algorithm: the canonical name plus the
// members of its parameter dictionary (copied out of JS).
type algParams struct {
	name string
	hash string // canonical hash name (HMAC, RSA*, ECDSA, HKDF, PBKDF2)

	iv, additionalData, counter, label, salt, info []byte
	hasAD, hasLabel                                bool
	tagLength                                      int
	hasTagLength                                   bool
	length                                         int // AES/HMAC key length, AES-CTR counter length
	hasLength                                      bool
	modulusLength                                  int
	publicExponent                                 []byte
	saltLength                                     int
	iterations                                     uint64
	namedCurve                                     string
	public                                         *cryptoKey
}

// lookupAlg finds the canonical name of a registered algorithm (known is
// set when the name is registered for some other operation).
func lookupAlg(op, name string) (canon, dict string, ok, known bool) {
	reg := algRegistry[op]
	for _, n := range algNames {
		if asciiEqualFold(n, name) {
			if dict, ok := reg[n]; ok {
				return n, dict, true, true
			}
			return n, "", false, true
		}
	}
	return "", "", false, false
}

// dictReader reads members of a parameter dictionary in WebIDL order.
type dictReader struct {
	s    *subtleState
	c    *Call
	o    *js.Object // nil: an algorithm given as a string
	dict string
}

func (d *dictReader) typeErr(member, msg string) {
	dict := d.dict
	if dict == "AesGcmParams" {
		dict = "AeadParams" // Chromium's name
	}
	d.c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': %s: %s: %s", d.s.method, dict, member, msg))
}

func (d *dictReader) get(key string) js.Value {
	if d.o == nil {
		return js.Undefined
	}
	return d.c.Get(d.o, key)
}

// buffer reads a BufferSource member (copied).
func (d *dictReader) buffer(key string, required bool) ([]byte, bool) {
	v := d.get(key)
	if v.IsUndefined() {
		if required {
			d.typeErr(key, "Missing required property")
		}
		return nil, false
	}
	b, ok, _ := d.s.w.BytesOf(v)
	if !ok {
		d.typeErr(key, "Not a BufferSource")
	}
	if b == nil {
		b = []byte{}
	}
	return b, true
}

// enforceRange reads an integer member with [EnforceRange].
func (d *dictReader) enforceRange(key string, max float64, required bool) (uint64, bool) {
	v := d.get(key)
	if v.IsUndefined() {
		if required {
			d.typeErr(key, "Missing required property")
		}
		return 0, false
	}
	f := d.s.w.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		d.typeErr(key, "Outside of numeric range")
	}
	f = math.Trunc(f)
	if f < 0 || f > max {
		d.typeErr(key, "Outside of numeric range")
	}
	return uint64(f), true
}

func (d *dictReader) value(key string, required bool) js.Value {
	v := d.get(key)
	if v.IsUndefined() && required {
		d.typeErr(key, "Missing required property")
	}
	return v
}

// normalize implements "normalize an algorithm". Errors are thrown (the
// caller turns them into a rejected promise).
func (s *subtleState) normalize(c *Call, alg js.Value, op string) *algParams {
	var o *js.Object
	var name string
	if alg.IsObject() {
		o = alg.Object()
		nv := c.Get(o, "name")
		if nv.IsUndefined() {
			c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Algorithm: name: Missing or not a string", s.method))
		}
		name = s.w.toStr(nv)
	} else {
		name = s.w.toStr(alg)
	}
	canon, dict, ok, known := lookupAlg(op, name)
	if !ok {
		msg := "Algorithm: Unrecognized name"
		if known {
			msg = canon + ": Unsupported operation: " + op
		}
		c.Throw(DOMErr("NotSupportedError", s.prefix()+msg))
	}
	p := &algParams{name: canon}
	d := &dictReader{s: s, c: c, o: o, dict: dict}
	var hashV js.Value = js.Undefined
	switch dict {
	case "":
	case "AesCbcParams":
		p.iv, _ = d.buffer("iv", true)
	case "AesCtrParams":
		p.counter, _ = d.buffer("counter", true)
		n, _ := d.enforceRange("length", 255, true)
		p.length, p.hasLength = int(n), true
	case "AesGcmParams":
		p.additionalData, p.hasAD = d.buffer("additionalData", false)
		p.iv, _ = d.buffer("iv", true)
		n, ok := d.enforceRange("tagLength", 255, false)
		p.tagLength, p.hasTagLength = int(n), ok
	case "AesKeyGenParams", "AesDerivedKeyParams":
		n, _ := d.enforceRange("length", 65535, true)
		p.length, p.hasLength = int(n), true
	case "HmacImportParams", "HmacKeyGenParams":
		hashV = d.value("hash", true)
		n, ok := d.enforceRange("length", 4294967295, false)
		p.length, p.hasLength = int(n), ok
	case "RsaHashedKeyGenParams":
		n, _ := d.enforceRange("modulusLength", 4294967295, true)
		p.modulusLength = int(n)
		ev := d.get("publicExponent")
		eo := ev.Object()
		var eb []byte
		var kind js.TypedArrayKind
		ok := false
		if eo != nil {
			eb, kind, ok = eo.TypedArrayBytes()
		}
		if !ok || kind != js.TypedUint8 {
			if eo == nil || !s.w.IsBufferSource(ev) || c.Call(s.w.helper("tag"), js.Undefined, ev).StringValue() != "[object Uint8Array]" {
				d.typeErr("publicExponent", "Missing or not a Uint8Array")
			}
		}
		p.publicExponent = append([]byte{}, eb...)
		hashV = d.value("hash", true)
	case "RsaHashedImportParams", "EcdsaParams":
		hashV = d.value("hash", true)
	case "RsaPssParams":
		n, _ := d.enforceRange("saltLength", 4294967295, true)
		p.saltLength = int(n)
	case "RsaOaepParams":
		p.label, p.hasLabel = d.buffer("label", false)
	case "EcKeyGenParams", "EcKeyImportParams":
		p.namedCurve = s.w.toStr(d.value("namedCurve", true))
		if _, _, ok := ecCurve(p.namedCurve); !ok {
			c.Throw(DOMErr("NotSupportedError", s.prefix()+dict+": Unrecognized namedCurve"))
		}
	case "EcdhKeyDeriveParams":
		pv := d.value("public", true)
		k := s.keyOf(pv)
		if k == nil {
			d.typeErr("public", "Must be a CryptoKey")
		}
		p.public = k
	case "HkdfParams":
		hashV = d.value("hash", true)
		p.info, _ = d.buffer("info", true)
		p.salt, _ = d.buffer("salt", true)
	case "Pbkdf2Params":
		hashV = d.value("hash", true)
		p.iterations, _ = d.enforceRange("iterations", 4294967295, true)
		p.salt, _ = d.buffer("salt", true)
	}
	if !hashV.IsUndefined() {
		p.hash = s.normalize(c, hashV, opDigest).name
	}
	return p
}
