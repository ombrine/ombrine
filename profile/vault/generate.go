package vault

import (
	"crypto/rand"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// Password generation for new-password fields, honouring the
// passwordrules attribute (https://github.com/whatwg/html/issues/3518,
// Apple's "Password Rules" syntax):
//
//	required: upper; required: digit; allowed: [-_.]; max-consecutive: 2; minlength: 20; maxlength: 30;
//
// Without rules the result is like Chromium's: 15 characters from lower
// and upper case letters and digits, at least one of each, without the
// easily confused characters l, o, I, O, 0 and 1.

// Generator defaults.
const (
	DefaultGenLength = 15
	MaxGenLength     = 128
	maxRulesLen      = 2048
)

const (
	genLower   = "abcdefghijkmnpqrstuvwxyz"
	genUpper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	genDigit   = "23456789"
	genSpecial = "-~!@#$%^&*_+=`|(){}[:;\"'<>,.?] /"
	// genDefaultSymbols are used when rules require "special" (a subset
	// that sites rarely reject); allowed special keeps the full set.
	genDefaultSymbols = "-_.:!@#$%*+=?"
)

// PasswordRules is a parsed passwordrules attribute.
type PasswordRules struct {
	Required       []string // each set must contribute at least one character
	Allowed        string   // further allowed characters
	MaxConsecutive int      // 0: unlimited
	MinLength      int
	MaxLength      int
}

func uniq(s string) string {
	seen := map[rune]bool{}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r > 0x7e || seen[r] {
			continue // ASCII printable only
		}
		seen[r] = true
		b.WriteRune(r)
	}
	return b.String()
}

// parseClasses parses a comma-separated class list ("upper, [-_]").
func parseClasses(v string, forRequired bool) []string {
	var out []string
	for len(v) > 0 {
		v = strings.TrimLeft(v, " \t,")
		if v == "" {
			break
		}
		if v[0] == '[' {
			// custom class: "]" may come first, "-" first or last
			end := strings.IndexByte(v[1:], ']')
			if end == 0 { // "[]...]"
				if e2 := strings.IndexByte(v[2:], ']'); e2 >= 0 {
					end = e2 + 1
				} else {
					end = -1
				}
			}
			if end < 0 {
				break
			}
			if s := uniq(v[1 : end+1]); s != "" {
				out = append(out, s)
			}
			v = v[end+2:]
			continue
		}
		name, rest, _ := strings.Cut(v, ",")
		v = rest
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "upper":
			out = append(out, genUpper)
		case "lower":
			out = append(out, genLower)
		case "digit":
			out = append(out, genDigit)
		case "special":
			if forRequired {
				out = append(out, genDefaultSymbols)
			} else {
				out = append(out, genSpecial)
			}
		case "ascii-printable", "unicode":
			out = append(out, genLower+genUpper+genDigit+genDefaultSymbols)
		}
	}
	return out
}

func canonicalClass(s string) string {
	b := []byte(s)
	slices.Sort(b)
	return string(b)
}

// ParsePasswordRules parses a passwordrules attribute value. Unknown
// rules and malformed values are ignored, as the syntax requires.
func ParsePasswordRules(s string) PasswordRules {
	var pr PasswordRules
	if len(s) > maxRulesLen {
		s = s[:maxRulesLen]
	}
	seenReq := map[string]bool{}
	for _, rule := range strings.Split(s, ";") {
		name, val, ok := strings.Cut(rule, ":")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		val = strings.TrimSpace(val)
		switch name {
		case "required":
			cls := parseClasses(val, true)
			if len(cls) > 0 && len(pr.Required) < 16 {
				// "required: upper, lower" means one of either; deduplicate
				// identical required sets so repeated 1-char rules cannot fill
				// the password length and force zero entropy.
				u := uniq(strings.Join(cls, ""))
				key := canonicalClass(u)
				if u != "" && !seenReq[key] {
					seenReq[key] = true
					pr.Required = append(pr.Required, u)
				}
			}
		case "allowed":
			pr.Allowed = uniq(pr.Allowed + strings.Join(parseClasses(val, false), ""))
		case "max-consecutive":
			if n, err := strconv.Atoi(val); err == nil && n > 0 {
				if pr.MaxConsecutive == 0 || n < pr.MaxConsecutive {
					pr.MaxConsecutive = n
				}
			}
		case "minlength":
			if n, err := strconv.Atoi(val); err == nil && n > 0 && n <= MaxGenLength {
				pr.MinLength = max(pr.MinLength, n)
			}
		case "maxlength":
			if n, err := strconv.Atoi(val); err == nil && n > 0 {
				if pr.MaxLength == 0 || n < pr.MaxLength {
					pr.MaxLength = n
				}
			}
		}
	}
	return pr
}

// GenerateOptions are the field's constraints besides passwordrules.
type GenerateOptions struct {
	Rules     string // passwordrules attribute
	MinLength int    // minlength attribute (0: none)
	MaxLength int    // maxlength attribute (0: none)
}

// GeneratePassword returns a random password satisfying opts.
func GeneratePassword(opts GenerateOptions) string {
	pr := ParsePasswordRules(opts.Rules)
	required := pr.Required
	if len(required) == 0 && pr.Allowed == "" {
		required = []string{genLower, genUpper, genDigit}
	}
	pool := pr.Allowed
	for _, r := range required {
		pool += r
	}
	pool = uniq(pool)
	length := DefaultGenLength
	lo, hi := 1, MaxGenLength
	for _, m := range []int{pr.MinLength, opts.MinLength} {
		if m > lo {
			lo = m
		}
	}
	for _, m := range []int{pr.MaxLength, opts.MaxLength} {
		if m > 0 && m < hi {
			hi = m
		}
	}
	if lo > MaxGenLength {
		lo = MaxGenLength
	}
	if hi < lo {
		hi = lo
	}
	length = min(max(length, lo), hi)
	if len(required) > length {
		required = required[:length]
	}
	// Refuse degenerate zero/low-entropy rules (single-char alphabets, tiny
	// pools on normal-length passwords, or single-slot forced constants).
	if len(pool) < 2 || (length >= 8 && len(pool) < 8) || (len(required) == length && len(required) == 1 && len(required[0]) == 1) {
		required = []string{genLower, genUpper, genDigit}
		pool = genLower + genUpper + genDigit
		if len(required) > length {
			required = required[:length]
		}
	}
	var best string
	for try := 0; try < 64; try++ {
		b := make([]byte, 0, length)
		for _, r := range required {
			b = append(b, r[randN(len(r))])
		}
		for len(b) < length {
			b = append(b, pool[randN(len(pool))])
		}
		for i := len(b) - 1; i > 0; i-- {
			j := randN(i + 1)
			b[i], b[j] = b[j], b[i]
		}
		best = string(b)
		if pr.MaxConsecutive == 0 || maxRun(best) <= pr.MaxConsecutive {
			return best
		}
	}
	return best
}

func maxRun(s string) int {
	best, run := 0, 0
	for i := 0; i < len(s); i++ {
		if i > 0 && s[i] == s[i-1] {
			run++
		} else {
			run = 1
		}
		best = max(best, run)
	}
	return best
}

func randN(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic("vault: crypto/rand failed: " + err.Error()) // the OS RNG never fails on supported platforms
	}
	return int(v.Int64())
}
