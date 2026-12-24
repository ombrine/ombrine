package xpath

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"browser/dom"
)

// The XPath 1.0 core function library, with Chromium's behaviour for
// arguments of the wrong type (count(), unions and paths fail; the name
// functions and sum() return ""/0).

type funcDef struct {
	min, max int // max -1: variadic
	rt       resultType
	flags    flags
	fn       func(ev *evaluator, c *evalCtx, args []expr) Value
}

var functions map[string]*funcDef

func init() {
	functions = map[string]*funcDef{
		"last":     {0, 0, rtNumber, flagSize, fnLast},
		"position": {0, 0, rtNumber, flagPos, fnPosition},
		"count":    {1, 1, rtNumber, 0, fnCount},
		"id":       {1, 1, rtNodeSet, 0, fnID},

		"local-name":    {0, 1, rtString, 0, fnLocalName},
		"namespace-uri": {0, 1, rtString, 0, fnNamespaceURI},
		"name":          {0, 1, rtString, 0, fnName},

		"string":           {0, 1, rtString, 0, fnString},
		"concat":           {2, -1, rtString, 0, fnConcat},
		"starts-with":      {2, 2, rtBoolean, 0, fnStartsWith},
		"contains":         {2, 2, rtBoolean, 0, fnContains},
		"substring-before": {2, 2, rtString, 0, fnSubstringBefore},
		"substring-after":  {2, 2, rtString, 0, fnSubstringAfter},
		"substring":        {2, 3, rtString, 0, fnSubstring},
		"string-length":    {0, 1, rtNumber, 0, fnStringLength},
		"normalize-space":  {0, 1, rtString, 0, fnNormalizeSpace},
		"translate":        {3, 3, rtString, 0, fnTranslate},

		"boolean": {1, 1, rtBoolean, 0, fnBoolean},
		"not":     {1, 1, rtBoolean, 0, fnNot},
		"true":    {0, 0, rtBoolean, 0, fnTrue},
		"false":   {0, 0, rtBoolean, 0, fnFalse},
		"lang":    {1, 1, rtBoolean, 0, fnLang},

		"number":  {0, 1, rtNumber, 0, fnNumber},
		"sum":     {1, 1, rtNumber, 0, fnSum},
		"floor":   {1, 1, rtNumber, 0, fnFloor},
		"ceiling": {1, 1, rtNumber, 0, fnCeiling},
		"round":   {1, 1, rtNumber, 0, fnRound},
	}
}

type callExpr struct {
	fn    *funcDef
	args  []expr
	flags flags
}

func (c *callExpr) eval(ev *evaluator, ctx *evalCtx) Value {
	ev.tick(1)
	return c.fn.fn(ev, ctx, c.args)
}

func (ev *evaluator) argString(c *evalCtx, args []expr, i int) string {
	s := ev.toString(args[i].eval(ev, c))
	ev.tick(len(s) >> 6)
	return s
}

// stringArg is the string of argument 0, or of the context node.
func (ev *evaluator) stringArg(c *evalCtx, args []expr) string {
	if len(args) == 0 {
		s := ev.stringValue(c.node)
		ev.tick(len(s) >> 6)
		return s
	}
	return ev.argString(c, args, 0)
}

func fnLast(ev *evaluator, c *evalCtx, args []expr) Value     { return num(float64(c.size)) }
func fnPosition(ev *evaluator, c *evalCtx, args []expr) Value { return num(float64(c.pos)) }

func fnCount(ev *evaluator, c *evalCtx, args []expr) Value {
	v := args[0].eval(ev, c)
	if v.Kind != NodeSetKind {
		typeError()
	}
	return num(float64(len(v.Nodes)))
}

