package webapi

// Web Crypto: the Go side of CryptoKey (subtle.go has the bindings).
// A cryptoKey is immutable once created, so worker goroutines may read it
// while the event loop wraps it; every JS wrapper (one per window and per
// structured clone) is a keyHandle that caches its algorithm and usages
// objects.

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"

	"browser/js"
)

// Key usages as a bit set; the bit order is the order in which CryptoKey
// usages are reported (as in Chromium).
type keyUsages uint16

const (
	useEncrypt keyUsages = 1 << iota
	useDecrypt
	useSign
	useVerify
	useDeriveKey
	useDeriveBits
	useWrapKey
	useUnwrapKey
	useEncapsulateKey // Modern Algorithms draft (ML-KEM)
	useEncapsulateBits
	useDecapsulateKey
	useDecapsulateBits
)

var usageNames = []string{"encrypt", "decrypt", "sign", "verify", "deriveKey", "deriveBits", "wrapKey", "unwrapKey",
	"encapsulateKey", "encapsulateBits", "decapsulateKey", "decapsulateBits"}

func usageBit(s string) (keyUsages, bool) {
	for i, n := range usageNames {
		if n == s {
			return 1 << i, true
		}
	}
	return 0, false
}

func (u keyUsages) list() []string {
	out := []string{}
	for i, n := range usageNames {
		if u&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return out
}

func (u keyUsages) has(b keyUsages) bool { return u&b != 0 }

// only reports whether u has no usage outside allowed.
func (u keyUsages) only(allowed keyUsages) bool { return u&^allowed == 0 }

// keyAlgorithm is the [[algorithm]] slot of a key.
type keyAlgorithm struct {
	name           string
	length         int    // AES, HMAC (bits)
	hash           string // HMAC, RSA*
	modulusLength  int    // RSA*
	publicExponent []byte // RSA* (big-endian, minimal)
	namedCurve     string // ECDSA, ECDH
}

const (
	keySecret  = "secret"
	keyPublic  = "public"
	keyPrivate = "private"
)

type cryptoKey struct {
	typ         string
	extractable bool
	usages      keyUsages
	alg         keyAlgorithm

	secret  []byte // AES, HMAC, HKDF, PBKDF2
	rsaPriv *rsa.PrivateKey
	rsaPub  *rsa.PublicKey
	ecPriv  *ecdsa.PrivateKey // ECDSA and ECDH
	ecPub   *ecdsa.PublicKey
	xPriv   *ecdh.PrivateKey // X25519
	xPub    *ecdh.PublicKey
	edPriv  ed25519.PrivateKey
	edPub   ed25519.PublicKey
	pq      *pqKey // ML-KEM, ML-DSA, hybrid KEMs (subtle_pq.go)
}

// keyPair is the result of generating an asymmetric key.
type keyPair struct{ pub, priv *cryptoKey }

// keyHandle is the host value of a CryptoKey wrapper.
type keyHandle struct {
	k      *cryptoKey
	alg    js.Value // cached algorithm object (undefined until first get)
	usages js.Value
}

// wrapKey creates a new CryptoKey object for k.
func (s *subtleState) wrapKeyObj(k *cryptoKey) js.Value {
	w := s.w
	return w.rt.NewHostObject(s.keyClass.JS, &keyHandle{k: k, alg: js.Undefined, usages: js.Undefined}).Value()
}

// keyOf returns the cryptoKey of a CryptoKey object (nil otherwise).
func (s *subtleState) keyOf(v js.Value) *cryptoKey {
	o := v.Object()
	if o == nil {
		return nil
	}
	if h, ok := o.Host().(*keyHandle); ok && s.keyClass.JS.InstanceOf(o) {
		return h.k
	}
	return nil
}

// algorithmObject builds the KeyAlgorithm dictionary of k (property order
// as in Chromium).
func (s *subtleState) algorithmObject(k *cryptoKey) js.Value {
	w := s.w
	a := k.alg
	o := w.rt.NewObject()
	def := func(key string, v js.Value) { o.DefineDataProperty(key, v, true, true, true) }
	hashObj := func(h string) js.Value {
		ho := w.rt.NewObject()
		ho.DefineDataProperty("name", Str(h), true, true, true)
		return ho.Value()
	}
	def("name", Str(a.name))
	switch a.name {
	case "AES-CTR", "AES-CBC", "AES-GCM", "AES-KW":
		def("length", Int(a.length))
	case "HMAC":
		def("hash", hashObj(a.hash))
		def("length", Int(a.length))
	case "RSASSA-PKCS1-v1_5", "RSA-PSS", "RSA-OAEP":
		def("hash", hashObj(a.hash))
		def("modulusLength", Int(a.modulusLength))
		def("publicExponent", w.rt.NewUint8Array(append([]byte(nil), a.publicExponent...)).Value())
	case "ECDSA", "ECDH":
		def("namedCurve", Str(a.namedCurve))
	case algKMAC128, algKMAC256:
		def("length", Int(a.length))
	}
	return o.Value()
}

// asciiEqualFold compares ASCII case-insensitively (algorithm names).
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}
