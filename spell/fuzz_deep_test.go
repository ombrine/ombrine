package spell

// Wall-clock limits are loose (loaded test hosts, -race); the time box
// itself is 40 ms plus one grace period.

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/internal/fuzzcheck"
)

// FuzzSpellStructured builds syntactically valid-looking .aff and .dic files
// from fuzz bytes, exercising affix cross-products, continuation flags,
// compounding, COMPOUNDRULE, CHECKCOMPOUNDPATTERN, REP, MAP, KEY, TRY, BREAK,
// ICONV/OCONV, AF aliases, ph: morphs, and special flags. It verifies no
// internal panic (errPanic), bounded Check/Suggest wall time, and suggestion
// invariants.
func FuzzSpellStructured(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{1, 0xFF, 0x80, 0x40, 0x20, 0x10, 0x08, 0x04, 0x02, 0x01, 0xAA, 0x55, 0x33, 0xCC})
	f.Add([]byte{2, 5, 10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120, 130, 140})
	f.Add([]byte{3, 7, 14, 21, 28, 35, 42, 49, 56, 63, 70, 77, 84, 91, 98, 105})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 || len(data) > 4096 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  500 * time.Millisecond,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			affBytes, dicBytes, words := buildStructuredSpell(data)
			lim := DefaultLimits
			lim.MaxWords = 20000
			lim.MaxAffixes = 10000
			lim.MaxTableLines = 8192

			d, err := LoadLimits(affBytes, dicBytes, lim)
			if errors.Is(err, errPanic) {
				t.Fatalf("LoadLimits recovered internal panic on structured input")
			}
			if err != nil {
				return
			}
			for _, w := range words {
				t0 := time.Now()
				_ = d.Check(w)
				if el := time.Since(t0); el > time.Second {
					t.Fatalf("Check(%q) took %v > 1s", w, el)
				}
				t1 := time.Now()
				sugs := d.Suggest(w, 5)
				if el := time.Since(t1); el > 600*time.Millisecond {
					t.Fatalf("Suggest(%q) took %v > 600ms (documented budget 40ms)", w, el)
				}
				checkSuggestInvariants(t, w, sugs, 5)
			}
		}, data)
	})
}

