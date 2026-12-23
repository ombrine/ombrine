package webapi

// Web Crypto (Modern Algorithms draft): ML-KEM-768/1024 (crypto/mlkem),
// ML-DSA-44/65/87 (crypto/mldsa) and the hybrid KEMs MLKEM768-P256,
// MLKEM768-X25519 and MLKEM1024-P384 of draft-irtf-cfrg-concrete-hybrid-
// kems (the combination crypto/hpke implements: SHAKE256 seed expansion,
// SHA3-256 combiner; built here from crypto/mlkem, crypto/ecdh and
// crypto/sha3 because crypto/hpke keeps encapsulation private).
//
// Formats: spki and pkcs8 (ML-KEM and ML-DSA; the seed-only private key
// encoding, the expanded and "both" encodings fail with NotSupportedError
// since the standard library exposes no expanded keys to compare), raw-
// public, raw-seed and jwk (kty "AKP", RFC 9964 pub/priv members).
//
// ML-KEM-512 and SLH-DSA are absent: the standard library does not
// implement them (webapi/TODO.md).

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/mldsa"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha3"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
)

// pqDERMax bounds the DER inputs of the spki and pkcs8 formats.
const pqDERMax = 16 << 10

// pqKey is the key material of an ML-KEM, ML-DSA or hybrid KEM key.
type pqKey struct {
	seed []byte              // private keys: the raw-seed form
	pub  []byte              // public key encoding (raw-public)
	dk   crypto.Decapsulator // KEM private key
	ek   crypto.Encapsulator // KEM public key
	sk   *mldsa.PrivateKey
	pk   *mldsa.PublicKey
}

// publicOnly returns the public half of q.
func (q *pqKey) publicOnly() *pqKey {
	return &pqKey{pub: q.pub, ek: q.ek, pk: q.pk}
}

// pqAlg describes one parameter set.
type pqAlg struct {
	kem     bool
	oid     asn1.ObjectIdentifier // nil: no spki/pkcs8 (hybrid KEMs)
	seedLen int
	newPriv func(seed []byte) (*pqKey, error)
	newPub  func(b []byte) (*pqKey, error)
}

var pqAlgs = map[string]*pqAlg{
	algMLKEM768: {kem: true, oid: asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 4, 2}, seedLen: mlkem.SeedSize,
		newPriv: func(seed []byte) (*pqKey, error) {
			dk, err := mlkem.NewDecapsulationKey768(seed)
			if err != nil {
				return nil, err
			}
			return kemKey(seed, dk), nil
		},
		newPub: func(b []byte) (*pqKey, error) {
			ek, err := mlkem.NewEncapsulationKey768(b)
			if err != nil {
				return nil, err
			}
			return &pqKey{pub: ek.Bytes(), ek: ek}, nil
		}},
	algMLKEM1024: {kem: true, oid: asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 4, 3}, seedLen: mlkem.SeedSize,
		newPriv: func(seed []byte) (*pqKey, error) {
			dk, err := mlkem.NewDecapsulationKey1024(seed)
			if err != nil {
				return nil, err
			}
			return kemKey(seed, dk), nil
		},
		newPub: func(b []byte) (*pqKey, error) {
			ek, err := mlkem.NewEncapsulationKey1024(b)
			if err != nil {
				return nil, err
			}
			return &pqKey{pub: ek.Bytes(), ek: ek}, nil
		}},
	algMLDSA44:    mldsaAlg(mldsa.MLDSA44(), 17),
	algMLDSA65:    mldsaAlg(mldsa.MLDSA65(), 18),
	algMLDSA87:    mldsaAlg(mldsa.MLDSA87(), 19),
	algMLKEM768P:  hybridAlg(hybridP256),
	algMLKEM768X:  hybridAlg(hybridX25519),
	algMLKEM1024P: hybridAlg(hybridP384),
}

func kemKey(seed []byte, dk crypto.Decapsulator) *pqKey {
	ek := dk.Encapsulator()
	return &pqKey{seed: append([]byte{}, seed...), pub: ek.Bytes(), dk: dk, ek: ek}
}

