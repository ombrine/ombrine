// Package webauthn is the protocol side of Web Authentication Level 3
// for the browser's platform software authenticator (passkeys stored in
// the profile vault): request and result types shared by the JavaScript
// bindings (webapi/credentials.go) and the engine (engine/passkey.go),
// relying party ID rules, client data, authenticator data, COSE keys,
// "none" attestation objects and the authenticator operations
// (credential generation, registration, assertion signatures).
//
// It holds no state and draws no UI: the engine owns the request flow,
// the user prompt and the store. Credentials are ES256 (ECDSA P-256 with
// SHA-256) or EdDSA (Ed25519), generated with crypto/ecdsa and
// crypto/ed25519; private keys travel as PKCS#8 DER. Every encoding uses
// webauthn/cbor, and every parser here is bounded and fuzzed.
//
// Not here yet (webauthn/TODO.md): USB security keys (CTAP2 over HID),
// hybrid transport (caBLE), related origin requests and the PRF and
// largeBlob extensions.
package webauthn

import (
	"encoding/base64"
	"errors"
)

// COSE algorithm identifiers (IANA COSE Algorithms registry).
const (
	AlgES256   int64 = -7
	AlgEdDSA   int64 = -8
	AlgEd25519 int64 = -19 // fully specified Ed25519 (RFC 9864)
	AlgRS256   int64 = -257
)

// Authenticator data flags (WebAuthn §6.1).
const (
	FlagUP byte = 0x01 // user present
	FlagUV byte = 0x04 // user verified
	FlagBE byte = 0x08 // backup eligible
	FlagBS byte = 0x10 // backed up
	FlagAT byte = 0x40 // attested credential data included
	FlagED byte = 0x80 // extension data included
)

// Limits on request members (hostile pages) and stored credentials.
const (
	MaxUserIDLen       = 64   // WebAuthn: user handles are 1 to 64 bytes
	MaxNameBytes       = 64   // names are truncated to 64 bytes (§6.4.1)
	MaxChallengeLen    = 4096 // Chromium has no limit; bound the client data
	MaxCredentialIDLen = 1023 // WebAuthn §5.10.3
	MaxDescriptors     = 256  // excludeCredentials / allowCredentials kept
	MaxCredParams      = 64
	MaxRPIDLen         = 253
	MaxOriginLen       = 2048
	MaxHints           = 8
	MaxTransports      = 8
)

// Timeouts (milliseconds): Chromium's default and clamp.
const (
	DefaultTimeoutMS = 300000
	MinTimeoutMS     = 10000
	MaxTimeoutMS     = 600000
)

// ClampTimeout returns the effective timeout in milliseconds for a
// request's timeout member (set reports whether it was present).
func ClampTimeout(ms uint32, set bool) uint32 {
	if !set {
		return DefaultTimeoutMS
	}
	return min(max(ms, MinTimeoutMS), MaxTimeoutMS)
}

// Error is a failed operation, reported to script as a DOMException with
// Name (NotAllowedError, SecurityError, InvalidStateError,
// NotSupportedError, AbortError, ConstraintError, EncodingError) or as a
// TypeError when Name is "TypeError".
type Error struct {
	Name    string
	Message string
}

func (e *Error) Error() string { return e.Name + ": " + e.Message }

// Errorf returns an *Error.
func Errorf(name, msg string) *Error { return &Error{Name: name, Message: msg} }

// AsError returns err as an *Error (NotAllowedError for other errors).
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Errorf("NotAllowedError", "The operation either timed out or was not allowed.")
}

// Chromium's messages for the common failures.
const (
	MsgNotAllowed    = "The operation either timed out or was not allowed. See: https://www.w3.org/TR/webauthn-2/#sctn-privacy-considerations-client."
	MsgInvalidDomain = "This is an invalid domain."
	MsgBadRPID       = "The relying party ID is not a registrable domain suffix of, nor equal to the current domain."
	MsgPending       = "A request is already pending."
	MsgExcluded      = "The user attempted to register an authenticator that contains one of the credentials already registered with the relying party."
)

// ---------------------------------------------------------------------------
// Requests and results

// RPEntity is PublicKeyCredentialRpEntity.
type RPEntity struct {
	ID    string
	IDSet bool // rp.id was present
	Name  string
}

// UserEntity is PublicKeyCredentialUserEntity.
type UserEntity struct {
	ID          []byte
	Name        string
	DisplayName string
}

