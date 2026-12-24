package glsl

import (
	"strconv"
	"strings"
)

// Preprocessor (GLSL ES 1.00 section 3.4 / ES 3.00 section 3.4 with
// ANGLE's behaviour where the spec is loose).

type ppKind uint8

const (
	pEOF ppKind = iota
	pNewline
	pIdent
	pNumber
	pPunct
	pInvalid // a character outside the GLSL ES character set
)

// token is a preprocessing token.
type token struct {
	kind      ppKind
	text      string
	p         pos
	lineStart bool // first token of its line
	space     bool // preceded by white space
	noExpand  bool // painted: never macro-expanded again
}

// ---- lexer ----

// ppLexer turns spliced source into preprocessing tokens.
type ppLexer struct {
	src     string
	splices []int // offsets in src where a line continuation was removed
	si      int
	i       int
	line    int // physical line
	lineAdj int // #line adjustment
	file    int
	bol     bool // at beginning of line
	log     *logger
	maxTok  int
}

// splice removes backslash-newline sequences.
func splice(src string) (string, []int) {
	if strings.IndexByte(src, '\\') < 0 {
		return src, nil
	}
	var b strings.Builder
	b.Grow(len(src))
	var sp []int
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == '\\' && i+1 < len(src) && (src[i+1] == '\n' || src[i+1] == '\r') {
			i++
			if src[i] == '\r' && i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			sp = append(sp, b.Len())
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), sp
}

func newPPLexer(src string, log *logger) *ppLexer {
	s, sp := splice(src)
	return &ppLexer{src: s, splices: sp, line: 1, bol: true, log: log}
}

func (l *ppLexer) pos() pos { return pos{l.file, l.line + l.lineAdj} }

