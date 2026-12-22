package webapi

// Web Crypto: ECDSA and ECDH on P-256/P-384/P-521, Ed25519 and X25519.
// ECDSA signatures are r||s (IEEE P1363), each padded to the curve size.

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/x509"
	"math/big"
	"strconv"
)

const ecMaxDER = 4 << 10

func ecCurve(name string) (elliptic.Curve, int, bool) {
	switch name {
	case "P-256":
		return elliptic.P256(), 32, true
	case "P-384":
		return elliptic.P384(), 48, true
	case "P-521":
		return elliptic.P521(), 66, true
	}
	return nil, 0, false
}

func curveName(c elliptic.Curve) string {
	switch c {
	case elliptic.P256():
		return "P-256"
	case elliptic.P384():
		return "P-384"
	case elliptic.P521():
		return "P-521"
	}
	return ""
}

func ecUsageMasks(name string) (pub, priv keyUsages) {
	if name == algECDH || name == algX25519 {
		return 0, useDeriveKey | useDeriveBits
	}
	return useVerify, useSign
}

var errBadCurve = notSupp("Unrecognized namedCurve")

func ecGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	pubMask, privMask := ecUsageMasks(p.name)
	if !usages.only(pubMask | privMask) {
		return nil, errBadUsages
	}
	curve, _, ok := ecCurve(p.namedCurve)
	if !ok {
		return nil, errBadCurve
	}
	priv, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		return nil, opErr("key generation failed")
	}
	pu, pr := splitUsages(usages, pubMask, privMask)
	alg := keyAlgorithm{name: p.name, namedCurve: p.namedCurve}
	return keyPair{
		pub:  &cryptoKey{typ: keyPublic, extractable: true, usages: pu, alg: alg, ecPub: &priv.PublicKey},
		priv: &cryptoKey{typ: keyPrivate, extractable: extractable, usages: pr, alg: alg, ecPriv: priv, ecPub: &priv.PublicKey},
	}, nil
}

// ecPoint parses an uncompressed or compressed SEC1 point.
func ecPoint(curve elliptic.Curve, size int, b []byte) (*ecdsa.PublicKey, error) {
	if len(b) == 1+size && (b[0] == 2 || b[0] == 3) {
		x, y := elliptic.UnmarshalCompressed(curve, b)
		if x == nil {
			return nil, dataErr("Invalid EC point")
		}
		u := make([]byte, 1+2*size)
		u[0] = 4
		x.FillBytes(u[1 : 1+size])
		y.FillBytes(u[1+size:])
		b = u
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(curve, b)
	if err != nil {
		return nil, dataErr("Invalid EC point")
	}
	return pub, nil
}

func ecImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	pubMask, privMask := ecUsageMasks(p.name)
	curve, size, ok := ecCurve(p.namedCurve)
	var pub *ecdsa.PublicKey
	var priv *ecdsa.PrivateKey
	switch format {
	case "raw", "raw-public":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if !ok {
			return nil, errBadCurve
		}
		var err error
		if pub, err = ecPoint(curve, size, data); err != nil {
			return nil, err
		}
	case "spki":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if !ok {
			return nil, errBadCurve
		}
		if len(data) > ecMaxDER {
			return nil, dataErr("Invalid keyData")
		}
		k, err := x509.ParsePKIXPublicKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		switch x := k.(type) {
		case *ecdsa.PublicKey:
			pub = x
		case *ecdh.PublicKey:
			if pub, err = ecPoint(curve, size, x.Bytes()); err != nil {
				return nil, err
			}
		default:
			return nil, dataErr("The key is not an EC key")
		}
		if pub.Curve != curve {
			return nil, dataErr("The imported EC key specifies a different curve than requested")
		}
	case "pkcs8":
		if !usages.only(privMask) {
			return nil, errBadUsages
		}
		if !ok {
			return nil, errBadCurve
		}
		if len(data) > ecMaxDER {
			return nil, dataErr("Invalid keyData")
		}
		k, err := x509.ParsePKCS8PrivateKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		x, isEC := k.(*ecdsa.PrivateKey)
		if !isEC {
			return nil, dataErr("The key is not an EC key")
		}
		if x.Curve != curve {
			return nil, dataErr("The imported EC key specifies a different curve than requested")
		}
		priv, pub = x, &x.PublicKey
	case "jwk":
		if j.has["d"] {
			if !usages.only(privMask) {
				return nil, errBadUsages
			}
		} else if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		use := "sig"
		if p.name == algECDH {
			use = "enc"
		}
		if err := j.check("EC", usages, use, extractable); err != nil {
			return nil, err
		}
		if !ok {
			return nil, errBadCurve
		}
		if j.Crv != p.namedCurve {
			return nil, dataErr("The JWK's \"crv\" member specifies a different curve than requested")
		}
		if p.name == algECDSA {
			want := map[string]string{"P-256": "ES256", "P-384": "ES384", "P-521": "ES512"}[p.namedCurve]
			if err := j.checkAlg(want); err != nil {
				return nil, err
			}
		}
		x, err := j.bytesOf("x")
		if err != nil {
			return nil, err
		}
		y, err := j.bytesOf("y")
		if err != nil {
			return nil, err
		}
		if len(x) != size || len(y) != size {
			return nil, dataErr("The JWK's \"x\" and \"y\" members have the wrong length")
		}
		pt := append(append([]byte{4}, x...), y...)
		if pub, err = ecPoint(curve, size, pt); err != nil {
			return nil, err
		}
		if j.has["d"] {
			d, err := j.bytesOf("d")
			if err != nil {
				return nil, err
			}
			if len(d) != size {
				return nil, dataErr("The JWK's \"d\" member has the wrong length")
			}
			if priv, err = ecdsa.ParseRawPrivateKey(curve, d); err != nil {
				return nil, dataErr("Invalid EC private key")
			}
			got, err := priv.PublicKey.Bytes()
			if err != nil || !bytes.Equal(got, pt) {
				return nil, dataErr("The JWK's public key does not match its private key")
			}
		}
	default:
		return nil, errBadFormat
	}
	k := &cryptoKey{typ: keyPublic, ecPub: pub, alg: keyAlgorithm{name: p.name, namedCurve: p.namedCurve}}
	if priv != nil {
		k.typ, k.ecPriv = keyPrivate, priv
	}
	return k, nil
}