// CredParam is PublicKeyCredentialParameters.
type CredParam struct {
	Type string
	Alg  int64
}

// CredDescriptor is PublicKeyCredentialDescriptor.
type CredDescriptor struct {
	Type       string
	ID         []byte
	Transports []string
}

// Selection is AuthenticatorSelectionCriteria.
type Selection struct {
	Attachment         string // "", "platform", "cross-platform"
	ResidentKey        string // "", "discouraged", "preferred", "required"
	RequireResidentKey bool
	UserVerification   string // "required", "preferred" (default), "discouraged"
}

// Extensions are the client extension inputs the browser understands;
// others are ignored (WebAuthn §9: clients ignore unknown extensions).
type Extensions struct {
	CredProps bool   // credProps (registration)
	AppID     string // appid (authentication; FIDO U2F AppID)
	AppIDSet  bool
}

// CreationOptions is PublicKeyCredentialCreationOptions after WebIDL
// conversion.
type CreationOptions struct {
	RP                 RPEntity
	User               UserEntity
	Challenge          []byte
	PubKeyCredParams   []CredParam
	Timeout            uint32
	TimeoutSet         bool
	ExcludeCredentials []CredDescriptor
	Selection          Selection
	Hints              []string
	Attestation        string // "none" (default), "indirect", "direct", "enterprise"
	Extensions         Extensions
}

// RequestOptions is PublicKeyCredentialRequestOptions after WebIDL
// conversion.
type RequestOptions struct {
	Challenge        []byte
	Timeout          uint32
	TimeoutSet       bool
	RPID             string
	RPIDSet          bool
	AllowCredentials []CredDescriptor
	UserVerification string
	Hints            []string
	Extensions       Extensions
}

// CreateResult is a new credential (PublicKeyCredential with an
// AuthenticatorAttestationResponse).
type CreateResult struct {
	CredentialID      []byte
	ClientDataJSON    []byte
	AttestationObject []byte
	AuthenticatorData []byte
	PublicKey         []byte // SubjectPublicKeyInfo DER
	Alg               int64
	Transports        []string
	// CredProps is the credProps extension output (nil: not requested).
	CredProps *bool
}

// GetResult is an assertion (PublicKeyCredential with an
// AuthenticatorAssertionResponse).
type GetResult struct {
	CredentialID      []byte
	ClientDataJSON    []byte
	AuthenticatorData []byte
	Signature         []byte
	UserHandle        []byte // nil: null
	// AppID is the appid extension output (nil: not requested).
	AppID *bool
}

// UserVerificationWanted reports whether a request with the given
// userVerification member asks for user verification when the
// authenticator can do it ("preferred", the default, and "required").
func UserVerificationWanted(uv string) bool { return uv != "discouraged" }

// ---------------------------------------------------------------------------
// base64url (RFC 4648 §5), the encoding of the JSON forms

// B64URL encodes b as unpadded base64url.
func B64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ParseB64URL decodes unpadded base64url. ok is false for
// anything else (standard-alphabet characters, whitespace, bad padding).
func ParseB64URL(s string) ([]byte, bool) {
	// WebAuthn's Base64URLString is unpadded: "AQ==" is an
	// EncodingError/TypeError in Chromium too
	for i := 0; i < len(s); i++ { // the decoder skips CR and LF
		if c := s[i]; !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, false
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, false
	}
	return b, true
}

// TruncateName truncates a user or relying party name to MaxNameBytes
// bytes on a UTF-8 character boundary (§6.4.1 string truncation).
func TruncateName(s string) string {
	if len(s) <= MaxNameBytes {
		return s
	}
	i := MaxNameBytes
	for i > 0 && s[i]&0xc0 == 0x80 {
		i--
	}
	return s[:i]
}

// Signal is a WebAuthn signal method call (PublicKeyCredential.signal*):
// Kind "unknown" (signalUnknownCredential: RPID, CredentialID),
// "accepted" (signalAllAcceptedCredentials: RPID, UserID, Accepted) or
// "user" (signalCurrentUserDetails: RPID, UserID, Name, DisplayName).
type Signal struct {
	Kind              string // "unknown", "accepted", "user"; "ignore": validate the RP ID only (an over-long list)
	RPID              string
	CredentialID      []byte
	UserID            []byte
	Accepted          [][]byte
	Name, DisplayName string
}