// adv moves past one byte, keeping line counts.
func (l *ppLexer) adv() {
	c := l.src[l.i]
	l.i++
	if c == '\n' || (c == '\r' && (l.i >= len(l.src) || l.src[l.i] != '\n')) {
		l.line++
	}
	for l.si < len(l.splices) && l.splices[l.si] <= l.i {
		l.si++
		l.line++
	}
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isIdentChar(c byte) bool {
	return isIdentStart(c) || isDigit(c)
}

var puncts3 = []string{"<<=", ">>="}
var puncts2 = []string{"++", "--", "<<", ">>", "<=", ">=", "==", "!=", "&&", "||", "^^", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "##"}

const punct1 = "{}[]().,;:?+-*/%<>=!~&|^#"

// next returns the next token (newlines are tokens).
func (l *ppLexer) next() token {
	space := false
	for {
		if l.i >= len(l.src) {
			return token{kind: pEOF, p: l.pos(), lineStart: l.bol, space: space}
		}
		c := l.src[l.i]
		switch {
		case c == '\n' || c == '\r':
			p := l.pos()
			l.adv()
			l.bol = true
			return token{kind: pNewline, p: p}
		case c == ' ' || c == '\t' || c == '\v' || c == '\f':
			l.adv()
			space = true
			continue
		case c == '/' && l.i+1 < len(l.src) && l.src[l.i+1] == '/':
			for l.i < len(l.src) && l.src[l.i] != '\n' && l.src[l.i] != '\r' {
				l.adv()
			}
			space = true
			continue
		case c == '/' && l.i+1 < len(l.src) && l.src[l.i+1] == '*':
			p := l.pos()
			l.adv()
			l.adv()
			closed := false
			for l.i < len(l.src) {
				if l.src[l.i] == '*' && l.i+1 < len(l.src) && l.src[l.i+1] == '/' {
					l.adv()
					l.adv()
					closed = true
					break
				}
				l.adv()
			}
			if !closed {
				l.log.fatalf(p, "/*", "unexpected end of file in comment")
			}
			space = true
			continue
		}
		t := token{p: l.pos(), lineStart: l.bol, space: space}
		l.bol = false
		start := l.i
		switch {
		case isIdentStart(c):
			for l.i < len(l.src) && isIdentChar(l.src[l.i]) {
				l.adv()
			}
			t.kind = pIdent
		case isDigit(c) || (c == '.' && l.i+1 < len(l.src) && isDigit(l.src[l.i+1])):
			for l.i < len(l.src) {
				d := l.src[l.i]
				if isIdentChar(d) || d == '.' {
					l.adv()
					continue
				}
				if (d == '+' || d == '-') && (l.src[l.i-1] == 'e' || l.src[l.i-1] == 'E') && !isHexStart(l.src[start:l.i]) {
					l.adv()
					continue
				}
				break
			}
			t.kind = pNumber
		default:
			t.kind = pPunct
			n := 0
			for _, s := range puncts3 {
				if strings.HasPrefix(l.src[l.i:], s) {
					n = 3
					break
				}
			}
			if n == 0 {
				for _, s := range puncts2 {
					if strings.HasPrefix(l.src[l.i:], s) {
						n = 2
						break
					}
				}
			}
			if n == 0 {
				n = 1
				if strings.IndexByte(punct1, c) < 0 {
					// Reported only if the token survives conditional
					// skipping (characters in #if 0 groups are allowed).
					t.kind = pInvalid
				}
			}
			for k := 0; k < n; k++ {
				l.adv()
			}
		}
		t.text = l.src[start:l.i]
		if l.maxTok > 0 && len(t.text) > l.maxTok && t.kind != pPunct {
			l.log.fatalf(t.p, t.text, "token too long")
		}
		return t
	}
}

func isHexStart(s string) bool {
	return len(s) >= 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X')
}

func invalidCharText(c byte) string {
	if c >= 0x20 && c < 0x7f {
		return string(c)
	}
	return "\\x" + strconv.FormatUint(uint64(c), 16)
}

// ---- macros ----

type macroKind uint8

const (
	mUser   macroKind = iota
	mObject           // predefined, constant body
	mLine             // __LINE__
	mFile             // __FILE__
)

type macro struct {
	name     string
	kind     macroKind
	funcLike bool
	params   []string
	body     []token
	disabled bool
}

func (m *macro) predefined() bool { return m.kind != mUser }

func sameBody(a, b *macro) bool {
	if a.funcLike != b.funcLike || len(a.params) != len(b.params) || len(a.body) != len(b.body) {
		return false
	}
	for i := range a.params {
		if a.params[i] != b.params[i] {
			return false
		}
	}
	for i := range a.body {
		if a.body[i].text != b.body[i].text || (i > 0 && a.body[i].space != b.body[i].space) {
			return false
		}
	}
	return true
}

// ---- preprocessor ----

type condState struct {
	active    bool // current group is being processed
	taken     bool // some group of this #if has been taken
	sawElse   bool
	parentOff bool // enclosing group is skipped
	p         pos
}

type extBehavior uint8

const (
	extDisable extBehavior = iota
	extEnable
	extWarn
	extRequire
)

// pp is the preprocessor state.
type pp struct {
	lex      *ppLexer
	log      *logger
	opts     *Options
	stage    stageKind
	macros   map[string]*macro
	conds    []condState
	version  int
	sawToken bool // a non-directive token or a directive other than #version was seen
	sawCode  bool // a non-preprocessor token was seen
	unget    []token
	ctx      []*mcontext
	produced int
	depth    int

	// results
	extensions   map[string]extBehavior // GLSL extension name -> behavior
	invariantAll bool
	versionLine  int
	versionSeen  bool
}

type mcontext struct {
	m    *macro
	toks []token
	i    int
}

type stageKind uint8

const (
	stVertex stageKind = iota
	stFragment
)

// glslExtensions maps the GLSL extension names we know to the WebGL
// extension that enables them (ES 1.00 only).
var glslExtensions = map[string]string{
	"GL_OES_standard_derivatives": "OES_standard_derivatives",
	"GL_EXT_frag_depth":           "EXT_frag_depth",
	"GL_EXT_shader_texture_lod":   "EXT_shader_texture_lod",
	"GL_EXT_draw_buffers":         "WEBGL_draw_buffers",
}

func newPP(src string, opts *Options, stage stageKind, log *logger) *pp {
	p := &pp{
		lex:        newPPLexer(src, log),
		log:        log,
		opts:       opts,
		stage:      stage,
		macros:     map[string]*macro{},
		version:    100,
		extensions: map[string]extBehavior{},
	}
	p.lex.maxTok = p.maxIdent()
	one := []token{{kind: pNumber, text: "1"}}
	p.macros["GL_ES"] = &macro{name: "GL_ES", kind: mObject, body: one}
	p.macros["GL_FRAGMENT_PRECISION_HIGH"] = &macro{name: "GL_FRAGMENT_PRECISION_HIGH", kind: mObject, body: one}
	p.macros["__LINE__"] = &macro{name: "__LINE__", kind: mLine}
	p.macros["__FILE__"] = &macro{name: "__FILE__", kind: mFile}
	p.macros["__VERSION__"] = &macro{name: "__VERSION__", kind: mObject, body: []token{{kind: pNumber, text: "100"}}}
	return p
}

// extAvailable reports whether a GLSL extension is supported in this
// context and version.
func (p *pp) extAvailable(name string) bool {
	w, ok := glslExtensions[name]
	if !ok || p.version != 100 {
		return false
	}
	if name == "GL_OES_standard_derivatives" || name == "GL_EXT_frag_depth" || name == "GL_EXT_draw_buffers" {
		// fragment-only extensions are still accepted in #extension of
		// vertex shaders (ANGLE does), they just add nothing.
	}
	return p.opts.Extensions[w]
}

// setVersion fixes the version and the predefined macros depending on it.
func (p *pp) setVersion(v int) {
	p.version = v
	p.macros["__VERSION__"].body = []token{{kind: pNumber, text: strconv.Itoa(v)}}
	if v == 100 {
		for g := range glslExtensions {
			if p.extAvailable(g) {
				p.macros[g] = &macro{name: g, kind: mObject, body: []token{{kind: pNumber, text: "1"}}}
			}
		}
	}
}

func (p *pp) skipping() bool {
	return len(p.conds) > 0 && !p.conds[len(p.conds)-1].active
}

// rawLine reads the remaining tokens of the current line.
func (p *pp) rawLine() []token {
	var ts []token
	for {
		t := p.lex.next()
		if t.kind == pNewline || t.kind == pEOF {
			if t.kind == pEOF {
				p.unget = append(p.unget, t)
			}
			return ts
		}
		ts = append(ts, t)
		if len(ts) > 1<<16 {
			p.log.fatalf(t.p, "", "directive too long")
		}
	}
}

// dirNext returns the next token after directive processing and
// conditional skipping (no macro expansion; newlines removed).
func (p *pp) dirNext() token {
	for {
		var t token
		if n := len(p.unget); n > 0 {
			t = p.unget[n-1]
			p.unget = p.unget[:n-1]
		} else {
			t = p.lex.next()
		}
		switch t.kind {
		case pNewline:
			continue
		case pEOF:
			if len(p.conds) > 0 {
				c := p.conds[len(p.conds)-1]
				p.log.errorf(c.p, "", "unexpected end of file found in conditional block")
				p.conds = nil
			}
			return t
		}
		if t.kind == pPunct && t.text == "#" && t.lineStart {
			p.directive(t)
			continue
		}
		if p.skipping() {
			continue
		}
		if t.kind == pInvalid {
			p.log.fatalf(t.p, invalidCharText(t.text[0]), "invalid character")
		}
		if !p.sawToken {
			p.sawToken = true
			p.setVersion(p.version)
		}
		p.sawCode = true
		return t
	}
}

func (p *pp) directive(hash token) {
	line := p.rawLine()
	if len(line) == 0 {
		return // null directive
	}
	name := line[0]
	args := line[1:]
	if name.kind != pIdent {
		if p.skipping() {
			return
		}
		if name.kind == pInvalid {
			p.log.fatalf(name.p, invalidCharText(name.text[0]), "invalid character")
		}
		p.log.errorf(name.p, name.text, "invalid directive name")
		return
	}
	switch name.text {
	case "if", "ifdef", "ifndef":
		p.dirIf(name, args)
		return
	case "elif", "else", "endif":
		p.dirElse(name, args)
		return
	}
	if p.skipping() {
		return
	}
	for _, a := range args {
		if a.kind == pInvalid {
			p.log.fatalf(a.p, invalidCharText(a.text[0]), "invalid character")
		}
	}
	if name.text != "version" && !p.sawToken {
		p.sawToken = true
		p.setVersion(p.version)
	}
	switch name.text {
	case "define":
		p.dirDefine(name, args)
	case "undef":
		p.dirUndef(name, args)
	case "error":
		var sb strings.Builder
		for i, a := range args {
			if i > 0 && a.space {
				sb.WriteByte(' ')
			}
			sb.WriteString(a.text)
		}
		p.log.errorf(name.p, sb.String(), "#error")
	case "pragma":
		p.dirPragma(name, args)
	case "extension":
		p.dirExtension(name, args)
	case "version":
		p.dirVersion(hash, name, args)
	case "line":
		p.dirLine(name, args)
	default:
		p.log.errorf(name.p, name.text, "invalid directive name")
	}
}

func (p *pp) checkMacroName(t token) bool {
	if t.kind != pIdent {
		p.log.errorf(t.p, t.text, "invalid macro name")
		return false
	}
	if t.text == "defined" {
		p.log.errorf(t.p, t.text, "macro name is reserved")
		return false
	}
	if strings.HasPrefix(t.text, "GL_") {
		p.log.errorf(t.p, t.text, "macro name is reserved")
		return false
	}
	if strings.Contains(t.text, "__") {
		p.log.warnf(t.p, t.text, "macro names containing \"__\" are reserved")
	}
	if m := p.macros[t.text]; m != nil && m.predefined() {
		p.log.errorf(t.p, t.text, "predefined macro redefined")
		return false
	}
	return true
}

func (p *pp) dirDefine(name token, args []token) {
	if len(args) == 0 {
		p.log.errorf(name.p, "define", "missing macro name")
		return
	}
	mt := args[0]
	if mt.kind == pIdent && len(mt.text) > p.maxIdent() {
		p.log.errorf(mt.p, mt.text, "macro name is too long")
		return
	}
	if !p.checkMacroName(mt) {
		return
	}
	m := &macro{name: mt.text}
	rest := args[1:]
	if len(rest) > 0 && rest[0].text == "(" && !rest[0].space {
		m.funcLike = true
		i := 1
		if i < len(rest) && rest[i].text == ")" {
			i++
		} else {
			for {
				if i >= len(rest) || rest[i].kind != pIdent {
					p.log.errorf(mt.p, mt.text, "invalid macro parameter list")
					return
				}
				for _, q := range m.params {
					if q == rest[i].text {
						p.log.errorf(rest[i].p, rest[i].text, "macro redefined: duplicate parameter name")
						return
					}
				}
				m.params = append(m.params, rest[i].text)
				i++
				if i < len(rest) && rest[i].text == "," {
					i++
					continue
				}
				if i < len(rest) && rest[i].text == ")" {
					i++
					break
				}
				p.log.errorf(mt.p, mt.text, "invalid macro parameter list")
				return
			}
		}
		rest = rest[i:]
	}
	for _, t := range rest {
		if t.kind == pPunct && t.text == "##" {
			p.log.errorf(t.p, t.text, "token pasting is not supported")
			return
		}
	}
	m.body = append([]token(nil), rest...)
	if len(m.body) > 0 {
		m.body[0].space = false
	}
	if old := p.macros[m.name]; old != nil && !sameBody(old, m) {
		p.log.errorf(mt.p, mt.text, "macro redefined")
		return
	}
	if len(p.macros) > 1<<14 {
		p.log.fatalf(mt.p, mt.text, "too many macros")
	}
	p.macros[m.name] = m
}

func (p *pp) dirUndef(name token, args []token) {
	if len(args) == 0 || args[0].kind != pIdent {
		p.log.errorf(name.p, "undef", "invalid macro name")
		return
	}
	t := args[0]
	if m := p.macros[t.text]; m != nil && m.predefined() || strings.HasPrefix(t.text, "GL_") || t.text == "defined" {
		p.log.errorf(t.p, t.text, "predefined macro undefined")
		return
	}
	if len(args) > 1 {
		p.log.errorf(args[1].p, args[1].text, "unexpected token after macro name")
		return
	}
	delete(p.macros, t.text)
}

func (p *pp) dirIf(name token, args []token) {
	if len(p.conds) >= 256 {
		p.log.fatalf(name.p, name.text, "conditional nesting too deep")
	}
	c := condState{p: name.p, parentOff: p.skipping()}
	if c.parentOff {
		p.conds = append(p.conds, c)
		return
	}
	var v bool
	switch name.text {
	case "if":
		v = p.evalIf(name, args)
	default:
		if len(args) == 0 || args[0].kind != pIdent {
			p.log.errorf(name.p, name.text, "invalid macro name")
		} else {
			if len(args) > 1 {
				p.log.errorf(args[1].p, args[1].text, "unexpected token after conditional expression")
			}
			_, def := p.macros[args[0].text]
			v = def == (name.text == "ifdef")
		}
	}
	c.active = v
	c.taken = v
	p.conds = append(p.conds, c)
}

func (p *pp) dirElse(name token, args []token) {
	if len(p.conds) == 0 {
		p.log.errorf(name.p, name.text, "unexpected #%s", name.text)
		return
	}
	c := &p.conds[len(p.conds)-1]
	switch name.text {
	case "endif":
		if len(args) > 0 && !c.parentOff {
			p.log.errorf(args[0].p, args[0].text, "unexpected token after #endif")
		}
		p.conds = p.conds[:len(p.conds)-1]
	case "else":
		if c.sawElse {
			p.log.errorf(name.p, "else", "unexpected #else found after another #else")
		}
		if len(args) > 0 && !c.parentOff {
			p.log.errorf(args[0].p, args[0].text, "unexpected token after #else")
		}
		c.sawElse = true
		c.active = !c.parentOff && !c.taken
		c.taken = true
	case "elif":
		if c.sawElse {
			p.log.errorf(name.p, "elif", "unexpected #elif found after #else")
		}
		if c.parentOff || c.taken {
			c.active = false
			return
		}
		v := p.evalIf(name, args)
		c.active = v
		c.taken = v
	}
}

func (p *pp) dirPragma(name token, args []token) {
	if len(args) >= 5 && args[0].text == "STDGL" && args[1].text == "invariant" && args[2].text == "(" && args[3].text == "all" && args[4].text == ")" {
		if p.stage == stFragment && p.version == 300 {
			p.log.errorf(args[1].p, "invariant", "#pragma STDGL invariant(all) can not be used in fragment shader")
			return
		}
		p.invariantAll = true
	}
	// Other pragmas (optimize, debug, unknown) are ignored.
}

func (p *pp) dirExtension(name token, args []token) {
	if len(args) != 3 || args[0].kind != pIdent || args[1].text != ":" || args[2].kind != pIdent {
		p.log.errorf(name.p, "extension", "invalid #extension directive")
		return
	}
	if p.sawCode && p.version == 300 {
		p.log.errorf(name.p, "extension", "#extension directive must occur before any non-preprocessor tokens in ESSL3")
		return
	}
	ext := args[0].text
	var b extBehavior
	switch args[2].text {
	case "require":
		b = extRequire
	case "enable":
		b = extEnable
	case "warn":
		b = extWarn
	case "disable":
		b = extDisable
	default:
		p.log.errorf(args[2].p, args[2].text, "invalid extension behavior")
		return
	}
	if ext == "all" {
		if b == extRequire || b == extEnable {
			p.log.errorf(args[2].p, args[2].text, "extension 'all' cannot have 'require' or 'enable' behavior")
			return
		}
		for g := range p.extensions {
			p.extensions[g] = b
		}
		return
	}
	if !p.extAvailable(ext) {
		switch b {
		case extRequire:
			p.log.errorf(args[0].p, ext, "extension is not supported")
		case extEnable, extWarn:
			p.log.warnf(args[0].p, ext, "extension is not supported")
		}
		return
	}
	p.extensions[ext] = b
}

func (p *pp) dirVersion(hash, name token, args []token) {
	if p.sawToken || p.versionSeen {
		p.log.errorf(name.p, "version", "#version directive must occur before anything else, except for comments and white space")
		return
	}
	p.versionSeen = true
	p.sawToken = true
	v := 0
	if len(args) >= 1 && args[0].kind == pNumber {
		v, _ = strconv.Atoi(args[0].text)
	}
	switch {
	case v == 100 && len(args) == 1:
		p.setVersion(100)
	case v == 300 && len(args) == 2 && args[1].text == "es":
		if hash.p.line != 1 || p.lex.lineAdj != 0 {
			p.log.errorf(name.p, "version", "#version directive must occur on the first line of the shader")
			p.setVersion(100)
			return
		}
		if !p.opts.WebGL2 {
			p.log.errorf(args[0].p, "300", "version number not supported")
			p.setVersion(100)
			return
		}
		p.setVersion(300)
	case len(args) == 0:
		p.log.errorf(name.p, "version", "missing version number")
		p.setVersion(100)
	default:
		p.log.errorf(args[0].p, args[0].text, "version number not supported")
		p.setVersion(100)
	}
}

func (p *pp) dirLine(name token, args []token) {
	ts := p.expandList(args, false)
	vals := []int64{}
	i := 0
	for len(vals) < 2 && i < len(ts) {
		v, n, ok := p.parseIntExpr(ts[i:], false)
		if !ok {
			p.log.errorf(name.p, "line", "invalid line directive")
			return
		}
		vals = append(vals, v)
		i += n
	}
	if len(vals) == 0 || i != len(ts) {
		p.log.errorf(name.p, "line", "invalid line directive")
		return
	}
	if vals[0] < 0 || vals[0] > 1<<30 {
		p.log.errorf(name.p, "line", "invalid line number")
		return
	}
	// The next line has number vals[0].
	p.lex.lineAdj = int(vals[0]) - p.lex.line
	if len(vals) == 2 {
		if vals[1] < 0 || vals[1] > 1<<30 {
			p.log.errorf(name.p, "line", "invalid file number")
			return
		}
		p.lex.file = int(vals[1])
	}
}

func (p *pp) maxIdent() int {
	if p.opts.Limits.MaxIdentifierLength > 0 {
		return p.opts.Limits.MaxIdentifierLength
	}
	if p.opts.WebGL2 {
		return 1024
	}
	return 256
}

// ---- #if expressions ----

func (p *pp) evalIf(name token, args []token) bool {
	ts := p.expandList(args, true)
	if len(ts) == 0 {
		p.log.errorf(name.p, name.text, "no expression in #%s", name.text)
		return false
	}
	v, n, ok := p.parseIntExpr(ts, true)
	if !ok {
		return false
	}
	if n != len(ts) {
		p.log.errorf(ts[n].p, ts[n].text, "unexpected token in preprocessor expression")
		return false
	}
	return v != 0
}

// parseIntExpr parses a preprocessor constant expression at the start of
// ts. full: whole binary-operator grammar; otherwise a single primary
// (for #line arguments separated by spaces).
func (p *pp) parseIntExpr(ts []token, full bool) (int64, int, bool) {
	e := &ppExpr{p: p, ts: ts}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(ppExprErr); !ok {
				panic(r)
			}
		}
	}()
	var v int64
	if full {
		v = e.binary(0, true)
	} else {
		v = e.unary(true)
	}
	return v, e.i, !e.failed
}

