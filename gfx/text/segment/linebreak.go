package segment

// Line breaking: UAX #14 (Unicode 15.1) with the "regex number" tailoring of
// UAX #14 §8.2 example 7 (the variant exercised by LineBreakTest.txt), plus
// the Unicode 16 number rules browsers (ICU) follow: LB15c SP ÷ IS NU and
// LB25 IS × NU, PR/PO × OP IS NU ("doi:10.1016" stays together).

type lbClass uint8

const (
	lbXX lbClass = iota
	lbBK
	lbCR
	lbLF
	lbNL
	lbSP
	lbZW
	lbWJ
	lbGL
	lbCM
	lbZWJ
	lbBA
	lbBB
	lbB2
	lbHY
	lbCB
	lbCL
	lbCP
	lbEX
	lbIN
	lbNS
	lbOP
	lbQU
	lbIS
	lbNU
	lbPO
	lbPR
	lbSY
	lbAL
	lbHL
	lbID
	lbEB
	lbEM
	lbH2
	lbH3
	lbJL
	lbJV
	lbJT
	lbRI
	lbCJ
	lbAK
	lbAP
	lbAS
	lbVF
	lbVI
)

// flag bits stored in the high byte of lbTable values.
const (
	lbfWide = 1 << 8  // East_Asian_Width F/W/H (only recorded for OP/CP)
	lbfPi   = 1 << 9  // QU with General_Category Pi
	lbfPf   = 1 << 10 // QU with General_Category Pf
	lbfEPCn = 1 << 11 // Extended_Pictographic and unassigned
)

// WordBreak selects the CSS word-break behaviour.
type WordBreak int

const (
	WordBreakNormal   WordBreak = iota
	WordBreakBreakAll           // word-break: break-all
	WordBreakKeepAll            // word-break: keep-all
)

// LineBreakOptions tailor LineBreaks to the CSS line-break / word-break properties.
type LineBreakOptions struct {
	WordBreak WordBreak
	// Strict selects CSS line-break: strict (no breaks before small kana,
	// class CJ treated as NS — the UAX #14 default). Otherwise CJ is treated
	// as ID: CSS Text 3 §5.3 allows breaks before small kana and the
	// prolonged sound mark for line-break: normal and loose (and Chromium
	// does so for auto too).
	Strict bool
	// Anywhere selects CSS line-break: anywhere: a break is allowed between
	// every pair of grapheme clusters.
	Anywhere bool
	// Normal is an explicit line-break: normal (as opposed to auto); the
	// two differ only for Japanese and Korean content (see Lang).
	Normal bool
	// Loose selects CSS line-break: loose: breaks before iteration marks
	// and between inseparable characters, plus (for Chinese, Japanese and
	// Korean content) before CJK hyphens, centred punctuation and
	// suffixes and after prefixes (CSS Text 3 §5.3).
	Loose bool
	// Lang is the content language (BCP 47). Its primary subtag ja, zh or
	// ko selects the CJK tailorings of CSS Text 3 §5.3 the way Chromium
	// (ICU's _cj line rules) applies them: line-break: normal (and auto for
	// Chinese) also allows breaks before 〜 U+301C and ゠ U+30A0.
	Lang string
}

// cjkLang classifies a BCP 47 tag by its primary subtag: 'j' (ja), 'z'
// (zh), 'k' (ko) or 0.
func cjkLang(tag string) byte {
	if len(tag) < 2 || (len(tag) > 2 && tag[2] != '-' && tag[2] != '_') {
		return 0
	}
	switch tag[0] | 0x20 {
	case 'j':
		if tag[1]|0x20 == 'a' {
			return 'j'
		}
	case 'z':
		if tag[1]|0x20 == 'h' {
			return 'z'
		}
	case 'k':
		if tag[1]|0x20 == 'o' {
			return 'k'
		}
	}
	return 0
}