// FuzzSpellPathologicalSuggest specifically targets Suggest() time-boxing and
// Check() termination against adversarial REP, MAP, TRY, KEY, BREAK, ICONV,
// OCONV, affix cross-product, and compounding tables.
func FuzzSpellPathologicalSuggest(f *testing.F) {
	// mode 0: REP flood; mode 1: MAP explosion; mode 2: TRY huge; mode 3: KEY huge;
	// mode 4: compound + REP/affix; mode 5: BREAK flood; mode 6: ph: morph flood
	f.Add(uint8(0), uint16(300), "aaaaaabbbbbb", "a", "b")
	f.Add(uint8(1), uint16(200), "aaaaaaaaaaaa", "ab", "cd")
	f.Add(uint8(2), uint16(500), "xyzxyzxyz", "abc", "def")
	f.Add(uint8(3), uint16(500), "aaaaaaaa", "a", "b")
	f.Add(uint8(4), uint16(100), "abababababab", "ab", "ba")
	f.Add(uint8(5), uint16(100), "a-b-c-d-e-f-g", "-", "x")
	f.Add(uint8(6), uint16(300), "misspeledword", "e", "ee")

	f.Fuzz(func(t *testing.T, mode uint8, count uint16, word, tokA, tokB string) {
		if len(word) == 0 || len(word) > 80 || len(tokA) > 16 || len(tokB) > 16 {
			return
		}
		if !utf8.ValidString(word) || !utf8.ValidString(tokA) || !utf8.ValidString(tokB) {
			return
		}
		// Keep dictionary sizes well within DefaultLimits (MaxTableLines=65536, maxLineLen=65536)
		// so any >350ms Suggest or >250ms Check is a genuine time-box / complexity bug.
		n := int(count%8000) + 1
		tokA = sanitizeToken(tokA, "a")
		tokB = sanitizeToken(tokB, "b")

		var aff, dic strings.Builder
		aff.WriteString("SET UTF-8\n")
		dic.WriteString("50\n")

		switch mode % 7 {
		case 0: // REP table without timeUp check + empty-append cross-product affixes
			aff.WriteString("PFX P Y 32\n")
			for i := 0; i < 32; i++ {
				fmt.Fprintf(&aff, "PFX P %c 0 .\n", 'a'+byte(i%26))
			}
			aff.WriteString("SFX S Y 32\n")
			for i := 0; i < 32; i++ {
				fmt.Fprintf(&aff, "SFX S %c 0 .\n", 'a'+byte(i%26))
			}
			aff.WriteString("COMPOUNDFLAG C\nCOMPOUNDMIN 1\n")
			fmt.Fprintf(&aff, "REP %d\n", n)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&aff, "REP %s %s%d\n", tokA, tokB, i)
			}
			dic.WriteString("word/PSC\nfoo/PSC\nbar/PSC\n")
		case 1: // MAP table explosion
			fmt.Fprintf(&aff, "MAP %d\n", n)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&aff, "MAP (%s)(%s)%c\n", tokA, tokB, 'a'+byte(i%26))
			}
			dic.WriteString("hello\nworld\n" + tokA + tokB + "\n")
		case 2: // Huge TRY alphabet (up to ~24 KiB, well under 64 KiB maxLineLen)
			aff.WriteString("TRY ")
			for i := 0; i < n; i++ {
				aff.WriteByte('a' + byte(i%26))
				aff.WriteRune(rune(0x0100 + (i % 200)))
			}
			aff.WriteByte('\n')
			aff.WriteString("PFX P Y 32\n")
			for i := 0; i < 32; i++ {
				fmt.Fprintf(&aff, "PFX P %c 0 .\n", 'a'+byte(i%26))
			}
			aff.WriteString("SFX S Y 32\n")
			for i := 0; i < 32; i++ {
				fmt.Fprintf(&aff, "SFX S %c 0 .\n", 'a'+byte(i%26))
			}
			aff.WriteString("COMPOUNDFLAG C\nCOMPOUNDMIN 1\n")
			dic.WriteString("hello/PSC\nworld/PSC\n" + tokA + "/PSC\n")
		case 3: // Huge KEY row with repeated chars
			aff.WriteString("KEY ")
			for i := 0; i < n; i++ {
				aff.WriteString(tokA)
				aff.WriteString(tokB)
			}
			aff.WriteByte('\n')
			dic.WriteString("hello\n" + tokA + "\n")
		case 4: // Compound + CHECKCOMPOUNDREP + COMPOUNDRULE
			aff.WriteString("COMPOUNDFLAG C\nCOMPOUNDMIN 1\nCHECKCOMPOUNDREP\nCHECKCOMPOUNDTRIPLE\nSIMPLIFIEDTRIPLE\n")
			aff.WriteString("COMPOUNDRULE 2\nCOMPOUNDRULE (C)*(C)?(C)*\nCOMPOUNDRULE C*C*C\n")
			fmt.Fprintf(&aff, "REP %d\n", min(n, 400))
			for i := 0; i < min(n, 400); i++ {
				fmt.Fprintf(&aff, "REP %s %s\n", tokA, tokB)
			}
			dic.WriteString(tokA + "/C\n" + tokB + "/C\n" + tokA + tokB + "/C\n")
		case 5: // BREAK + ICONV + OCONV
			fmt.Fprintf(&aff, "BREAK %d\n", min(n, 300))
			for i := 0; i < min(n, 300); i++ {
				fmt.Fprintf(&aff, "BREAK %s\n", tokA)
			}
			fmt.Fprintf(&aff, "ICONV %d\n", min(n, 300))
			for i := 0; i < min(n, 300); i++ {
				fmt.Fprintf(&aff, "ICONV %s %s%s\n", tokA, tokB, tokB)
			}
			dic.WriteString("hello\n" + tokB + "\n")
		case 6: // ph: phonetic morphs creating huge REP table
			for i := 0; i < n; i++ {
				fmt.Fprintf(&dic, "w%d ph:%s->%s%d ph:%s*\n", i, tokA, tokB, i, tokA)
			}
		}

		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  500 * time.Millisecond,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			d, err := Load([]byte(aff.String()), []byte(dic.String()))
			if errors.Is(err, errPanic) {
				t.Fatalf("Load recovered internal panic")
			}
			if err != nil {
				return
			}
			t0 := time.Now()
			_ = d.Check(word)
			if el := time.Since(t0); el > time.Second {
				t.Fatalf("mode %d: Check(%q) took %v > 1s", mode%7, word, el)
			}
			t1 := time.Now()
			sugs := d.Suggest(word, 5)
			if el := time.Since(t1); el > 600*time.Millisecond {
				t.Fatalf("mode %d (n=%d): Suggest(%q) took %v > 600ms (budget 40ms)", mode%7, n, word, el)
			}
			checkSuggestInvariants(t, word, sugs, 5)
		}, mode, count, word, tokA, tokB)
	})
}

func sanitizeToken(s, def string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 0x20 && r != '/' && r != '\t' && r != '\n' && r != '\r' && r != '#' && r != '(' && r != ')' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return def
	}
	return b.String()
}

