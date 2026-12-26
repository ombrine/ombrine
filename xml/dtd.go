package xml

import (
	"strings"
	"unicode/utf8"
)

// parseDoctype parses <!DOCTYPE ...> including the internal subset.
func (p *parser) parseDoctype() error {
	start := p.pos
	if len(p.frames) > 0 || len(p.stack) > 0 || p.rootSeen {
		return p.errAt(start, "DOCTYPE not allowed here")
	}
	if p.doctypeSeen {
		return p.errAt(start, "more than one DOCTYPE")
	}
	p.doctypeSeen = true
	const what = "DOCTYPE"
	p.pos += len("<!DOCTYPE")
	if err := p.requireSpace(what); err != nil {
		return err
	}
	name, err := p.scanName("DOCTYPE name")
	if err != nil {
		return err
	}
	ws := p.skipSpace()
	pub, sys, hasID, err := p.parseExternalID(ws, false, what)
	if err != nil {
		return err
	}
	if hasID {
		p.hasExtSubset = true
		p.htmlEntities = htmlEntityPublicID(pub)
		p.skipSpace()
	}
	if p.pos < len(p.src) && p.src[p.pos] == '[' {
		if err := p.parseInternalSubset(); err != nil {
			return err
		}
		p.skipSpace()
	}
	if p.pos >= len(p.src) {
		return p.eof(what)
	}
	if p.src[p.pos] != '>' {
		return p.errAt(p.pos, "unexpected character in DOCTYPE")
	}
	p.pos++
	return p.appendNode(start, p.doc.CreateDocumentType(name, pub, sys))
}

// parseExternalID parses an optional ExternalID (SYSTEM "s" | PUBLIC "p" "s").
// ws reports whether whitespace precedes p.pos. If publicOnly is true (a
// NOTATION declaration) the system literal after PUBLIC is optional.
func (p *parser) parseExternalID(ws, publicOnly bool, what string) (pub, sys string, ok bool, err error) {
	if m, _ := p.atPrefix("SYSTEM"); m {
		if !ws {
			return "", "", false, p.errAt(p.pos, "whitespace required before SYSTEM")
		}
		p.pos += 6
		if err := p.requireSpace(what); err != nil {
			return "", "", false, err
		}
		sys, err = p.parseLiteral(false, what)
		return "", sys, true, err
	}
	if m, _ := p.atPrefix("PUBLIC"); m {
		if !ws {
			return "", "", false, p.errAt(p.pos, "whitespace required before PUBLIC")
		}
		p.pos += 6
		if err := p.requireSpace(what); err != nil {
			return "", "", false, err
		}
		if pub, err = p.parseLiteral(true, what); err != nil {
			return "", "", false, err
		}
		ws := p.skipSpace()
		if publicOnly && (p.pos >= len(p.src) || (p.src[p.pos] != '"' && p.src[p.pos] != '\'')) {
			return pub, "", true, nil
		}
		if !ws {
			if p.pos >= len(p.src) {
				return "", "", false, p.eof(what)
			}
			return "", "", false, p.errAt(p.pos, "whitespace required before system literal")
		}
		sys, err = p.parseLiteral(false, what)
		return pub, sys, true, err
	}
	return "", "", false, nil
}

// parseLiteral parses a SystemLiteral or PubidLiteral.
func (p *parser) parseLiteral(pubid bool, what string) (string, error) {
	if p.pos >= len(p.src) {
		return "", p.eof(what)
	}
	q := p.src[p.pos]
	if q != '"' && q != '\'' {
		return "", p.errAt(p.pos, "expected quoted literal in %s", what)
	}
	start := p.pos + 1
	end := strings.IndexByte(p.src[start:], q)
	if end < 0 {
		return "", p.eof(what)
	}
	v := p.src[start : start+end]
	if len(v) > p.lim.MaxAttrValueLen {
		return "", p.limitErr(start, "literal longer than %d bytes", p.lim.MaxAttrValueLen)
	}
	if pubid {
		for i := 0; i < len(v); i++ {
			if !isPubidChar(v[i]) {
				r, _ := utf8.DecodeRuneInString(v[i:])
				return "", p.errAt(start+i, "invalid character %q in public identifier", r)
			}
		}
	}
	p.pos = start + end + 1
	return strings.Clone(v), nil
}