// lbTailor applies the CSS line-break strictness and content-language
// tailorings to the class c of r (measured against Chromium 156, which
// follows ICU's line_normal/line_loose and their _cj variants).
func lbTailor(r rune, c lbClass, opts *LineBreakOptions, cjk byte) lbClass {
	switch c {
	case lbCJ:
		// Chromium keeps CJ breakable for Korean even under strict
		// (ICU has no Korean strict rule set).
		if opts.Strict && cjk != 'k' {
			return lbNS
		}
		return lbID
	case lbNS, lbEX, lbBA, lbPO, lbPR:
	default:
		return c
	}
	if opts.Strict {
		return c
	}
	switch r {
	case 0x3005, 0x303B, 0x309D, 0x309E, 0x30FD, 0x30FE: // iteration marks
		if opts.Loose {
			return lbID
		}
	case 0x301C, 0x30A0: // 〜 ゠
		if cjk != 0 && (opts.Loose || opts.Normal || cjk == 'z') {
			return lbID
		}
	case 0x2010, 0x2013, // ‐ –
		0x30FB, 0xFF1A, 0xFF1B, 0xFF65, 0x203C, 0x2047, 0x2048, 0x2049, 0xFF01, 0xFF1F, // centred punctuation
		0x00B0, 0x2030, 0x2032, 0x2033, 0x2103, 0xFF05, 0xFFE0, // suffixes (PO)
		0x20AC, 0x2116, 0xFF04, 0xFFE1, 0xFFE5: // prefixes (PR); Chromium keeps £ ¥ unbreakable
		if cjk != 0 && opts.Loose {
			return lbID
		}
	}
	return c
}

// Break is a line-break opportunity.
type Break struct {
	Pos       int  // byte offset: a line may break before s[Pos] (0 < Pos <= len(s))
	Mandatory bool // hard break (after BK/CR/LF/NL; CRLF kept together); always true at len(s)
	Hyphen    bool // the break follows a soft hyphen (U+00AD): render a hyphen if broken here
}

// BreakOpportunities returns the byte offsets of all soft and hard break
// opportunities of s with default options. len(s) is included when s != "".
func BreakOpportunities(s string) []int {
	bs := LineBreaks(s, LineBreakOptions{})
	out := make([]int, len(bs))
	for i, b := range bs {
		out[i] = b.Pos
	}
	return out
}

// LineBreaks returns the line-break opportunities of s in ascending order.
// The end of the text (len(s)) is always reported as a mandatory break
// unless s is empty, in which case the result is empty.
func LineBreaks(s string, opts LineBreakOptions) []Break {
	if s == "" {
		return nil
	}
	rs, offs := decode(s)
	n := len(rs)
	raw := make([]lbClass, n)
	flg := make([]uint16, n)
	cjk := cjkLang(opts.Lang)
	for i, r := range rs {
		p := lbProp(r)
		c := lbTailor(r, lbClass(p&0xFF), &opts, cjk)
		switch opts.WordBreak {
		case WordBreakBreakAll:
			switch c {
			case lbAL, lbHL, lbNU, lbAK, lbAS:
				c = lbID
			}
		case WordBreakKeepAll:
			switch c {
			case lbID, lbH2, lbH3, lbJL, lbJV, lbJT:
				c = lbAL
			}
		}
		raw[i] = c
		flg[i] = p &^ 0xFF
	}

	// LB9/LB10: attach combining marks and ZWJ to their base.
	eff := make([]lbClass, n)
	absorbed := make([]bool, n)
	for i := 0; i < n; i++ {
		c := raw[i]
		if c == lbCM || c == lbZWJ {
			if i > 0 {
				switch eff[i-1] {
				case lbBK, lbCR, lbLF, lbNL, lbSP, lbZW:
				default:
					absorbed[i] = true
					eff[i] = eff[i-1]
					flg[i] = flg[i-1]
					continue
				}
			}
			eff[i] = lbAL
			flg[i] = 0
			continue
		}
		eff[i] = c
	}

	// Units: the non-absorbed characters.
	units := make([]int32, 0, n)
	unitOf := make([]int32, n)
	for i := 0; i < n; i++ {
		if !absorbed[i] {
			units = append(units, int32(i))
		}
		unitOf[i] = int32(len(units) - 1)
	}
	nu := len(units)
	ucls := func(k int) lbClass { return eff[units[k]] }
	uflg := func(k int) uint16 { return flg[units[k]] }
	lnsp := make([]int32, nu) // last unit <= k that is not SP, or -1
	num := make([]bool, nu)   // NU (NU|SY|IS)* ending at k
	ri := make([]int32, nu)   // number of consecutive RI units ending at k
	for k := 0; k < nu; k++ {
		c := ucls(k)
		if c != lbSP {
			lnsp[k] = int32(k)
		} else if k > 0 {
			lnsp[k] = lnsp[k-1]
		} else {
			lnsp[k] = -1
		}
		switch c {
		case lbNU:
			num[k] = true
		case lbSY, lbIS:
			num[k] = k > 0 && num[k-1]
		}
		if c == lbRI {
			ri[k] = 1
			if k > 0 {
				ri[k] += ri[k-1]
			}
		}
	}
	akLike := func(k int) bool {
		c := ucls(k)
		return c == lbAK || c == lbAS || rs[units[k]] == 0x25CC
	}

	out := make([]Break, 0, n/4+1)
	for i := 1; i < n; i++ {
		if absorbed[i] {
			continue
		}
		k := int(unitOf[i])
		a, b := ucls(k-1), ucls(k)
		brk, mand := lbDecide(k, a, b, raw[i-1], ucls, uflg, lnsp, num, ri, akLike, nu)
		if !brk && opts.Loose && !opts.Strict && a == lbIN && b == lbIN {
			brk = true // CSS line-break: loose: breaks between inseparables
		}
		if brk {
			out = append(out, Break{Pos: offs[i], Mandatory: mand, Hyphen: rs[i-1] == 0xAD})
		}
	}
	out = append(out, Break{Pos: len(s), Mandatory: true, Hyphen: rs[n-1] == 0xAD})

	if opts.Anywhere {
		gbs := GraphemeBoundaries(s)
		merged := make([]Break, 0, len(gbs))
		j := 0
		for _, p := range gbs {
			if p == 0 {
				continue
			}
			for j < len(out) && out[j].Pos < p {
				merged = append(merged, out[j])
				j++
			}
			if j < len(out) && out[j].Pos == p {
				merged = append(merged, out[j])
				j++
				continue
			}
			merged = append(merged, Break{Pos: p})
		}
		merged = append(merged, out[j:]...)
		out = merged
	}
	return out
}

