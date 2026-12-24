package csp

import (
	"bytes"
	"sort"
	"strings"
)

// Subresource Integrity (SRI, W3C Subresource Integrity §3.3) lives here
// because it shares the hash machinery of hash-sources (decodeB64,
// digestB64) and the integrity metadata CSP already matches for
// external scripts. The package stays a leaf: callers fetch, decide
// whether the response is eligible (not opaque: CORS-same-origin or a
// passed CORS check) and pass the body; they block the resource, fire
// error and log the messages.
//
// Parsing follows Chromium's SubresourceIntegrity::ParseIntegrityAttribute:
// whitespace-separated "alg-digest[?options]" tokens; the algorithm
// prefixes sha256/sha384/sha512 (and sha-256/sha-384/sha-512) are case
// sensitive; a token with an unknown algorithm, no '-' or an invalid
// digest is skipped with a console error; options are ignored. Metadata
// with no valid hash means "no integrity check" (the resource loads,
// whatever its CORS state). Otherwise only the hashes of the strongest
// algorithm present count, and any one of them matching passes.

// Bounds for hostile integrity attributes.
const (
	// MaxIntegrityLen caps the attribute text considered (the rest is
	// ignored).
	MaxIntegrityLen = 64 << 10
	// MaxIntegrityHashes caps the tokens parsed.
	MaxIntegrityHashes = 256
)

// IntegrityMetadata is a parsed integrity attribute (or fetch()
// integrity option, or import map integrity entry).
type IntegrityMetadata struct {
	hashes []integrityHash
	// Warnings are parse errors in Chromium's console wording (Chromium
	// logs them as errors); the token is skipped, nothing is blocked.
	Warnings []string
}

type integrityHash struct {
	alg    HashAlg
	digest string // as written (base64 or base64url, maybe padded)
}

// ParseIntegrity parses integrity metadata. It never fails: invalid
// tokens are dropped with a warning.
func ParseIntegrity(attr string) IntegrityMetadata {
	var m IntegrityMetadata
	s := attr
	if len(s) > MaxIntegrityLen {
		s = s[:MaxIntegrityLen]
	}
	quoted := attr
	if len(quoted) > 256 {
		quoted = quoted[:256] + "..."
	}
	i := 0
	for i < len(s) && len(m.hashes)+len(m.Warnings) < MaxIntegrityHashes {
		for i < len(s) && isSRISpace(s[i]) {
			i++
		}
		if i >= len(s) {
			break
		}
		j := i
		for j < len(s) && !isSRISpace(s[j]) {
			j++
		}
		tok := s[i:j]
		i = j
		alg, rest, ok := integrityAlgorithm(tok)
		if !ok {
			if strings.IndexByte(tok, '-') >= 0 {
				m.Warnings = append(m.Warnings, "Error parsing 'integrity' attribute ('"+quoted+"'). The specified hash algorithm must be one of 'sha256', 'sha384', or 'sha512'.")
			} else {
				m.Warnings = append(m.Warnings, "Error parsing 'integrity' attribute ('"+quoted+"'). The hash algorithm must be one of 'sha256', 'sha384', or 'sha512', followed by a '-' character.")
			}
			continue
		}
		k := 0
		for k < len(rest) && isIntegrityChar(rest[k]) {
			k++
		}
		if k == 0 || k < len(rest) && rest[k] != '?' {
			m.Warnings = append(m.Warnings, "Error parsing 'integrity' attribute ('"+quoted+"'). The digest must be a valid, base64-encoded value.")
			continue
		}
		// options after '?' are ignored (none are defined)
		m.hashes = append(m.hashes, integrityHash{alg: alg, digest: rest[:k]})
	}
	return m
}

// integrityAlgorithm splits "alg-rest" for a supported algorithm.
func integrityAlgorithm(tok string) (HashAlg, string, bool) {
	for _, p := range [...]struct {
		prefix string
		alg    HashAlg
	}{
		{"sha256-", SHA256}, {"sha-256-", SHA256},
		{"sha384-", SHA384}, {"sha-384-", SHA384},
		{"sha512-", SHA512}, {"sha-512-", SHA512},
	} {
		if strings.HasPrefix(tok, p.prefix) {
			return p.alg, tok[len(p.prefix):], true
		}
	}
	return 0, "", false
}