// parseInternalSubset tokenizes [ ... ] and records internal general
// entity declarations. Everything else is checked for basic syntax and
// skipped.
func (p *parser) parseInternalSubset() error {
	const what = "DOCTYPE internal subset"
	p.pos++ // '['
	for {
		if err := p.pollAbort(); err != nil {
			return err
		}
		p.skipSpace()
		if p.pos >= len(p.src) {
			return p.eof(what)
		}
		c := p.src[p.pos]
		if c == ']' {
			p.pos++
			return nil
		}
		if c == '%' {
			p.pos++
			if _, err := p.scanName("parameter entity name"); err != nil {
				return err
			}
			if p.pos >= len(p.src) {
				return p.eof(what)
			}
			if p.src[p.pos] != ';' {
				return p.errAt(p.pos, "parameter entity reference missing ';'")
			}
			p.pos++
			p.peRefSeen = true
			continue
		}
		var err error
		matched := false
		for _, kw := range [...]string{"<!--", "<?", "<!ENTITY", "<!ELEMENT", "<!ATTLIST", "<!NOTATION"} {
			m, _ := p.atPrefix(kw)
			if !m {
				continue
			}
			matched = true
			switch kw {
			case "<!--":
				err = p.parseComment(false)
			case "<?":
				err = p.parsePI(false)
			case "<!ENTITY":
				err = p.parseEntityDecl()
			default:
				err = p.skipMarkupDecl(len(kw))
			}
			break
		}
		if err != nil {
			return err
		}
		if !matched {
			rest := p.src[p.pos:]
			for _, kw := range [...]string{"<!--", "<!ENTITY", "<!ELEMENT", "<!ATTLIST", "<!NOTATION"} {
				if len(rest) < len(kw) && strings.HasPrefix(kw, rest) {
					return p.eof(what)
				}
			}
			return p.errAt(p.pos, "invalid markup in DOCTYPE internal subset")
		}
	}
}

// skipMarkupDecl skips an ELEMENT, ATTLIST or NOTATION declaration, honoring
// quoted strings (which may contain '>').
func (p *parser) skipMarkupDecl(kwLen int) error {
	const what = "markup declaration"
	start := p.pos
	p.pos += kwLen
	if err := p.requireSpace(what); err != nil {
		return err
	}
	s := p.src
	for i := p.pos; i < len(s); i++ {
		switch c := s[i]; c {
		case '>':
			p.pos = i + 1
			return nil
		case '"', '\'':
			j := strings.IndexByte(s[i+1:], c)
			if j < 0 {
				p.pos = len(s)
				return p.eof(what)
			}
			i += j + 1
		case '<':
			return p.errAt(i, "unexpected '<' in markup declaration")
		case '%':
			return p.errAt(i, "parameter entity reference not allowed within markup declaration in internal subset")
		}
		if i-start > p.lim.MaxCommentLen {
			return p.limitErr(start, "markup declaration longer than %d bytes", p.lim.MaxCommentLen)
		}
	}
	return p.eof(what)
}

