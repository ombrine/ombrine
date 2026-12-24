package pdffont

import "strings"

// Glyph names of the TeX fonts (Computer Modern and its EC/cm-super text
// fonts, the AMS symbol fonts msam/msbm, the math extension font cmex)
// that the Adobe Glyph List does not define. pdfTeX embeds these fonts
// without a ToUnicode CMap unless asked to, so text extraction falls back
// to the glyph names.
//
// Written for this project: each name is mapped to the Unicode character
// that its name (or the TeX command that draws it) describes, chosen from
// the Unicode character names; size and piece variants of the math
// extension font are handled by rules (texVariant). The table is merged
// into the Adobe Glyph List lookup (loadAGL) and only replaces Adobe
// values that are private-use code points ("dotlessj").
var texGlyphNames = map[string]string{
	// Text fonts (OT1/T1 encodings, cm-super).
	"dotlessj":        "\u0237", // LATIN SMALL LETTER DOTLESS J
	"Ng":              "\u014A", // LATIN CAPITAL LETTER ENG
	"ng":              "\u014B", // LATIN SMALL LETTER ENG
	"Dbar":            "\u0110", // LATIN CAPITAL LETTER D WITH STROKE
	"dbar":            "\u0111", // LATIN SMALL LETTER D WITH STROKE
	"SS":              "SS",     // capital sharp s as two letters
	"Germandbls":      "SS",
	"Yen":             "\u00A5",
	"st":              "\uFB06", // LATIN SMALL LIGATURE ST
	"ct":              "ct",     // no Unicode ligature
	"longst":          "\uFB05", // LATIN SMALL LIGATURE LONG S T
	"longsh":          "\u017Fh",
	"longsi":          "\u017Fi",
	"longsl":          "\u017Fl",
	"longdbls":        "\u017F\u017F",
	"visiblespace":    "\u2423", // OPEN BOX, the visible space symbol
	"visualspace":     "\u2423",
	"cwm":             "\u200C", // compound word mark: zero-width non-joiner
	"compwordmark":    "\u200C",
	"hyphenchar":      "-",
	"punctdash":       "\u2014", // EM DASH
	"rangedash":       "\u2013", // EN DASH
	"interrobang":     "\u203D",
	"interrobangdown": "\u2E18", // INVERTED INTERROBANG
	"pertenthousand":  "\u2031",
	"Ifractur":        "\u2111", // AGL spells it Ifraktur
	"Rfractur":        "\u211C",

	// Math italic and symbol fonts (cmmi, cmsy).
	"epsilon1":           "\u03F5", // \epsilon: GREEK LUNATE EPSILON SYMBOL
	"rho1":               "\u03F1", // \varrho: GREEK RHO SYMBOL
	"pi1":                "\u03D6", // \varpi: GREEK PI SYMBOL
	"lscript":            "\u2113", // SCRIPT SMALL L
	"planckover2pi":      "\u210F", // PLANCK CONSTANT OVER TWO PI
	"planckover2pi1":     "\u210F",
	"vector":             "\u20D7", // COMBINING RIGHT ARROW ABOVE
	"slurabove":          "\u2322", // FROWN
	"slurbelow":          "\u2323", // SMILE
	"frown":              "\u2322",
	"smile":              "\u2323",
	"star":               "\u22C6", // STAR OPERATOR
	"triangle":           "\u25B3", // WHITE UP-POINTING TRIANGLE
	"triangleinv":        "\u25BD", // WHITE DOWN-POINTING TRIANGLE
	"triangleleft":       "\u25C1",
	"triangleright":      "\u25B7",
	"asteriskcentered":   "\u2217", // ASTERISK OPERATOR
	"diamondmath":        "\u22C4", // DIAMOND OPERATOR
	"circlecopyrt":       "\u20DD", // circle of \copyright: COMBINING ENCLOSING CIRCLE
	"negationslash":      "\u0338", // COMBINING LONG SOLIDUS OVERLAY
	"prime":              "\u2032",
	"owner":              "\u220B", // \ni: CONTAINS AS MEMBER
	"latticetop":         "\u22A4", // \top: DOWN TACK
	"turnstileleft":      "\u22A2", // \vdash: RIGHT TACK
	"turnstileright":     "\u22A3", // \dashv: LEFT TACK
	"bardbl":             "\u2016", // DOUBLE VERTICAL LINE
	"angbracketleft":     "\u27E8", // MATHEMATICAL LEFT ANGLE BRACKET
	"angbracketright":    "\u27E9",
	"ceilingleft":        "\u2308", // LEFT CEILING
	"ceilingright":       "\u2309",
	"floorleft":          "\u230A", // LEFT FLOOR
	"floorright":         "\u230B",
	"dblbracketleft":     "\u27E6", // MATHEMATICAL LEFT WHITE SQUARE BRACKET
	"dblbracketright":    "\u27E7",
	"arrowbothv":         "\u2195", // UP DOWN ARROW
	"arrowdblbothv":      "\u21D5", // UP DOWN DOUBLE ARROW
	"arrownortheast":     "\u2197",
	"arrownorthwest":     "\u2196",
	"arrowsoutheast":     "\u2198",
	"arrowsouthwest":     "\u2199",
	"arrowhookleft":      "\u21AA", // hook piece of \hookrightarrow (\lhook in plain.tex)
	"arrowhookright":     "\u21A9", // hook piece of \hookleftarrow (\rhook)
	"arrowlefttophalf":   "\u21BC", // harpoons: LEFTWARDS HARPOON WITH BARB UPWARDS
	"arrowleftbothalf":   "\u21BD",
	"arrowrighttophalf":  "\u21C0",
	"arrowrightbothalf":  "\u21C1",
	"unionmulti":         "\u228E", // MULTISET UNION
	"unionsq":            "\u2294", // SQUARE CUP
	"intersectionsq":     "\u2293", // SQUARE CAP
	"wreathproduct":      "\u2240",
	"coproduct":          "\u2A3F", // AMALGAMATION OR COPRODUCT
	"circledot":          "\u2299", // CIRCLED DOT OPERATOR
	"circleminus":        "\u2296",
	"circledivide":       "\u2298", // CIRCLED DIVISION SLASH
	"circleasterisk":     "\u229B",
	"circleequal":        "\u229C",
	"circlering":         "\u229A", // CIRCLED RING OPERATOR
	"vextendsingle":      "\u2223", // vertical rule pieces: DIVIDES
	"vextenddouble":      "\u2225", // PARALLEL TO
	"bracehtipdownleft":  "\u23DE", // tips of \overbrace: TOP CURLY BRACKET
	"bracehtipdownright": "\u23DE",
	"bracehtipupleft":    "\u23DF", // tips of \underbrace: BOTTOM CURLY BRACKET
	"bracehtipupright":   "\u23DF",
	"contintegral":       "\u222E", // CONTOUR INTEGRAL
	"hat":                "\u0302", // base of hatwide...: COMBINING CIRCUMFLEX ACCENT

	// AMS symbol fonts (msam, msbm); comments give the amssymb command
	// where the glyph name does not say it.
	"square":              "\u25A1", // WHITE SQUARE
	"squaresolid":         "\u25A0", // BLACK SQUARE
	"diamondsolid":        "\u2666",
	"check":               "\u2713", // CHECK MARK
	"maltesecross":        "\u2720",
	"flat":                "\u266D", // MUSIC FLAT SIGN
	"natural":             "\u266E",
	"sharp":               "\u266F",
	"circleR":             "\u00AE", // \circledR
	"circleS":             "\u24C8", // CIRCLED LATIN CAPITAL LETTER S
	"beth":                "\u2136", // BET SYMBOL
	"daleth":              "\u2138", // DALET SYMBOL
	"Digamma":             "\u03DD", // \digamma: GREEK SMALL LETTER DIGAMMA
	"Finv":                "\u2132", // TURNED CAPITAL F
	"Gmir":                "\u2141", // TURNED SANS-SERIF CAPITAL G
	"Omegainv":            "\u2127", // \mho: INVERTED OHM SIGN
	"complement":          "\u2201",
	"measuredangle":       "\u2221",
	"sphericalangle":      "\u2222",
	"between":             "\u226C",
	"fork":                "\u22D4", // \pitchfork: PITCHFORK
	"intercal":            "\u22BA", // INTERCALATE
	"nand":                "\u22BC", // \barwedge: NAND
	"orunderscore":        "\u22BB", // \veebar: XOR
	"dotplus":             "\u2214",
	"dividemultiply":      "\u22C7", // DIVISION TIMES
	"uprise":              "\u22CF", // \curlywedge: CURLY LOGICAL AND
	"downfall":            "\u22CE", // \curlyvee: CURLY LOGICAL OR
	"intersectiondbl":     "\u22D2", // DOUBLE INTERSECTION
	"uniondbl":            "\u22D3",
	"subsetdbl":           "\u22D0", // DOUBLE SUBSET
	"supersetdbl":         "\u22D1",
	"squaredot":           "\u22A1", // SQUARED DOT OPERATOR
	"squareminus":         "\u229F",
	"squareplus":          "\u229E",
	"squaremultiply":      "\u22A0", // SQUARED TIMES
	"squareimage":         "\u228F", // SQUARE IMAGE OF
	"squareoriginal":      "\u2290",
	"subsetsqequal":       "\u2291",
	"supersetsqequal":     "\u2292",
	"multicloseleft":      "\u22C9", // \ltimes
	"multicloseright":     "\u22CA", // \rtimes
	"multiopenleft":       "\u22CB", // \leftthreetimes
	"multiopenright":      "\u22CC", // \rightthreetimes
	"multimap":            "\u22B8",
	"triangledownsld":     "\u25BC", // sld = solid: BLACK DOWN-POINTING TRIANGLE
	"triangleleftsld":     "\u25C0",
	"trianglerightsld":    "\u25B6",
	"trianglesolid":       "\u25B2",
	"triangleleftequal":   "\u22B4", // \trianglelefteq
	"trianglerightequal":  "\u22B5",
	"nottriangleleft":     "\u22EA", // \ntriangleleft
	"nottriangleright":    "\u22EB",
	"nottriangeqlleft":    "\u22EC", // \ntrianglelefteq
	"nottriangeqlright":   "\u22ED",
	"rightanglenw":        "\u231C", // \ulcorner: TOP LEFT CORNER
	"rightanglene":        "\u231D",
	"rightanglesw":        "\u231E",
	"rightanglese":        "\u231F",
	"primereverse":        "\u2035", // REVERSED PRIME
	"anticlockwise":       "\u27F2",
	"clockwise":           "\u27F3",
	"archleftdown":        "\u21B6", // \curvearrowleft
	"archrightdown":       "\u21B7",
	"arrowparrleftright":  "\u21C6", // \leftrightarrows
	"arrowparrrightleft":  "\u21C4",
	"arrowtailleft":       "\u21A2", // LEFTWARDS ARROW WITH TAIL
	"arrowtailright":      "\u21A3",
	"arrowtripleleft":     "\u21DA", // LEFTWARDS TRIPLE ARROW
	"arrowtripleright":    "\u21DB",
	"curlyleft":           "\u21AB", // \looparrowleft
	"curlyright":          "\u21AC",
	"dblarrowdwn":         "\u21CA", // DOWNWARDS PAIRED ARROWS
	"dblarrowup":          "\u21C8",
	"dblarrowheadleft":    "\u219E", // LEFTWARDS TWO HEADED ARROW
	"dblarrowheadright":   "\u21A0",
	"harpoondownleft":     "\u21C3", // DOWNWARDS HARPOON WITH BARB LEFTWARDS
	"harpoondownright":    "\u21C2",
	"harpoonupleft":       "\u21BF",
	"harpoonupright":      "\u21BE",
	"harpoonleftright":    "\u21CC", // \rightleftharpoons
	"harpoonrightleft":    "\u21CB",
	"shiftleft":           "\u21B0", // \Lsh
	"shiftright":          "\u21B1",
	"squiggleright":       "\u21DD", // RIGHTWARDS SQUIGGLE ARROW
	"squiggleleftright":   "\u21AD", // LEFT RIGHT WAVE ARROW
	"notarrowleft":        "\u219A", // LEFTWARDS ARROW WITH STROKE
	"notarrowright":       "\u219B",
	"notarrowboth":        "\u21AE",
	"notdblarrowleft":     "\u21CD",
	"notdblarrowright":    "\u21CF",
	"notdblarrowboth":     "\u21CE",
	"upslope":             "\u29F8", // BIG SOLIDUS
	"downslope":           "\u29F9", // BIG REVERSE SOLIDUS
	"epsiloninv":          "\u03F6", // \backepsilon
	"integerdivide":       "\u2216", // \smallsetminus: SET MINUS
	"lessdot":             "\u22D6", // LESS-THAN WITH DOT
	"greaterdot":          "\u22D7",
	"lessmuch":            "\u226A", // MUCH LESS-THAN
	"greatermuch":         "\u226B",
	"lessdblequal":        "\u2266", // \leqq: LESS-THAN OVER EQUAL TO
	"greaterdblequal":     "\u2267",
	"lessorequalslant":    "\u2A7D", // \leqslant
	"greaterorequalslant": "\u2A7E",
	"equalorless":         "\u2A95", // \eqslantless
	"equalorgreater":      "\u2A96",
	"lessorsimilar":       "\u2272", // \lesssim: LESS-THAN OR EQUIVALENT TO
	"greaterorsimilar":    "\u2273",
	"lessorapproxeql":     "\u2A85", // \lessapprox
	"greaterorapproxeql":  "\u2A86",
	"lessequalgreater":    "\u22DA", // \lesseqgtr
	"greaterlessequal":    "\u22DB",
	"lessdbleqlgreater":   "\u2A8B", // \lesseqqgtr
	"greaterdbleqlless":   "\u2A8C",
	"lessnotequal":        "\u2A87", // \lneq
	"greaternotequal":     "\u2A88",
	"lessnotdblequal":     "\u2A89", // \lnapprox
	"greaternotdblequal":  "\u2A8A",
	"lessornotequal":      "\u2268", // \lneqq: LESS-THAN BUT NOT EQUAL TO
	"greaterornotequal":   "\u2269",
	"lessornotdbleql":     "\u2268", // \lvertneqq
	"greaterornotdbleql":  "\u2269",
	"notlessequal":        "\u2270", // NEITHER LESS-THAN NOR EQUAL TO
	"notgreaterequal":     "\u2271",
	"notlessdblequal":     "\u2266\u0338",
	"notgreaterdblequal":  "\u2267\u0338",
	"notlessorslnteql":    "\u2A7D\u0338", // \nleqslant
	"notgreaterorslnteql": "\u2A7E\u0338",
	"follows":             "\u227B", // SUCCEEDS
	"followsorcurly":      "\u227D", // \succcurlyeq
	"followsorequal":      "\u227F", // \succsim
	"followsequal":        "\u2AB0", // \succeq
	"follownotslnteql":    "\u2AB6", // \succneqq
	"follownotdbleqv":     "\u2ABA", // \succnapprox
	"followornoteqvlnt":   "\u22E9", // \succnsim
	"equalorfollows":      "\u22DF", // \curlyeqsucc
	"notfollows":          "\u2281", // DOES NOT SUCCEED
	"notfollowsoreql":     "\u2AB0\u0338",
	"precedesorcurly":     "\u227C", // \preccurlyeq
	"precedesorequal":     "\u227E", // \precsim
	"precedesequal":       "\u2AAF", // \preceq
	"precedenotslnteql":   "\u2AB5", // \precneqq
	"precedenotdbleqv":    "\u2AB9", // \precnapprox
	"precedeornoteqvlnt":  "\u22E8", // \precnsim
	"equalorprecedes":     "\u22DE", // \curlyeqprec
	"notprecedesoreql":    "\u2AAF\u0338",
	"approxorequal":       "\u224A", // \approxeq: ALMOST EQUAL OR EQUAL TO
	"equalorsimilar":      "\u2242", // \eqsim: MINUS TILDE
	"similarequal":        "\u2243", // \simeq: ASYMPTOTICALLY EQUAL TO
	"revsimilar":          "\u223D", // REVERSED TILDE
	"revasymptequal":      "\u22CD", // \backsimeq: REVERSED TILDE EQUALS
	"notsimilar":          "\u2241", // NOT TILDE
	"notapproxequal":      "\u2247",
	"equivasymptotic":     "\u224D", // \asymp: EQUIVALENT TO
	"geomequivalent":      "\u224E", // \Bumpeq
	"difference":          "\u224F", // \bumpeq: DIFFERENCE BETWEEN
	"equalsdots":          "\u2251", // \doteqdot: GEOMETRICALLY EQUAL TO
	"equaldotleftright":   "\u2252", // \fallingdotseq
	"equaldotrightleft":   "\u2253", // \risingdotseq
	"ringinequal":         "\u2256", // RING IN EQUAL TO
	"defines":             "\u225C", // \triangleq: DELTA EQUAL TO
	"satisfies":           "\u22A8", // \vDash: TRUE
	"forces":              "\u22A9", // \Vdash: FORCES
	"forcesbar":           "\u22AA", // \Vvdash
	"notturnstile":        "\u22AC", // DOES NOT PROVE
	"notsatisfies":        "\u22AD", // NOT TRUE
	"notforces":           "\u22AE", // DOES NOT FORCE
	"notforcesextra":      "\u22AF", // \nVDash
	"notbar":              "\u2224", // \nmid: DOES NOT DIVIDE
	"notexistential":      "\u2204", // THERE DOES NOT EXIST
	"perpcorrespond":      "\u2A5E", // \doublebarwedge
	"subsetdblequal":      "\u2AC5", // \subseteqq
	"supersetdblequal":    "\u2AC6",
	"subsetnoteql":        "\u228A", // \subsetneq
	"supersetnoteql":      "\u228B",
	"subsetornotdbleql":   "\u2ACB", // \subsetneqq
	"supersetornotdbleql": "\u2ACC",
	"notsubseteql":        "\u2288", // \nsubseteq
	"notsuperseteql":      "\u2289",
	"notsubsetoreql":      "\u228A", // \varsubsetneq
	"notsupersetoreql":    "\u228B",
	"notsubsetordbleql":   "\u2AC5\u0338", // \nsubseteqq
	"notsupersetordbleql": "\u2AC6\u0338",
}