func mldsaAlg(params mldsa.Parameters, oidLast int) *pqAlg {
	return &pqAlg{oid: asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 3, oidLast}, seedLen: mldsa.PrivateKeySize,
		newPriv: func(seed []byte) (*pqKey, error) {
			sk, err := mldsa.NewPrivateKey(params, seed)
			if err != nil {
				return nil, err
			}
			pk := sk.PublicKey()
			return &pqKey{seed: append([]byte{}, seed...), pub: pk.Bytes(), sk: sk, pk: pk}, nil
		},
		newPub: func(b []byte) (*pqKey, error) {
			pk, err := mldsa.NewPublicKey(params, b)
			if err != nil {
				return nil, err
			}
			return &pqKey{pub: pk.Bytes(), pk: pk}, nil
		}}
}

func pqUsageMasks(a *pqAlg) (pub, priv keyUsages) {
	if a.kem {
		return useEncapsulateKey | useEncapsulateBits, useDecapsulateKey | useDecapsulateBits
	}
	return useVerify, useSign
}

func pqGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	a := pqAlgs[p.name]
	pubMask, privMask := pqUsageMasks(a)
	if !usages.only(pubMask | privMask) {
		return nil, errBadUsages
	}
	seed := make([]byte, a.seedLen)
	rand.Read(seed)
	q, err := a.newPriv(seed)
	if err != nil {
		return nil, opErr("key generation failed")
	}
	pu, pr := splitUsages(usages, pubMask, privMask)
	alg := keyAlgorithm{name: p.name}
	return keyPair{
		pub:  &cryptoKey{typ: keyPublic, extractable: true, usages: pu, alg: alg, pq: q.publicOnly()},
		priv: &cryptoKey{typ: keyPrivate, extractable: extractable, usages: pr, alg: alg, pq: q},
	}, nil
}

// spkiDER and pkcs8DER are the ASN.1 structures of the spki and pkcs8
// formats.
type spkiDER struct {
	Algorithm pkix.AlgorithmIdentifier
	PublicKey asn1.BitString
}

type pkcs8DER struct {
	Version    int
	Algorithm  pkix.AlgorithmIdentifier
	PrivateKey []byte
}

func parseDER(data []byte, v any) error {
	if len(data) > pqDERMax {
		return dataErr("Invalid keyData")
	}
	rest, err := asn1.Unmarshal(data, v)
	if err != nil || len(rest) != 0 {
		return dataErr("Invalid keyData")
	}
	return nil
}

// pqSeedFromPKCS8 extracts the seed of a seed-only ML-KEM/ML-DSA private
// key ([0] IMPLICIT OCTET STRING).
func pqSeedFromPKCS8(a *pqAlg, der []byte) ([]byte, error) {
	var pk pkcs8DER
	if err := parseDER(der, &pk); err != nil {
		return nil, err
	}
	if (pk.Version != 0 && pk.Version != 1) || !pk.Algorithm.Algorithm.Equal(a.oid) {
		return nil, dataErr("The key is not of the requested algorithm")
	}
	if len(pk.Algorithm.Parameters.FullBytes) != 0 {
		return nil, dataErr("Unexpected algorithm parameters")
	}
	var inner asn1.RawValue
	rest, err := asn1.Unmarshal(pk.PrivateKey, &inner)
	if err != nil || len(rest) != 0 {
		return nil, dataErr("Invalid private key")
	}
	switch {
	case inner.Class == asn1.ClassContextSpecific && inner.Tag == 0 && !inner.IsCompound:
		if len(inner.Bytes) != a.seedLen {
			return nil, dataErr("Invalid private key seed length")
		}
		return inner.Bytes, nil
	case inner.Class == asn1.ClassUniversal && (inner.Tag == asn1.TagOctetString || inner.Tag == asn1.TagSequence):
		return nil, notSupp("Only the seed private key format is supported")
	}
	return nil, dataErr("Invalid private key")
}

func pqImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	a := pqAlgs[p.name]
	pubMask, privMask := pqUsageMasks(a)
	var q *pqKey
	var err error
	priv := func(seed []byte) error {
		if len(seed) != a.seedLen {
			return dataErr("Invalid seed length")
		}
		if q, err = a.newPriv(seed); err != nil {
			return dataErr("Invalid private key")
		}
		return nil
	}
	pub := func(b []byte) error {
		if q, err = a.newPub(b); err != nil {
			return dataErr("Invalid public key")
		}
		return nil
	}
	switch format {
	case "spki":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if a.oid == nil {
			return nil, errBadFormat
		}
		var sp spkiDER
		if err := parseDER(data, &sp); err != nil {
			return nil, err
		}
		if !sp.Algorithm.Algorithm.Equal(a.oid) {
			return nil, dataErr("The key is not of the requested algorithm")
		}
		if len(sp.Algorithm.Parameters.FullBytes) != 0 {
			return nil, dataErr("Unexpected algorithm parameters")
		}
		if sp.PublicKey.BitLength%8 != 0 {
			return nil, dataErr("Invalid public key")
		}
		if err := pub(sp.PublicKey.Bytes); err != nil {
			return nil, err
		}
	case "pkcs8":
		if !usages.only(privMask) {
			return nil, errBadUsages
		}
		if a.oid == nil {
			return nil, errBadFormat
		}
		seed, err := pqSeedFromPKCS8(a, data)
		if err != nil {
			return nil, err
		}
		if err := priv(seed); err != nil {
			return nil, err
		}
	case "raw-public":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if err := pub(data); err != nil {
			return nil, err
		}
	case "raw-seed":
		if !usages.only(privMask) {
			return nil, errBadUsages
		}
		if err := priv(data); err != nil {
			return nil, err
		}
	case "jwk":
		if j.has["priv"] {
			if !usages.only(privMask) {
				return nil, errBadUsages
			}
		} else if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		use := "sig"
		if a.kem {
			use = "enc"
		}
		if j.Kty != "AKP" {
			return nil, dataErr("The JWK \"kty\" member was not \"AKP\"")
		}
		if !j.has["alg"] || j.Alg != p.name {
			return nil, dataErr("The JWK \"alg\" member was not \"" + p.name + "\"")
		}
		if err := j.check("AKP", usages, use, extractable); err != nil {
			return nil, err
		}
		pb, err := j.bytesOf("pub")
		if err != nil {
			return nil, err
		}
		if j.has["priv"] {
			seed, err := j.bytesOf("priv")
			if err != nil {
				return nil, err
			}
			if err := priv(seed); err != nil {
				return nil, err
			}
			if !bytes.Equal(q.pub, pb) {
				return nil, dataErr("The JWK's public key does not match its private key")
			}
		} else if err := pub(pb); err != nil {
			return nil, err
		}
	default:
		return nil, errBadFormat
	}
	k := &cryptoKey{typ: keyPublic, alg: keyAlgorithm{name: p.name}, pq: q}
	if q.seed != nil {
		k.typ = keyPrivate
	}
	return k, nil
}

func pqExport(format string, k *cryptoKey) (any, error) {
	a := pqAlgs[k.alg.name]
	q := k.pq
	switch format {
	case "spki", "raw-public":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		if format == "raw-public" {
			return append([]byte{}, q.pub...), nil
		}
		if a.oid == nil {
			return nil, errBadExportFormat
		}
		b, err := asn1.Marshal(spkiDER{Algorithm: pkix.AlgorithmIdentifier{Algorithm: a.oid},
			PublicKey: asn1.BitString{Bytes: q.pub, BitLength: 8 * len(q.pub)}})
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "pkcs8", "raw-seed":
		if k.typ != keyPrivate {
			return nil, errKeyType
		}
		if format == "raw-seed" {
			return append([]byte{}, q.seed...), nil
		}
		if a.oid == nil {
			return nil, errBadExportFormat
		}
		inner, err := asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, Bytes: q.seed})
		if err != nil {
			return nil, opErr("export failed")
		}
		b, err := asn1.Marshal(pkcs8DER{Algorithm: pkix.AlgorithmIdentifier{Algorithm: a.oid}, PrivateKey: inner})
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "jwk":
		m := map[string]any{"kty": "AKP", "alg": k.alg.name, "pub": b64url(q.pub)}
		if k.typ == keyPrivate {
			m["priv"] = b64url(q.seed)
		}
		return jwkOut(k, m)
	}
	return nil, errBadExportFormat
}