func isXMLSpaceRune(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

func fnID(ev *evaluator, c *evalCtx, args []expr) Value {
	v := args[0].eval(ev, c)
	var list string
	if v.Kind == NodeSetKind {
		var b strings.Builder
		for _, x := range v.Nodes {
			s := ev.stringValue(x)
			ev.checkString(b.Len() + len(s) + 1)
			ev.tick(1)
			ev.chargeBytes(len(s))
			b.WriteString(s)
			b.WriteByte(' ')
		}
		list = b.String()
	} else {
		list = ev.toString(v)
	}
	var doc *dom.Document
	var root *dom.Node
	if c.node.N != nil {
		doc = c.node.N.OwnerDocument
		root = c.node.N.Root()
	} else {
		doc = ev.doc
	}
	if doc == nil {
		return nodeSet(nil)
	}
	// the context node's tree scope: its shadow root, else its document
	lookup := doc.GetElementByID
	if root != nil && root.IsShadowRoot() {
		var ids map[string]*dom.Node
		lookup = func(id string) *dom.Node {
			if ids == nil { // one walk of the shadow tree
				ids = map[string]*dom.Node{}
				root.Descendants(func(x *dom.Node) bool {
					ev.tick(1)
					if x.Type == dom.ElementNode {
						if v := x.ID(); v != "" && ids[v] == nil {
							ids[v] = x
						}
					}
					return true
				})
			}
			return ids[id]
		}
	}
	var out []Node
	var seen map[*dom.Node]struct{}
	for _, tok := range strings.FieldsFunc(list, isXMLSpaceRune) {
		ev.tick(1)
		el := lookup(tok)
		if el == nil {
			continue
		}
		if seen == nil {
			seen = map[*dom.Node]struct{}{}
		}
		if _, dup := seen[el]; !dup {
			seen[el] = struct{}{}
			out = append(out, Node{N: el})
		}
	}
	return nodeSet(out)
}

// nodeArg returns the first node (document order) of argument 0, or the
// context node; ok false when the argument is not a node-set or empty.
func (ev *evaluator) nodeArg(c *evalCtx, args []expr) (Node, bool) {
	if len(args) == 0 {
		return c.node, true
	}
	v := args[0].eval(ev, c)
	if v.Kind != NodeSetKind || len(v.Nodes) == 0 {
		return Node{}, false
	}
	return ev.orderer().first(v.Nodes), true
}

func localName(x Node) string {
	if x.A != nil {
		return x.A.Name
	}
	switch x.N.Type {
	case dom.ElementNode:
		return x.N.LocalName
	case dom.ProcessingInstructionNode:
		return x.N.Target
	}
	return ""
}

func fnLocalName(ev *evaluator, c *evalCtx, args []expr) Value {
	x, ok := ev.nodeArg(c, args)
	if !ok {
		return str("")
	}
	return str(localName(x))
}

func fnNamespaceURI(ev *evaluator, c *evalCtx, args []expr) Value {
	x, ok := ev.nodeArg(c, args)
	if !ok {
		return str("")
	}
	if x.A != nil {
		return str(x.A.Namespace)
	}
	if x.N.Type == dom.ElementNode {
		return str(x.N.Namespace)
	}
	return str("")
}

func fnName(ev *evaluator, c *evalCtx, args []expr) Value {
	x, ok := ev.nodeArg(c, args)
	if !ok {
		return str("")
	}
	prefix := ""
	if x.A != nil {
		prefix = x.A.Prefix
	} else if x.N.Type == dom.ElementNode {
		prefix = x.N.Prefix
	}
	if prefix != "" {
		return str(prefix + ":" + localName(x))
	}
	return str(localName(x))
}

func fnString(ev *evaluator, c *evalCtx, args []expr) Value { return str(ev.stringArg(c, args)) }

func fnConcat(ev *evaluator, c *evalCtx, args []expr) Value {
	var b strings.Builder
	for i := range args {
		s := ev.argString(c, args, i)
		ev.checkString(b.Len() + len(s))
		ev.chargeBytes(len(s))
		b.WriteString(s)
	}
	return str(b.String())
}

func fnStartsWith(ev *evaluator, c *evalCtx, args []expr) Value {
	return boolean(strings.HasPrefix(ev.argString(c, args, 0), ev.argString(c, args, 1)))
}

func fnContains(ev *evaluator, c *evalCtx, args []expr) Value {
	s, sub := ev.argString(c, args, 0), ev.argString(c, args, 1)
	ev.tick(len(s) >> 4)
	return boolean(strings.Contains(s, sub))
}

func fnSubstringBefore(ev *evaluator, c *evalCtx, args []expr) Value {
	s, sep := ev.argString(c, args, 0), ev.argString(c, args, 1)
	if sep == "" {
		return str("")
	}
	ev.tick(len(s) >> 4)
	if i := strings.Index(s, sep); i >= 0 {
		return str(s[:i])
	}
	return str("")
}

func fnSubstringAfter(ev *evaluator, c *evalCtx, args []expr) Value {
	s, sep := ev.argString(c, args, 0), ev.argString(c, args, 1)
	ev.tick(len(s) >> 4)
	if i := strings.Index(s, sep); i >= 0 {
		return str(s[i+len(sep):])
	}
	return str("")
}

// isASCII reports whether s has only ASCII bytes (one UTF-16 code unit
// per byte).
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func fnSubstring(ev *evaluator, c *evalCtx, args []expr) Value {
	s := ev.argString(c, args, 0)
	start := round(ev.toNumber(args[1].eval(ev, c)))
	end := math.Inf(1)
	if len(args) == 3 {
		end = start + round(ev.toNumber(args[2].eval(ev, c)))
	}
	// characters at positions p (1-based) with start <= p < end; NaN
	// bounds select nothing
	if !(start < end) {
		return str("")
	}
	if isASCII(s) {
		lo, hi := clampPos(start, len(s)), clampPos(end, len(s))
		return str(s[lo:hi])
	}
	ev.chargeBytes(6 * len(s)) // runes and UTF-16 copies
	u := utf16.Encode([]rune(s))
	lo, hi := clampPos(start, len(u)), clampPos(end, len(u))
	return str(string(utf16.Decode(u[lo:hi])))
}

// clampPos converts the 1-based position bound p to a 0-based index in
// [0, n].
func clampPos(p float64, n int) int {
	switch {
	case !(p > 1): // also NaN
		return 0
	case p > float64(n)+1:
		return n
	}
	return int(p) - 1
}

func fnStringLength(ev *evaluator, c *evalCtx, args []expr) Value {
	s := ev.stringArg(c, args)
	if isASCII(s) {
		return num(float64(len(s)))
	}
	return num(float64(dom.UTF16Len(s)))
}

// isSpaceOrNewline is Chromium's whitespace for number parsing: ASCII whitespace and Unicode bidi class WS.
func isSpaceOrNewline(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1680, 0x2028, 0x205F, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func fnNormalizeSpace(ev *evaluator, c *evalCtx, args []expr) Value {
	s := ev.stringArg(c, args)
	ev.chargeBytes(2 * len(s))
	return str(strings.Join(strings.FieldsFunc(s, isXMLSpaceRune), " "))
}

func fnTranslate(ev *evaluator, c *evalCtx, args []expr) Value {
	s, from, to := ev.argString(c, args, 0), ev.argString(c, args, 1), ev.argString(c, args, 2)
	ev.chargeBytes(len(s) + len(from))
	if isASCII(s) && isASCII(from) && isASCII(to) {
		var m [128]int32
		for i := range m {
			m[i] = -1
		}
		for i := len(from) - 1; i >= 0; i-- { // the first occurrence wins
			m[from[i]] = int32(i)
		}
		b := make([]byte, 0, len(s))
		for i := 0; i < len(s); i++ {
			switch j := m[s[i]]; {
			case j < 0:
				b = append(b, s[i])
			case int(j) < len(to):
				b = append(b, to[j])
			}
		}
		return str(string(b))
	}
	ev.chargeBytes(6 * (len(s) + len(from) + len(to)))
	us, uf, ut := utf16.Encode([]rune(s)), utf16.Encode([]rune(from)), utf16.Encode([]rune(to))
	idx := make(map[uint16]int, len(uf))
	for i := len(uf) - 1; i >= 0; i-- {
		idx[uf[i]] = i
	}
	out := make([]uint16, 0, len(us))
	for _, ch := range us {
		j, ok := idx[ch]
		switch {
		case !ok:
			out = append(out, ch)
		case j < len(ut):
			out = append(out, ut[j])
		}
	}
	return str(string(utf16.Decode(out)))
}

func fnBoolean(ev *evaluator, c *evalCtx, args []expr) Value {
	return boolean(ev.toBool(args[0].eval(ev, c)))
}

func fnNot(ev *evaluator, c *evalCtx, args []expr) Value {
	return boolean(!ev.toBool(args[0].eval(ev, c)))
}

func fnTrue(ev *evaluator, c *evalCtx, args []expr) Value  { return boolean(true) }
func fnFalse(ev *evaluator, c *evalCtx, args []expr) Value { return boolean(false) }

// fnLang looks for xml:lang only, like Chromium (not the HTML lang
// attribute).
func fnLang(ev *evaluator, c *evalCtx, args []expr) Value {
	lang := ev.argString(c, args, 0)
	var val string
	found := false
	if c.node.A == nil {
		for n := c.node.N; n != nil && !found; n = n.Parent {
			ev.tick(1)
			if n.Type != dom.ElementNode {
				continue
			}
			for _, a := range n.Attrs {
				if a.Namespace == dom.NamespaceXML && a.Name == "lang" {
					val, found = a.Value, true
					break
				}
			}
		}
	}
	if !found {
		return boolean(false)
	}
	for {
		if equalFoldASCII(val, lang) {
			return boolean(true)
		}
		i := strings.LastIndexByte(val, '-')
		if i < 0 {
			return boolean(false)
		}
		val = val[:i]
	}
}

func fnNumber(ev *evaluator, c *evalCtx, args []expr) Value {
	if len(args) == 0 {
		return num(stringToNumber(ev.stringValue(c.node)))
	}
	return num(ev.toNumber(args[0].eval(ev, c)))
}

func fnSum(ev *evaluator, c *evalCtx, args []expr) Value {
	v := args[0].eval(ev, c)
	if v.Kind != NodeSetKind {
		return num(0)
	}
	sum := 0.0
	ev.tick(len(v.Nodes))
	for _, x := range v.Nodes {
		sum += stringToNumber(ev.stringValue(x))
	}
	return num(sum)
}

func fnFloor(ev *evaluator, c *evalCtx, args []expr) Value {
	return num(math.Floor(ev.toNumber(args[0].eval(ev, c))))
}

func fnCeiling(ev *evaluator, c *evalCtx, args []expr) Value {
	return num(math.Ceil(ev.toNumber(args[0].eval(ev, c))))
}

func fnRound(ev *evaluator, c *evalCtx, args []expr) Value {
	return num(round(ev.toNumber(args[0].eval(ev, c))))
}

// round is XPath round(): the closest integer, halves toward +Inf, -0
// for [-0.5, -0].
func round(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return f
	}
	if math.Signbit(f) && f >= -0.5 {
		return math.Copysign(0, -1)
	}
	return math.Floor(f + 0.5)
}

// stringToNumber is XPath number() of a string, as Chromium parses it:
// surrounding whitespace, an optional minus sign, digits with at most one
// decimal point ("12." and ".5" are numbers), nothing else.
func stringToNumber(s string) float64 {
	s = strings.TrimFunc(s, isSpaceOrNewline)
	if s == "" {
		return math.NaN()
	}
	t := s
	if t[0] == '-' {
		t = t[1:]
	}
	digits, dots := 0, 0
	for i := 0; i < len(t); i++ {
		switch c := t[i]; {
		case c >= '0' && c <= '9':
			digits++
		case c == '.':
			dots++
		default:
			return math.NaN()
		}
	}
	if digits == 0 || dots > 1 {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
			return math.NaN()
		}
	}
	return f
}

// numberToString formats a number like Chromium's XPath: six significant
// digits (WTF::String::Number), exponential notation for exponents below
// -6 or above 5 ("1.00000e+21"), trailing zeros dropped otherwise.
func numberToString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case f == 0:
		return "0"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	e := strconv.FormatFloat(f, 'e', 5, 64) // d.ddddde±XX, rounded
	i := strings.IndexByte(e, 'e')
	exp, _ := strconv.Atoi(e[i+1:])
	if exp < -6 || exp >= 6 {
		digits := strings.TrimLeft(e[i+2:], "0")
		if digits == "" {
			digits = "0"
		}
		return e[:i+2] + digits
	}
	s := strconv.FormatFloat(f, 'f', 5-exp, 64)
	if strings.IndexByte(s, '.') >= 0 {
		s = strings.TrimRight(s, "0")
		s = strings.TrimSuffix(s, ".")
	}
	return s
}
