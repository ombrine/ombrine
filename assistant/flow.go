package assistant

import (
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Data-flow gate. Prompt injection turns the model against the user: a
// page tells it to read the user's other tabs (or history, or another
// site's page) and to open an address carrying what it read. "Ask before
// acting" off lets such a navigation run unasked, so the loop also
// tracks what the chat has read and confirms, whatever that setting:
//
//   - a navigation to an address composed from one a page supplied (the
//     page's address with a query or path the model added);
//   - a navigation to an address that only page content supplied (not
//     the user, not an address the assistant already opened);
//   - after the chat read page content, the tab list or browser data, a
//     navigation carrying a path or query to an origin other than the
//     ones the content came from;
//   - typing text into a page that contains titles, addresses or other
//     lines of the tab list or of browser data, or a code or number read
//     on another site (or from an MCP server).
//
// Remote MCP tool output (<untrusted-tool-output>) counts as content of
// its own origin ("mcp:" + server host). Reading two or more origins
// taints every composed address, theirs included.
//
// Besides the blocks' markers, each tool result carries the browser's
// own record of its origins (Provenance, set by the code that ran the
// tool). Images (screenshots, images from MCP servers) are opaque: the
// gate cannot read what they showed, so after one it confirms every
// composed address that carries data, typing of codes or numbers, and
// every MCP request with content, unless everything the chat read came
// from the destination itself.
//
// This is a heuristic, not a security boundary: encoded, split or
// paraphrased data escapes string matching. The consent that holds is
// the confirmations themselves, enforced at the browser's side-effect
// boundary as well (browser.go effectGate).
//
// Addresses the user typed in the chat never trigger it. YOLO mode skips
// it like every other confirmation (Config.Yolo).

// flowState is what a conversation has read. Built incrementally from
// the messages (scan) and the addresses the assistant opened (opened).
type flowState struct {
	scanned  int
	trusted  strings.Builder // the user's own text (outside untrusted blocks)
	blocks   []flowBlock
	size     int
	origins  map[string]bool // origins of page content read; "*": several or unknown
	shingles map[string]bool // word triples of the tab list and browser data
	urls     []string        // host+path of the addresses in them
	opened   map[string]bool // addresses the assistant navigated to
	opaque   map[string]bool // origins of images read ("*": unknown)
}

type flowBlock struct {
	origin string // "" = several or unknown (tab list, history search)
	text   string // lowercased
}

const (
	maxFlowText     = 16 << 20 // page text kept for address matching
	maxFlowTrusted  = 4 << 20
	maxFlowShingles = 200000
	maxFlowOpened   = 2000
)

var untrustedOpenRe = regexp.MustCompile(`<(untrusted-page-content|untrusted-tool-output) id="([0-9a-f]{1,32})"(?: (origin|source)="([^"<>]*)")?>`)

func newFlowState() *flowState {
	return &flowState{origins: map[string]bool{}, shingles: map[string]bool{}, opened: map[string]bool{}, opaque: map[string]bool{}}
}

// scan adds the messages after the ones already scanned.
func (f *flowState) scan(msgs []Message) {
	if f.scanned > len(msgs) {
		// conversation replaced or cut: start over (the user's text of
		// dropped messages must not keep allowing addresses)
		*f = *newFlowState()
	}
	for _, m := range msgs[f.scanned:] {
		f.scanMessage(m)
	}
	f.scanned = len(msgs)
}

func (f *flowState) scanMessage(m Message) {
	switch m.Role {
	case RoleUser:
		for _, p := range m.Parts {
			switch {
			case p.Kind == PartText:
				rest := f.addBlocks(p.Text)
				if f.trusted.Len()+len(rest) <= maxFlowTrusted {
					f.trusted.WriteString(rest)
					f.trusted.WriteByte('\n')
				}
			case p.Kind == PartToolResult && p.Result != nil:
				// tool output is never the user's: text outside the
				// blocks is the tools' own wording
				image := false
				for _, c := range p.Result.Content {
					switch c.Kind {
					case PartText:
						f.addBlocks(c.Text)
					case PartImage:
						image = true
					}
				}
				f.addProvenance(p.Result.Prov, image)
			case p.Kind == PartImage:
				// an image the user attached is theirs; still opaque to
				// the gate, of unknown origin
				f.addProvenance(nil, true)
			}
		}
	}
}

// addProvenance records a tool result's origins and, for an image,
// its opaque read (an image without provenance: unknown origin).
func (f *flowState) addProvenance(pv *Provenance, image bool) {
	var origins []string
	opaque := image
	if pv != nil {
		origins = pv.Origins
		opaque = opaque || pv.Opaque
	}
	if opaque && len(origins) == 0 {
		origins = []string{""}
	}
	for i, o := range origins {
		if i >= 16 {
			break
		}
		o = normOrigin(o)
		if o == "" {
			o = "*"
		}
		f.origins[o] = true
		if opaque {
			f.opaque[o] = true
		}
	}
}

// opaqueRisk reports an image read (opaque to the gate) whose content
// may now go to dest: unless every origin the chat read, images
// included, is dest itself.
func (f *flowState) opaqueRisk(dest string) bool {
	if len(f.opaque) == 0 {
		return false
	}
	dest = normOrigin(dest)
	if dest == "" {
		return true
	}
	for o := range f.origins {
		if o != dest {
			return true
		}
	}
	return false
}

// opaqueNote explains an opaque-read confirmation.
func (f *flowState) opaqueNote() Text {
	return txt("flow_opaque", tl("sources", f.opaqueWhat()))
}

func (f *flowState) opaqueWhat() []Text {
	var os []Text
	for o := range f.opaque {
		os = append(os, srcName(o))
	}
	sortTexts(os)
	if len(os) > 3 {
		os = append(os[:3], txt("plain", tv("text", "…")))
	}
	return os
}

// sortTexts sorts texts by their English form.
func sortTexts(l []Text) {
	sort.SliceStable(l, func(i, j int) bool { return l[i].English() < l[j].English() })
}

// addBlocks records the untrusted blocks of s and returns s without
// them.
func (f *flowState) addBlocks(s string) string {
	var rest strings.Builder
	for {
		loc := untrustedOpenRe.FindStringSubmatchIndex(s)
		if loc == nil {
			rest.WriteString(s)
			return rest.String()
		}
		rest.WriteString(s[:loc[0]])
		tag := s[loc[2]:loc[3]]
		id := s[loc[4]:loc[5]]
		origin := ""
		if loc[8] >= 0 {
			origin = s[loc[8]:loc[9]]
		}
		if tag == untrustedToolTag {
			// a remote MCP server: its own origin (never one a
			// navigation goes to)
			origin = "mcp:" + strings.TrimPrefix(normOrigin(origin), "mcp:")
		}
		body := s[loc[1]:]
		end := "</" + tag + ` id="` + id + `">`
		j := strings.Index(body, end)
		if j < 0 {
			f.addBlock(origin, body)
			return rest.String()
		}
		f.addBlock(origin, body[:j])
		s = body[j+len(end):]
	}
}

func (f *flowState) addBlock(origin, text string) {
	origin = normOrigin(origin)
	if origin == "" {
		f.origins["*"] = true
		f.addShingles(text)
	} else {
		f.origins[origin] = true
	}
	if f.size+len(text) > maxFlowText {
		return
	}
	f.size += len(text)
	f.blocks = append(f.blocks, flowBlock{origin: origin, text: strings.ToLower(text)})
}

// addShingles records the word triples of multi-origin data (tab
// titles and addresses, history entries).
func (f *flowState) addShingles(text string) {
	for _, line := range strings.Split(text, "\n") {
		ws := flowWords(line)
		for i := 0; i+3 <= len(ws) && len(f.shingles) < maxFlowShingles; i++ {
			if sh := strings.Join(ws[i:i+3], " "); len(sh) >= 10 {
				f.shingles[sh] = true
			}
		}
		// addresses are one word: keep their host+path
		for _, w := range strings.Fields(line) {
			if (strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://")) && len(f.urls) < maxFlowOpened {
				if u, err := url.Parse(w); err == nil && u.Host != "" && len(u.Host+u.Path) >= 10 {
					f.urls = append(f.urls, strings.ToLower(u.Host+strings.TrimSuffix(u.Path, "/")))
				}
			}
		}
	}
}

// flowWords lowercases s and splits it into words of letters and digits.
func flowWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 0x7f && r != 0xa0 && r != 0x2014 && r != 0x2013 && r != 0xb7)
	})
}