// lbDecide applies rules LB4–LB31 at the boundary before unit k.
func lbDecide(k int, a, b lbClass, rawPrev lbClass, ucls func(int) lbClass, uflg func(int) uint16,
	lnsp []int32, num []bool, ri []int32, akLike func(int) bool, nu int) (brk, mandatory bool) {
	// LB4, LB5
	switch a {
	case lbBK, lbLF, lbNL:
		return true, true
	case lbCR:
		if b == lbLF {
			return false, false
		}
		return true, true
	}
	// LB6, LB7
	switch b {
	case lbBK, lbCR, lbLF, lbNL, lbSP, lbZW:
		return false, false
	}
	// LB8: ZW SP* ÷
	prev := int(lnsp[k-1]) // last non-space unit before the boundary
	if prev >= 0 && ucls(prev) == lbZW {
		return true, false
	}
	// LB8a: ZWJ ×
	if rawPrev == lbZWJ {
		return false, false
	}
	// LB11
	if a == lbWJ || b == lbWJ {
		return false, false
	}
	// LB12, LB12a
	if a == lbGL {
		return false, false
	}
	if b == lbGL && a != lbSP && a != lbBA && a != lbHY {
		return false, false
	}
	// LB13 (tailored): × EX; [^NU] × (CL|CP|IS|SY)
	if b == lbEX {
		return false, false
	}
	// (LB15c, Unicode 16: SP ÷ IS NU, checked after LB14 below.)
	spISNU := a == lbSP && b == lbIS && k+1 < nu && ucls(k+1) == lbNU
	if (b == lbCL || b == lbCP || b == lbIS || b == lbSY) && a != lbNU && !spISNU {
		return false, false
	}
	pc := lbXX
	if prev >= 0 {
		pc = ucls(prev)
	}
	// LB14: OP SP* ×
	if pc == lbOP {
		return false, false
	}
	// LB15c: SP ÷ IS NU ("subtract .5")
	if spISNU {
		return true, false
	}
	// LB15a: (sot|BK|CR|LF|NL|OP|QU|GL|SP|ZW) QU_Pi SP* ×
	if pc == lbQU && uflg(prev)&lbfPi != 0 {
		if prev == 0 {
			return false, false
		}
		switch ucls(prev - 1) {
		case lbBK, lbCR, lbLF, lbNL, lbOP, lbQU, lbGL, lbSP, lbZW:
			return false, false
		}
	}
	// LB15b: × QU_Pf (SP|GL|WJ|CL|QU|CP|EX|IS|SY|BK|CR|LF|NL|ZW|eot)
	if b == lbQU && uflg(k)&lbfPf != 0 {
		if k+1 >= nu {
			return false, false
		}
		switch ucls(k + 1) {
		case lbSP, lbGL, lbWJ, lbCL, lbQU, lbCP, lbEX, lbIS, lbSY, lbBK, lbCR, lbLF, lbNL, lbZW:
			return false, false
		}
	}
	// LB16: (CL|CP) SP* × NS
	if b == lbNS && (pc == lbCL || pc == lbCP) {
		return false, false
	}
	// LB17: B2 SP* × B2
	if b == lbB2 && pc == lbB2 {
		return false, false
	}
	// LB18
	if a == lbSP {
		return true, false
	}
	// LB19
	if a == lbQU || b == lbQU {
		return false, false
	}
	// LB20
	if a == lbCB || b == lbCB {
		return true, false
	}
	// LB21
	if b == lbBA || b == lbHY || b == lbNS || a == lbBB {
		return false, false
	}
	// LB21a: HL (HY|BA) ×
	if (a == lbHY || a == lbBA) && k >= 2 && ucls(k-2) == lbHL {
		return false, false
	}
	// LB21b
	if a == lbSY && b == lbHL {
		return false, false
	}
	// LB22
	if b == lbIN {
		return false, false
	}
	// LB23
	if (a == lbAL || a == lbHL) && b == lbNU || a == lbNU && (b == lbAL || b == lbHL) {
		return false, false
	}
	// LB23a
	if a == lbPR && (b == lbID || b == lbEB || b == lbEM) || (a == lbID || a == lbEB || a == lbEM) && b == lbPO {
		return false, false
	}
	// LB24
	if (a == lbPR || a == lbPO) && (b == lbAL || b == lbHL) || (a == lbAL || a == lbHL) && (b == lbPR || b == lbPO) {
		return false, false
	}
	// LB25 (regex number tailoring; plus the Unicode 16 "IS? NU" forms:
	// PR × OP IS NU, IS × NU, as in ICU/Chromium: "doi:10.1016", "$(.5)")
	if a == lbPR || a == lbPO {
		if b == lbNU || (b == lbOP || b == lbHY) && k+1 < nu && (ucls(k+1) == lbNU ||
			ucls(k+1) == lbIS && k+2 < nu && ucls(k+2) == lbNU) {
			return false, false
		}
	}
	if (a == lbOP || a == lbHY || a == lbIS) && b == lbNU {
		return false, false
	}
	switch b {
	case lbNU, lbSY, lbIS, lbCL, lbCP:
		if num[k-1] {
			return false, false
		}
	case lbPO, lbPR:
		if num[k-1] || (a == lbCL || a == lbCP) && k >= 2 && num[k-2] {
			return false, false
		}
	}
	// LB26
	switch a {
	case lbJL:
		if b == lbJL || b == lbJV || b == lbH2 || b == lbH3 {
			return false, false
		}
	case lbJV, lbH2:
		if b == lbJV || b == lbJT {
			return false, false
		}
	case lbJT, lbH3:
		if b == lbJT {
			return false, false
		}
	}
	// LB27
	switch a {
	case lbJL, lbJV, lbJT, lbH2, lbH3:
		if b == lbPO {
			return false, false
		}
	}
	if a == lbPR {
		switch b {
		case lbJL, lbJV, lbJT, lbH2, lbH3:
			return false, false
		}
	}
	// LB28
	if (a == lbAL || a == lbHL) && (b == lbAL || b == lbHL) {
		return false, false
	}
	// LB28a
	if a == lbAP && akLike(k) {
		return false, false
	}
	if akLike(k-1) && (b == lbVF || b == lbVI) {
		return false, false
	}
	if a == lbVI && k >= 2 && akLike(k-2) && akLike(k) && ucls(k) != lbAS {
		return false, false
	}
	if akLike(k-1) && akLike(k) && k+1 < nu && ucls(k+1) == lbVF {
		return false, false
	}
	// LB29
	if a == lbIS && (b == lbAL || b == lbHL) {
		return false, false
	}
	// LB30
	if (a == lbAL || a == lbHL || a == lbNU) && b == lbOP && uflg(k)&lbfWide == 0 {
		return false, false
	}
	if a == lbCP && uflg(k-1)&lbfWide == 0 && (b == lbAL || b == lbHL || b == lbNU) {
		return false, false
	}
	// LB30a
	if a == lbRI && b == lbRI {
		return ri[k-1]%2 == 0, false
	}
	// LB30b
	if b == lbEM && (a == lbEB || uflg(k-1)&lbfEPCn != 0) {
		return false, false
	}
	return true, false
}