// texNaryOps maps binary operators to their n-ary (large operator) forms,
// for the "display" and "text" sizes of the math extension font.
var texNaryOps = map[string]rune{
	"coproduct":      0x2210, // N-ARY COPRODUCT
	"intersection":   0x22C2, // N-ARY INTERSECTION
	"union":          0x22C3, // N-ARY UNION
	"logicaland":     0x22C0, // N-ARY LOGICAL AND
	"logicalor":      0x22C1, // N-ARY LOGICAL OR
	"circledot":      0x2A00, // N-ARY CIRCLED DOT OPERATOR
	"circleplus":     0x2A01, // N-ARY CIRCLED PLUS OPERATOR
	"circlemultiply": 0x2A02, // N-ARY CIRCLED TIMES OPERATOR
	"unionmulti":     0x2A04, // N-ARY UNION OPERATOR WITH PLUS
	"unionsq":        0x2A06, // N-ARY SQUARE UNION OPERATOR
}

// texVariant maps the size variants and pieces of the math extension
// font (cmex: "parenleftbig", "summationdisplay", "radicalbt",
// "hatwider", ...) to the character of the base name, and the TeX small
// capitals ligatures ("FFIsmall", "Germandblssmall") to lower case. It
// returns "" for other names.
func texVariant(name string) string {
	for _, suf := range [...]string{"bigg", "Bigg", "big", "Big", "display", "text", "widest", "wider", "wide", "vertex", "tp", "bt"} {
		base, ok := strings.CutSuffix(name, suf)
		if !ok || base == "" {
			continue
		}
		if suf == "display" || suf == "text" {
			if r, ok := texNaryOps[base]; ok {
				return string(r)
			}
		}
		if v := aglLookup(base); v != "" {
			return string(decodeAGLValue(v, nil))
		}
		return ""
	}
	if base, ok := strings.CutSuffix(name, "small"); ok && base != "" {
		if v := aglLookup(base); v != "" {
			return strings.ToLower(string(decodeAGLValue(v, nil)))
		}
		// Ligatures of capitals: "FFI" -> "ffi".
		for i := 0; i < len(base); i++ {
			if base[i] < 'A' || base[i] > 'Z' {
				return ""
			}
		}
		return strings.ToLower(base)
	}
	return ""
}