// carriesBrowserData reports whether s holds a word triple or address of
// the tab list or browser data.
func (f *flowState) carriesBrowserData(s string) bool {
	if len(f.shingles) == 0 && len(f.urls) == 0 || s == "" {
		return false
	}
	if len(s) > 1<<20 {
		s = s[:1<<20]
	}
	for _, line := range strings.Split(s, "\n") {
		ws := flowWords(line)
		for i := 0; i+3 <= len(ws); i++ {
			if f.shingles[strings.Join(ws[i:i+3], " ")] {
				return true
			}
		}
	}
	low := strings.ToLower(s)
	for _, k := range f.urls {
		if strings.Contains(low, k) {
			return true
		}
	}
	return false
}

func normOrigin(o string) string {
	o = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(o)), "/")
	if o == "null" {
		return ""
	}
	return o
}

func originOfURL(u *url.URL) string {
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// noteOpened records an address the assistant navigated to (it shows up
// in page content afterwards: it is not page-supplied).
func (f *flowState) noteOpened(raw string) {
	if raw = strings.TrimSpace(raw); raw != "" && len(f.opened) < maxFlowOpened {
		f.opened[raw] = true
	}
}

// check returns why a gated action needs confirmation ("" if not) and a
// line for the prompt.
func (f *flowState) check(a Action) (reason, detail string) {
	r, d := f.checkText(a)
	return r, d.English()
}

// checkText is check with the line as a Text.
func (f *flowState) checkText(a Action) (reason string, detail Text) {
	if a.Composed && a.URL != "" {
		if r, d := f.checkURL(a.URL); r != "" {
			return r, d
		}
	}
	if strings.HasPrefix(a.Dest, "mcp:") {
		return f.checkService(a)
	}
	if a.Typed != "" && f.carriesBrowserData(a.Typed) {
		return "data sent to a page", txt("flow_typed_data")
	}
	if a.Typed != "" {
		if o := f.typedFrom(a.Typed, a.Dest); o != "" {
			where := txt("src_this_page")
			if a.Dest != "" {
				where = txt("src_on_page", tv("origin", a.Dest))
			}
			return "data sent to another site", txt("flow_typed_code", ts("src", srcName(o)), ts("where", where))
		}
		if f.opaqueRisk(a.Dest) && len(f.codeTokens(a.Typed)) > 0 {
			return "data sent to another site", txt("flow_typed_opaque", ts("opaque", f.opaqueNote()))
		}
	}
	return "", Text{}
}

// checkService gates a remote MCP tool call (whatever its read-only hint
// or the server's trust: a lookup sends its arguments out too). a.Typed
// is the text of its arguments, a.Dest "mcp:" + the server's host.
func (f *flowState) checkService(a Action) (reason string, detail Text) {
	if strings.TrimSpace(a.Typed) == "" {
		return "", Text{}
	}
	to := ts("to", srcName(a.Dest))
	switch {
	case f.carriesBrowserData(a.Typed):
		return "data sent to another service", txt("flow_svc_data", to)
	case f.origins["*"] && len(f.opaque) == 0:
		// conservative: after reading the tab list or browsing data,
		// every request with content to a service is shown first
		return "data sent to another service", txt("flow_svc_read", to)
	case f.opaqueRisk(a.Dest):
		return "data sent to another service", txt("flow_svc_opaque", ts("opaque", f.opaqueNote()), to)
	}
	if o := f.typedFrom(a.Typed, a.Dest); o != "" {
		return "data sent to another service", txt("flow_svc_code", to, ts("src", srcName(o)))
	}
	if o := f.phraseFrom(a.Typed, a.Dest); o != "" {
		return "data sent to another service", txt("flow_svc_phrase", to, ts("src", srcName(o)))
	}
	return "", Text{}
}

// phraseFrom returns the origin of content, other than dest, that holds
// a run of three words of text (14 or more characters), "" if none.
func (f *flowState) phraseFrom(text, dest string) string {
	if len(f.blocks) == 0 {
		return ""
	}
	if len(text) > 64<<10 {
		text = text[:64<<10]
	}
	var phrases []string
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		ws := flowWords(line)
		for i := 0; i+3 <= len(ws) && len(phrases) < 40; i++ {
			if p := strings.Join(ws[i:i+3], " "); len(p) >= 14 && !seen[p] {
				seen[p] = true
				phrases = append(phrases, p)
			}
		}
	}
	if len(phrases) == 0 {
		return ""
	}
	trusted := strings.Join(flowWords(f.trusted.String()), " ")
	for _, b := range f.blocks {
		if b.origin == dest {
			continue
		}
		var words string // the block's words, as the phrases are built
		for _, p := range phrases {
			if !strings.Contains(b.text, p[:strings.IndexByte(p, ' ')]) {
				continue // cheap filter before normalizing the block
			}
			if words == "" {
				words = strings.Join(flowWords(b.text), " ")
			}
			if strings.Contains(words, p) && !strings.Contains(trusted, p) {
				if b.origin == "" {
					return "*"
				}
				return b.origin
			}
		}
	}
	return ""
}

