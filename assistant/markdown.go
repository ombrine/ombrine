package assistant

import (
	"net/url"
	"strconv"
	"strings"
)

// A small Markdown subset for the panel: model output is untrusted text,
// so it is never treated as HTML; it is parsed into styled spans that
// the panel draws itself. Supported: paragraphs, # headings, - / 1.
// lists (nested by indentation), > quotes, ``` code blocks, --- rules,
// **bold**, *italic*, `code` and [text](http(s) URL) links. Everything
// else is plain text. Linear time; bounded output.

// MDKind is a block kind.
type MDKind int

const (
	MDPara MDKind = iota
	MDHeading
	MDBullet
	MDNumbered
	MDQuote
	MDCode
	MDRule
)

// MDSpan is a run of inline text with one style.
type MDSpan struct {
	Text   string
	Bold   bool
	Italic bool
	Code   bool
	URL    string // link target (http/https only)
}

// MDBlock is one block.
type MDBlock struct {
	Kind   MDKind
	Level  int // heading level 1-3; list nesting depth 0-3
	Number int // numbered list item number
	Spans  []MDSpan
	Code   string // MDCode content
	Lang   string // MDCode info string
}

const (
	mdMaxInput  = 4 << 20
	mdMaxBlocks = 10000
	mdMaxInline = 16 << 10 // longer lines are not inline-parsed
)

// ParseMarkdown parses s.
func ParseMarkdown(s string) []MDBlock {
	if len(s) > mdMaxInput {
		s = s[:mdMaxInput]
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var out []MDBlock
	var para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, MDBlock{Kind: MDPara, Spans: ParseInline(strings.Join(para, " "))})
			para = para[:0]
		}
	}
	for i := 0; i < len(lines) && len(out) < mdMaxBlocks; i++ {
		raw := lines[i]
		line := strings.TrimRight(raw, " \t")
		trim := strings.TrimLeft(line, " \t")
		indent := len(line) - len(trim)
		switch {
		case strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~"):
			flush()
			fence := trim[:3]
			lang := oneLineCut(strings.TrimSpace(trim[3:]), 20)
			var code []string
			i++
			for ; i < len(lines); i++ {
				if strings.HasPrefix(strings.TrimLeft(lines[i], " \t"), fence) {
					break
				}
				code = append(code, strings.TrimRight(lines[i], "\r"))
			}
			out = append(out, MDBlock{Kind: MDCode, Code: strings.Join(code, "\n"), Lang: lang})
		case trim == "":
			flush()
		case isRule(trim):
			flush()
			out = append(out, MDBlock{Kind: MDRule})
		case strings.HasPrefix(trim, "#"):
			n := 0
			for n < len(trim) && trim[n] == '#' {
				n++
			}
			if n <= 6 && (n == len(trim) || trim[n] == ' ') {
				flush()
				out = append(out, MDBlock{Kind: MDHeading, Level: min(n, 3), Spans: ParseInline(strings.TrimSpace(strings.TrimRight(trim[n:], "#")))})
			} else {
				para = append(para, trim)
			}
		case strings.HasPrefix(trim, ">"):
			flush()
			out = append(out, MDBlock{Kind: MDQuote, Spans: ParseInline(strings.TrimSpace(strings.TrimPrefix(trim, ">")))})
		case len(trim) > 1 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && trim[1] == ' ':
			flush()
			out = append(out, MDBlock{Kind: MDBullet, Level: min(indent/2, 3), Spans: ParseInline(strings.TrimSpace(trim[2:]))})
		default:
			if n, rest, ok := numbered(trim); ok {
				flush()
				out = append(out, MDBlock{Kind: MDNumbered, Level: min(indent/2, 3), Number: n, Spans: ParseInline(rest)})
				continue
			}
			// continuation of a list item
			if indent >= 2 && len(para) == 0 && len(out) > 0 && (out[len(out)-1].Kind == MDBullet || out[len(out)-1].Kind == MDNumbered) {
				b := &out[len(out)-1]
				b.Spans = append(b.Spans, MDSpan{Text: " "})
				b.Spans = append(b.Spans, ParseInline(trim)...)
				continue
			}
			para = append(para, trim)
		}
	}
	flush()
	return out
}