func checkSuggestInvariants(t *testing.T, word string, sugs []string, maxN int) {
	t.Helper()
	if len(sugs) > maxN {
		t.Fatalf("Suggest(%q, %d) returned %d > max", word, maxN, len(sugs))
	}
	seen := make(map[string]bool, len(sugs))
	for _, sg := range sugs {
		if sg == "" {
			t.Fatalf("Suggest(%q) returned empty suggestion", word)
		}
		if !utf8.ValidString(sg) {
			t.Fatalf("Suggest(%q) returned invalid UTF-8 %q", word, sg)
		}
		if seen[sg] {
			t.Fatalf("Suggest(%q) returned duplicate suggestion %q", word, sg)
		}
		seen[sg] = true
	}
}

type byteCursor struct {
	b []byte
	i int
}

func (c *byteCursor) next() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[c.i%len(c.b)]
	c.i++
	return v
}

func (c *byteCursor) word(maxLen int) string {
	alphabet := "abceiorsunmt-'.éßİ"
	rs := []rune(alphabet)
	n := int(c.next())%maxLen + 1
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteRune(rs[int(c.next())%len(rs)])
	}
	return sb.String()
}

func buildStructuredSpell(data []byte) (affBytes, dicBytes []byte, words []string) {
	c := &byteCursor{b: data}
	var aff, dic strings.Builder

	// Flag mode
	flagModes := []string{"", "FLAG long\n", "FLAG num\n", "FLAG UTF-8\n"}
	fm := int(c.next()) % len(flagModes)
	aff.WriteString("SET UTF-8\n")
	aff.WriteString(flagModes[fm])

	mkFlag := func(idx int) string {
		switch fm {
		case 1: // long
			return fmt.Sprintf("%c%c", 'A'+byte(idx%26), 'a'+byte((idx/26)%26))
		case 2: // num
			return fmt.Sprintf("%d", (idx%50)+1)
		default:
			return string(rune('A' + (idx % 26)))
		}
	}
	joinFlags := func(fs []string) string {
		if fm == 2 {
			return strings.Join(fs, ",")
		}
		return strings.Join(fs, "")
	}

	opts := c.next()
	if opts&1 != 0 {
		aff.WriteString("KEEPCASE " + mkFlag(0) + "\n")
	}
	if opts&2 != 0 {
		aff.WriteString("FORBIDDENWORD " + mkFlag(1) + "\n")
	}
	if opts&4 != 0 {
		aff.WriteString("NOSUGGEST " + mkFlag(2) + "\n")
	}
	if opts&8 != 0 {
		aff.WriteString("NEEDAFFIX " + mkFlag(3) + "\n")
	}
	if opts&16 != 0 {
		aff.WriteString("ONLYINCOMPOUND " + mkFlag(4) + "\n")
	}
	if opts&32 != 0 {
		aff.WriteString("CIRCUMFIX " + mkFlag(5) + "\n")
	}
	if opts&64 != 0 {
		aff.WriteString("CHECKSHARPS\nFULLSTRIP\n")
	}
	if opts&128 != 0 {
		aff.WriteString("LANG tr_TR\n")
	}

	opts2 := c.next()
	if opts2&1 != 0 {
		aff.WriteString("COMPOUNDFLAG " + mkFlag(6) + "\n")
		aff.WriteString("COMPOUNDBEGIN " + mkFlag(7) + "\n")
		aff.WriteString("COMPOUNDMIDDLE " + mkFlag(8) + "\n")
		aff.WriteString("COMPOUNDEND " + mkFlag(9) + "\n")
		aff.WriteString("COMPOUNDPERMITFLAG " + mkFlag(10) + "\n")
		aff.WriteString("COMPOUNDFORBIDFLAG " + mkFlag(11) + "\n")
		fmt.Fprintf(&aff, "COMPOUNDMIN %d\n", int(c.next()%4)+1)
	}
	if opts2&2 != 0 {
		aff.WriteString("CHECKCOMPOUNDDUP\nCHECKCOMPOUNDREP\nCHECKCOMPOUNDTRIPLE\nSIMPLIFIEDTRIPLE\nCHECKCOMPOUNDCASE\nCOMPOUNDMORESUFFIXES\n")
	}
	if opts2&4 != 0 {
		f1, f2 := mkFlag(6), mkFlag(7)
		if fm == 1 || fm == 2 {
			fmt.Fprintf(&aff, "COMPOUNDRULE 1\nCOMPOUNDRULE (%s)*(%s)?\n", f1, f2)
		} else {
			fmt.Fprintf(&aff, "COMPOUNDRULE 1\nCOMPOUNDRULE %s*%s?\n", f1, f2)
		}
	}
	if opts2&8 != 0 {
		aff.WriteString("CHECKCOMPOUNDPATTERN 1\nCHECKCOMPOUNDPATTERN a b\n")
	}
	if opts2&16 != 0 {
		aff.WriteString("TRY " + c.word(12) + "\n")
		aff.WriteString("KEY " + c.word(6) + "|" + c.word(6) + "\n")
	}
	if opts2&32 != 0 {
		aff.WriteString("AF 2\nAF " + joinFlags([]string{mkFlag(6), mkFlag(12)}) + "\nAF " + joinFlags([]string{mkFlag(13), mkFlag(14)}) + "\n")
	}

	// REP / MAP / ICONV / OCONV / BREAK
	nRep := int(c.next()) % 8
	if nRep > 0 {
		fmt.Fprintf(&aff, "REP %d\n", nRep)
		for i := 0; i < nRep; i++ {
			fmt.Fprintf(&aff, "REP %s %s\n", c.word(4), c.word(4))
		}
	}
	nMap := int(c.next()) % 5
	if nMap > 0 {
		fmt.Fprintf(&aff, "MAP %d\n", nMap)
		for i := 0; i < nMap; i++ {
			fmt.Fprintf(&aff, "MAP (%s)%s\n", c.word(2), c.word(3))
		}
	}
	if c.next()&1 != 0 {
		aff.WriteString("ICONV 1\nICONV " + c.word(2) + " " + c.word(2) + "\n")
		aff.WriteString("OCONV 1\nOCONV " + c.word(2) + " " + c.word(2) + "\n")
	}
	if c.next()&1 != 0 {
		aff.WriteString("BREAK 2\nBREAK -\nBREAK ^-\n")
	}

	// PFX / SFX with continuation flags and conditions
	nPfx := int(c.next()) % 6
	if nPfx > 0 {
		fl := mkFlag(12)
		cross := "Y"
		if c.next()&1 == 0 {
			cross = "N"
		}
		fmt.Fprintf(&aff, "PFX %s %s %d\n", fl, cross, nPfx)
		for i := 0; i < nPfx; i++ {
			strip := "0"
			if c.next()&1 != 0 {
				strip = c.word(2)
			}
			app := c.word(3)
			if c.next()&1 != 0 {
				app += "/" + joinFlags([]string{mkFlag(13), mkFlag(int(c.next()) % 12)})
			}
			cond := "."
			switch c.next() % 4 {
			case 1:
				cond = "[aeiou]"
			case 2:
				cond = "[^aeiou]"
			case 3:
				cond = "[" + c.word(3)
			}
			fmt.Fprintf(&aff, "PFX %s %s %s %s\n", fl, strip, app, cond)
		}
	}
	nSfx := int(c.next()) % 8
	if nSfx > 0 {
		fl := mkFlag(13)
		fmt.Fprintf(&aff, "SFX %s Y %d\n", fl, nSfx)
		for i := 0; i < nSfx; i++ {
			strip := "0"
			if c.next()&1 != 0 {
				strip = c.word(2)
			}
			app := c.word(3)
			if c.next()&1 != 0 {
				app += "/" + joinFlags([]string{mkFlag(14), mkFlag(int(c.next()) % 12)})
			}
			cond := "."
			if c.next()&1 != 0 {
				cond = "[^y]"
			}
			fmt.Fprintf(&aff, "SFX %s %s %s %s\n", fl, strip, app, cond)
		}
		fl2 := mkFlag(14)
		fmt.Fprintf(&aff, "SFX %s Y 2\nSFX %s 0 s .\nSFX %s 0 ed .\n", fl2, fl2, fl2)
	}

	// Dictionary words
	nWords := int(c.next())%20 + 2
	fmt.Fprintf(&dic, "%d\n", nWords)
	for i := 0; i < nWords; i++ {
		w := c.word(8)
		var fs []string
		nf := int(c.next()) % 5
		for j := 0; j < nf; j++ {
			fs = append(fs, mkFlag(int(c.next())%15))
		}
		dic.WriteString(w)
		if len(fs) > 0 {
			dic.WriteByte('/')
			if opts2&32 != 0 && c.next()&1 != 0 {
				dic.WriteString("1")
			} else {
				dic.WriteString(joinFlags(fs))
			}
		}
		if c.next()%4 == 0 {
			fmt.Fprintf(&dic, "\tph:%s", c.word(5))
		}
		dic.WriteByte('\n')
	}

	// Query words (including upper/mixed/compound-like/dotted)
	for i := 0; i < 4; i++ {
		w := c.word(12)
		switch i {
		case 1:
			w = strings.ToUpper(w)
		case 2:
			w = w + c.word(6)
		case 3:
			w = w + "."
		}
		words = append(words, w)
	}
	return []byte(aff.String()), []byte(dic.String()), words
}