// parseEntityDecl parses <!ENTITY ...>.
func (p *parser) parseEntityDecl() error {
	const what = "entity declaration"
	p.pos += len("<!ENTITY")
	if err := p.requireSpace(what); err != nil {
		return err
	}
	pe := false
	if p.pos < len(p.src) && p.src[p.pos] == '%' {
		pe = true
		p.pos++
		if err := p.requireSpace(what); err != nil {
			return err
		}
	}
	noff := p.pos
	name, err := p.scanName("entity name")
	if err != nil {
		return err
	}
	if strings.IndexByte(name, ':') >= 0 {
		return p.errAt(noff, "colon in entity name %q", name)
	}
	if err := p.requireSpace(what); err != nil {
		return err
	}
	if p.pos >= len(p.src) {
		return p.eof(what)
	}
	var ent *entity
	if c := p.src[p.pos]; c == '"' || c == '\'' {
		v, err := p.parseEntityValue()
		if err != nil {
			return err
		}
		ent = &entity{name: name, value: v}
	} else {
		_, _, ok, err := p.parseExternalID(true, false, what)
		if err != nil {
			return err
		}
		if !ok {
			return p.errAt(p.pos, "expected entity value or external ID")
		}
		ws := p.skipSpace()
		if m, _ := p.atPrefix("NDATA"); m {
			if pe {
				return p.errAt(p.pos, "NDATA not allowed in parameter entity declaration")
			}
			if !ws {
				return p.errAt(p.pos, "whitespace required before NDATA")
			}
			p.pos += 5
			if err := p.requireSpace(what); err != nil {
				return err
			}
			if _, err := p.scanName("notation name"); err != nil {
				return err
			}
		}
		ent = &entity{name: name, external: true}
	}
	p.skipSpace()
	if p.pos >= len(p.src) {
		return p.eof(what)
	}
	if p.src[p.pos] != '>' {
		return p.errAt(p.pos, "expected '>' at end of entity declaration")
	}
	p.pos++
	// XML 1.0 §4.2: the first declaration wins; §5.1: declarations after an
	// unread parameter entity reference are not processed.
	if pe || p.peRefSeen {
		return nil
	}
	if _, ok := predefined(name); ok {
		return nil
	}
	if p.entities == nil {
		p.entities = map[string]*entity{}
	}
	if p.entities[name] == nil {
		p.entities[name] = ent
	}
	return nil
}

// parseEntityValue parses a quoted EntityValue, expanding character
// references (general entity references are kept for expansion at use).
func (p *parser) parseEntityValue() (string, error) {
	const what = "entity value"
	q := p.src[p.pos]
	start := p.pos + 1
	s := p.src
	end := strings.IndexByte(s[start:], q)
	if end < 0 {
		// Report an earlier '%' or bad '&' first if present.
		end = len(s) - start
	}
	v := s[start : start+end]
	if strings.IndexAny(v, "%&") < 0 {
		if start+end >= len(s) {
			return "", p.eof(what)
		}
		p.pos = start + end + 1
		return strings.Clone(v), nil
	}
	var b []byte
	for i := 0; i < len(v); {
		c := v[i]
		switch c {
		case '%':
			return "", p.errAt(start+i, "parameter entity reference not allowed within markup declaration in internal subset")
		case '&':
			r, name, n, msg := parseRef(v, i)
			if msg != "" {
				return "", p.errAt(start+i, "%s", msg)
			}
			if name == "" {
				b = utf8.AppendRune(b, r)
			} else {
				b = append(b, v[i:i+n]...)
			}
			i += n
		default:
			j := i + 1
			for j < len(v) && v[j] != '%' && v[j] != '&' {
				j++
			}
			b = append(b, v[i:j]...)
			i = j
		}
	}
	if start+end >= len(s) {
		return "", p.eof(what)
	}
	p.pos = start + end + 1
	return string(b), nil
}

// htmlEntityPublicID reports whether a DOCTYPE public identifier is one for
// which HTML ("Parsing XML documents") requires a DTD defining the HTML
// named character references.
func htmlEntityPublicID(pub string) bool {
	switch pub {
	case "-//W3C//DTD XHTML 1.0 Transitional//EN",
		"-//W3C//DTD XHTML 1.1//EN",
		"-//W3C//DTD XHTML 1.0 Strict//EN",
		"-//W3C//DTD XHTML 1.0 Frameset//EN",
		"-//W3C//DTD XHTML Basic 1.0//EN",
		"-//W3C//DTD XHTML 1.1 plus MathML 2.0//EN",
		"-//W3C//DTD XHTML 1.1 plus MathML 2.0 plus SVG 1.1//EN",
		"-//W3C//DTD MathML 2.0//EN",
		"-//WAPFORUM//DTD XHTML Mobile 1.0//EN",
		// not in HTML's list, but browsers (and WPT) include them
		"-//WAPFORUM//DTD XHTML Mobile 1.1//EN",
		"-//WAPFORUM//DTD XHTML Mobile 1.2//EN":
		return true
	}
	return false
}