func isRule(s string) bool {
	if len(s) < 3 {
		return false
	}
	c := s[0]
	if c != '-' && c != '*' && c != '_' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != c && s[i] != ' ' {
			return false
		}
	}
	return true
}

func numbered(s string) (int, string, bool) {
	i := 0
	for i < len(s) && i < 9 && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(s) || (s[i] != '.' && s[i] != ')') || s[i+1] != ' ' {
		return 0, "", false
	}
	n, _ := strconv.Atoi(s[:i])
	return n, strings.TrimSpace(s[i+2:]), true
}

// ParseInline parses inline markup of one block.
func ParseInline(s string) []MDSpan {
	if len(s) > mdMaxInline {
		return []MDSpan{{Text: s}}
	}
	var out []MDSpan
	var cur strings.Builder
	bold, italic := false, false
	// last positions of the markers: "is there a closing marker later" in O(1)
	lastDbl := map[byte]int{'*': strings.LastIndex(s, "**"), '_': strings.LastIndex(s, "__")}
	lastOne := map[byte]int{'*': strings.LastIndexByte(s, '*'), '_': strings.LastIndexByte(s, '_')}
	emit := func() {
		if cur.Len() > 0 {
			out = append(out, MDSpan{Text: cur.String(), Bold: bold, Italic: italic})
			cur.Reset()
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_[]()#>-+.!", s[i+1]) >= 0:
			cur.WriteByte(s[i+1])
			i += 2
		case c == '`':
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				cur.WriteByte(c)
				i++
				continue
			}
			emit()
			out = append(out, MDSpan{Text: s[i+1 : i+1+j], Code: true, Bold: bold, Italic: italic})
			i += j + 2
		case (c == '*' || c == '_') && i+1 < len(s) && s[i+1] == c:
			// ** toggles bold when a closing marker exists (or closes)
			if bold || lastDbl[c] >= i+2 {
				emit()
				bold = !bold
			} else {
				cur.WriteString(s[i : i+2])
			}
			i += 2
		case c == '*' || c == '_' && (i == 0 || !isWordByte(s[i-1])):
			if italic || (i+1 < len(s) && s[i+1] != ' ' && lastOne[c] > i) {
				emit()
				italic = !italic
			} else {
				cur.WriteByte(c)
			}
			i++
		case c == '_' && italic && (i+1 == len(s) || !isWordByte(s[i+1])):
			emit()
			italic = false
			i++
		case c == '[':
			if text, target, n, ok := mdLink(s[i:]); ok {
				emit()
				out = append(out, MDSpan{Text: text, URL: target, Bold: bold, Italic: italic})
				i += n
				continue
			}
			cur.WriteByte(c)
			i++
		default:
			cur.WriteByte(c)
			i++
		}
	}
	emit()
	return out
}

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

// mdLink parses [text](url) at the start of s; only http(s) URLs make
// links (others stay text).
func mdLink(s string) (text, target string, n int, ok bool) {
	close := strings.Index(s, "](")
	if close < 1 || close > 1000 || strings.IndexByte(s[1:close], '[') >= 0 {
		return "", "", 0, false
	}
	end := strings.IndexByte(s[close+2:], ')')
	if end < 0 || end > 2048 {
		return "", "", 0, false
	}
	raw := strings.TrimSpace(s[close+2 : close+2+end])
	if sp := strings.IndexByte(raw, ' '); sp >= 0 {
		raw = raw[:sp] // drop a title
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", "", 0, false
	}
	return s[1:close], u.String(), close + 2 + end + 1, true
}