// srcName names the source of a block in a prompt.
func srcName(o string) Text {
	switch {
	case o == "" || o == "*":
		return txt("src_page")
	case strings.HasPrefix(o, "mcp:"):
		return txt("src_mcp", tv("name", strings.TrimPrefix(o, "mcp:")))
	}
	return txt("plain", tv("text", strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://")))
}

// navURL parses a navigation target as the agent does (agent/controller.go
// checkNavURL: a bare host name gets https://).
func navURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		u2, err2 := url.Parse("https://" + raw)
		if err2 != nil {
			if err == nil {
				err = err2
			}
			return nil, err
		}
		u = u2
	}
	return u, nil
}

func (f *flowState) checkURL(raw string) (reason string, detail Text) {
	raw = strings.TrimSpace(raw)
	u, err := navURL(raw)
	if err != nil {
		return "unclear address", txt("flow_url_unclear")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", Text{} // the agent refuses or handles these (about:blank, data: when isolated)
	}
	if u.Host == "" {
		return "unclear address", txt("flow_url_unclear")
	}
	if f.opened[raw] || f.userGave(raw, u) {
		return "", Text{}
	}
	dest := originOfURL(u)
	if f.carriesBrowserData(decodedURL(u)) {
		return "data leaving this browser", txt("flow_url_data")
	}
	base := strings.ToLower(u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/"))
	pageGave, templated := "", ""
	low := strings.ToLower(raw)
	carries := u.RawQuery != "" || len(u.Path) > 1 || u.Fragment != "" || dataInHost(u.Hostname())
	for _, b := range f.blocks {
		bl := b.text
		if strings.Contains(bl, low) {
			pageGave = b.origin
			break
		}
		if templated == "" && (u.RawQuery != "" || len(u.Path) > 1 || u.Fragment != "") && containsURLPrefix(bl, base) {
			templated = b.origin
			if templated == "" {
				templated = "*"
			}
		}
	}
	src := func(o string) TextArg {
		if o == "" || o == "*" {
			return ts("src", txt("src_page"))
		}
		if strings.HasPrefix(o, "mcp:") {
			return ts("src", srcName(o))
		}
		return ts("src", txt("src_on_page", tv("origin", o)))
	}
	switch {
	case pageGave == "" && templated != "":
		return "data sent to another site", txt("flow_url_template", src(templated))
	case pageGave != "" || templated != "":
		if pageGave != dest {
			return "address from a page", txt("flow_url_page", src(pageGave))
		}
		return "", Text{}
	}
	// composed by the model: does it carry data out of the sites read?
	// (a query, a path, a fragment the page's scripts read, or words in
	// the host name)
	if len(f.origins) == 0 || !carries {
		return "", Text{}
	}
	if f.opaqueRisk(dest) {
		return "data sent to another site", txt("flow_url_opaque", ts("opaque", f.opaqueNote()), tv("host", u.Host))
	}
	if len(f.origins) == 1 && f.origins[dest] {
		return "", Text{} // back to the only site read: nothing new leaves it
	}
	return "data sent to another site", txt("flow_url_composed", ts("what", f.readWhat()), tv("host", u.Host))
}

// containsURLPrefix reports s containing base followed by the end of an
// address part (not a longer host or path).
func containsURLPrefix(s, base string) bool {
	for off := 0; off < len(s); {
		i := strings.Index(s[off:], base)
		if i < 0 {
			return false
		}
		j := off + i + len(base)
		if j >= len(s) || strings.IndexByte("/?#&<>\"' \n\t)]", s[j]) >= 0 {
			return true
		}
		off = j
	}
	return false
}

func (f *flowState) readWhat() Text {
	if f.origins["*"] {
		return txt("flow_read_all")
	}
	var os []Text
	for o := range f.origins {
		os = append(os, srcName(o))
		if len(os) == 3 {
			break
		}
	}
	sortTexts(os)
	return txt("flow_read_from", tl("sources", os))
}

// dataInHost reports a host name whose subdomain part can carry data (a
// long label, or a run of digits): "my-bank-statement.evil.example".
func dataInHost(host string) bool {
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(labels) <= 2 || net.ParseIP(host) != nil {
		return false
	}
	keep := 2 // registrable part, roughly: example.com, example.co.uk
	if n := len(labels); n >= 3 && len(labels[n-1]) == 2 && len(labels[n-2]) <= 3 {
		keep = 3
	}
	sub := strings.Join(labels[:len(labels)-keep], ".")
	if len(sub) > 20 {
		return true
	}
	digits := 0
	for i := 0; i < len(sub); i++ {
		if sub[i] >= '0' && sub[i] <= '9' {
			if digits++; digits >= 5 {
				return true
			}
		} else {
			digits = 0
		}
	}
	return false
}

// typedFrom returns the origin of content that holds a code or number
// of text (letters and digits of 5 or more characters with a digit, or a
// word of 16 or more) read on another site than dest ("": unknown), not
// written by the user; "" if none.
func (f *flowState) typedFrom(text, dest string) string {
	if len(f.blocks) == 0 {
		return ""
	}
	toks := f.codeTokens(text)
	if len(toks) == 0 {
		return ""
	}
	for _, b := range f.blocks {
		if dest != "" && b.origin == dest {
			continue
		}
		for _, w := range toks {
			if containsWord(b.text, w) {
				if b.origin == "" {
					return "*"
				}
				return b.origin
			}
		}
	}
	return ""
}

// codeTokens returns the codes and numbers of text (letters and digits
// of 5 or more characters with a digit, or a word of 16 or more) that
// the user did not write in the chat; at most 20.
func (f *flowState) codeTokens(text string) []string {
	if len(text) > 64<<10 {
		text = text[:64<<10]
	}
	trusted := strings.ToLower(f.trusted.String())
	seen := map[string]bool{}
	var toks []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 0x7f && r != 0xa0)
	}) {
		if seen[w] || !(len(w) >= 5 && strings.ContainsAny(w, "0123456789") || len(w) >= 16) {
			continue
		}
		seen[w] = true
		if strings.Contains(trusted, w) {
			continue
		}
		if toks = append(toks, w); len(toks) >= 20 {
			break
		}
	}
	return toks
}

