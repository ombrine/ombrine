package webapi

// Web Crypto: RSASSA-PKCS1-v1_5, RSA-PSS and RSA-OAEP on crypto/rsa.
//
// Bounds (as Chromium 156): generateKey accepts a modulusLength that is a
// multiple of 8 between 256 and 8192 bits, rounded down to a multiple of
// 128 as BoringSSL does, and a publicExponent of 3 or 65537
// (OperationError otherwise); imported keys may have at most 16384 bits
// (DataError). crypto/rsa refuses keys smaller than 1024 bits, so
// generating one, or using an imported one, fails with OperationError
// (Chromium accepts them from 256 bits).
//
// RSA-PSS with saltLength 0 cannot be expressed with crypto/rsa (0 means
// "auto"), so it is encoded here (EMSA-PSS, RFC 8017) over a math/big RSA
// operation; the private operation is blinded and checked with the public
// one.

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"math/big"
)

const (
	rsaMinGoBits  = 1024
	rsaMaxBits    = 16384
	rsaMaxGenBits = 8192
	rsaMaxDER     = 32 << 10
)

func rsaUsageMasks(name string) (pub, priv keyUsages) {
	if name == algRSAOAEP {
		return useEncrypt | useWrapKey, useDecrypt | useUnwrapKey
	}
	return useVerify, useSign
}

func rsaJWKAlg(name, hash string) string {
	switch name {
	case algRSASSA:
		return map[string]string{algSHA1: "RS1", algSHA256: "RS256", algSHA384: "RS384", algSHA512: "RS512"}[hash]
	case algRSAPSS:
		return map[string]string{algSHA1: "PS1", algSHA256: "PS256", algSHA384: "PS384", algSHA512: "PS512"}[hash]
	}
	return map[string]string{algSHA1: "RSA-OAEP", algSHA256: "RSA-OAEP-256", algSHA384: "RSA-OAEP-384", algSHA512: "RSA-OAEP-512"}[hash]
}

func rsaKeyAlg(p *algParams, pub *rsa.PublicKey) keyAlgorithm {
	return keyAlgorithm{name: p.name, hash: p.hash, modulusLength: pub.N.BitLen(), publicExponent: big.NewInt(int64(pub.E)).Bytes()}
}

func rsaGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	pubMask, privMask := rsaUsageMasks(p.name)
	if !usages.only(pubMask | privMask) {
		return nil, errBadUsages
	}
	bits := p.modulusLength
	if bits < 256 || bits > rsaMaxGenBits || bits%8 != 0 {
		return nil, opErr("The modulus length must be a multiple of 8 bits and >= 256 and <= 8192")
	}
	bits &^= 127
	e := new(big.Int).SetBytes(p.publicExponent)
	if !e.IsInt64() || (e.Int64() != 3 && e.Int64() != 65537) {
		return nil, opErr("The \"publicExponent\" must be either 3 or 65537")
	}
	if bits < rsaMinGoBits {
		return nil, opErr("RSA keys smaller than 1024 bits are not supported")
	}
	var priv *rsa.PrivateKey
	var err error
	if e.Int64() == 65537 {
		priv, err = rsa.GenerateKey(rand.Reader, bits)
	} else {
		priv, err = rsaGenerateE3(bits)
	}
	if err != nil {
		return nil, opErr("RSA key generation failed")
	}
	pu, pr := splitUsages(usages, pubMask, privMask)
	alg := rsaKeyAlg(p, &priv.PublicKey)
	return keyPair{
		pub:  &cryptoKey{typ: keyPublic, extractable: true, usages: pu, alg: alg, rsaPub: &priv.PublicKey},
		priv: &cryptoKey{typ: keyPrivate, extractable: extractable, usages: pr, alg: alg, rsaPriv: priv, rsaPub: &priv.PublicKey},
	}, nil
}

// rsaGenerateE3 generates a two-prime key with public exponent 3
// (rsa.GenerateKey always uses 65537).
func rsaGenerateE3(bits int) (*rsa.PrivateKey, error) {
	one := big.NewInt(1)
	three := big.NewInt(3)
	// a prime with p-1 coprime to 3 (p = 2 mod 3)
	prime := func(n int) (*big.Int, error) {
		for i := 0; i < 200; i++ {
			p, err := rand.Prime(rand.Reader, n)
			if err != nil {
				return nil, err
			}
			if new(big.Int).Mod(p, three).Int64() == 2 {
				return p, nil
			}
		}
		return nil, opErr("RSA key generation failed")
	}
	for tries := 0; tries < 20; tries++ {
		p, err := prime(bits - bits/2)
		if err != nil {
			return nil, err
		}
		q, err := prime(bits / 2)
		if err != nil {
			return nil, err
		}
		if p.Cmp(q) == 0 {
			continue
		}
		pm1 := new(big.Int).Sub(p, one)
		qm1 := new(big.Int).Sub(q, one)
		n := new(big.Int).Mul(p, q)
		if n.BitLen() != bits {
			continue
		}
		g := new(big.Int).GCD(nil, nil, pm1, qm1)
		lambda := new(big.Int).Div(new(big.Int).Mul(pm1, qm1), g)
		d := new(big.Int).ModInverse(three, lambda)
		if d == nil {
			continue
		}
		if p.Cmp(q) < 0 {
			p, q = q, p
		}
		priv := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: n, E: 3}, D: d, Primes: []*big.Int{p, q}}
		priv.Precompute()
		if err := priv.Validate(); err != nil {
			continue
		}
		return priv, nil
	}
	return nil, opErr("RSA key generation failed")
}

func rsaImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	pubMask, privMask := rsaUsageMasks(p.name)
	var pub *rsa.PublicKey
	var priv *rsa.PrivateKey
	switch format {
	case "spki":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if len(data) > rsaMaxDER {
			return nil, dataErr("The key data is too large")
		}
		k, err := x509.ParsePKIXPublicKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		var ok bool
		if pub, ok = k.(*rsa.PublicKey); !ok {
			return nil, dataErr("The key is not an RSA key")
		}
	case "pkcs8":
		if !usages.only(privMask) {
			return nil, errBadUsages
		}
		if len(data) > rsaMaxDER || pkcs8RSABits(data) > rsaMaxBits {
			return nil, dataErr("The key data is too large")
		}
		k, err := x509.ParsePKCS8PrivateKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		var ok bool
		if priv, ok = k.(*rsa.PrivateKey); !ok {
			return nil, dataErr("The key is not an RSA key")
		}
		pub = &priv.PublicKey
	case "jwk":
		var err error
		if j.has["d"] {
			if !usages.only(privMask) {
				return nil, errBadUsages
			}
		} else if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		use := "sig"
		if p.name == algRSAOAEP {
			use = "enc"
		}
		if err := j.check("RSA", usages, use, extractable); err != nil {
			return nil, err
		}
		if err := j.checkAlg(rsaJWKAlg(p.name, p.hash)); err != nil {
			return nil, err
		}
		if pub, priv, err = rsaFromJWK(j); err != nil {
			return nil, err
		}
	default:
		return nil, errBadFormat
	}
	if pub.N.BitLen() > rsaMaxBits {
		return nil, dataErr("RSA keys larger than 16384 bits are not supported")
	}
	k := &cryptoKey{typ: keyPublic, rsaPub: pub, alg: rsaKeyAlg(p, pub)}
	if priv != nil {
		k.typ, k.rsaPriv = keyPrivate, priv
	}
	return k, nil
}

// pkcs8RSABits returns the modulus size of a PKCS #8 RSA key (0 if it
// does not parse as one), so oversized keys are refused before
// x509.ParsePKCS8PrivateKey validates them (which costs a private-key
// operation).
func pkcs8RSABits(der []byte) int {
	var info struct {
		Version    int
		Algo       pkix.AlgorithmIdentifier
		PrivateKey []byte
	}
	if _, err := asn1.Unmarshal(der, &info); err != nil {
		return 0
	}
	var head struct {
		Version int
		N       *big.Int
	}
	if _, err := asn1.Unmarshal(info.PrivateKey, &head); err != nil || head.N == nil {
		return 0
	}
	return head.N.BitLen()
}

func jwkBigInt(j *jwkKey, name string) (*big.Int, error) {
	b, err := j.bytesOf(name)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b) > rsaMaxBits/8+1 {
		return nil, dataErr("The JWK member \"" + name + "\" has an invalid length")
	}
	return new(big.Int).SetBytes(b), nil
}

func rsaFromJWK(j *jwkKey) (*rsa.PublicKey, *rsa.PrivateKey, error) {
	if j.HasOth {
		return nil, nil, notSupp("Multi-prime RSA keys are not supported")
	}
	n, err := jwkBigInt(j, "n")
	if err != nil {
		return nil, nil, err
	}
	e, err := jwkBigInt(j, "e")
	if err != nil {
		return nil, nil, err
	}
	if !e.IsInt64() || e.Int64() < 2 || e.Int64() > 1<<31-1 || n.BitLen() > rsaMaxBits {
		return nil, nil, dataErr("Invalid RSA public key")
	}
	pub := &rsa.PublicKey{N: n, E: int(e.Int64())}
	if !j.has["d"] {
		return pub, nil, nil
	}
	var v [6]*big.Int
	for i, name := range []string{"d", "p", "q", "dp", "dq", "qi"} {
		if v[i], err = jwkBigInt(j, name); err != nil {
			return nil, nil, err
		}
	}
	priv := &rsa.PrivateKey{PublicKey: *pub, D: v[0], Primes: []*big.Int{v[1], v[2]}}
	if err := priv.Validate(); err != nil {
		return nil, nil, dataErr("Invalid RSA private key")
	}
	priv.Precompute()
	pc := priv.Precomputed
	if pc.Dp == nil || pc.Dp.Cmp(v[3]) != 0 || pc.Dq.Cmp(v[4]) != 0 || pc.Qinv.Cmp(v[5]) != 0 {
		return nil, nil, dataErr("Invalid RSA private key")
	}
	return &priv.PublicKey, priv, nil
}

