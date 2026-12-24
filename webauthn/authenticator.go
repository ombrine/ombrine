package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"io"
)

// The platform software authenticator. Its credentials are always
// discoverable (client-side discoverable, "resident") and live in the
// profile vault. They are never synced, but the encrypted profile backup
// (profile/backup) carries them to another computer, so they are backup
// eligible (BE=1, which never changes for a credential) and not backed
// up as far as the authenticator knows (BS=0). Signature counters stay at zero, as for
// every passkey provider (WebAuthn §6.1.1: a zero counter means "not
// supported"). Attestation is always "none" with a zero AAGUID.

// Credential is a stored passkey as the authenticator needs it. The
// engine converts it from and to the vault's record.
type Credential struct {
	ID          []byte
	RPID        string
	UserHandle  []byte
	UserName    string
	DisplayName string
	Alg         int64
	PrivateKey  []byte // PKCS#8 DER
}

// CredentialIDLen is the length of generated credential IDs (random,
// 128 bits like Chromium's platform authenticators).
const CredentialIDLen = 16

// Transports reported for credentials of the platform authenticator.
var Transports = []string{"internal"}

// ChooseAlg returns the first algorithm of params (in the relying
// party's order of preference) the authenticator supports. Entries whose
// type is not "public-key" are skipped. ok is false when none is
// supported (NotSupportedError).
func ChooseAlg(params []CredParam) (int64, bool) {
	for _, p := range params {
		if p.Type == "public-key" && Supported(p.Alg) {
			return p.Alg, true
		}
	}
	return 0, false
}

// NewCredential generates a credential for rpID and user with alg. rnd
// is the randomness source (nil: crypto/rand).
func NewCredential(rnd io.Reader, alg int64, rpID string, user UserEntity) (Credential, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	if !Supported(alg) {
		return Credential{}, ErrKey
	}
	id := make([]byte, CredentialIDLen)
	if _, err := io.ReadFull(rnd, id); err != nil {
		return Credential{}, err
	}
	var priv any
	switch alg {
	case AlgES256:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rnd)
		if err != nil {
			return Credential{}, err
		}
		priv = k
	default:
		_, k, err := ed25519.GenerateKey(rnd)
		if err != nil {
			return Credential{}, err
		}
		priv = k
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return Credential{}, err
	}
	return Credential{
		ID:          id,
		RPID:        rpID,
		UserHandle:  append([]byte(nil), user.ID...),
		UserName:    TruncateName(user.Name),
		DisplayName: TruncateName(user.DisplayName),
		Alg:         alg,
		PrivateKey:  der,
	}, nil
}

// signer returns the credential's private key.
func (c Credential) signer() (crypto.Signer, error) {
	k, err := x509.ParsePKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		return nil, ErrKey
	}
	switch k := k.(type) {
	case *ecdsa.PrivateKey:
		if c.Alg != AlgES256 || k.Curve != elliptic.P256() {
			return nil, ErrKey
		}
		return k, nil
	case ed25519.PrivateKey:
		if c.Alg != AlgEdDSA && c.Alg != AlgEd25519 {
			return nil, ErrKey
		}
		return k, nil
	}
	return nil, ErrKey
}

// PublicKey returns the credential's public key.
func (c Credential) PublicKey() (crypto.PublicKey, error) {
	s, err := c.signer()
	if err != nil {
		return nil, err
	}
	return s.Public(), nil
}

// Valid reports whether the credential's key parses and matches its
// algorithm.
func (c Credential) Valid() bool {
	_, err := c.signer()
	return err == nil && len(c.ID) > 0 && len(c.ID) <= MaxCredentialIDLen && c.RPID != ""
}

// sign signs authData || clientDataHash.
func (c Credential) sign(rnd io.Reader, authData, clientDataHash []byte) ([]byte, error) {
	s, err := c.signer()
	if err != nil {
		return nil, err
	}
	msg := append(append([]byte(nil), authData...), clientDataHash...)
	switch k := s.(type) {
	case *ecdsa.PrivateKey:
		h := sha256.Sum256(msg)
		return ecdsa.SignASN1(rnd, k, h[:])
	case ed25519.PrivateKey:
		return ed25519.Sign(k, msg), nil
	}
	return nil, ErrKey
}

// Register returns the registration result of a credential the
// authenticator just created: authenticator data with the attested
// credential, a "none" attestation object, the SubjectPublicKeyInfo.
// uv reports that the user was verified (UP is always set).
func Register(c Credential, clientDataJSON []byte, uv bool) (CreateResult, error) {
	pub, err := c.PublicKey()
	if err != nil {
		return CreateResult{}, err
	}
	cose, err := EncodeCOSEKey(pub, c.Alg)
	if err != nil {
		return CreateResult{}, err
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return CreateResult{}, err
	}
	ad := BuildAuthData(c.RPID, flagsFor(uv), 0, &AttestedCredential{CredentialID: c.ID, PublicKey: cose}, nil)
	att, err := AttestationObjectNone(ad)
	if err != nil {
		return CreateResult{}, err
	}
	return CreateResult{
		CredentialID:      append([]byte(nil), c.ID...),
		ClientDataJSON:    clientDataJSON,
		AttestationObject: att,
		AuthenticatorData: ad,
		PublicKey:         spki,
		Alg:               c.Alg,
		Transports:        append([]string(nil), Transports...),
	}, nil
}

// Assert returns an assertion by credential c over clientDataJSON. rnd
// is the randomness source for ECDSA (nil: crypto/rand).
func Assert(rnd io.Reader, c Credential, clientDataJSON []byte, uv bool) (GetResult, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	ad := BuildAuthData(c.RPID, flagsFor(uv), 0, nil, nil)
	sig, err := c.sign(rnd, ad, Hash(clientDataJSON))
	if err != nil {
		return GetResult{}, err
	}
	return GetResult{
		CredentialID:      append([]byte(nil), c.ID...),
		ClientDataJSON:    clientDataJSON,
		AuthenticatorData: ad,
		Signature:         sig,
		UserHandle:        append([]byte{}, c.UserHandle...),
	}, nil
}

func flagsFor(uv bool) byte {
	f := FlagUP | FlagBE // BE: profile backups can copy it; BS: unknown, clear
	if uv {
		f |= FlagUV
	}
	return f
}

// ErrSignature reports a signature that does not verify.
var ErrSignature = errors.New("webauthn: bad signature")

// VerifySignature checks an assertion signature over authData ||
// SHA-256(clientDataJSON) with a credential public key (the relying
// party side; tests and the passkey manager's self-check).
func VerifySignature(pub crypto.PublicKey, alg int64, authData, clientDataJSON, sig []byte) error {
	msg := append(append([]byte(nil), authData...), Hash(clientDataJSON)...)
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		h := sha256.Sum256(msg)
		if alg == AlgES256 && ecdsa.VerifyASN1(k, h[:], sig) {
			return nil
		}
	case ed25519.PublicKey:
		if (alg == AlgEdDSA || alg == AlgEd25519) && len(k) == ed25519.PublicKeySize && ed25519.Verify(k, msg, sig) {
			return nil
		}
	}
	return ErrSignature
}
