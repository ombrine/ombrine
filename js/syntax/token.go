package syntax

// TokenType identifies the lexical class of a token.
type TokenType uint8

const (
	TEOF         TokenType = iota
	TName                  // identifier or keyword (see Token.Kw)
	TPrivateName           // #name
	TNumber
	TBigInt
	TString
	TTemplate // no-substitution template or template head/middle/tail
	TRegExp
	TPunct // punctuator, see Token.P
)

// Punct identifies a punctuator.
type Punct uint8

const (
	PNone Punct = iota
	PLBrace
	PRBrace
	PLParen
	PRParen
	PLBrack
	PRBrack
	PDot
	PEllipsis
	PSemi
	PComma
	PLt
	PGt
	PLe
	PGe
	PEq    // ==
	PNe    // !=
	PSeq   // ===
	PSne   // !==
	PPlus  // +
	PMinus // -
	PStar
	PSlash
	PPercent
	PExp // **
	PInc
	PDec
	PShl
	PSar // >>
	PShr // >>>
	PAmp
	PPipe
	PCaret
	PNot   // !
	PTilde // ~
	PAndAnd
	POrOr
	PNullish // ??
	PQuestion
	POptChain // ?.
	PColon
	PAssign // =
	PAddAssign
	PSubAssign
	PMulAssign
	PDivAssign
	PModAssign
	PExpAssign
	PShlAssign
	PSarAssign
	PShrAssign
	PAndAssign
	POrAssign
	PXorAssign
	PAndAndAssign
	POrOrAssign
	PNullishAssign
	PArrow // =>
	PAt
	PHash
)

var punctStrings = [...]string{
	PNone: "", PLBrace: "{", PRBrace: "}", PLParen: "(", PRParen: ")", PLBrack: "[", PRBrack: "]",
	PDot: ".", PEllipsis: "...", PSemi: ";", PComma: ",", PLt: "<", PGt: ">", PLe: "<=", PGe: ">=",
	PEq: "==", PNe: "!=", PSeq: "===", PSne: "!==", PPlus: "+", PMinus: "-", PStar: "*", PSlash: "/",
	PPercent: "%", PExp: "**", PInc: "++", PDec: "--", PShl: "<<", PSar: ">>", PShr: ">>>", PAmp: "&",
	PPipe: "|", PCaret: "^", PNot: "!", PTilde: "~", PAndAnd: "&&", POrOr: "||", PNullish: "??",
	PQuestion: "?", POptChain: "?.", PColon: ":", PAssign: "=", PAddAssign: "+=", PSubAssign: "-=",
	PMulAssign: "*=", PDivAssign: "/=", PModAssign: "%=", PExpAssign: "**=", PShlAssign: "<<=",
	PSarAssign: ">>=", PShrAssign: ">>>=", PAndAssign: "&=", POrAssign: "|=", PXorAssign: "^=",
	PAndAndAssign: "&&=", POrOrAssign: "||=", PNullishAssign: "??=", PArrow: "=>", PAt: "@", PHash: "#",
}

func (p Punct) String() string {
	if int(p) < len(punctStrings) {
		return punctStrings[p]
	}
	return "?"
}

// Keyword identifies reserved and contextual words.
type Keyword uint8

const (
	KwNone Keyword = iota
	// reserved words
	KwBreak
	KwCase
	KwCatch
	KwClass
	KwConst
	KwContinue
	KwDebugger
	KwDefault
	KwDelete
	KwDo
	KwElse
	KwEnum
	KwExport
	KwExtends
	KwFalse
	KwFinally
	KwFor
	KwFunction
	KwIf
	KwImport
	KwIn
	KwInstanceof
	KwNew
	KwNull
	KwReturn
	KwSuper
	KwSwitch
	KwThis
	KwThrow
	KwTrue
	KwTry
	KwTypeof
	KwVar
	KwVoid
	KwWhile
	KwWith
	kwLastReserved
	// strict-mode reserved
	KwImplements
	KwInterface
	KwLet
	KwPackage
	KwPrivate
	KwProtected
	KwPublic
	KwStatic
	KwYield
	kwLastStrictReserved
	// contextual
	KwAwait
	KwAsync
	KwOf
	KwGet
	KwSet
	KwTarget
	KwMeta
	KwArguments
	KwEval
	KwAs
	KwFrom
	KwConstructor
)

var keywords = map[string]Keyword{
	"break": KwBreak, "case": KwCase, "catch": KwCatch, "class": KwClass, "const": KwConst,
	"continue": KwContinue, "debugger": KwDebugger, "default": KwDefault, "delete": KwDelete,
	"do": KwDo, "else": KwElse, "enum": KwEnum, "export": KwExport, "extends": KwExtends,
	"false": KwFalse, "finally": KwFinally, "for": KwFor, "function": KwFunction, "if": KwIf,
	"import": KwImport, "in": KwIn, "instanceof": KwInstanceof, "new": KwNew, "null": KwNull,
	"return": KwReturn, "super": KwSuper, "switch": KwSwitch, "this": KwThis, "throw": KwThrow,
	"true": KwTrue, "try": KwTry, "typeof": KwTypeof, "var": KwVar, "void": KwVoid,
	"while": KwWhile, "with": KwWith,
	"implements": KwImplements, "interface": KwInterface, "let": KwLet, "package": KwPackage,
	"private": KwPrivate, "protected": KwProtected, "public": KwPublic, "static": KwStatic,
	"yield": KwYield,
	"await": KwAwait, "async": KwAsync, "of": KwOf, "get": KwGet, "set": KwSet, "target": KwTarget,
	"meta": KwMeta, "arguments": KwArguments, "eval": KwEval, "as": KwAs, "from": KwFrom,
	"constructor": KwConstructor,
}

// kwIndex lists the keywords by length and first letter (all keywords
// are lowercase ASCII, 2 to 11 bytes long).
type kwEntry struct {
	s string
	k Keyword
}

var kwIndex = func() (ix [12][26][]kwEntry) {
	for s, k := range keywords {
		ix[len(s)][s[0]-'a'] = append(ix[len(s)][s[0]-'a'], kwEntry{s, k})
	}
	return
}()

// lookupKeyword returns the keyword s spells (KwNone if none) without a
// map lookup for the common cases (short or capitalized identifiers).
func lookupKeyword(s string) Keyword {
	if len(s) < 2 || len(s) > 11 || s[0] < 'a' || s[0] > 'z' {
		return KwNone
	}
	for _, e := range kwIndex[len(s)][s[0]-'a'] {
		if e.s == s {
			return e.k
		}
	}
	return KwNone
}

// IsReserved reports whether the keyword is always reserved.
func (k Keyword) IsReserved() bool { return k > KwNone && k < kwLastReserved }

// IsStrictReserved reports whether the keyword is reserved in strict mode
// (in addition to the always-reserved words).
func (k Keyword) IsStrictReserved() bool { return k > kwLastReserved && k < kwLastStrictReserved }

// Token is a lexical token.
type Token struct {
	Type          TokenType
	P             Punct
	Kw            Keyword
	Pos, End      int // byte offsets into source
	NewlineBefore bool
	Escaped       bool // identifier contained unicode escapes
	Octal         bool // legacy octal literal / octal escape (\1, \08) / \8 \9 escape
	Value         string
	Num           float64
	// template literal parts
	CookedValid bool
	Raw         string
	TemplateEnd bool // template ends with ` (else with ${)
	// regexp
	Flags string
}
