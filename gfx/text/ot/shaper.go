// Derived from HarfBuzz, MIT; see THIRD_PARTY_NOTICES.md.

package ot

// shaperDef describes a script-specific shaper.
type shaperDef struct {
	name               string
	collect            func(m *mapBuilder, p *plan)
	override           func(m *mapBuilder, p *plan)
	dataCreate         func(f *Font, p *plan) any
	preprocess         func(sc *shapeCtx)
	setupMasks         func(sc *shapeCtx)
	postprocessGlyphs  func(sc *shapeCtx)
	decompose          func(sc *shapeCtx, r rune) []rune
	compose            func(sc *shapeCtx, a, b rune) rune
	mustDecomposeFn    func(r rune) bool
	normMode           int
	reorderMarks       bool
	zeroMarks          int
	fallbackPos        bool
	insertDottedCircle bool
}

func (s *shaperDef) mustDecompose(r rune) bool {
	if s.mustDecomposeFn == nil {
		return false
	}
	return s.mustDecomposeFn(r)
}

var defaultShaper = &shaperDef{
	name:         "default",
	normMode:     normComposed,
	reorderMarks: true,
	zeroMarks:    zeroMarksLate,
	fallbackPos:  true,
}

// selectShaper picks the shaper for a script (HarfBuzz's categorization).
func selectShaper(s Script, p *plan) *shaperDef {
	switch s {
	case "Arab", "Syrc", "Mong", "Nkoo", "Phag", "Mand", "Mani", "Hmnp", "Psal", "Adlm", "Sogd", "Chrs", "Ougr":
		if s == "Arab" || s == "Syrc" || p.foundScript[0] {
			return arabicShaper
		}
		return defaultShaper
	case "Thai", "Laoo":
		return thaiShaper
	case "Hang":
		return hangulShaper
	case "Hebr":
		return hebrewShaper
	case "Deva", "Beng", "Guru", "Gujr", "Orya", "Taml", "Telu", "Knda", "Mlym":
		// new-spec (dev2 …) and old-spec tags both use the Indic shaper
		return indicShaper
	case "Khmr":
		return khmerShaper
	case "Mymr":
		return myanmarShaper
	case "Sinh", "Tibt", "Bali", "Java", "Sund", "Bugi", "Buhd", "Hano", "Tagb", "Tglg", "Lana", "Tavt",
		"Cham", "Kali", "Lepc", "Limb", "Saur", "Bhks", "Brah", "Cakm", "Gran", "Khoj", "Kthi", "Mahj",
		"Modi", "Mtei", "Newa", "Rjng", "Shrd", "Sidd", "Sind", "Sylo", "Takr", "Tirh", "Batk", "Dogr",
		"Gonm", "Gong", "Maka", "Zanb", "Soyo", "Diak", "Kawi", "Nand", "Tale", "Talu":
		if p.foundScript[0] || p.foundScript[1] {
			return useShaper
		}
		return defaultShaper
	}
	return defaultShaper
}
