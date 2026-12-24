package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
)

// Passphrase-encrypted PKCS#8 (RFC 8018 PBES2: PBKDF2 + AES-CBC), the
// "ENCRYPTED PRIVATE KEY" PEM that
//
//	openssl pkcs8 -topk8 -v2 aes-256-cbc -v2prf hmacWithSHA256 -iter 600000
//
// writes. keygen -encrypt writes the same (PBKDF2-HMAC-SHA256, 600000
// iterations, AES-256-CBC), so either tool can read the other's files.

var (
	oidPBES2      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidHMACSHA1   = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 7}
	oidHMACSHA256 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 9}
	oidHMACSHA512 = asn1.ObjectIdentifier{1, 2, 840, 113549, 2, 11}
	oidAES128CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 2}
	oidAES192CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 22}
	oidAES256CBC  = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
)

type algID struct {
	Algorithm asn1.ObjectIdentifier
	Params    asn1.RawValue `asn1:"optional"`
}

type encryptedPKInfo struct {
	Algo algID
	Data []byte
}

type pbes2Params struct {
	KDF algID
	Enc algID
}

type pbkdf2Params struct {
	Salt   []byte
	Iter   int
	KeyLen int   `asn1:"optional"`
	PRF    algID `asn1:"optional"`
}

// encryptIterations is keygen -encrypt's PBKDF2 count (lowered by tests).
var encryptIterations = 600_000

const maxIterations = 10_000_000 // bounds the work a key file can ask for

// readPassphrase reads the first line of path (the file itself, a pipe
// such as <(pass show release-key) or /dev/fd/3).
func readPassphrase(path string) (string, error) {
	if path == "" {
		return "", errors.New("the key is encrypted: give its passphrase with -pass-file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097)) // bounded: the path may be a stream
	f.Close()
	if err != nil {
		return "", err
	}
	if len(b) > 4096 {
		return "", errors.New("-pass-file: passphrase longer than 4096 bytes")
	}
	line, _, _ := strings.Cut(string(b), "\n")
	line = strings.TrimSuffix(line, "\r")
	if line == "" {
		return "", errors.New("-pass-file: empty passphrase")
	}
	return line, nil
}

// decryptPKCS8 decrypts an EncryptedPrivateKeyInfo to PKCS#8 DER.
func decryptPKCS8(der []byte, pass string) ([]byte, error) {
	var info encryptedPKInfo
	if rest, err := asn1.Unmarshal(der, &info); err != nil || len(rest) != 0 {
		return nil, errors.New("malformed encrypted private key")
	}
	if !info.Algo.Algorithm.Equal(oidPBES2) {
		return nil, fmt.Errorf("unsupported key encryption %v (want PBES2)", info.Algo.Algorithm)
	}
	var p pbes2Params
	if _, err := asn1.Unmarshal(info.Algo.Params.FullBytes, &p); err != nil {
		return nil, errors.New("malformed PBES2 parameters")
	}
	if !p.KDF.Algorithm.Equal(oidPBKDF2) {
		return nil, errors.New("unsupported key derivation (want PBKDF2)")
	}
	var kp pbkdf2Params
	if _, err := asn1.Unmarshal(p.KDF.Params.FullBytes, &kp); err != nil {
		return nil, errors.New("malformed PBKDF2 parameters")
	}
	if kp.Iter < 1 || kp.Iter > maxIterations || len(kp.Salt) == 0 || len(kp.Salt) > 1024 {
		return nil, errors.New("PBKDF2 parameters out of range")
	}
	var prf func() hash.Hash
	switch {
	case len(kp.PRF.Algorithm) == 0 || kp.PRF.Algorithm.Equal(oidHMACSHA1):
		prf = sha1.New
	case kp.PRF.Algorithm.Equal(oidHMACSHA256):
		prf = sha256.New
	case kp.PRF.Algorithm.Equal(oidHMACSHA512):
		prf = sha512.New
	default:
		return nil, errors.New("unsupported PBKDF2 PRF")
	}
	var keyLen int
	switch {
	case p.Enc.Algorithm.Equal(oidAES128CBC):
		keyLen = 16
	case p.Enc.Algorithm.Equal(oidAES192CBC):
		keyLen = 24
	case p.Enc.Algorithm.Equal(oidAES256CBC):
		keyLen = 32
	default:
		return nil, errors.New("unsupported key cipher (want AES-CBC)")
	}
	if kp.KeyLen != 0 && kp.KeyLen != keyLen {
		return nil, errors.New("PBKDF2 key length does not match the cipher")
	}
	var iv []byte
	if _, err := asn1.Unmarshal(p.Enc.Params.FullBytes, &iv); err != nil || len(iv) != aes.BlockSize {
		return nil, errors.New("malformed AES-CBC IV")
	}
	if len(info.Data) == 0 || len(info.Data)%aes.BlockSize != 0 {
		return nil, errors.New("malformed encrypted key data")
	}
	key, err := pbkdf2.Key(prf, pass, kp.Salt, kp.Iter, keyLen)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(info.Data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, info.Data)
	n := int(out[len(out)-1])
	if n == 0 || n > aes.BlockSize || !bytes.Equal(out[len(out)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
		return nil, errors.New("wrong passphrase")
	}
	return out[:len(out)-n], nil
}

// encryptPKCS8 encrypts PKCS#8 DER with PBES2 (PBKDF2-HMAC-SHA256,
// AES-256-CBC).
func encryptPKCS8(der []byte, pass string, iter int) ([]byte, error) {
	salt := make([]byte, 16)
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	key, err := pbkdf2.Key(sha256.New, pass, salt, iter, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	n := aes.BlockSize - len(der)%aes.BlockSize
	plain := append(append([]byte(nil), der...), bytes.Repeat([]byte{byte(n)}, n)...)
	ct := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, plain)

	raw := func(v any) (asn1.RawValue, error) {
		b, err := asn1.Marshal(v)
		return asn1.RawValue{FullBytes: b}, err
	}
	nullParams := asn1.RawValue{FullBytes: []byte{5, 0}}
	kdfP, err := raw(pbkdf2Params{Salt: salt, Iter: iter, PRF: algID{Algorithm: oidHMACSHA256, Params: nullParams}})
	if err != nil {
		return nil, err
	}
	ivP, err := raw(iv)
	if err != nil {
		return nil, err
	}
	p2, err := raw(pbes2Params{KDF: algID{Algorithm: oidPBKDF2, Params: kdfP}, Enc: algID{Algorithm: oidAES256CBC, Params: ivP}})
	if err != nil {
		return nil, err
	}
	return asn1.Marshal(encryptedPKInfo{Algo: algID{Algorithm: oidPBES2, Params: p2}, Data: ct})
}

// parseKeyPEM reads an Ed25519 private key from a PEM file's bytes:
// "PRIVATE KEY" (plain PKCS#8) or "ENCRYPTED PRIVATE KEY" (PBES2, with
// the passphrase pass returns).
func parseKeyPEM(name string, b []byte, pass func() (string, error)) (ed25519.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("%s: not a PEM private key", name)
	}
	der := blk.Bytes
	switch blk.Type {
	case "PRIVATE KEY":
	case "ENCRYPTED PRIVATE KEY":
		pw, err := pass()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if der, err = decryptPKCS8(der, pw); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	default:
		return nil, fmt.Errorf("%s: not a PKCS#8 private key (PEM type %q)", name, blk.Type)
	}
	k, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an Ed25519 key", name)
	}
	return priv, nil
}