// ---------------------------------------------------------------------------
// ML-DSA

func mldsaOptions(p *algParams) (*mldsa.Options, error) {
	if len(p.context) > 255 {
		return nil, opErr("The context must be at most 255 bytes long")
	}
	return &mldsa.Options{Context: string(p.context)}, nil
}

func mldsaSign(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	opts, err := mldsaOptions(p)
	if err != nil {
		return nil, err
	}
	if k.typ != keyPrivate {
		return nil, errKeyType
	}
	sig, err := k.pq.sk.Sign(nil, data, opts)
	if err != nil {
		return nil, opErr("signing failed")
	}
	return sig, nil
}

func mldsaVerify(p *algParams, k *cryptoKey, sig, data []byte) (bool, error) {
	opts, err := mldsaOptions(p)
	if err != nil {
		return false, err
	}
	if k.typ != keyPublic {
		return false, errKeyType
	}
	return mldsa.Verify(k.pq.pk, data, sig, opts) == nil, nil
}

// ---------------------------------------------------------------------------
// Encapsulation

// encapsulated is the result of encapsulateBits (or the bits of
// encapsulateKey before the shared key is imported).
type encapsulated struct{ sharedKey, ciphertext []byte }

// encapsulatedKey is the result of encapsulateKey.
type encapsulatedKey struct {
	sharedKey  *cryptoKey
	ciphertext []byte
}

func kemEncapsulate(k *cryptoKey) (encapsulated, error) {
	if k.typ != keyPublic || k.pq == nil || k.pq.ek == nil {
		return encapsulated{}, errKeyType
	}
	ss, ct := k.pq.ek.Encapsulate()
	if ss == nil {
		return encapsulated{}, opErr("encapsulation failed")
	}
	return encapsulated{ss, ct}, nil
}

func kemDecapsulate(k *cryptoKey, ct []byte) ([]byte, error) {
	if k.typ != keyPrivate || k.pq == nil || k.pq.dk == nil {
		return nil, errKeyType
	}
	ss, err := k.pq.dk.Decapsulate(ct)
	if err != nil {
		return nil, opErr("decapsulation failed")
	}
	return ss, nil
}

// ---------------------------------------------------------------------------
// Hybrid KEMs

type hybridParams struct {
	label    string
	curve    ecdh.Curve
	seedT    int // bytes of SHAKE256 output per curve private key attempt
	pqPriv   func(seed []byte) (crypto.Decapsulator, error)
	pqPub    func(b []byte) (crypto.Encapsulator, error)
	pqPubLen int
	pqCTLen  int
	tPubLen  int
}

var (
	hybridX25519 = &hybridParams{label: "\\.//^\\", curve: ecdh.X25519(), seedT: 32,
		pqPriv: mlkem768Priv, pqPub: mlkem768Pub, pqPubLen: mlkem.EncapsulationKeySize768, pqCTLen: mlkem.CiphertextSize768, tPubLen: 32}
	hybridP256 = &hybridParams{label: "MLKEM768-P256", curve: ecdh.P256(), seedT: 32,
		pqPriv: mlkem768Priv, pqPub: mlkem768Pub, pqPubLen: mlkem.EncapsulationKeySize768, pqCTLen: mlkem.CiphertextSize768, tPubLen: 65}
	hybridP384 = &hybridParams{label: "MLKEM1024-P384", curve: ecdh.P384(), seedT: 48,
		pqPriv: mlkem1024Priv, pqPub: mlkem1024Pub, pqPubLen: mlkem.EncapsulationKeySize1024, pqCTLen: mlkem.CiphertextSize1024, tPubLen: 97}
)

func mlkem768Priv(seed []byte) (crypto.Decapsulator, error) {
	return mlkem.NewDecapsulationKey768(seed)
}
func mlkem768Pub(b []byte) (crypto.Encapsulator, error) { return mlkem.NewEncapsulationKey768(b) }
func mlkem1024Priv(seed []byte) (crypto.Decapsulator, error) {
	return mlkem.NewDecapsulationKey1024(seed)
}
func mlkem1024Pub(b []byte) (crypto.Encapsulator, error) { return mlkem.NewEncapsulationKey1024(b) }