func ecExport(format string, k *cryptoKey) (any, error) {
	switch format {
	case "raw", "raw-public":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		b, err := k.ecPub.Bytes()
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "spki":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		b, err := x509.MarshalPKIXPublicKey(k.ecPub)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "pkcs8":
		if k.typ != keyPrivate {
			return nil, errKeyType
		}
		b, err := x509.MarshalPKCS8PrivateKey(k.ecPriv)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "jwk":
		_, size, _ := ecCurve(k.alg.namedCurve)
		pt, err := k.ecPub.Bytes()
		if err != nil || len(pt) != 1+2*size {
			return nil, opErr("export failed")
		}
		m := map[string]any{"kty": "EC", "crv": k.alg.namedCurve, "x": b64url(pt[1 : 1+size]), "y": b64url(pt[1+size:])}
		if k.ecPriv != nil {
			d, err := k.ecPriv.Bytes()
			if err != nil {
				return nil, opErr("export failed")
			}
			m["d"] = b64url(d)
		}
		return jwkOut(k, m)
	}
	return nil, errBadExportFormat
}

func ecdsaSign(p *algParams, k *cryptoKey, data []byte) ([]byte, error) {
	if k.typ != keyPrivate {
		return nil, errKeyType
	}
	_, size, _ := ecCurve(k.alg.namedCurve)
	r, s, err := ecdsa.Sign(rand.Reader, k.ecPriv, digestBytes(p.hash, data))
	if err != nil {
		return nil, opErr("")
	}
	out := make([]byte, 2*size)
	r.FillBytes(out[:size])
	s.FillBytes(out[size:])
	return out, nil
}

func ecdsaVerify(p *algParams, k *cryptoKey, sig, data []byte) (bool, error) {
	if k.typ != keyPublic {
		return false, errKeyType
	}
	_, size, _ := ecCurve(k.alg.namedCurve)
	if len(sig) != 2*size {
		return false, nil
	}
	r := new(big.Int).SetBytes(sig[:size])
	s := new(big.Int).SetBytes(sig[size:])
	return ecdsa.Verify(k.ecPub, digestBytes(p.hash, data), r, s), nil
}

