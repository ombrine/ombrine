package webapi

// Executable-sink and fixed-vocabulary checks for content-blocker scriptlets.
//
// Policy: filter-list content is never executable page code, for trusted
// lists as well as untrusted ones. A filter list may only choose values
// from Ombrine's fixed vocabulary (or, for trusted variants, bounded JSON
// whose string leaves are themselves in that vocabulary); free-form list
// text and regex backreferences are never inserted into page JS or the DOM.
// Existing executable-sink checks stay in place as defence in depth.

import (
	"encoding/json"
	"html"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"browser/dom"
	"browser/internal/whatwgurl"
	"browser/js"
)

const (
	maxSafetyURLBytes     = 65536
	maxSafetyStyleBytes   = 65536
	maxEntityPasses       = 4
	maxScriptletJSONBytes = 4096 // 4 KiB cap for trusted JSON values
	maxScriptletJSONDepth = 8    // max container nesting depth for trusted JSON
	minScriptletVocabInt  = -1
	maxScriptletVocabInt  = 32767 // 0x7FFF, matching uBO's documented limit
)

// scriptletVocabWords is the fixed allowlist of short words that scriptlets
// may insert into page JS or the DOM, derived from uBlock Origin's
// documented non-trusted set-constant, set-cookie, set-local-storage-item,
// and set-attr vocabularies.
var scriptletVocabWords = map[string]bool{
	"":             true,
	"undefined":    true,
	"null":         true,
	"true":         true,
	"false":        true,
	"t":            true,
	"f":            true,
	"yes":          true,
	"no":           true,
	"y":            true,
	"n":            true,
	"ok":           true,
	"on":           true,
	"off":          true,
	"accept":       true,
	"accepted":     true,
	"notaccepted":  true,
	"reject":       true,
	"rejected":     true,
	"allow":        true,
	"allowed":      true,
	"disallow":     true,
	"deny":         true,
	"denied":       true,
	"enable":       true,
	"enabled":      true,
	"disable":      true,
	"disabled":     true,
	"agree":        true,
	"disagree":     true,
	"decline":      true,
	"declined":     true,
	"dismiss":      true,
	"dismissed":    true,
	"open":         true,
	"close":        true,
	"closed":       true,
	"hide":         true,
	"hidden":       true,
	"visible":      true,
	"necessary":    true,
	"required":     true,
	"essential":    true,
	"nonessential": true,
	"functional":   true,
	"mandatory":    true,
	"none":         true,
	"auto":         true,
	"all":          true,
}

