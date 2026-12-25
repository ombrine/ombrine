package html

import (
	"slices"
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// tokenType is the kind of a token.
type tokenType int

const (
	tkChars tokenType = iota
	tkStartTag
	tkEndTag
	tkComment
	tkDoctype
	tkPI
	tkEOF
)

// token is a tokenizer output token.
type token struct {
	typ         tokenType
	name        string // tag name, doctype name, PI target
	data        string // characters, comment data, PI data
	attrs       []dom.Attr
	selfClosing bool
	ackSelf     bool

	// DOCTYPE
	publicID, systemID            string
	hasName, hasPublic, hasSystem bool
	forceQuirks                   bool
}

func (t *token) attr(name string) (string, bool) {
	for _, a := range t.attrs {
		if a.Name == name && a.Namespace == "" {
			return a.Value, true
		}
	}
	return "", false
}

// Tokenizer states.
type tState int

const (
	sData tState = iota
	sRCDATA
	sRAWTEXT
	sScriptData
	sPLAINTEXT
	sTagOpen
	sEndTagOpen
	sTagName
	sRCDATALessThan
	sRCDATAEndTagOpen
	sRCDATAEndTagName
	sRAWTEXTLessThan
	sRAWTEXTEndTagOpen
	sRAWTEXTEndTagName
	sScriptDataLessThan
	sScriptDataEndTagOpen
	sScriptDataEndTagName
	sScriptDataEscapeStart
	sScriptDataEscapeStartDash
	sScriptDataEscaped
	sScriptDataEscapedDash
	sScriptDataEscapedDashDash
	sScriptDataEscapedLessThan
	sScriptDataEscapedEndTagOpen
	sScriptDataEscapedEndTagName
	sScriptDataDoubleEscapeStart
	sScriptDataDoubleEscaped
	sScriptDataDoubleEscapedDash
	sScriptDataDoubleEscapedDashDash
	sScriptDataDoubleEscapedLessThan
	sScriptDataDoubleEscapeEnd
	sBeforeAttrName
	sAttrName
	sAfterAttrName
	sBeforeAttrValue
	sAttrValueDQ
	sAttrValueSQ
	sAttrValueUnquoted
	sAfterAttrValueQuoted
	sSelfClosingStartTag
	sBogusComment
	sMarkupDeclOpen
	sCommentStart
	sCommentStartDash
	sComment
	sCommentLessThan
	sCommentLessThanBang
	sCommentLessThanBangDash
	sCommentLessThanBangDashDash
	sCommentEndDash
	sCommentEnd
	sCommentEndBang
	sDOCTYPE
	sBeforeDOCTYPEName
	sDOCTYPEName
	sAfterDOCTYPEName
	sAfterDOCTYPEPublicKeyword
	sBeforeDOCTYPEPublicID
	sDOCTYPEPublicIDDQ
	sDOCTYPEPublicIDSQ
	sAfterDOCTYPEPublicID
	sBetweenDOCTYPEPublicSystem
	sAfterDOCTYPESystemKeyword
	sBeforeDOCTYPESystemID
	sDOCTYPESystemIDDQ
	sDOCTYPESystemIDSQ
	sAfterDOCTYPESystemID
	sBogusDOCTYPE
	sCDATASection
	sCDATASectionBracket
	sCDATASectionEnd
	sPIOpen
	sPITarget
	sAfterPITarget
	sPIData
	sPIQuestionable
	sCharRef
	sNamedCharRef
	sAmbiguousAmpersand
	sNumericCharRef
	sHexCharRefStart
	sDecCharRefStart // unused (spec reconsumes directly into decimal state)
	sHexCharRef
	sDecCharRef
	sNumericCharRefEnd
)

const eof = -1

// tokenizer implements the WHATWG HTML tokenizer as a resumable state
// machine over a rune buffer. Input can be appended (Write) or inserted at
// the insertion point (document.write).
type tokenizer struct {
	buf    []rune
	pos    int
	closed bool // no more input will be appended (EOF can be emitted)
	// limit, if >= 0, stops tokenization at that buffer index (used while
	// tokenizing document.write input reentrantly).
	limit int

	state, returnState tState

	tok          token // current tag/comment/doctype/PI token
	tagName      sbuf
	attrName     sbuf
	attrValue    sbuf
	inAttr       bool
	attrDropped  bool // current attribute is dropped (duplicate / over limits)
	attrSeen     map[string]struct{}
	commentData  sbuf
	tmp          []rune
	charRefCode  int
	lastStartTag string
	text         sbuf
	// attrBuf is the attribute list reused by start tags; a token being
	// emitted holds it (nil here meanwhile, so a reentrant tag uses a
	// fresh one) and consumers copy what they keep
	attrBuf []dom.Attr

	emitFn       func(t *token)
	cdataAllowed func() bool
	errFn        func(code string, pos int)

	lim      Limits
	keepCtrl bool
	stopped  bool
	// pollFn, if set, is called every pollSteps steps; true pauses the
	// run (paused) until the next one: the script that asked for the
	// parse was interrupted or the DOM budget is exhausted
	pollFn      func() bool
	pollN       int
	paused      bool
	lastWasCR   bool
	tagTooLong  bool
	dropCurrent bool
	totalInput  int // cumulative runes accepted across appendInput/insertInput
}

func newTokenizer(lim Limits, keepCtrl bool) *tokenizer {
	return &tokenizer{limit: -1, lim: lim, keepCtrl: keepCtrl}
}

// ---------------------------------------------------------------------------
// Input handling

// isStripped reports whether r is removed from the input stream by the
// browser's policy (C0/C1 controls except tab/LF/FF/CR/NUL, and noncharacters).
func isStripped(r rune) bool {
	if r < 0x20 {
		return r != '\t' && r != '\n' && r != '\f' && r != '\r' && r != 0
	}
	if r >= 0x7F && r <= 0x9F {
		return true
	}
	return isNoncharacter(r)
}

func isNoncharacter(r rune) bool {
	return (r >= 0xFDD0 && r <= 0xFDEF) || (r&0xFFFE == 0xFFFE && r <= 0x10FFFF)
}

// preprocess converts s to runes, normalizing newlines (CRLF/CR -> LF),
// replacing invalid UTF-8 with U+FFFD and stripping controls per policy.
func (t *tokenizer) preprocess(s string) []rune {
	return t.preprocessAppendLimit(make([]rune, 0, len(s)), s, -1)
}

// preprocessAppend is preprocess appending to out, capped at maxAdd runes
// when maxAdd >= 0.
func (t *tokenizer) preprocessAppendLimit(out []rune, s string, maxAdd int) []rune {
	if maxAdd == 0 || len(s) == 0 {
		return out
	}
	grow := len(s)
	if maxAdd > 0 && grow > maxAdd {
		grow = maxAdd
	}
	// every input byte yields at most one rune: write into the capacity
	out = slices.Grow(out, grow)
	startLen := len(out)
	j := startLen
	buf := out[:cap(out)]
	limit := len(buf)
	if maxAdd > 0 && startLen+maxAdd < limit {
		limit = startLen + maxAdd
	}
	for i := 0; i < len(s) && j < limit; {
		c := s[i]
		if c >= 0x20 && c < 0x7F {
			// printable ASCII runs: kept as is (the common case)
			t.lastWasCR = false
			for i < len(s) && j < limit {
				c = s[i]
				if c < 0x20 || c >= 0x7F {
					break
				}
				buf[j] = rune(c)
				j++
				i++
			}
			continue
		}
		var r rune
		if c < utf8.RuneSelf {
			r = rune(c)
			i++
		} else {
			var sz int
			r, sz = utf8.DecodeRuneInString(s[i:])
			i += sz
		}
		if r == '\n' && t.lastWasCR {
			t.lastWasCR = false
			continue
		}
		t.lastWasCR = false
		if r == '\r' {
			t.lastWasCR = true
			r = '\n'
		}
		if !t.keepCtrl && isStripped(r) {
			continue
		}
		buf[j] = r
		j++
	}
	return buf[:j]
}

// appendInput appends s at the end of the input buffer.
func (t *tokenizer) appendInput(s string) {
	if t.pos > 0 && t.pos == len(t.buf) && t.limit < 0 && len(t.buf) > 1<<16 {
		// everything consumed: drop the processed prefix to save memory
		t.buf = t.buf[:0]
		t.pos = 0
	}
	rem := -1
	if t.lim.MaxInputSize > 0 {
		rem = t.lim.MaxInputSize - t.totalInput
		if rem <= 0 {
			return // over the cumulative input limit: dropped
		}
	}
	// preprocess straight into the buffer (no intermediate rune slice)
	start := len(t.buf)
	t.buf = t.preprocessAppendLimit(t.buf, s, rem)
	t.totalInput += len(t.buf) - start
}

// insertInput inserts s at index at (document.write insertion point) and
// returns the number of runes inserted.
func (t *tokenizer) insertInput(at int, s string) int {
	rem := -1
	if t.lim.MaxInputSize > 0 {
		rem = t.lim.MaxInputSize - t.totalInput
		if rem <= 0 {
			return 0
		}
	}
	saveCR := t.lastWasCR
	t.lastWasCR = false
	grow := len(s)
	if rem > 0 && grow > rem {
		grow = rem
	}
	rs := t.preprocessAppendLimit(make([]rune, 0, grow), s, rem)
	t.lastWasCR = saveCR
	if len(rs) == 0 {
		return 0
	}
	if at < 0 || at > len(t.buf) {
		at = len(t.buf)
	}
	t.totalInput += len(rs)
	t.buf = append(t.buf, rs...)
	copy(t.buf[at+len(rs):], t.buf[at:len(t.buf)-len(rs)])
	copy(t.buf[at:], rs)
	return len(rs)
}

func (t *tokenizer) end() int {
	if t.limit >= 0 && t.limit < len(t.buf) {
		return t.limit
	}
	return len(t.buf)
}

// atEOF reports whether the end of the available input is the real EOF.
func (t *tokenizer) atEOF() bool {
	return t.closed && (t.limit < 0 || t.limit >= len(t.buf))
}

func (t *tokenizer) consume() rune {
	if t.pos >= t.end() {
		return eof
	}
	r := t.buf[t.pos]
	t.pos++
	return r
}

// reconsume pushes back the character just consumed (no-op for EOF).
func (t *tokenizer) reconsume(c rune) {
	if c != eof {
		t.pos--
	}
}

// avail reports whether n more characters are available, or the real EOF
// has been reached (so the caller can decide). If false the tokenizer must
// suspend until more input arrives.
func (t *tokenizer) avail(n int) bool {
	return t.end()-t.pos >= n || t.atEOF()
}

func (t *tokenizer) err(code string) {
	if t.errFn != nil {
		t.errFn(code, t.pos)
	}
}

// ---------------------------------------------------------------------------
// Emission

func (t *tokenizer) emitChar(r rune) { t.text.WriteRune(r) }

func (t *tokenizer) emitString(s string) { t.text.WriteString(s) }

func (t *tokenizer) flushText() {
	if t.text.Len() == 0 {
		return
	}
	tk := token{typ: tkChars, data: t.text.String()}
	t.text.Reset()
	t.emitFn(&tk)
}

func (t *tokenizer) emit(tk *token) {
	t.flushText()
	if tk.typ == tkStartTag {
		t.lastStartTag = tk.name
	}
	t.emitFn(tk)
}

func (t *tokenizer) emitEOF() {
	t.flushText()
	t.emitFn(&token{typ: tkEOF})
	t.stopped = true
}

func (t *tokenizer) newTag(typ tokenType) {
	t.tok = token{typ: typ}
	t.tagName.Reset()
	t.inAttr = false
	t.attrSeen = nil
	t.tagTooLong = false
}

func (t *tokenizer) appendTagName(r rune) {
	if t.tagName.Len() >= t.lim.MaxTagNameLen {
		t.tagTooLong = true
		return
	}
	t.tagName.WriteRune(r)
}

func (t *tokenizer) startAttr() {
	t.finishAttr()
	t.attrName.Reset()
	t.attrValue.Reset()
	t.inAttr = true
	t.attrDropped = false
}

// finishAttrName runs the duplicate-attribute check when leaving the
// attribute name state.
func (t *tokenizer) finishAttrName() {
	if !t.inAttr || t.attrDropped {
		return
	}
	name := t.attrName.b
	if len(name) > t.lim.MaxAttrNameLen || len(t.tok.attrs) >= t.lim.MaxAttrs {
		t.attrDropped = true
		return
	}
	if len(t.tok.attrs) < 16 && t.attrSeen == nil {
		for _, a := range t.tok.attrs {
			if a.Name == string(name) {
				t.err("duplicate-attribute")
				t.attrDropped = true
				return
			}
		}
		return
	}
	if t.attrSeen == nil {
		t.attrSeen = make(map[string]struct{}, 32)
		for _, a := range t.tok.attrs {
			t.attrSeen[a.Name] = struct{}{}
		}
	}
	if _, dup := t.attrSeen[string(name)]; dup {
		t.err("duplicate-attribute")
		t.attrDropped = true
	}
}

func (t *tokenizer) finishAttr() {
	if !t.inAttr {
		return
	}
	t.inAttr = false
	if t.attrDropped {
		return
	}
	if t.attrValue.Len() > t.lim.MaxAttrValueLen {
		return
	}
	name := t.attrName.atom()
	if t.tok.attrs == nil {
		t.tok.attrs, t.attrBuf = t.attrBuf[:0], nil
	}
	t.tok.attrs = append(t.tok.attrs, dom.Attr{Name: name, Value: t.attrValue.String()})
	if t.attrSeen != nil {
		t.attrSeen[name] = struct{}{}
	}
}

func (t *tokenizer) appendAttrValue(r rune) {
	if t.attrDropped {
		return
	}
	if t.attrValue.Len() > t.lim.MaxAttrValueLen {
		t.attrDropped = true
		return
	}
	t.attrValue.WriteRune(r)
}

func (t *tokenizer) emitTag() {
	t.finishAttr()
	t.tok.name = t.tagName.atom()
	if t.tagTooLong {
		// pathological tag names are dropped entirely
		t.err("tag-name-too-long")
		return
	}
	if t.tok.typ == tkEndTag {
		if len(t.tok.attrs) > 0 {
			t.err("end-tag-with-attributes")
		}
		if t.tok.selfClosing {
			t.err("end-tag-with-trailing-solidus")
		}
	}
	tk := t.tok
	t.emit(&tk)
	// the consumers copied the attributes they keep: reuse the list
	if t.attrBuf == nil && tk.attrs != nil && cap(tk.attrs) <= 64 {
		clear(tk.attrs)
		t.attrBuf = tk.attrs[:0]
	}
}

func (t *tokenizer) isAppropriateEndTag() bool {
	return t.lastStartTag != "" && t.tagName.is(t.lastStartTag)
}

func (t *tokenizer) newComment(data string) {
	t.tok = token{typ: tkComment}
	t.commentData.Reset()
	t.commentData.WriteString(data)
}

func (t *tokenizer) appendComment(r rune) {
	if t.commentData.Len() < t.lim.MaxCommentLen {
		t.commentData.WriteRune(r)
	}
}

func (t *tokenizer) appendCommentStr(s string) {
	if t.commentData.Len() < t.lim.MaxCommentLen {
		t.commentData.WriteString(s)
	}
}

func (t *tokenizer) emitComment() {
	t.tok.data = t.commentData.String()
	tk := t.tok
	t.emit(&tk)
}

func (t *tokenizer) newDoctype() {
	t.tok = token{typ: tkDoctype}
	t.commentData.Reset()
}

// doctype fields are accumulated in commentData then stored.
func (t *tokenizer) appendDoctype(r rune) {
	if t.commentData.Len() < t.lim.MaxDoctypeLen {
		t.commentData.WriteRune(r)
	}
}

func (t *tokenizer) storeDoctypeName() {
	t.tok.name = t.commentData.String()
	t.commentData.Reset()
}

func (t *tokenizer) emitDoctype() {
	tk := t.tok
	t.emit(&tk)
}

func (t *tokenizer) emitPI() {
	t.tok.data = t.commentData.String()
	tk := t.tok
	t.emit(&tk)
}

// tmpToComment implements "convert the temporary buffer to a comment".
func (t *tokenizer) tmpToComment() {
	t.newComment("?" + string(t.tmp))
}

func (t *tokenizer) charRefInAttr() bool {
	switch t.returnState {
	case sAttrValueDQ, sAttrValueSQ, sAttrValueUnquoted:
		return true
	}
	return false
}

func (t *tokenizer) flushCharRef() {
	if t.charRefInAttr() {
		for _, r := range t.tmp {
			t.appendAttrValue(r)
		}
	} else {
		for _, r := range t.tmp {
			t.emitChar(r)
		}
	}
}

func isASCIIAlpha(r rune) bool { return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' }
func isASCIIDigit(r rune) bool { return '0' <= r && r <= '9' }
func isASCIIAlnum(r rune) bool { return isASCIIAlpha(r) || isASCIIDigit(r) }
func isASCIIHex(r rune) bool {
	return isASCIIDigit(r) || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F'
}
func isASCIIUpper(r rune) bool { return 'A' <= r && r <= 'Z' }
func toLower(r rune) rune {
	if isASCIIUpper(r) {
		return r + 0x20
	}
	return r
}
func isWS(r rune) bool { return r == '\t' || r == '\n' || r == '\f' || r == ' ' }

// matchAhead reports whether the input at pos matches s (ASCII
// case-insensitively if ci).
func (t *tokenizer) matchAhead(s string, ci bool) bool {
	if t.end()-t.pos < len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		r := t.buf[t.pos+i]
		c := rune(s[i])
		if ci {
			r, c = toLower(r), toLower(c)
		}
		if r != c {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// The state machine

// run tokenizes until the input is exhausted (suspending) or EOF is
// emitted or the tokenizer is stopped.
func (t *tokenizer) run() {
	t.paused = false
	for !t.stopped {
		if t.pos >= t.end() && !t.atEOF() {
			break
		}
		if t.pollFn != nil {
			if t.pollN++; t.pollN >= pollSteps {
				t.pollN = 0
				if t.pollFn() {
					t.paused = true
					break
				}
			}
		}
		if !t.step() {
			break
		}
	}
	if !t.stopped {
		t.flushText()
	}
}

// pollSteps is the number of tokenizer steps between two polls of
// tokenizer.pollFn.
const pollSteps = 2048

// step processes one state transition; returns false to suspend (waiting
// for more input without consuming anything).
func (t *tokenizer) step() bool {
	switch t.state {
	case sData:
		// fast path over ordinary characters (in slices, so that a huge
		// text polls pollFn too)
		if i, end := t.pos, min(t.end(), t.pos+1<<16); i < end {
			for i < end {
				r := t.buf[i]
				if r == '&' || r == '<' || r == 0 {
					break
				}
				i++
			}
			t.text.writeRunes(t.buf[t.pos:i])
			t.pos = i
		}
		c := t.consume()
		switch c {
		case '&':
			t.returnState = sData
			t.state = sCharRef
		case '<':
			t.state = sTagOpen
		case 0:
			t.err("unexpected-null-character")
			t.emitChar(0)
		case eof:
			if t.atEOF() {
				t.emitEOF()
			}
		default:
			t.emitChar(c)
		}

	case sRCDATA, sRAWTEXT, sScriptData, sPLAINTEXT:
		st := t.state
		if i, end := t.pos, min(t.end(), t.pos+1<<16); i < end {
			for i < end {
				r := t.buf[i]
				if r == 0 || r == '<' && st != sPLAINTEXT || r == '&' && st == sRCDATA {
					break
				}
				i++
			}
			t.text.writeRunes(t.buf[t.pos:i])
			t.pos = i
			if i == end && i < t.end() {
				return true
			}
		}
		c := t.consume()
		switch {
		case c == eof:
			if t.atEOF() {
				t.emitEOF()
			}
		case c == 0:
			t.err("unexpected-null-character")
			t.emitChar(0xFFFD)
		case c == '&' && st == sRCDATA:
			t.returnState = sRCDATA
			t.state = sCharRef
		case c == '<' && st == sRCDATA:
			t.state = sRCDATALessThan
		case c == '<' && st == sRAWTEXT:
			t.state = sRAWTEXTLessThan
		case c == '<' && st == sScriptData:
			t.state = sScriptDataLessThan
		default:
			t.emitChar(c)
		}

	case sTagOpen:
		c := t.consume()
		switch {
		case c == '!':
			t.state = sMarkupDeclOpen
		case c == '/':
			t.state = sEndTagOpen
		case isASCIIAlpha(c):
			t.newTag(tkStartTag)
			t.reconsume(c)
			t.state = sTagName
		case c == '?':
			t.tmp = t.tmp[:0]
			t.state = sPIOpen
		case c == eof:
			t.err("eof-before-tag-name")
			t.emitChar('<')
			t.emitEOF()
		default:
			t.err("invalid-first-character-of-tag-name")
			t.emitChar('<')
			t.reconsume(c)
			t.state = sData
		}

	case sEndTagOpen:
		c := t.consume()
		switch {
		case isASCIIAlpha(c):
			t.newTag(tkEndTag)
			t.reconsume(c)
			t.state = sTagName
		case c == '>':
			t.err("missing-end-tag-name")
			t.state = sData
		case c == eof:
			t.err("eof-before-tag-name")
			t.emitString("</")
			t.emitEOF()
		default:
			t.err("invalid-first-character-of-tag-name")
			t.newComment("")
			t.reconsume(c)
			t.state = sBogusComment
		}

	case sTagName:
		c := t.consume()
		switch {
		case isWS(c):
			t.state = sBeforeAttrName
		case c == '/':
			t.state = sSelfClosingStartTag
		case c == '>':
			t.state = sData
			t.emitTag()
		case isASCIIUpper(c):
			t.appendTagName(c + 0x20)
		case c == 0:
			t.err("unexpected-null-character")
			t.appendTagName(0xFFFD)
		case c == eof:
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			t.appendTagName(c)
		}

	case sRCDATALessThan, sRAWTEXTLessThan:
		c := t.consume()
		if c == '/' {
			t.tmp = t.tmp[:0]
			if t.state == sRCDATALessThan {
				t.state = sRCDATAEndTagOpen
			} else {
				t.state = sRAWTEXTEndTagOpen
			}
		} else {
			t.emitChar('<')
			t.reconsume(c)
			if t.state == sRCDATALessThan {
				t.state = sRCDATA
			} else {
				t.state = sRAWTEXT
			}
		}

	case sRCDATAEndTagOpen, sRAWTEXTEndTagOpen, sScriptDataEndTagOpen, sScriptDataEscapedEndTagOpen:
		c := t.consume()
		var nameState, back tState
		switch t.state {
		case sRCDATAEndTagOpen:
			nameState, back = sRCDATAEndTagName, sRCDATA
		case sRAWTEXTEndTagOpen:
			nameState, back = sRAWTEXTEndTagName, sRAWTEXT
		case sScriptDataEndTagOpen:
			nameState, back = sScriptDataEndTagName, sScriptData
		default:
			nameState, back = sScriptDataEscapedEndTagName, sScriptDataEscaped
		}
		if isASCIIAlpha(c) {
			t.newTag(tkEndTag)
			t.reconsume(c)
			t.state = nameState
		} else {
			t.emitString("</")
			t.reconsume(c)
			t.state = back
		}

	case sRCDATAEndTagName, sRAWTEXTEndTagName, sScriptDataEndTagName, sScriptDataEscapedEndTagName:
		c := t.consume()
		var back tState
		switch t.state {
		case sRCDATAEndTagName:
			back = sRCDATA
		case sRAWTEXTEndTagName:
			back = sRAWTEXT
		case sScriptDataEndTagName:
			back = sScriptData
		default:
			back = sScriptDataEscaped
		}
		switch {
		case isWS(c) && t.isAppropriateEndTag():
			t.state = sBeforeAttrName
		case c == '/' && t.isAppropriateEndTag():
			t.state = sSelfClosingStartTag
		case c == '>' && t.isAppropriateEndTag():
			t.state = sData
			t.emitTag()
		case isASCIIUpper(c):
			t.appendTagName(c + 0x20)
			t.tmp = append(t.tmp, c)
			if len(t.tmp) > len(t.lastStartTag) {
				// Cannot match lastStartTag anymore; flush as text and return
				// to the rawtext/rcdata/script state to bound t.tmp.
				t.emitString("</")
				for _, r := range t.tmp {
					t.emitChar(r)
				}
				t.tmp = t.tmp[:0]
				t.state = back
			}
		case 'a' <= c && c <= 'z':
			t.appendTagName(c)
			t.tmp = append(t.tmp, c)
			if len(t.tmp) > len(t.lastStartTag) {
				t.emitString("</")
				for _, r := range t.tmp {
					t.emitChar(r)
				}
				t.tmp = t.tmp[:0]
				t.state = back
			}
		default:
			t.emitString("</")
			for _, r := range t.tmp {
				t.emitChar(r)
			}
			t.reconsume(c)
			t.state = back
		}

	case sScriptDataLessThan:
		c := t.consume()
		switch c {
		case '/':
			t.tmp = t.tmp[:0]
			t.state = sScriptDataEndTagOpen
		case '!':
			t.state = sScriptDataEscapeStart
			t.emitString("<!")
		default:
			t.emitChar('<')
			t.reconsume(c)
			t.state = sScriptData
		}

	case sScriptDataEscapeStart:
		c := t.consume()
		if c == '-' {
			t.state = sScriptDataEscapeStartDash
			t.emitChar('-')
		} else {
			t.reconsume(c)
			t.state = sScriptData
		}

	case sScriptDataEscapeStartDash:
		c := t.consume()
		if c == '-' {
			t.state = sScriptDataEscapedDashDash
			t.emitChar('-')
		} else {
			t.reconsume(c)
			t.state = sScriptData
		}

	case sScriptDataEscaped:
		c := t.consume()
		switch c {
		case '-':
			t.state = sScriptDataEscapedDash
			t.emitChar('-')
		case '<':
			t.state = sScriptDataEscapedLessThan
		case 0:
			t.err("unexpected-null-character")
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.emitChar(c)
		}

	case sScriptDataEscapedDash:
		c := t.consume()
		switch c {
		case '-':
			t.state = sScriptDataEscapedDashDash
			t.emitChar('-')
		case '<':
			t.state = sScriptDataEscapedLessThan
		case 0:
			t.err("unexpected-null-character")
			t.state = sScriptDataEscaped
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.state = sScriptDataEscaped
			t.emitChar(c)
		}

	case sScriptDataEscapedDashDash:
		c := t.consume()
		switch c {
		case '-':
			t.emitChar('-')
		case '<':
			t.state = sScriptDataEscapedLessThan
		case '>':
			t.state = sScriptData
			t.emitChar('>')
		case 0:
			t.err("unexpected-null-character")
			t.state = sScriptDataEscaped
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.state = sScriptDataEscaped
			t.emitChar(c)
		}

	case sScriptDataEscapedLessThan:
		c := t.consume()
		switch {
		case c == '/':
			t.tmp = t.tmp[:0]
			t.state = sScriptDataEscapedEndTagOpen
		case isASCIIAlpha(c):
			t.tmp = t.tmp[:0]
			t.emitChar('<')
			t.reconsume(c)
			t.state = sScriptDataDoubleEscapeStart
		default:
			t.emitChar('<')
			t.reconsume(c)
			t.state = sScriptDataEscaped
		}

	case sScriptDataDoubleEscapeStart, sScriptDataDoubleEscapeEnd:
		c := t.consume()
		start := t.state == sScriptDataDoubleEscapeStart
		switch {
		case isWS(c) || c == '/' || c == '>':
			if string(t.tmp) == "script" {
				if start {
					t.state = sScriptDataDoubleEscaped
				} else {
					t.state = sScriptDataEscaped
				}
			} else {
				if start {
					t.state = sScriptDataEscaped
				} else {
					t.state = sScriptDataDoubleEscaped
				}
			}
			t.emitChar(c)
		case isASCIIUpper(c):
			if len(t.tmp) <= 6 {
				t.tmp = append(t.tmp, c+0x20)
			}
			t.emitChar(c)
		case 'a' <= c && c <= 'z':
			if len(t.tmp) <= 6 {
				t.tmp = append(t.tmp, c)
			}
			t.emitChar(c)
		default:
			t.reconsume(c)
			if start {
				t.state = sScriptDataEscaped
			} else {
				t.state = sScriptDataDoubleEscaped
			}
		}

	case sScriptDataDoubleEscaped:
		c := t.consume()
		switch c {
		case '-':
			t.state = sScriptDataDoubleEscapedDash
			t.emitChar('-')
		case '<':
			t.state = sScriptDataDoubleEscapedLessThan
			t.emitChar('<')
		case 0:
			t.err("unexpected-null-character")
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.emitChar(c)
		}

	case sScriptDataDoubleEscapedDash:
		c := t.consume()
		switch c {
		case '-':
			t.state = sScriptDataDoubleEscapedDashDash
			t.emitChar('-')
		case '<':
			t.state = sScriptDataDoubleEscapedLessThan
			t.emitChar('<')
		case 0:
			t.err("unexpected-null-character")
			t.state = sScriptDataDoubleEscaped
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.state = sScriptDataDoubleEscaped
			t.emitChar(c)
		}

	case sScriptDataDoubleEscapedDashDash:
		c := t.consume()
		switch c {
		case '-':
			t.emitChar('-')
		case '<':
			t.state = sScriptDataDoubleEscapedLessThan
			t.emitChar('<')
		case '>':
			t.state = sScriptData
			t.emitChar('>')
		case 0:
			t.err("unexpected-null-character")
			t.state = sScriptDataDoubleEscaped
			t.emitChar(0xFFFD)
		case eof:
			t.err("eof-in-script-html-comment-like-text")
			t.emitEOF()
		default:
			t.state = sScriptDataDoubleEscaped
			t.emitChar(c)
		}

	case sScriptDataDoubleEscapedLessThan:
		c := t.consume()
		if c == '/' {
			t.tmp = t.tmp[:0]
			t.state = sScriptDataDoubleEscapeEnd
			t.emitChar('/')
		} else {
			t.reconsume(c)
			t.state = sScriptDataDoubleEscaped
		}

	case sBeforeAttrName:
		c := t.consume()
		switch {
		case isWS(c):
		case c == '/' || c == '>' || c == eof:
			t.reconsume(c)
			t.state = sAfterAttrName
		case c == '=':
			t.err("unexpected-equals-sign-before-attribute-name")
			t.startAttr()
			t.attrName.WriteRune(c)
			t.state = sAttrName
		default:
			t.startAttr()
			t.reconsume(c)
			t.state = sAttrName
		}

	case sAttrName:
		c := t.consume()
		switch {
		case isWS(c) || c == '/' || c == '>' || c == eof:
			t.finishAttrName()
			t.reconsume(c)
			t.state = sAfterAttrName
		case c == '=':
			t.finishAttrName()
			t.state = sBeforeAttrValue
		case isASCIIUpper(c):
			t.appendAttrName(c + 0x20)
		case c == 0:
			t.err("unexpected-null-character")
			t.appendAttrName(0xFFFD)
		default:
			if c == '"' || c == '\'' || c == '<' {
				t.err("unexpected-character-in-attribute-name")
			}
			t.appendAttrName(c)
		}

	case sAfterAttrName:
		c := t.consume()
		switch {
		case isWS(c):
		case c == '/':
			t.state = sSelfClosingStartTag
		case c == '=':
			t.state = sBeforeAttrValue
		case c == '>':
			t.state = sData
			t.emitTag()
		case c == eof:
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			t.startAttr()
			t.reconsume(c)
			t.state = sAttrName
		}

	case sBeforeAttrValue:
		c := t.consume()
		switch {
		case isWS(c):
		case c == '"':
			t.state = sAttrValueDQ
		case c == '\'':
			t.state = sAttrValueSQ
		case c == '>':
			t.err("missing-attribute-value")
			t.state = sData
			t.emitTag()
		default:
			t.reconsume(c)
			t.state = sAttrValueUnquoted
		}

	case sAttrValueDQ, sAttrValueSQ:
		q := rune('"')
		if t.state == sAttrValueSQ {
			q = '\''
		}
		if !t.attrDropped {
			for t.pos < t.end() {
				r := t.buf[t.pos]
				if r == q || r == '&' || r == 0 || t.attrValue.Len() > t.lim.MaxAttrValueLen {
					break
				}
				t.attrValue.WriteRune(r)
				t.pos++
			}
		}
		c := t.consume()
		switch c {
		case q:
			t.state = sAfterAttrValueQuoted
		case '&':
			t.returnState = t.state
			t.state = sCharRef
		case 0:
			t.err("unexpected-null-character")
			t.appendAttrValue(0xFFFD)
		case eof:
			if !t.atEOF() {
				// The fast loop above ran out of buffered input: suspend
				// until the next Write instead of treating it as EOF.
				return true
			}
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			t.appendAttrValue(c)
		}

	case sAttrValueUnquoted:
		c := t.consume()
		switch {
		case isWS(c):
			t.state = sBeforeAttrName
		case c == '&':
			t.returnState = sAttrValueUnquoted
			t.state = sCharRef
		case c == '>':
			t.state = sData
			t.emitTag()
		case c == 0:
			t.err("unexpected-null-character")
			t.appendAttrValue(0xFFFD)
		case c == eof:
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			if c == '"' || c == '\'' || c == '<' || c == '=' || c == '`' {
				t.err("unexpected-character-in-unquoted-attribute-value")
			}
			t.appendAttrValue(c)
		}

	case sAfterAttrValueQuoted:
		c := t.consume()
		switch {
		case isWS(c):
			t.state = sBeforeAttrName
		case c == '/':
			t.state = sSelfClosingStartTag
		case c == '>':
			t.state = sData
			t.emitTag()
		case c == eof:
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			t.err("missing-whitespace-between-attributes")
			t.reconsume(c)
			t.state = sBeforeAttrName
		}

	case sSelfClosingStartTag:
		c := t.consume()
		switch c {
		case '>':
			t.tok.selfClosing = true
			t.state = sData
			t.emitTag()
		case eof:
			t.err("eof-in-tag")
			t.emitEOF()
		default:
			t.err("unexpected-solidus-in-tag")
			t.reconsume(c)
			t.state = sBeforeAttrName
		}

	case sBogusComment:
		for t.pos < t.end() {
			r := t.buf[t.pos]
			if r == '>' || r == 0 {
				break
			}
			t.appendComment(r)
			t.pos++
		}
		c := t.consume()
		switch c {
		case '>':
			t.state = sData
			t.emitComment()
		case eof:
			if t.atEOF() {
				t.emitComment()
				t.emitEOF()
			}
		case 0:
			t.err("unexpected-null-character")
			t.appendComment(0xFFFD)
		default:
			t.appendComment(c)
		}

	case sMarkupDeclOpen:
		if !t.avail(7) {
			// could still become "--", "DOCTYPE" or "[CDATA[": wait for more input
			have := t.buf[t.pos:t.end()]
			if !t.matchAhead("--", false) && (couldPrefix(have, "--", false) ||
				couldPrefix(have, "doctype", true) || couldPrefix(have, "[CDATA[", false)) {
				return false
			}
		}
		switch {
		case t.matchAhead("--", false):
			t.pos += 2
			t.newComment("")
			t.state = sCommentStart
		case t.matchAhead("doctype", true):
			t.pos += 7
			t.state = sDOCTYPE
		case t.matchAhead("[CDATA[", false):
			t.pos += 7
			if t.cdataAllowed != nil && t.cdataAllowed() {
				t.state = sCDATASection
			} else {
				t.err("cdata-in-html-content")
				t.newComment("[CDATA[")
				t.state = sBogusComment
			}
		default:
			t.err("incorrectly-opened-comment")
			t.newComment("")
			t.state = sBogusComment
		}

	case sCommentStart:
		c := t.consume()
		switch c {
		case '-':
			t.state = sCommentStartDash
		case '>':
			t.err("abrupt-closing-of-empty-comment")
			t.state = sData
			t.emitComment()
		default:
			t.reconsume(c)
			t.state = sComment
		}

	case sCommentStartDash:
		c := t.consume()
		switch c {
		case '-':
			t.state = sCommentEnd
		case '>':
			t.err("abrupt-closing-of-empty-comment")
			t.state = sData
			t.emitComment()
		case eof:
			t.err("eof-in-comment")
			t.emitComment()
			t.emitEOF()
		default:
			t.appendComment('-')
			t.reconsume(c)
			t.state = sComment
		}

	case sComment:
		end := min(t.end(), t.pos+1<<16)
		for t.pos < end {
			r := t.buf[t.pos]
			if r == '<' || r == '-' || r == 0 {
				break
			}
			t.appendComment(r)
			t.pos++
		}
		if t.pos == end && t.pos < t.end() {
			return true
		}
		c := t.consume()
		switch c {
		case '<':
			t.appendComment(c)
			t.state = sCommentLessThan
		case '-':
			t.state = sCommentEndDash
		case 0:
			t.err("unexpected-null-character")
			t.appendComment(0xFFFD)
		case eof:
			if t.atEOF() {
				t.err("eof-in-comment")
				t.emitComment()
				t.emitEOF()
			}
		default:
			t.appendComment(c)
		}

	case sCommentLessThan:
		c := t.consume()
		switch c {
		case '!':
			t.appendComment(c)
			t.state = sCommentLessThanBang
		case '<':
			t.appendComment(c)
		default:
			t.reconsume(c)
			t.state = sComment
		}

	case sCommentLessThanBang:
		c := t.consume()
		if c == '-' {
			t.state = sCommentLessThanBangDash
		} else {
			t.reconsume(c)
			t.state = sComment
		}

	case sCommentLessThanBangDash:
		c := t.consume()
		if c == '-' {
			t.state = sCommentLessThanBangDashDash
		} else {
			t.reconsume(c)
			t.state = sCommentEndDash
		}

	case sCommentLessThanBangDashDash:
		c := t.consume()
		if c != '>' && c != eof {
			t.err("nested-comment")
		}
		t.reconsume(c)
		t.state = sCommentEnd

	case sCommentEndDash:
		c := t.consume()
		switch c {
		case '-':
			t.state = sCommentEnd
		case eof:
			t.err("eof-in-comment")
			t.emitComment()
			t.emitEOF()
		default:
			t.appendComment('-')
			t.reconsume(c)
			t.state = sComment
		}

	case sCommentEnd:
		c := t.consume()
		switch c {
		case '>':
			t.state = sData
			t.emitComment()
		case '!':
			t.state = sCommentEndBang
		case '-':
			t.appendComment('-')
		case eof:
			t.err("eof-in-comment")
			t.emitComment()
			t.emitEOF()
		default:
			t.appendCommentStr("--")
			t.reconsume(c)
			t.state = sComment
		}

	case sCommentEndBang:
		c := t.consume()
		switch c {
		case '-':
			t.appendCommentStr("--!")
			t.state = sCommentEndDash
		case '>':
			t.err("incorrectly-closed-comment")
			t.state = sData
			t.emitComment()
		case eof:
			t.err("eof-in-comment")
			t.emitComment()
			t.emitEOF()
		default:
			t.appendCommentStr("--!")
			t.reconsume(c)
			t.state = sComment
		}

	case sDOCTYPE:
		c := t.consume()
		switch {
		case isWS(c):
			t.state = sBeforeDOCTYPEName
		case c == '>':
			t.reconsume(c)
			t.state = sBeforeDOCTYPEName
		case c == eof:
			t.err("eof-in-doctype")
			t.newDoctype()
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.err("missing-whitespace-before-doctype-name")
			t.reconsume(c)
			t.state = sBeforeDOCTYPEName
		}

	case sBeforeDOCTYPEName:
		c := t.consume()
		switch {
		case isWS(c):
		case isASCIIUpper(c):
			t.newDoctype()
			t.tok.hasName = true
			t.appendDoctype(c + 0x20)
			t.state = sDOCTYPEName
		case c == 0:
			t.err("unexpected-null-character")
			t.newDoctype()
			t.tok.hasName = true
			t.appendDoctype(0xFFFD)
			t.state = sDOCTYPEName
		case c == '>':
			t.err("missing-doctype-name")
			t.newDoctype()
			t.tok.forceQuirks = true
			t.state = sData
			t.emitDoctype()
		case c == eof:
			t.err("eof-in-doctype")
			t.newDoctype()
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.newDoctype()
			t.tok.hasName = true
			t.appendDoctype(c)
			t.state = sDOCTYPEName
		}

	case sDOCTYPEName:
		c := t.consume()
		switch {
		case isWS(c):
			t.storeDoctypeName()
			t.state = sAfterDOCTYPEName
		case c == '>':
			t.storeDoctypeName()
			t.state = sData
			t.emitDoctype()
		case isASCIIUpper(c):
			t.appendDoctype(c + 0x20)
		case c == 0:
			t.err("unexpected-null-character")
			t.appendDoctype(0xFFFD)
		case c == eof:
			t.err("eof-in-doctype")
			t.storeDoctypeName()
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.appendDoctype(c)
		}

	case sAfterDOCTYPEName:
		if !t.avail(6) {
			return false
		}
		c := t.consume()
		switch {
		case isWS(c):
		case c == '>':
			t.state = sData
			t.emitDoctype()
		case c == eof:
			t.err("eof-in-doctype")
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.reconsume(c)
			if t.matchAhead("public", true) {
				t.pos += 6
				t.state = sAfterDOCTYPEPublicKeyword
			} else if t.matchAhead("system", true) {
				t.pos += 6
				t.state = sAfterDOCTYPESystemKeyword
			} else {
				t.pos++
				t.err("invalid-character-sequence-after-doctype-name")
				t.tok.forceQuirks = true
				t.state = sBogusDOCTYPE
			}
		}

	case sAfterDOCTYPEPublicKeyword, sAfterDOCTYPESystemKeyword:
		pub := t.state == sAfterDOCTYPEPublicKeyword
		c := t.consume()
		switch {
		case isWS(c):
			if pub {
				t.state = sBeforeDOCTYPEPublicID
			} else {
				t.state = sBeforeDOCTYPESystemID
			}
		case c == '"' || c == '\'':
			if pub {
				t.err("missing-whitespace-after-doctype-public-keyword")
			} else {
				t.err("missing-whitespace-after-doctype-system-keyword")
			}
			t.startDoctypeID(pub, c)
		case c == '>':
			if pub {
				t.err("missing-doctype-public-identifier")
			} else {
				t.err("missing-doctype-system-identifier")
			}
			t.tok.forceQuirks = true
			t.state = sData
			t.emitDoctype()
		case c == eof:
			t.err("eof-in-doctype")
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			if pub {
				t.err("missing-quote-before-doctype-public-identifier")
			} else {
				t.err("missing-quote-before-doctype-system-identifier")
			}
			t.tok.forceQuirks = true
			t.reconsume(c)
			t.state = sBogusDOCTYPE
		}

	case sBeforeDOCTYPEPublicID, sBeforeDOCTYPESystemID:
		pub := t.state == sBeforeDOCTYPEPublicID
		c := t.consume()
		switch {
		case isWS(c):
		case c == '"' || c == '\'':
			t.startDoctypeID(pub, c)
		case c == '>':
			if pub {
				t.err("missing-doctype-public-identifier")
			} else {
				t.err("missing-doctype-system-identifier")
			}
			t.tok.forceQuirks = true
			t.state = sData
			t.emitDoctype()
		case c == eof:
			t.err("eof-in-doctype")
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			if pub {
				t.err("missing-quote-before-doctype-public-identifier")
			} else {
				t.err("missing-quote-before-doctype-system-identifier")
			}
			t.tok.forceQuirks = true
			t.reconsume(c)
			t.state = sBogusDOCTYPE
		}

	case sDOCTYPEPublicIDDQ, sDOCTYPEPublicIDSQ, sDOCTYPESystemIDDQ, sDOCTYPESystemIDSQ:
		pub := t.state == sDOCTYPEPublicIDDQ || t.state == sDOCTYPEPublicIDSQ
		q := rune('"')
		if t.state == sDOCTYPEPublicIDSQ || t.state == sDOCTYPESystemIDSQ {
			q = '\''
		}
		c := t.consume()
		switch c {
		case q:
			t.storeDoctypeID(pub)
			if pub {
				t.state = sAfterDOCTYPEPublicID
			} else {
				t.state = sAfterDOCTYPESystemID
			}
		case 0:
			t.err("unexpected-null-character")
			t.appendDoctype(0xFFFD)
		case '>':
			if pub {
				t.err("abrupt-doctype-public-identifier")
			} else {
				t.err("abrupt-doctype-system-identifier")
			}
			t.storeDoctypeID(pub)
			t.tok.forceQuirks = true
			t.state = sData
			t.emitDoctype()
		case eof:
			t.err("eof-in-doctype")
			t.storeDoctypeID(pub)
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.appendDoctype(c)
		}

	case sAfterDOCTYPEPublicID, sBetweenDOCTYPEPublicSystem:
		between := t.state == sBetweenDOCTYPEPublicSystem
		c := t.consume()
		switch {
		case isWS(c):
			t.state = sBetweenDOCTYPEPublicSystem
		case c == '>':
			t.state = sData
			t.emitDoctype()
		case c == '"' || c == '\'':
			if !between {
				t.err("missing-whitespace-between-doctype-public-and-system-identifiers")
			}
			t.startDoctypeID(false, c)
		case c == eof:
			t.err("eof-in-doctype")
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.err("missing-quote-before-doctype-system-identifier")
			t.tok.forceQuirks = true
			t.reconsume(c)
			t.state = sBogusDOCTYPE
		}

	case sAfterDOCTYPESystemID:
		c := t.consume()
		switch {
		case isWS(c):
		case c == '>':
			t.state = sData
			t.emitDoctype()
		case c == eof:
			t.err("eof-in-doctype")
			t.tok.forceQuirks = true
			t.emitDoctype()
			t.emitEOF()
		default:
			t.err("unexpected-character-after-doctype-system-identifier")
			t.reconsume(c)
			t.state = sBogusDOCTYPE
		}

	case sBogusDOCTYPE:
		c := t.consume()
		switch c {
		case '>':
			t.state = sData
			t.emitDoctype()
		case 0:
			t.err("unexpected-null-character")
		case eof:
			t.emitDoctype()
			t.emitEOF()
		}

	case sCDATASection:
		end := min(t.end(), t.pos+1<<16)
		for t.pos < end {
			r := t.buf[t.pos]
			if r == ']' {
				break
			}
			t.text.WriteRune(r)
			t.pos++
		}
		if t.pos == end && t.pos < t.end() {
			return true
		}
		c := t.consume()
		switch c {
		case ']':
			t.state = sCDATASectionBracket
		case eof:
			if t.atEOF() {
				t.err("eof-in-cdata")
				t.emitEOF()
			}
		default:
			t.emitChar(c)
		}

	case sCDATASectionBracket:
		c := t.consume()
		if c == ']' {
			t.state = sCDATASectionEnd
		} else {
			t.emitChar(']')
			t.reconsume(c)
			t.state = sCDATASection
		}

	case sCDATASectionEnd:
		c := t.consume()
		switch c {
		case ']':
			t.emitChar(']')
		case '>':
			t.state = sData
		default:
			t.emitString("]]")
			t.reconsume(c)
			t.state = sCDATASection
		}

	case sPIOpen:
		c := t.consume()
		switch {
		case isASCIIAlpha(c) || c == '_':
			t.reconsume(c)
			t.state = sPITarget
		case c == eof:
			t.err("eof-in-processing-instruction")
			t.emitEOF()
		default:
			t.err("invalid-first-character-of-processing-instruction-target")
			t.tmpToComment()
			t.reconsume(c)
			t.state = sBogusComment
		}

	case sPITarget:
		c := t.consume()
		switch {
		case isWS(c) || c == '?' || c == '>':
			target := string(t.tmp)
			lt := strings.ToLower(target)
			if lt == "xml" || lt == "xml-stylesheet" {
				t.err("disallowed-processing-instruction-target")
				t.tmpToComment()
				t.reconsume(c)
				t.state = sBogusComment
			} else {
				t.tok = token{typ: tkPI, name: target}
				t.commentData.Reset()
				t.reconsume(c)
				t.state = sAfterPITarget
			}
		case isASCIIAlnum(c) || c == '-' || c == '_':
			if len(t.tmp) < t.lim.MaxTagNameLen {
				t.tmp = append(t.tmp, c)
			}
		case c == eof:
			t.err("eof-in-processing-instruction")
			t.emitEOF()
		default:
			t.err("invalid-processing-instruction-target")
			t.tmpToComment()
			t.reconsume(c)
			t.state = sBogusComment
		}

	case sAfterPITarget:
		c := t.consume()
		if !isWS(c) {
			t.reconsume(c)
			t.state = sPIData
		}

	case sPIData:
		c := t.consume()
		switch c {
		case '?':
			t.state = sPIQuestionable
		case '>':
			t.state = sData
			t.emitPI()
		case eof:
			t.err("eof-in-processing-instruction")
			t.emitEOF()
		default:
			t.appendComment(c)
		}

	case sPIQuestionable:
		c := t.consume()
		switch c {
		case '>':
			t.state = sData
			t.emitPI()
		case eof:
			t.err("eof-in-processing-instruction")
			t.emitEOF()
		default:
			t.appendComment('?')
			t.reconsume(c)
			t.state = sPIData
		}

	case sCharRef:
		t.tmp = append(t.tmp[:0], '&')
		c := t.consume()
		switch {
		case isASCIIAlnum(c):
			t.reconsume(c)
			t.state = sNamedCharRef
		case c == '#':
			t.tmp = append(t.tmp, c)
			t.state = sNumericCharRef
		default:
			t.flushCharRef()
			t.reconsume(c)
			t.state = t.returnState
		}

	case sNamedCharRef:
		return t.namedCharRef()

	case sAmbiguousAmpersand:
		c := t.consume()
		switch {
		case isASCIIAlnum(c):
			if t.charRefInAttr() {
				t.appendAttrValue(c)
			} else {
				t.emitChar(c)
			}
		case c == ';':
			t.err("unknown-named-character-reference")
			t.reconsume(c)
			t.state = t.returnState
		default:
			t.reconsume(c)
			t.state = t.returnState
		}

	case sNumericCharRef:
		t.charRefCode = 0
		c := t.consume()
		switch {
		case c == 'x' || c == 'X':
			t.tmp = append(t.tmp, c)
			t.state = sHexCharRefStart
		case isASCIIDigit(c):
			t.reconsume(c)
			t.state = sDecCharRef
		default:
			t.err("absence-of-digits-in-numeric-character-reference")
			t.flushCharRef()
			t.reconsume(c)
			t.state = t.returnState
		}

	case sHexCharRefStart:
		c := t.consume()
		if isASCIIHex(c) {
			t.reconsume(c)
			t.state = sHexCharRef
		} else {
			t.err("absence-of-digits-in-numeric-character-reference")
			t.flushCharRef()
			t.reconsume(c)
			t.state = t.returnState
		}

	case sHexCharRef:
		c := t.consume()
		switch {
		case isASCIIDigit(c):
			t.addCharRefDigit(16, int(c-'0'))
		case 'A' <= c && c <= 'F':
			t.addCharRefDigit(16, int(c-'A'+10))
		case 'a' <= c && c <= 'f':
			t.addCharRefDigit(16, int(c-'a'+10))
		case c == ';':
			t.numericCharRefEnd()
		default:
			t.err("missing-semicolon-after-character-reference")
			t.reconsume(c)
			t.numericCharRefEnd()
		}

	case sDecCharRef:
		c := t.consume()
		switch {
		case isASCIIDigit(c):
			t.addCharRefDigit(10, int(c-'0'))
		case c == ';':
			t.numericCharRefEnd()
		default:
			t.err("missing-semicolon-after-character-reference")
			t.reconsume(c)
			t.numericCharRefEnd()
		}
	}
	return true
}

func (t *tokenizer) appendAttrName(r rune) {
	if t.attrName.Len() <= t.lim.MaxAttrNameLen {
		t.attrName.WriteRune(r)
	} else {
		t.attrDropped = true
	}
}

func couldPrefix(have []rune, want string, ci bool) bool {
	if len(have) > len(want) {
		have = have[:len(want)]
	}
	for i, r := range have {
		c := rune(want[i])
		if ci {
			r, c = toLower(r), toLower(c)
		}
		if r != c {
			return false
		}
	}
	return true
}

func (t *tokenizer) startDoctypeID(pub bool, q rune) {
	t.commentData.Reset()
	if pub {
		t.tok.hasPublic = true
		if q == '"' {
			t.state = sDOCTYPEPublicIDDQ
		} else {
			t.state = sDOCTYPEPublicIDSQ
		}
	} else {
		t.tok.hasSystem = true
		if q == '"' {
			t.state = sDOCTYPESystemIDDQ
		} else {
			t.state = sDOCTYPESystemIDSQ
		}
	}
}

func (t *tokenizer) storeDoctypeID(pub bool) {
	if pub {
		t.tok.publicID = t.commentData.String()
	} else {
		t.tok.systemID = t.commentData.String()
	}
	t.commentData.Reset()
}

func (t *tokenizer) addCharRefDigit(base, d int) {
	if t.charRefCode <= 0x10FFFF {
		t.charRefCode = t.charRefCode*base + d
	}
}

var c1Replacements = map[int]rune{
	0x80: 0x20AC, 0x82: 0x201A, 0x83: 0x0192, 0x84: 0x201E, 0x85: 0x2026, 0x86: 0x2020,
	0x87: 0x2021, 0x88: 0x02C6, 0x89: 0x2030, 0x8A: 0x0160, 0x8B: 0x2039, 0x8C: 0x0152,
	0x8E: 0x017D, 0x91: 0x2018, 0x92: 0x2019, 0x93: 0x201C, 0x94: 0x201D, 0x95: 0x2022,
	0x96: 0x2013, 0x97: 0x2014, 0x98: 0x02DC, 0x99: 0x2122, 0x9A: 0x0161, 0x9B: 0x203A,
	0x9C: 0x0153, 0x9E: 0x017E, 0x9F: 0x0178,
}

func (t *tokenizer) numericCharRefEnd() {
	code := t.charRefCode
	switch {
	case code == 0:
		t.err("null-character-reference")
		code = 0xFFFD
	case code > 0x10FFFF:
		t.err("character-reference-outside-unicode-range")
		code = 0xFFFD
	case code >= 0xD800 && code <= 0xDFFF:
		t.err("surrogate-character-reference")
		code = 0xFFFD
	}
	if isNoncharacter(rune(code)) {
		t.err("noncharacter-character-reference")
	}
	if code == 0x0D || (code < 0x20 && !isWS(rune(code))) || (code >= 0x7F && code <= 0x9F) {
		t.err("control-character-reference")
		if r, ok := c1Replacements[code]; ok {
			code = int(r)
		}
	}
	t.tmp = t.tmp[:0]
	if t.keepCtrl || !isStripped(rune(code)) {
		t.tmp = append(t.tmp, rune(code))
	}
	t.flushCharRef()
	t.state = t.returnState
}

// namedCharRef implements the named character reference state.
func (t *tokenizer) namedCharRef() bool {
	// Gather the run of ASCII alphanumerics (up to the longest entity name).
	start := t.pos
	i := start
	end := t.end()
	for i < end && i-start < maxEntityNameLen && isASCIIAlnum(t.buf[i]) {
		i++
	}
	if i == end && !t.atEOF() && i-start < maxEntityNameLen {
		return false // need more input to find the end of the name
	}
	n := i - start
	var nb [maxEntityNameLen + 1]byte // ASCII alphanumerics (and ';')
	for k := 0; k < n; k++ {
		nb[k] = byte(t.buf[start+k])
	}
	matchLen := 0 // in runes, including ';' if matched
	var repl string
	if i < end && t.buf[i] == ';' {
		nb[n] = ';'
		if v, ok := entities[string(nb[:n+1])]; ok {
			matchLen, repl = n+1, v
		}
	}
	if matchLen == 0 {
		for k := n; k >= 1; k-- {
			if v, ok := entities[string(nb[:k])]; ok {
				matchLen, repl = k, v
				break
			}
		}
	}
	if matchLen == 0 {
		// no match: flush "&" and go to the ambiguous ampersand state
		t.flushCharRef()
		t.state = sAmbiguousAmpersand
		return true
	}
	t.tmp = append(t.tmp, t.buf[start:start+matchLen]...)
	t.pos = start + matchLen
	lastSemicolon := t.buf[start+matchLen-1] == ';'
	if t.charRefInAttr() && !lastSemicolon && t.pos < end &&
		(t.buf[t.pos] == '=' || isASCIIAlnum(t.buf[t.pos])) {
		t.flushCharRef()
		t.state = t.returnState
		return true
	}
	if !lastSemicolon {
		t.err("missing-semicolon-after-character-reference")
	}
	t.tmp = t.tmp[:0]
	for _, r := range repl {
		t.tmp = append(t.tmp, r)
	}
	t.flushCharRef()
	t.state = t.returnState
	return true
}