// checkPeer validates the public key of an ECDH/X25519 derivation.
func checkPeer(p *algParams, k *cryptoKey) error {
	pk := p.public
	if k.typ != keyPrivate {
		return errKeyType
	}
	if pk.typ != keyPublic {
		return accessErr("The public parameter for ECDH key derivation is not a public EC key")
	}
	if pk.alg.name != k.alg.name {
		return accessErr("The public parameter for ECDH key derivation must be for ECDH")
	}
	if pk.alg.namedCurve != k.alg.namedCurve {
		return accessErr("The public parameter for ECDH key derivation is for a different named curve")
	}
	return nil
}

func deriveLength(secret []byte, length int, hasLength bool) ([]byte, error) {
	if !hasLength {
		return secret, nil
	}
	if length > 8*len(secret) {
		return nil, opErr("Length specified for ECDH key derivation is too large. Maximum allowed is " + strconv.Itoa(8*len(secret)) + " bits")
	}
	return truncateBits(secret, length), nil
}

func ecdhDerive(p *algParams, k *cryptoKey, length int, hasLength bool) ([]byte, error) {
	if err := checkPeer(p, k); err != nil {
		return nil, err
	}
	priv, err := k.ecPriv.ECDH()
	if err != nil {
		return nil, opErr("")
	}
	pub, err := p.public.ecPub.ECDH()
	if err != nil {
		return nil, opErr("")
	}
	secret, err := priv.ECDH(pub)
	if err != nil {
		return nil, opErr("")
	}
	return deriveLength(secret, length, hasLength)
}

func x25519Derive(p *algParams, k *cryptoKey, length int, hasLength bool) ([]byte, error) {
	if err := checkPeer(p, k); err != nil {
		return nil, err
	}
	secret, err := k.xPriv.ECDH(p.public.xPub)
	if err != nil {
		return nil, opErr("")
	}
	if subtle.ConstantTimeCompare(secret, make([]byte, len(secret))) == 1 {
		return nil, opErr("")
	}
	return deriveLength(secret, length, hasLength)
}

// ---------------------------------------------------------------------------
// Ed25519 and X25519

func okpGenerate(p *algParams, extractable bool, usages keyUsages) (any, error) {
	pubMask, privMask := ecUsageMasks(p.name)
	if !usages.only(pubMask | privMask) {
		return nil, errBadUsages
	}
	pu, pr := splitUsages(usages, pubMask, privMask)
	alg := keyAlgorithm{name: p.name}
	pubK := &cryptoKey{typ: keyPublic, extractable: true, usages: pu, alg: alg}
	privK := &cryptoKey{typ: keyPrivate, extractable: extractable, usages: pr, alg: alg}
	if p.name == algEd25519 {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, opErr("key generation failed")
		}
		pubK.edPub, privK.edPriv, privK.edPub = pub, priv, pub
	} else {
		priv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, opErr("key generation failed")
		}
		pubK.xPub, privK.xPriv, privK.xPub = priv.PublicKey(), priv, priv.PublicKey()
	}
	return keyPair{pub: pubK, priv: privK}, nil
}