// isScriptletVocabInt reports whether s is a canonical decimal integer in
// [minScriptletVocabInt, maxScriptletVocabInt] ([-1, 32767]).
func isScriptletVocabInt(s string) (int64, bool) {
	if !isDecimalInt(s) {
		return 0, false
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	if strings.HasPrefix(s, "-0") {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < minScriptletVocabInt || n > maxScriptletVocabInt {
		return 0, false
	}
	return n, true
}

// isScriptletVocabWord reports whether s is in Ombrine's fixed vocabulary:
// "" (empty), a fixed short word (ASCII case-insensitive), or a canonical
// decimal integer in [-1, 32767].
func isScriptletVocabWord(s string) bool {
	if len(s) > 32 {
		return false
	}
	if scriptletVocabWords[strings.ToLower(s)] {
		return true
	}
	_, ok := isScriptletVocabInt(s)
	return ok
}

// isAllowedTextReplacement reports whether repl is permitted as a
// replacement in text-replacement scriptlets (replace-fetch/xhr-response,
// replace-node-text, and replace-argument "repl:" forms): only "" (delete)
// or a fixed vocabulary word, never backreferences ($1/$&) or free text.
func isAllowedTextReplacement(repl string) bool {
	if strings.ContainsRune(repl, '$') {
		return false
	}
	return isScriptletVocabWord(repl)
}

func isScriptletTimestampToken(s string) bool {
	return s == "$now$" || s == "$currentDate$" || s == "$currentISODate$"
}

func expandScriptletTimestampToken(tok string, now time.Time) string {
	switch tok {
	case "$now$":
		return strconv.FormatInt(now.UnixMilli(), 10)
	case "$currentDate$":
		return now.UTC().Format(time.RFC1123)
	case "$currentISODate$":
		return now.UTC().Format(time.RFC3339)
	default:
		return tok
	}
}

// isAllowedTrustedJSON reports whether raw is a valid single JSON value
// within maxScriptletJSONBytes (4 KiB) and container nesting depth <=
// maxScriptletJSONDepth (8), whose every string leaf (object keys excluded)
// is itself in Ombrine's fixed vocabulary (or, when allowTimestamps is
// true, an exact Ombrine timestamp token). Top-level scalar numbers must be
// integers in [-1, 32767]; numbers inside objects/arrays must be finite.
func isAllowedTrustedJSON(raw string, allowTimestamps bool) bool {
	_, ok := parseAllowedTrustedJSON(raw, allowTimestamps)
	return ok
}

func parseAllowedTrustedJSON(raw string, allowTimestamps bool) (any, bool) {
	if len(raw) == 0 || len(raw) > maxScriptletJSONBytes {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, false
	}
	if !validateTrustedJSONValue(val, 0, allowTimestamps) {
		return nil, false
	}
	return val, true
}

func validateTrustedJSONValue(v any, depth int, allowTimestamps bool) bool {
	switch x := v.(type) {
	case nil, bool:
		return true
	case json.Number:
		s := x.String()
		if depth == 0 {
			_, ok := isScriptletVocabInt(s)
			return ok
		}
		f, err := strconv.ParseFloat(s, 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		if allowTimestamps && isScriptletTimestampToken(x) {
			return true
		}
		return isScriptletVocabWord(x)
	case []any:
		if depth+1 > maxScriptletJSONDepth {
			return false
		}
		for _, elem := range x {
			if !validateTrustedJSONValue(elem, depth+1, allowTimestamps) {
				return false
			}
		}
		return true
	case map[string]any:
		if depth+1 > maxScriptletJSONDepth {
			return false
		}
		for _, elem := range x {
			if !validateTrustedJSONValue(elem, depth+1, allowTimestamps) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// expandTrustedJSONTimestamps validates raw as a trusted JSON container
// (object or array) and expands any exact Ombrine timestamp token leaves
// ($now$, $currentDate$, $currentISODate$). When no timestamp tokens appear,
// raw is returned unchanged.
func expandTrustedJSONTimestamps(raw string, now time.Time) (string, bool) {
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
		return "", false
	}
	val, ok := parseAllowedTrustedJSON(raw, true)
	if !ok {
		return "", false
	}
	if !strings.Contains(raw, "$now$") && !strings.Contains(raw, "$currentDate$") && !strings.Contains(raw, "$currentISODate$") {
		return raw, true
	}
	changed := false
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if isScriptletTimestampToken(x) {
				changed = true
				return expandScriptletTimestampToken(x, now)
			}
			return x
		case []any:
			for i, elem := range x {
				x[i] = walk(elem)
			}
			return x
		case map[string]any:
			for k, elem := range x {
				x[k] = walk(elem)
			}
			return x
		default:
			return v
		}
	}
	val = walk(val)
	if !changed {
		return raw, true
	}
	b, err := json.Marshal(val)
	if err != nil || len(b) > maxScriptletJSONBytes {
		return "", false
	}
	return string(b), true
}

// parseReplaceArgPattern parses a uBO trusted-replace-argument "repl:"
// specifier of the form "repl:/pattern/replacement/flags" and enforces
// isAllowedTextReplacement on the replacement (no backreferences, fixed
// vocabulary or empty deletion only).
func parseReplaceArgPattern(raw string) (re *regexp.Regexp, repl string, replaceAll bool, ok bool) {
	if !strings.HasPrefix(raw, "repl:/") || len(raw) > maxScriptletPatternLen {
		return nil, "", false, false
	}
	body := raw[6:]
	findSlash := func(s string, start int) int {
		for i := start; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if s[i] == '/' {
				return i
			}
		}
		return -1
	}
	sep1 := findSlash(body, 0)
	if sep1 <= 0 {
		return nil, "", false, false
	}
	sep2 := findSlash(body, sep1+1)
	if sep2 < 0 {
		return nil, "", false, false
	}
	pat := body[:sep1]
	replRaw := unescapeRegexSlashes(body[sep1+1 : sep2])
	flags := body[sep2+1:]
	if !isAllowedTextReplacement(replRaw) {
		return nil, "", false, false
	}
	compiled, isRegex, valid := compileRegexLiteral("/" + pat + "/" + flags)
	if !isRegex || !valid {
		return nil, "", false, false
	}
	return compiled, replRaw, strings.ContainsRune(flags, 'g'), true
}

// isExecutableScriptElement reports whether el is a <script> element whose
// text content executes or controls script/navigation execution: HTML
// classic scripts, ES modules, importmaps, speculationrules, and SVG
// scripts. Non-executable data blocks (application/json,
// application/ld+json, text/plain, etc.) return false.
func isExecutableScriptElement(el *dom.Node) bool {
	if el == nil || el.Type != dom.ElementNode || !strings.EqualFold(el.LocalName, "script") {
		return false
	}
	if el.Namespace == dom.NamespaceSVG {
		return true
	}
	if el.Namespace != dom.NamespaceHTML && el.Namespace != "" {
		return false
	}
	if t, ok := el.GetAttribute("type"); ok {
		tt := strings.ToLower(strings.TrimSpace(t))
		if tt == "" || isJSMIME(tt) {
			return true
		}
		base := tt
		if i := strings.IndexByte(base, ';'); i >= 0 {
			base = strings.TrimSpace(base[:i])
		}
		return base == "module" || base == "importmap" || base == "speculationrules"
	}
	if lang, ok := el.GetAttribute("language"); ok && strings.TrimSpace(lang) != "" {
		return isJSMIME("text/" + strings.ToLower(strings.TrimSpace(lang)))
	}
	return true
}

// isExecutableScriptNode reports whether n is an executable <script>
// element or a descendant of one (bounded ancestor walk; fails closed).
func isExecutableScriptNode(n *dom.Node) bool {
	for cur, depth := n, 0; cur != nil; cur, depth = cur.ParentElement(), depth+1 {
		if depth > maxDOMScriptletDepth {
			return true
		}
		if isExecutableScriptElement(cur) {
			return true
		}
	}
	return false
}

// isStyleNode reports whether n is a <style> element or a descendant of one.
func isStyleNode(n *dom.Node) bool {
	for cur, depth := n, 0; cur != nil; cur, depth = cur.ParentElement(), depth+1 {
		if depth > maxDOMScriptletDepth {
			return true
		}
		if cur.Type == dom.ElementNode && strings.EqualFold(cur.LocalName, "style") {
			return true
		}
	}
	return false
}

// unescapeHTMLEntitiesBounded decodes HTML character references (including
// numeric references without a trailing semicolon, as HTML5 accepts) for
// up to maxEntityPasses passes to defeat entity-obfuscated schemes.
func unescapeHTMLEntitiesBounded(s string) string {
	if !strings.ContainsRune(s, '&') || len(s) > maxSafetyURLBytes {
		return s
	}
	cur := s
	for pass := 0; pass < maxEntityPasses; pass++ {
		next := decodeNumericEntitiesNoSemi(html.UnescapeString(cur))
		if next == cur || len(next) > maxSafetyURLBytes {
			return next
		}
		cur = next
	}
	return cur
}

// decodeNumericEntitiesNoSemi decodes HTML5 numeric character references
// like &#106 or &#x6a that omit the trailing semicolon.
func decodeNumericEntitiesNoSemi(s string) string {
	if !strings.Contains(s, "&#") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '&' && i+2 < len(s) && s[i+1] == '#' {
			j := i + 2
			hex := false
			if j < len(s) && (s[j] == 'x' || s[j] == 'X') {
				hex = true
				j++
			}
			start := j
			for j < len(s) && j-start < 16 {
				c := s[j]
				if hex {
					if !isHexDigit(c) {
						break
					}
				} else if c < '0' || c > '9' {
					break
				}
				j++
			}
			if j > start {
				base := 10
				if hex {
					base = 16
				}
				if cp, err := strconv.ParseUint(s[start:j], base, 32); err == nil {
					if j < len(s) && s[j] == ';' {
						j++
					}
					if cp <= utf8.MaxRune && utf8.ValidRune(rune(cp)) {
						b.WriteRune(rune(cp))
					} else {
						b.WriteRune(utf8.RuneError)
					}
					i = j
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// isDangerousScriptletURL reports whether raw resolves to an executable
// URL scheme (javascript:, vbscript:, livescript:, mocha:, or an
// executable data: MIME such as text/html, image/svg+xml,
// application/xhtml+xml, or JavaScript). Parsing is case-, whitespace-,
// control-char-, and HTML-entity-insensitive.
func isDangerousScriptletURL(raw string) bool {
	if raw == "" {
		return false
	}
	if len(raw) > maxSafetyURLBytes {
		return true
	}
	if checkURLStringDangerous(raw) {
		return true
	}
	if unesc := unescapeHTMLEntitiesBounded(raw); unesc != raw {
		if checkURLStringDangerous(unesc) {
			return true
		}
	}
	return false
}

func checkURLStringDangerous(s string) bool {
	if len(s) > maxSafetyURLBytes {
		return true
	}
	// WHATWG URL parser strips leading/trailing C0 controls & spaces and
	// all ASCII tabs/newlines; strip NUL too as defense in depth.
	cleaned := stripURLControls(s)
	if cleaned == "" {
		return false
	}
	if u, ok := whatwgurl.Parse(cleaned, nil); ok {
		rest := u.OpaquePath
		if !u.Opaque {
			rest = strings.Join(u.Path, "/")
		}
		if isDangerousURLScheme(u.Scheme, rest) {
			return true
		}
	}
	// Fallback scheme check in case the remainder fails URL parsing.
	if colon := strings.IndexByte(cleaned, ':'); colon > 0 {
		var sb strings.Builder
		sb.Grow(colon)
		valid := true
		for i := 0; i < colon; i++ {
			c := cleaned[i]
			if c <= 0x20 {
				continue
			}
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if sb.Len() == 0 {
				if c < 'a' || c > 'z' {
					valid = false
					break
				}
			} else if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.') {
				valid = false
				break
			}
			sb.WriteByte(c)
		}
		if valid && sb.Len() > 0 && isDangerousURLScheme(sb.String(), cleaned[colon+1:]) {
			return true
		}
	}
	return false
}

func stripURLControls(s string) string {
	start, end := 0, len(s)
	for start < end && s[start] <= 0x20 {
		start++
	}
	for end > start && s[end-1] <= 0x20 {
		end--
	}
	s = s[start:end]
	if !strings.ContainsAny(s, "\t\n\r\x00") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\t', '\n', '\r', 0:
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func isDangerousURLScheme(scheme, rest string) bool {
	switch strings.ToLower(scheme) {
	case "javascript", "vbscript", "livescript", "mocha":
		return true
	case "data":
		hdr := rest
		if comma := strings.IndexByte(hdr, ','); comma >= 0 {
			hdr = hdr[:comma]
		}
		if semi := strings.IndexByte(hdr, ';'); semi >= 0 {
			hdr = hdr[:semi]
		}
		mime := compactASCIILower(hdr)
		if mime == "" {
			return false // empty data: MIME defaults to text/plain
		}
		if mime == "text/html" ||
			mime == "application/xhtml+xml" ||
			mime == "image/svg+xml" ||
			mime == "text/xml" ||
			mime == "application/xml" ||
			mime == "application/wasm" ||
			isJSMIME(mime) ||
			strings.HasSuffix(mime, "+html") ||
			strings.HasSuffix(mime, "+xml") ||
			strings.Contains(mime, "javascript") ||
			strings.Contains(mime, "ecmascript") {
			return true
		}
	}
	return false
}

func compactASCIILower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// isDangerousStyleValue reports whether CSS declaration/stylesheet text
// contains executable constructs: expression(), -moz-binding, behavior,
// or url()/@import pointing at a dangerous URL scheme. Comments, CSS
// backslash escapes, and HTML entities are decoded before inspection.
func isDangerousStyleValue(raw string) bool {
	if raw == "" {
		return false
	}
	if len(raw) > maxSafetyStyleBytes {
		return true
	}
	if checkCSSStringDangerous(raw) {
		return true
	}
	if unesc := unescapeHTMLEntitiesBounded(raw); unesc != raw {
		if checkCSSStringDangerous(unesc) {
			return true
		}
	}
	return false
}

func checkCSSStringDangerous(s string) bool {
	norm := normalizeCSSForSafety(s)
	if hasCSSFunction(norm, "expression") ||
		hasCSSProperty(norm, "-moz-binding") ||
		hasCSSProperty(norm, "behavior") {
		return true
	}
	// Check every url(...) argument.
	for i := 0; i < len(norm); {
		idx := strings.Index(norm[i:], "url")
		if idx < 0 {
			break
		}
		pos := i + idx
		if pos > 0 && isCSSIdentChar(norm[pos-1]) {
			i = pos + 3
			continue
		}
		j := skipCSSSpace(norm, pos+3)
		if j >= len(norm) || norm[j] != '(' {
			i = pos + 3
			continue
		}
		arg, next := extractCSSURLArg(norm, j+1)
		if isDangerousScriptletURL(arg) {
			return true
		}
		i = next
	}
	// Check @import "..." / @import '...' (url() form is covered above).
	for i := 0; i < len(norm); {
		idx := strings.Index(norm[i:], "@import")
		if idx < 0 {
			break
		}
		j := skipCSSSpace(norm, i+idx+7)
		if j < len(norm) && (norm[j] == '"' || norm[j] == '\'') {
			q := norm[j]
			k := j + 1
			for k < len(norm) && norm[k] != q {
				k++
			}
			if isDangerousScriptletURL(norm[j+1 : k]) {
				return true
			}
			i = k + 1
			continue
		}
		i = i + idx + 7
	}
	return false
}

// normalizeCSSForSafety strips CSS comments, decodes CSS backslash
// escapes, and lowercases ASCII.
func normalizeCSSForSafety(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		// Strip /* ... */ comments.
		if s[i] == '/' && i+1 < n && s[i+1] == '*' {
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				break
			}
			i += 2 + end + 2
			continue
		}
		// Decode CSS backslash escapes.
		if s[i] == '\\' && i+1 < n {
			next := s[i+1]
			if next == '\n' || next == '\f' {
				i += 2
				continue
			}
			if next == '\r' {
				i += 2
				if i < n && s[i] == '\n' {
					i++
				}
				continue
			}
			if isHexDigit(next) {
				j := i + 1
				var cp uint32
				for j < n && j-(i+1) < 6 && isHexDigit(s[j]) {
					cp = cp<<4 | uint32(unhexDigit(s[j]))
					j++
				}
				// Optional single trailing whitespace after hex escape.
				if j < n {
					if s[j] == '\r' && j+1 < n && s[j+1] == '\n' {
						j += 2
					} else if s[j] == ' ' || s[j] == '\t' || s[j] == '\n' || s[j] == '\r' || s[j] == '\f' {
						j++
					}
				}
				if cp >= 'A' && cp <= 'Z' {
					cp += 'a' - 'A'
				}
				if cp > 0 && cp <= utf8.MaxRune && utf8.ValidRune(rune(cp)) {
					b.WriteRune(rune(cp))
				}
				i = j
				continue
			}
			if next >= 'A' && next <= 'Z' {
				next += 'a' - 'A'
			}
			b.WriteByte(next)
			i += 2
			continue
		}
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func isCSSIdentChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
}

func skipCSSSpace(s string, i int) int {
	for i < len(s) && s[i] <= 0x20 {
		i++
	}
	return i
}

func hasCSSFunction(norm, fn string) bool {
	for i := 0; i < len(norm); {
		idx := strings.Index(norm[i:], fn)
		if idx < 0 {
			return false
		}
		pos := i + idx
		if pos == 0 || !isCSSIdentChar(norm[pos-1]) {
			j := skipCSSSpace(norm, pos+len(fn))
			if j < len(norm) && norm[j] == '(' {
				return true
			}
		}
		i = pos + len(fn)
	}
	return false
}

func hasCSSProperty(norm, prop string) bool {
	for i := 0; i < len(norm); {
		idx := strings.Index(norm[i:], prop)
		if idx < 0 {
			return false
		}
		pos := i + idx
		if pos == 0 || !isCSSIdentChar(norm[pos-1]) {
			j := skipCSSSpace(norm, pos+len(prop))
			if j < len(norm) && norm[j] == ':' {
				return true
			}
		}
		i = pos + len(prop)
	}
	return false
}

func extractCSSURLArg(norm string, start int) (arg string, next int) {
	j := skipCSSSpace(norm, start)
	if j >= len(norm) {
		return "", len(norm)
	}
	if norm[j] == '"' || norm[j] == '\'' {
		q := norm[j]
		k := j + 1
		for k < len(norm) && norm[k] != q {
			k++
		}
		arg = norm[j+1 : k]
		if k < len(norm) {
			k++
		}
		return arg, k
	}
	k := j
	for k < len(norm) && norm[k] != ')' && norm[k] != ';' {
		k++
	}
	arg = strings.TrimSpace(norm[j:k])
	if k < len(norm) {
		k++
	}
	return arg, k
}

// ---------------------------------------------------------------------------
// Attribute sinks (set-attr, trusted-set-attr, href-sanitizer, setAttribute)

func attrNames(attr string) (low, local string) {
	low = strings.ToLower(strings.TrimSpace(attr))
	local = low
	if i := strings.LastIndexByte(low, ':'); i >= 0 {
		local = low[i+1:]
	}
	return low, local
}

func isURLAttrName(low, local string) bool {
	switch local {
	case "href", "src", "action", "formaction", "data", "poster":
		return true
	}
	return low == "xlink:href"
}

func isDangerousLinkRel(val string) bool {
	for _, tok := range strings.Fields(strings.ToLower(val)) {
		if tok == "import" || tok == "modulepreload" {
			return true
		}
	}
	return false
}

func hasLinkRelToken(val, want string) bool {
	for _, tok := range strings.Fields(strings.ToLower(val)) {
		if tok == want {
			return true
		}
	}
	return false
}

func isExecutableLinkAs(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "script", "worker", "sharedworker", "serviceworker", "audioworklet", "paintworklet", "xslt":
		return true
	}
	return false
}

// isAlwaysExecutableAttr checks element-independent executable attribute
// sinks at rule install time. When isCopy is true, val is a "[otherAttr]"
// reference whose actual value is checked per element at runtime.
func isAlwaysExecutableAttr(attr, val string, isCopy bool) bool {
	low, local := attrNames(attr)
	if low == "" {
		return false
	}
	if strings.HasPrefix(low, "on") || strings.HasPrefix(local, "on") {
		return true
	}
	if low == "srcdoc" || local == "srcdoc" {
		return true
	}
	if isCopy {
		return false
	}
	if isURLAttrName(low, local) && isDangerousScriptletURL(val) {
		return true
	}
	if (low == "style" || local == "style") && isDangerousStyleValue(val) {
		return true
	}
	if (low == "rel" || local == "rel") && isDangerousLinkRel(val) {
		return true
	}
	return false
}

// isExecutableAttrSink checks both element-independent and element-specific
// executable attribute sinks before a scriptlet writes (attr, val) onto el.
func isExecutableAttrSink(el *dom.Node, attr, val string) bool {
	if isAlwaysExecutableAttr(attr, val, false) {
		return true
	}
	if el == nil || el.Type != dom.ElementNode {
		return false
	}
	_, local := attrNames(attr)
	tag := strings.ToLower(el.LocalName)
	switch tag {
	case "script":
		// Any attribute that makes <script> load external code or switch
		// from a data block into an executable script.
		switch local {
		case "src", "href", "type", "language":
			return true
		}
	case "link":
		switch local {
		case "rel":
			if isDangerousLinkRel(val) {
				return true
			}
			if hasLinkRelToken(val, "preload") && isExecutableLinkAs(el.GetAttr("as")) {
				return true
			}
		case "as":
			if isExecutableLinkAs(val) {
				return true
			}
		case "href":
			rel := el.GetAttr("rel")
			if isDangerousLinkRel(rel) || (hasLinkRelToken(rel, "preload") && isExecutableLinkAs(el.GetAttr("as"))) {
				return true
			}
		}
	case "base":
		if local == "href" {
			return true
		}
	case "meta":
		if local == "http-equiv" && strings.EqualFold(strings.TrimSpace(val), "refresh") {
			return true
		}
		if local == "content" && strings.EqualFold(strings.TrimSpace(el.GetAttr("http-equiv")), "refresh") {
			return true
		}
	case "animate", "set", "animatemotion", "animatetransform":
		if local == "attributename" {
			tLow, tLocal := attrNames(val)
			if strings.HasPrefix(tLow, "on") || strings.HasPrefix(tLocal, "on") ||
				tLocal == "srcdoc" || tLocal == "style" || isURLAttrName(tLow, tLocal) {
				return true
			}
		}
		if local == "to" || local == "from" || local == "by" || local == "values" {
			if isDangerousScriptletURL(val) || isDangerousStyleValue(val) {
				return true
			}
			if local == "values" && strings.ContainsRune(val, ';') {
				for _, part := range strings.Split(val, ";") {
					if isDangerousScriptletURL(part) || isDangerousStyleValue(part) {
						return true
					}
				}
			}
			tLow, tLocal := attrNames(el.GetAttr("attributeName"))
			if strings.HasPrefix(tLow, "on") || strings.HasPrefix(tLocal, "on") || tLocal == "srcdoc" {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Response / network resource sinks (replace-fetch/xhr-response, prevent-fetch)

// isExecutableResponse reports whether resp carries an executable resource
// (JavaScript, HTML, SVG, Wasm) by Content-Type header or URL path.
func isExecutableResponse(resp *netResponse) bool {
	if resp == nil {
		return false
	}
	if resp.header != nil {
		if ct, ok := resp.header.getRaw("content-type"); ok {
			if isExecutableResponseMIME(ct) {
				return true
			}
		}
	}
	return isExecutableURLPath(resp.url)
}

func isExecutableResponseMIME(ct string) bool {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	mime := strings.ToLower(strings.TrimSpace(ct))
	if mime == "" {
		return false
	}
	return isJSMIME(mime) ||
		mime == "text/html" ||
		mime == "application/xhtml+xml" ||
		mime == "image/svg+xml" ||
		mime == "application/wasm" ||
		strings.HasSuffix(mime, "+html") ||
		strings.Contains(mime, "javascript") ||
		strings.Contains(mime, "ecmascript")
}

func isExecutableURLPath(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	p := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		p = u.Path
	} else {
		if i := strings.IndexAny(p, "?#"); i >= 0 {
			p = p[:i]
		}
	}
	p = strings.ToLower(p)
	for _, ext := range []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", ".wasm", ".html", ".htm", ".xhtml", ".svg", ".svgz"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}

func isExecutableFetchRequest(r *request) bool {
	if r == nil {
		return false
	}
	switch r.destination {
	case "script", "worker", "sharedworker", "serviceworker", "audioworklet", "paintworklet", "document", "iframe", "xslt":
		return true
	}
	if isExecutableURLPath(r.url) {
		return true
	}
	if r.headers != nil {
		if acc, ok := r.headers.getRaw("accept"); ok {
			low := strings.ToLower(acc)
			if !strings.Contains(low, "*/*") {
				for _, part := range strings.Split(low, ",") {
					if isExecutableResponseMIME(part) {
						return true
					}
				}
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Function-argument and constant sinks (trusted-replace-argument, set-constant)

func isExecutableTagName(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "script", "iframe", "object", "embed", "link", "base", "meta", "style":
		return true
	}
	return false
}

func isAlwaysBlockedArgFuncName(name string) bool {
	switch name {
	case "eval", "Function", "AsyncFunction", "GeneratorFunction", "AsyncGeneratorFunction",
		"execScript", "write", "writeln", "insertAdjacentHTML", "setHTMLUnsafe",
		"parseHTMLUnsafe", "parseFromString", "createContextualFragment",
		"importScripts", "Worker", "SharedWorker", "addModule", "createPolicy":
		return true
	}
	return false
}

// isExecutableArgSink classifies whether a trusted-replace-argument target
// is statically forbidden (blockedAlways) or requires runtime attribute
// checking (checkSetAttr).
func isExecutableArgSink(segs []string, pos int, replVal js.Value, replRaw string) (blockedAlways bool, checkSetAttr bool) {
	if len(segs) == 0 {
		return false, false
	}
	leaf := segs[len(segs)-1]
	chain := strings.Join(segs, ".")
	if isAlwaysBlockedArgFuncName(leaf) {
		return true, false
	}
	// Defence in depth: block .call/.apply/.bind on always-blocked
	// executable sinks (e.g. eval.call, Function.prototype.apply) and
	// Reflect.apply / Reflect.construct.
	if leaf == "call" || leaf == "apply" || leaf == "bind" {
		for _, s := range segs[:len(segs)-1] {
			if isAlwaysBlockedArgFuncName(s) || s == "setTimeout" || s == "setInterval" || s == "Reflect" {
				return true, false
			}
		}
	}
	if leaf == "construct" && len(segs) >= 2 && segs[0] == "Reflect" {
		return true, false
	}
	// navigator.serviceWorker.register / ServiceWorkerContainer.prototype.register
	if leaf == "register" && (strings.Contains(chain, "serviceWorker") || strings.Contains(chain, "ServiceWorker")) {
		return true, false
	}
	// WebAssembly compilation/instantiation
	if strings.Contains(chain, "WebAssembly") {
		switch leaf {
		case "compile", "instantiate", "compileStreaming", "instantiateStreaming", "Module":
			return true, false
		}
	}
	// setTimeout / setInterval arg 0 executes string code.
	if (leaf == "setTimeout" || leaf == "setInterval") && pos == 0 {
		if !replVal.IsUndefined() && !replVal.IsNull() && !replVal.IsCallable() {
			return true, false
		}
	}
	// createElement / createElementNS tag name substitution.
	if (leaf == "createElement" && pos == 0) || (leaf == "createElementNS" && pos == 1) {
		if replVal.IsString() && isExecutableTagName(replVal.StringValue()) {
			return true, false
		}
		if isExecutableTagName(replRaw) {
			return true, false
		}
	}
	// Navigation sinks with dangerous URL schemes.
	if (leaf == "open" || leaf == "assign" || leaf == "replace") && pos == 0 {
		if replVal.IsString() && isDangerousScriptletURL(replVal.StringValue()) {
			return true, false
		}
		if isDangerousScriptletURL(replRaw) {
			return true, false
		}
	}
	// setAttribute / setAttributeNS: reject statically dangerous attr names
	// and validate (el, attr, val) at runtime on every call.
	if leaf == "setAttribute" || leaf == "setAttributeNS" {
		namePos := 0
		if leaf == "setAttributeNS" {
			namePos = 1
		}
		if pos == namePos {
			if replVal.IsString() && isAlwaysExecutableAttr(replVal.StringValue(), "", true) {
				return true, false
			}
			if isAlwaysExecutableAttr(replRaw, "", true) {
				return true, false
			}
		}
		return false, true
	}
	return false, false
}

// isExecutableSetConstantSink rejects trusted-set-constant assignments of
// executable URLs or HTML markup onto URL/HTML sink property names.
func isExecutableSetConstantSink(segs []string, val js.Value) bool {
	if len(segs) == 0 || !val.IsString() {
		return false
	}
	return isExecutableSetConstantSinkRaw(segs, val.StringValue())
}

func isExecutableSetConstantSinkRaw(segs []string, s string) bool {
	if len(segs) == 0 || s == "" {
		return false
	}
	low, local := attrNames(segs[len(segs)-1])
	if low == "srcdoc" || local == "srcdoc" {
		return true
	}
	if isURLAttrName(low, local) && isDangerousScriptletURL(s) {
		return true
	}
	if low == "innerhtml" || low == "outerhtml" {
		return true
	}
	return false
}