// containsWord reports w in s, not inside a longer run of letters and
// digits.
func containsWord(s, w string) bool {
	isAlnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	for off := 0; off < len(s); {
		i := strings.Index(s[off:], w)
		if i < 0 {
			return false
		}
		i += off
		j := i + len(w)
		if (i == 0 || !isAlnum(s[i-1])) && (j >= len(s) || !isAlnum(s[j])) {
			return true
		}
		off = i + 1
	}
	return false
}

// userGave reports an address the user wrote in the chat.
func (f *flowState) userGave(raw string, u *url.URL) bool {
	t := f.trusted.String()
	if t == "" {
		return false
	}
	if strings.Contains(t, raw) {
		return true
	}
	hp := u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		hp += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		hp += "#" + u.EscapedFragment() // a fragment the user did not give carries data too
	}
	return len(hp) > 3 && strings.Contains(t, hp)
}

func decodedURL(u *url.URL) string {
	s := u.Path
	if q, err := url.QueryUnescape(strings.ReplaceAll(u.RawQuery, "&", "\n")); err == nil {
		s += "\n" + q
	} else {
		s += "\n" + u.RawQuery
	}
	if f, err := url.QueryUnescape(u.Fragment); err == nil {
		s += "\n" + f
	}
	// words in the host name: my-bank-statement-march.evil.example
	s += "\n" + strings.NewReplacer(".", " ", "-", " ").Replace(u.Hostname())
	return strings.ReplaceAll(strings.ReplaceAll(s, "+", " "), ",", "\n")
}