func okpImport(p *algParams, format string, data []byte, j *jwkKey, extractable bool, usages keyUsages) (*cryptoKey, error) {
	pubMask, privMask := ecUsageMasks(p.name)
	ed := p.name == algEd25519
	k := &cryptoKey{typ: keyPublic, alg: keyAlgorithm{name: p.name}}
	setPub := func(b []byte) error {
		if len(b) != 32 {
			return dataErr("Invalid key length")
		}
		if ed {
			k.edPub = ed25519.PublicKey(append([]byte{}, b...))
			return nil
		}
		pub, err := ecdh.X25519().NewPublicKey(b)
		if err != nil {
			return dataErr("Invalid key")
		}
		k.xPub = pub
		return nil
	}
	setPriv := func(seed []byte) error {
		if len(seed) != 32 {
			return dataErr("Invalid key length")
		}
		k.typ = keyPrivate
		if ed {
			k.edPriv = ed25519.NewKeyFromSeed(seed)
			k.edPub = k.edPriv.Public().(ed25519.PublicKey)
			return nil
		}
		priv, err := ecdh.X25519().NewPrivateKey(seed)
		if err != nil {
			return dataErr("Invalid key")
		}
		k.xPriv, k.xPub = priv, priv.PublicKey()
		return nil
	}
	switch format {
	case "raw", "raw-public":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if err := setPub(data); err != nil {
			return nil, err
		}
	case "spki":
		if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		if len(data) > ecMaxDER {
			return nil, dataErr("Invalid keyData")
		}
		key, err := x509.ParsePKIXPublicKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		switch x := key.(type) {
		case ed25519.PublicKey:
			if !ed {
				return nil, dataErr("The key is not an X25519 key")
			}
			err = setPub(x)
		case *ecdh.PublicKey:
			if ed || x.Curve() != ecdh.X25519() {
				return nil, dataErr("The key is not an " + p.name + " key")
			}
			err = setPub(x.Bytes())
		default:
			return nil, dataErr("The key is not an " + p.name + " key")
		}
		if err != nil {
			return nil, err
		}
	case "pkcs8":
		if !usages.only(privMask) {
			return nil, errBadUsages
		}
		if len(data) > ecMaxDER {
			return nil, dataErr("Invalid keyData")
		}
		key, err := x509.ParsePKCS8PrivateKey(data)
		if err != nil {
			return nil, dataErr("Invalid keyData")
		}
		switch x := key.(type) {
		case ed25519.PrivateKey:
			if !ed {
				return nil, dataErr("The key is not an X25519 key")
			}
			err = setPriv(x.Seed())
		case *ecdh.PrivateKey:
			if ed || x.Curve() != ecdh.X25519() {
				return nil, dataErr("The key is not an " + p.name + " key")
			}
			err = setPriv(x.Bytes())
		default:
			return nil, dataErr("The key is not an " + p.name + " key")
		}
		if err != nil {
			return nil, err
		}
	case "jwk":
		if j.has["d"] {
			if !usages.only(privMask) {
				return nil, errBadUsages
			}
		} else if !usages.only(pubMask) {
			return nil, errBadUsages
		}
		use := "sig"
		if !ed {
			use = "enc"
		}
		if err := j.check("OKP", usages, use, extractable); err != nil {
			return nil, err
		}
		if j.Crv != p.name {
			return nil, dataErr("The JWK's \"crv\" member specifies a different curve than requested")
		}
		if ed {
			if err := j.checkAlg("Ed25519", "EdDSA"); err != nil {
				return nil, err
			}
		}
		x, err := j.bytesOf("x")
		if err != nil {
			return nil, err
		}
		if j.has["d"] {
			d, err := j.bytesOf("d")
			if err != nil {
				return nil, err
			}
			if err := setPriv(d); err != nil {
				return nil, err
			}
			if !bytes.Equal(okpPublicBytes(k), x) {
				return nil, dataErr("The JWK's public key does not match its private key")
			}
		} else if err := setPub(x); err != nil {
			return nil, err
		}
	default:
		return nil, errBadFormat
	}
	return k, nil
}

func okpPublicBytes(k *cryptoKey) []byte {
	if k.alg.name == algEd25519 {
		return []byte(k.edPub)
	}
	return k.xPub.Bytes()
}

func okpExport(format string, k *cryptoKey) (any, error) {
	ed := k.alg.name == algEd25519
	switch format {
	case "raw", "raw-public":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		return append([]byte{}, okpPublicBytes(k)...), nil
	case "spki":
		if k.typ != keyPublic {
			return nil, errKeyType
		}
		var pub any = k.xPub
		if ed {
			pub = k.edPub
		}
		b, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "pkcs8":
		if k.typ != keyPrivate {
			return nil, errKeyType
		}
		var priv any = k.xPriv
		if ed {
			priv = k.edPriv
		}
		b, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, opErr("export failed")
		}
		return b, nil
	case "jwk":
		m := map[string]any{"kty": "OKP", "crv": k.alg.name, "x": b64url(okpPublicBytes(k))}
		if ed {
			m["alg"] = "Ed25519"
		}
		if k.typ == keyPrivate {
			if ed {
				m["d"] = b64url(k.edPriv.Seed())
			} else {
				m["d"] = b64url(k.xPriv.Bytes())
			}
		}
		return jwkOut(k, m)
	}
	return nil, errBadExportFormat
}

func ed25519Sign(k *cryptoKey, data []byte) ([]byte, error) {
	if k.typ != keyPrivate {
		return nil, errKeyType
	}
	return ed25519.Sign(k.edPriv, data), nil
}

func ed25519Verify(k *cryptoKey, sig, data []byte) (bool, error) {
	if k.typ != keyPublic {
		return false, errKeyType
	}
	if len(sig) != ed25519.SignatureSize || len(k.edPub) != ed25519.PublicKeySize {
		return false, nil
	}
	return ed25519.Verify(k.edPub, data, sig), nil
}