func rsaExport(format string, k *cryptoKey) (any, error) {
	switch format {
	case "spki":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		b, err := x509.MarshalPKIXPublicKey(k.rsaPub)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "pkcs8":
		if k.typ != keyPrivate {
			return nil, errKeyType
		}
		b, err := x509.MarshalPKCS8PrivateKey(k.rsaPriv)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "jwk":
		m := map[string]any{"kty": "RSA", "alg": rsaJWKAlg(k.alg.name, k.alg.hash),
			"n": b64url(k.rsaPub.N.Bytes()), "e": b64url(big.NewInt(int64(k.rsaPub.E)).Bytes())}
		if pr := k.rsaPriv; pr != nil {
			if len(pr.Primes) != 2 {
				return nil, notSupp("Multi-prime RSA keys are not supported")
			}
			pc := pr.Precomputed
			one := big.NewInt(1)
			dp, dq, qi := pc.Dp, pc.Dq, pc.Qinv
			if dp == nil || dq == nil || qi == nil {
				p, q := pr.Primes[0], pr.Primes[1]
				dp = new(big.Int).Mod(pr.D, new(big.Int).Sub(p, one))
				dq = new(big.Int).Mod(pr.D, new(big.Int).Sub(q, one))
				qi = new(big.Int).ModInverse(q, p)
			}
			m["d"] = b64url(pr.D.Bytes())
			m["p"] = b64url(pr.Primes[0].Bytes())
			m["q"] = b64url(pr.Primes[1].Bytes())
			m["dp"] = b64url(dp.Bytes())
			m["dq"] = b64url(dq.Bytes())
			m["qi"] = b64url(qi.Bytes())
		}
		return jwkOut(k, m)
	}
	return nil, errBadExportFormat
}

func rsaUsable(k *cryptoKey) error {
	if k.alg.modulusLength < rsaMinGoBits {
		return opErr("RSA keys smaller than 1024 bits are not supported")
	}
	return nil
}

func rsaSign(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	if k.typ != keyPrivate {
		return nil, errKeyType
	}
	if err := rsaUsable(k); err != nil {
		return nil, err
	}
	h := cryptoHash(k.alg.hash)
	digest := digestBytes(k.alg.hash, data)
	var sig []byte
	var err error
	if p.name == algRSASSA {
		sig, err = rsa.SignPKCS1v15(nil, k.rsaPriv, h, digest)
	} else if p.saltLength == 0 {
		sig, err = rsaPSSSignNoSalt(k.rsaPriv, k.alg.hash, digest)
	} else {
		sig, err = rsa.SignPSS(rand.Reader, k.rsaPriv, h, digest, &rsa.PSSOptions{SaltLength: p.saltLength, Hash: h})
	}
	if err != nil {
		return nil, opErr("")
	}
	return sig, nil
}

func rsaVerify(p *algParams, k *cryptoKey, sig, data []byte) (bool, error) {
	if k.typ != keyPublic {
		return false, errKeyType
	}
	if err := rsaUsable(k); err != nil {
		return false, err
	}
	h := cryptoHash(k.alg.hash)
	digest := digestBytes(k.alg.hash, data)
	switch {
	case p.name == algRSASSA:
		return rsa.VerifyPKCS1v15(k.rsaPub, h, digest, sig) == nil, nil
	case p.saltLength == 0:
		return rsaPSSVerifyNoSalt(k.rsaPub, k.alg.hash, digest, sig), nil
	}
	return rsa.VerifyPSS(k.rsaPub, h, digest, sig, &rsa.PSSOptions{SaltLength: p.saltLength, Hash: h}) == nil, nil
}

func rsaOAEPEncrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	if k.typ != keyPublic {
		return nil, errKeyType
	}
	if err := rsaUsable(k); err != nil {
		return nil, err
	}
	out, err := rsa.EncryptOAEP(hashNew(k.alg.hash)(), rand.Reader, k.rsaPub, data, p.label)
	if err != nil {
		return nil, opErr("")
	}
	return out, nil
}