func hybridAlg(h *hybridParams) *pqAlg {
	return &pqAlg{kem: true, seedLen: 32,
		newPriv: func(seed []byte) (*pqKey, error) {
			dk, err := h.newPrivate(seed)
			if err != nil {
				return nil, err
			}
			return kemKey(seed, dk), nil
		},
		newPub: func(b []byte) (*pqKey, error) {
			ek, err := h.newPublic(b)
			if err != nil {
				return nil, err
			}
			return &pqKey{pub: ek.Bytes(), ek: ek}, nil
		}}
}

type hybridPub struct {
	h  *hybridParams
	pq crypto.Encapsulator
	t  *ecdh.PublicKey
}

type hybridPriv struct {
	h   *hybridParams
	pq  crypto.Decapsulator
	t   *ecdh.PrivateKey
	pub *hybridPub
}

var errHybrid = errors.New("invalid hybrid KEM key")

func (h *hybridParams) newPublic(b []byte) (*hybridPub, error) {
	if len(b) != h.pqPubLen+h.tPubLen {
		return nil, errHybrid
	}
	pq, err := h.pqPub(b[:h.pqPubLen])
	if err != nil {
		return nil, err
	}
	t, err := h.curve.NewPublicKey(b[h.pqPubLen:])
	if err != nil {
		return nil, err
	}
	return &hybridPub{h, pq, t}, nil
}

// newPrivate expands a 32-byte seed with SHAKE256 into the ML-KEM seed
// and a curve private key (rejection sampling for the NIST curves).
func (h *hybridParams) newPrivate(seed []byte) (*hybridPriv, error) {
	if len(seed) != 32 {
		return nil, errHybrid
	}
	x := sha3.NewSHAKE256()
	x.Write(seed)
	seedPQ := make([]byte, mlkem.SeedSize)
	x.Read(seedPQ)
	pq, err := h.pqPriv(seedPQ)
	if err != nil {
		return nil, err
	}
	st := make([]byte, h.seedT)
	for range 1000 { // a failure has probability < 2^-32 per attempt
		x.Read(st)
		t, err := h.curve.NewPrivateKey(st)
		if err != nil {
			continue
		}
		return &hybridPriv{h: h, pq: pq, t: t, pub: &hybridPub{h, pq.Encapsulator(), t.PublicKey()}}, nil
	}
	return nil, errHybrid
}

func (h *hybridParams) combine(ssPQ, ssT, ctT, ekT []byte) []byte {
	d := sha3.New256()
	d.Write(ssPQ)
	d.Write(ssT)
	d.Write(ctT)
	d.Write(ekT)
	d.Write([]byte(h.label))
	return d.Sum(nil)
}

func (k *hybridPub) Bytes() []byte { return append(k.pq.Bytes(), k.t.Bytes()...) }

// Encapsulate returns nil values on failure (kemEncapsulate reports an
// OperationError).
func (k *hybridPub) Encapsulate() (sharedKey, ciphertext []byte) {
	e, err := k.h.curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil
	}
	ssT, err := e.ECDH(k.t)
	if err != nil {
		return nil, nil
	}
	ctT := e.PublicKey().Bytes()
	ssPQ, ctPQ := k.pq.Encapsulate()
	return k.h.combine(ssPQ, ssT, ctT, k.t.Bytes()), append(ctPQ, ctT...)
}

func (k *hybridPriv) Encapsulator() crypto.Encapsulator { return k.pub }

func (k *hybridPriv) Decapsulate(ct []byte) ([]byte, error) {
	h := k.h
	if len(ct) != h.pqCTLen+h.tPubLen {
		return nil, errHybrid
	}
	ctPQ, ctT := ct[:h.pqCTLen], ct[h.pqCTLen:]
	ssPQ, err := k.pq.Decapsulate(ctPQ)
	if err != nil {
		return nil, err
	}
	pub, err := h.curve.NewPublicKey(ctT)
	if err != nil {
		return nil, err
	}
	ssT, err := k.t.ECDH(pub)
	if err != nil {
		return nil, err
	}
	return h.combine(ssPQ, ssT, ctT, k.t.PublicKey().Bytes()), nil
}