func isSRISpace(c byte) bool { return isASCIIWS(c) || c == '\v' }

func isIntegrityChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '+' || c == '/' || c == '=' || c == '-' || c == '_'
}

// Empty reports metadata with no valid hash: no integrity check applies.
func (m IntegrityMetadata) Empty() bool { return len(m.hashes) == 0 }

// Strongest returns the strongest algorithm of the metadata (0 if empty).
func (m IntegrityMetadata) Strongest() HashAlg {
	var best HashAlg
	for _, h := range m.hashes {
		if h.alg > best {
			best = h.alg
		}
	}
	return best
}

// Match reports whether body matches the metadata ("do bytes match
// metadataList"): true for empty metadata; otherwise a hash of the
// strongest algorithm must equal the body's digest. computed is the
// body's digest in that algorithm (standard base64), for messages.
func (m IntegrityMetadata) Match(body []byte) (ok bool, computed string) {
	alg := m.Strongest()
	if alg == 0 {
		return true, ""
	}
	computed = digestB64(alg, string(body))
	want, _ := decodeB64(computed)
	for _, h := range m.hashes {
		if h.alg != alg {
			continue
		}
		if d, ok := decodeB64(h.digest); ok && bytes.Equal(d, want) {
			return true, computed
		}
	}
	return false, computed
}

// AlgorithmName is the name Chromium's messages give alg ("SHA-256").
func AlgorithmName(alg HashAlg) string {
	switch alg {
	case SHA384:
		return "SHA-384"
	case SHA512:
		return "SHA-512"
	case SHA256:
		return "SHA-256"
	}
	return ""
}

// IntegrityResult is the outcome of CheckIntegrity.
type IntegrityResult struct {
	// OK: the resource may be used.
	OK bool
	// Checked: the metadata had a valid hash, so a check happened.
	Checked bool
	// Error is the console error of a failure (Chromium's wording).
	Error string
	// Warnings are the metadata's parse errors (logged as errors too).
	Warnings []string
}

// CheckIntegrity runs the whole SRI check of a fetched resource: attr is
// its integrity metadata, body the response body, eligible whether the
// response may be checked (not opaque: CORS-same-origin, or a CORS-mode
// fetch that passed the CORS check), and resource the URL as the
// messages should show it.
func CheckIntegrity(attr string, body []byte, eligible bool, resource string) IntegrityResult {
	if attr == "" {
		return IntegrityResult{OK: true}
	}
	m := ParseIntegrity(attr)
	r := IntegrityResult{Warnings: m.Warnings}
	if m.Empty() {
		r.OK = true
		return r
	}
	r.Checked = true
	if !eligible {
		r.Error = "Subresource Integrity: The resource '" + resource + "' has an integrity attribute, but the resource requires the request to be CORS enabled to check the integrity, and it is not. The resource has been blocked because the integrity cannot be enforced."
		return r
	}
	ok, computed := m.Match(body)
	if !ok {
		r.Error = "Failed to find a valid digest in the 'integrity' attribute for resource '" + resource + "' with computed " +
			AlgorithmName(m.Strongest()) + " integrity '" + computed + "'. The resource has been blocked."
		return r
	}
	r.OK = true
	return r
}

// Canonical returns the metadata's hashes in a canonical form: sorted
// "alg-digest" tokens, digests in standard base64 without padding,
// options and invalid tokens dropped. Metadata with equal canonical
// forms check the same way (Chromium compares parsed metadata sets when
// deciding whether a consumer may reuse a preload).
func (m IntegrityMetadata) Canonical() string {
	toks := make([]string, 0, len(m.hashes))
	for _, h := range m.hashes {
		d := strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(h.digest), "=")
		toks = append(toks, AlgorithmName(h.alg)+"-"+d)
	}
	sort.Strings(toks)
	return strings.Join(toks, " ")
}