func rsaOAEPDecrypt(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	if k.typ != keyPrivate {
		return nil, errKeyType
	}
	if err := rsaUsable(k); err != nil {
		return nil, err
	}
	out, err := rsa.DecryptOAEP(hashNew(k.alg.hash)(), nil, k.rsaPriv, data, p.label)
	if err != nil {
		return nil, opErr("")
	}
	if out == nil {
		out = []byte{}
	}
	return out, nil
}

// mgf1XOR xors out with MGF1(seed) (RFC 8017 B.2.1).
func mgf1XOR(out []byte, hashName string, seed []byte) {
	var ctr [4]byte
	done := 0
	for done < len(out) {
		h := hashNew(hashName)()
		h.Write(seed)
		h.Write(ctr[:])
		d := h.Sum(nil)
		for i := 0; i < len(d) && done < len(out); i++ {
			out[done] ^= d[i]
			done++
		}
		for i := 3; i >= 0; i-- {
			ctr[i]++
			if ctr[i] != 0 {
				break
			}
		}
	}
}

// pssEncodeNoSalt is EMSA-PSS-ENCODE with an empty salt.
func pssEncodeNoSalt(hashName string, mHash []byte, emBits int) ([]byte, error) {
	hLen := len(mHash)
	emLen := (emBits + 7) / 8
	if emLen < hLen+2 {
		return nil, opErr("key too small")
	}
	m := make([]byte, 8+hLen)
	copy(m[8:], mHash)
	hh := hashNew(hashName)()
	hh.Write(m)
	h := hh.Sum(nil)
	db := make([]byte, emLen-hLen-1)
	db[len(db)-1] = 0x01
	mgf1XOR(db, hashName, h)
	db[0] &= 0xff >> (8*emLen - emBits)
	em := append(db, h...)
	return append(em, 0xbc), nil
}

// rsaPSSSignNoSalt signs with RSA-PSS and a zero-length salt.
func rsaPSSSignNoSalt(priv *rsa.PrivateKey, hashName string, mHash []byte) ([]byte, error) {
	n := priv.N
	em, err := pssEncodeNoSalt(hashName, mHash, n.BitLen()-1)
	if err != nil {
		return nil, err
	}
	m := new(big.Int).SetBytes(em)
	// blinded m^d mod n
	var r *big.Int
	for {
		r, err = rand.Int(rand.Reader, n)
		if err != nil {
			return nil, err
		}
		if r.Sign() > 0 && new(big.Int).GCD(nil, nil, r, n).Cmp(big.NewInt(1)) == 0 {
			break
		}
	}
	e := big.NewInt(int64(priv.E))
	c := new(big.Int).Mul(m, new(big.Int).Exp(r, e, n))
	c.Mod(c, n)
	s := new(big.Int).Exp(c, priv.D, n)
	s.Mul(s, new(big.Int).ModInverse(r, n))
	s.Mod(s, n)
	if new(big.Int).Exp(s, e, n).Cmp(m) != 0 {
		return nil, opErr("RSA signature check failed")
	}
	return s.FillBytes(make([]byte, (n.BitLen()+7)/8)), nil
}

// rsaPSSVerifyNoSalt verifies an RSA-PSS signature with a zero-length
// salt (EMSA-PSS-VERIFY).
func rsaPSSVerifyNoSalt(pub *rsa.PublicKey, hashName string, mHash, sig []byte) bool {
	n := pub.N
	k := (n.BitLen() + 7) / 8
	if len(sig) != k {
		return false
	}
	s := new(big.Int).SetBytes(sig)
	if s.Cmp(n) >= 0 {
		return false
	}
	emBits := n.BitLen() - 1
	emLen := (emBits + 7) / 8
	m := new(big.Int).Exp(s, big.NewInt(int64(pub.E)), n)
	if m.BitLen() > emLen*8 {
		return false
	}
	em := m.FillBytes(make([]byte, emLen))
	hLen := len(mHash)
	if emLen < hLen+2 || em[emLen-1] != 0xbc {
		return false
	}
	db := append([]byte{}, em[:emLen-hLen-1]...)
	h := em[emLen-hLen-1 : emLen-1]
	if db[0]&^(0xff>>(8*emLen-emBits)) != 0 {
		return false
	}
	mgf1XOR(db, hashName, h)
	db[0] &= 0xff >> (8*emLen - emBits)
	want := make([]byte, len(db))
	want[len(want)-1] = 0x01
	if !bytes.Equal(db, want) {
		return false
	}
	mm := make([]byte, 8+hLen)
	copy(mm[8:], mHash)
	hh := hashNew(hashName)()
	hh.Write(mm)
	return subtle.ConstantTimeCompare(hh.Sum(nil), h) == 1
}