type ppExprErr struct{}

type ppExpr struct {
	p      *pp
	ts     []token
	i      int
	depth  int
	failed bool
}

func (e *ppExpr) fail(t token, msg string) {
	e.p.log.errorf(t.p, t.text, "%s", msg)
	e.failed = true
	panic(ppExprErr{})
}

func (e *ppExpr) peek() token {
	if e.i < len(e.ts) {
		return e.ts[e.i]
	}
	var t token
	if len(e.ts) > 0 {
		t.p = e.ts[len(e.ts)-1].p
	}
	return t
}

var ppPrec = map[string]int{
	"||": 1, "&&": 2, "|": 3, "^": 4, "&": 5, "==": 6, "!=": 6,
	"<": 7, ">": 7, "<=": 7, ">=": 7, "<<": 8, ">>": 8, "+": 9, "-": 9, "*": 10, "/": 10, "%": 10,
}

func (e *ppExpr) binary(minPrec int, eval bool) int64 {
	l := e.unary(eval)
	for {
		t := e.peek()
		pr, ok := ppPrec[t.text]
		if !ok || t.kind != pPunct || pr <= minPrec {
			return l
		}
		e.i++
		ev := eval
		if t.text == "&&" && l == 0 || t.text == "||" && l != 0 {
			ev = false
		}
		r := e.binary(pr, ev)
		if !eval {
			continue
		}
		a, b := int32(l), int32(r)
		var v int32
		switch t.text {
		case "||":
			v = b2i(a != 0 || b != 0)
		case "&&":
			v = b2i(a != 0 && b != 0)
		case "|":
			v = a | b
		case "^":
			v = a ^ b
		case "&":
			v = a & b
		case "==":
			v = b2i(a == b)
		case "!=":
			v = b2i(a != b)
		case "<":
			v = b2i(a < b)
		case ">":
			v = b2i(a > b)
		case "<=":
			v = b2i(a <= b)
		case ">=":
			v = b2i(a >= b)
		case "<<":
			if b < 0 || b > 31 {
				e.fail(t, "invalid shift in preprocessor expression")
			}
			v = a << uint(b)
		case ">>":
			if b < 0 || b > 31 {
				e.fail(t, "invalid shift in preprocessor expression")
			}
			v = a >> uint(b)
		case "+":
			v = a + b
		case "-":
			v = a - b
		case "*":
			v = a * b
		case "/", "%":
			if b == 0 {
				e.fail(t, "division by zero in preprocessor expression")
			}
			if a == -1<<31 && b == -1 {
				v = a
				if t.text == "%" {
					v = 0
				}
			} else if t.text == "/" {
				v = a / b
			} else {
				v = a % b
			}
		}
		l = int64(v)
	}
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

func (e *ppExpr) unary(eval bool) int64 {
	e.depth++
	if e.depth > 256 {
		e.fail(e.peek(), "preprocessor expression too complex")
	}
	defer func() { e.depth-- }()
	t := e.peek()
	if e.i >= len(e.ts) {
		e.fail(t, "unexpected end of preprocessor expression")
	}
	e.i++
	switch {
	case t.kind == pPunct && (t.text == "+" || t.text == "-" || t.text == "~" || t.text == "!"):
		v := int32(e.unary(eval))
		switch t.text {
		case "-":
			v = -v
		case "~":
			v = ^v
		case "!":
			v = b2i(v == 0)
		}
		return int64(v)
	case t.kind == pPunct && t.text == "(":
		v := e.binary(0, eval)
		if c := e.peek(); e.i >= len(e.ts) || c.text != ")" {
			e.fail(c, "missing ')' in preprocessor expression")
		}
		e.i++
		return v
	case t.kind == pNumber:
		v, ok := parsePPInt(t.text)
		if !ok {
			e.fail(t, "invalid integer constant in preprocessor expression")
		}
		return int64(int32(uint32(v)))
	case t.kind == pIdent:
		e.fail(t, "undefined identifier in preprocessor expression")
	}
	e.fail(t, "unexpected token in preprocessor expression")
	return 0
}

// parsePPInt parses a decimal, octal or hex integer (optional u suffix).
func parsePPInt(s string) (uint64, bool) {
	s = strings.TrimSuffix(strings.TrimSuffix(s, "u"), "U")
	if s == "" {
		return 0, false
	}
	base := 10
	switch {
	case isHexStart(s):
		base = 16
		s = s[2:]
	case len(s) > 1 && s[0] == '0':
		base = 8
		s = s[1:]
	}
	v, err := strconv.ParseUint(s, base, 64)
	if err != nil || v > 0xFFFFFFFF {
		return 0, false
	}
	return v, true
}

// ---- macro expansion ----

func (p *pp) budget(t token, n int) {
	p.produced += n
	if p.produced > p.opts.Limits.MaxMacroTokens {
		p.log.fatalf(t.p, t.text, "macro expansion too large")
	}
}

// expandList macro-expands a directive's token list in isolation. inIf
// enables the 'defined' operator.
func (p *pp) expandList(ts []token, inIf bool) []token {
	sub := &expander{p: p, base: ts, inIf: inIf}
	var out []token
	for {
		t, ok := sub.next()
		if !ok {
			return out
		}
		out = append(out, t)
	}
}

// expander performs macro expansion over a token source: either the
// directive layer (base == nil && fromPP) or a fixed list.
type expander struct {
	p      *pp
	fromPP bool
	base   []token
	bi     int
	ctx    []*mcontext
	unget  []token
	inIf   bool
	depth  int // nesting of argument pre-expansion
}

// raw returns the next unexpanded token.
func (e *expander) raw() (token, bool) {
	if n := len(e.unget); n > 0 {
		t := e.unget[n-1]
		e.unget = e.unget[:n-1]
		return t, true
	}
	for len(e.ctx) > 0 {
		c := e.ctx[len(e.ctx)-1]
		if c.i < len(c.toks) {
			t := c.toks[c.i]
			c.i++
			if t.kind == pIdent && !t.noExpand {
				if m := e.p.macros[t.text]; m != nil && m.disabled {
					t.noExpand = true
				}
			}
			return t, true
		}
		if c.m != nil {
			c.m.disabled = false
		}
		e.ctx = e.ctx[:len(e.ctx)-1]
	}
	if e.fromPP {
		t := e.p.dirNext()
		return t, t.kind != pEOF
	}
	if e.bi < len(e.base) {
		e.bi++
		return e.base[e.bi-1], true
	}
	return token{}, false
}

// next returns the next fully expanded token.
func (e *expander) next() (token, bool) {
	for {
		t, ok := e.raw()
		if !ok {
			return t, false
		}
		if t.kind != pIdent || t.noExpand {
			return t, true
		}
		if e.inIf && t.text == "defined" {
			return e.defined(t), true
		}
		m := e.p.macros[t.text]
		if m == nil {
			return t, true
		}
		if m.disabled {
			t.noExpand = true
			return t, true
		}
		if !e.expand(t, m) {
			return t, true
		}
	}
}

func (e *expander) defined(t token) token {
	n, ok := e.raw()
	paren := false
	if ok && n.text == "(" {
		paren = true
		n, ok = e.raw()
	}
	if !ok || n.kind != pIdent {
		e.p.log.errorf(t.p, "defined", "invalid argument to 'defined'")
		return token{kind: pNumber, text: "0", p: t.p}
	}
	if paren {
		c, ok := e.raw()
		if !ok || c.text != ")" {
			e.p.log.errorf(t.p, "defined", "missing ')' after 'defined'")
		}
	}
	v := "0"
	if _, def := e.p.macros[n.text]; def {
		v = "1"
	}
	return token{kind: pNumber, text: v, p: t.p}
}

// expand pushes the expansion of macro m invoked by t. It returns false if
// t is a function-like macro name not followed by '('.
func (e *expander) expand(t token, m *macro) bool {
	if len(e.ctx)+e.depth >= e.p.opts.Limits.MaxMacroDepth {
		e.p.log.fatalf(t.p, t.text, "macro expansion nested too deeply")
	}
	var body []token
	switch m.kind {
	case mLine:
		body = []token{{kind: pNumber, text: strconv.Itoa(t.p.line)}}
	case mFile:
		body = []token{{kind: pNumber, text: strconv.Itoa(t.p.file)}}
	default:
		if !m.funcLike {
			body = m.body
			break
		}
		// Look for '('.
		var skipped []token
		var n token
		var ok bool
		for {
			n, ok = e.raw()
			if !ok || n.kind != pNewline {
				break
			}
			skipped = append(skipped, n)
		}
		if !ok || n.text != "(" || n.kind != pPunct {
			if ok {
				e.unget = append(e.unget, n)
			}
			return false
		}
		args := e.collectArgs(t)
		if len(args) == 1 && len(args[0]) == 0 && len(m.params) == 0 {
			args = nil
		}
		if len(args) != len(m.params) {
			if len(args) < len(m.params) {
				e.p.log.errorf(t.p, t.text, "macro has too few arguments")
			} else {
				e.p.log.errorf(t.p, t.text, "macro has too many arguments")
			}
			return true // tokens consumed; nothing produced
		}
		// Pre-expand arguments.
		exp := make([][]token, len(args))
		for i, a := range args {
			sub := &expander{p: e.p, base: a, depth: e.depth + len(e.ctx) + 1, inIf: e.inIf}
			for {
				x, ok := sub.next()
				if !ok {
					break
				}
				exp[i] = append(exp[i], x)
				e.p.budget(x, 1)
			}
		}
		for _, bt := range m.body {
			pi := -1
			if bt.kind == pIdent {
				for k, q := range m.params {
					if q == bt.text {
						pi = k
						break
					}
				}
			}
			if pi < 0 {
				body = append(body, bt)
				continue
			}
			for k, x := range exp[pi] {
				if k == 0 {
					x.space = bt.space
				}
				body = append(body, x)
			}
			if len(body) > e.p.opts.Limits.MaxMacroTokens {
				e.p.log.fatalf(t.p, t.text, "macro expansion too large")
			}
		}
	}
	e.p.budget(t, len(body))
	toks := make([]token, len(body))
	for i, bt := range body {
		bt.p = t.p
		bt.lineStart = false
		if i == 0 {
			bt.space = t.space
		}
		toks[i] = bt
	}
	m.disabled = true
	e.ctx = append(e.ctx, &mcontext{m: m, toks: toks})
	return true
}

// collectArgs reads a macro argument list after '('.
func (e *expander) collectArgs(t token) [][]token {
	var args [][]token
	var cur []token
	depth := 0
	n := 0
	for {
		a, ok := e.raw()
		if !ok {
			e.p.log.fatalf(t.p, t.text, "unexpected end of file in macro invocation")
		}
		n++
		if n > e.p.opts.Limits.MaxMacroTokens {
			e.p.log.fatalf(t.p, t.text, "macro invocation too long")
		}
		if a.kind == pNewline {
			continue
		}
		if a.kind == pPunct {
			switch a.text {
			case "(":
				depth++
			case ")":
				if depth == 0 {
					return append(args, cur)
				}
				depth--
			case ",":
				if depth == 0 {
					args = append(args, cur)
					cur = nil
					continue
				}
			}
		}
		cur = append(cur, a)
	}
}

// preprocess runs the preprocessor over the whole source and returns the
// token list.
func (p *pp) run() []token {
	e := &expander{p: p, fromPP: true}
	var out []token
	for {
		t, ok := e.next()
		if !ok {
			break
		}
		out = append(out, t)
		if len(out) > p.opts.Limits.MaxTokens {
			p.log.fatalf(t.p, t.text, "shader has too many tokens")
		}
	}
	if !p.sawToken {
		p.setVersion(p.version)
	}
	return out
}
