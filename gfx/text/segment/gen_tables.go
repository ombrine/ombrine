//go:build ignore

// gen_tables generates tables.go from a local Unicode Character Database.
//
//	go run gen_tables.go -ucd /usr/share/unicode
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const maxRune = 0x110000

var ucd = flag.String("ucd", "/usr/share/unicode", "UCD directory")

type rec struct {
	lo, hi  int
	fields  []string
	missing bool
}

func parse(name string) []rec {
	f, err := os.Open(filepath.Join(*ucd, name))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	var out []rec
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		missing := false
		if strings.HasPrefix(line, "# @missing:") {
			line = strings.TrimPrefix(line, "# @missing:")
			missing = true
		} else if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ";")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		r := parts[0]
		lo, hi := r, r
		if i := strings.Index(r, ".."); i >= 0 {
			lo, hi = r[:i], r[i+2:]
		}
		l, err1 := strconv.ParseUint(lo, 16, 32)
		h, err2 := strconv.ParseUint(hi, 16, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, rec{int(l), int(h), parts[1:], missing})
	}
	return out
}

func fill(arr []uint16, recs []rec, val func(r rec) (uint16, bool)) {
	// @missing first, in file order; then explicit.
	for pass := 0; pass < 2; pass++ {
		for _, r := range recs {
			if r.missing != (pass == 0) {
				continue
			}
			v, ok := val(r)
			if !ok {
				continue
			}
			for c := r.lo; c <= r.hi && c < maxRune; c++ {
				arr[c] = v
			}
		}
	}
}

type rng struct {
	lo, hi int
	v      uint16
}

func compress(arr []uint16, def uint16) []rng {
	var out []rng
	for c := 0; c < maxRune; {
		v := arr[c]
		e := c
		for e+1 < maxRune && arr[e+1] == v {
			e++
		}
		if v != def {
			out = append(out, rng{c, e, v})
		}
		c = e + 1
	}
	return out
}

func emit(w *bytes.Buffer, name, typ string, rs []rng) {
	fmt.Fprintf(w, "var %s = [...]%s{\n", name, typ)
	for i, r := range rs {
		fmt.Fprintf(w, "{0x%X,0x%X,%d},", r.lo, r.hi, r.v)
		if i%4 == 3 {
			w.WriteByte('\n')
		}
	}
	fmt.Fprintf(w, "\n}\n\n")
}

func main() {
	flag.Parse()
	gc := make([]string, maxRune)
	for i := range gc {
		gc[i] = "Cn"
	}
	for _, r := range parse("extracted/DerivedGeneralCategory.txt") {
		if r.missing {
			continue
		}
		for c := r.lo; c <= r.hi; c++ {
			gc[c] = r.fields[0]
		}
	}
	extPict := make([]bool, maxRune)
	for _, r := range parse("emoji/emoji-data.txt") {
		if !r.missing && r.fields[0] == "Extended_Pictographic" {
			for c := r.lo; c <= r.hi; c++ {
				extPict[c] = true
			}
		}
	}
	eaw := make([]string, maxRune)
	for _, r := range parse("EastAsianWidth.txt") {
		for c := r.lo; c <= r.hi && c < maxRune; c++ {
			eaw[c] = r.fields[0]
		}
	}

	// ---- line break ----
	lbNames := []string{"XX", "BK", "CR", "LF", "NL", "SP", "ZW", "WJ", "GL", "CM", "ZWJ", "BA", "BB", "B2", "HY", "CB",
		"CL", "CP", "EX", "IN", "NS", "OP", "QU", "IS", "NU", "PO", "PR", "SY", "AL", "HL", "ID", "EB", "EM",
		"H2", "H3", "JL", "JV", "JT", "RI", "CJ", "AK", "AP", "AS", "VF", "VI"}
	lbIdx := map[string]uint16{}
	for i, n := range lbNames {
		lbIdx[n] = uint16(i)
	}
	lbRaw := make([]string, maxRune)
	for _, r := range parse("LineBreak.txt") {
		for c := r.lo; c <= r.hi && c < maxRune; c++ {
			lbRaw[c] = r.fields[0]
		}
	}
	lb := make([]uint16, maxRune)
	const (
		fWide = 1 << 8
		fPi   = 1 << 9
		fPf   = 1 << 10
		fEPCn = 1 << 11
	)
	for c := 0; c < maxRune; c++ {
		n := lbRaw[c]
		switch n {
		case "AI", "SG", "XX", "":
			n = "AL"
		case "SA":
			if gc[c] == "Mn" || gc[c] == "Mc" {
				n = "CM"
			} else {
				n = "AL"
			}
		}
		v, ok := lbIdx[n]
		if !ok {
			log.Fatalf("unknown lb class %q", n)
		}
		if (n == "OP" || n == "CP") && (eaw[c] == "F" || eaw[c] == "W" || eaw[c] == "H") {
			v |= fWide
		}
		if n == "QU" && gc[c] == "Pi" {
			v |= fPi
		}
		if n == "QU" && gc[c] == "Pf" {
			v |= fPf
		}
		if extPict[c] && gc[c] == "Cn" {
			v |= fEPCn
		}
		lb[c] = v
	}

	// ---- grapheme ----
	gbNames := []string{"Other", "CR", "LF", "Control", "Extend", "ZWJ", "Regional_Indicator", "Prepend", "SpacingMark", "L", "V", "T", "LV", "LVT"}
	gbIdx := map[string]uint16{}
	for i, n := range gbNames {
		gbIdx[n] = uint16(i)
	}
	gb := make([]uint16, maxRune)
	fill(gb, parse("auxiliary/GraphemeBreakProperty.txt"), func(r rec) (uint16, bool) {
		v, ok := gbIdx[r.fields[0]]
		if !ok {
			log.Fatalf("gb %q", r.fields[0])
		}
		return v, true
	})
	for _, r := range parse("DerivedCoreProperties.txt") {
		if r.missing || len(r.fields) < 2 || r.fields[0] != "InCB" {
			continue
		}
		var f uint16
		switch r.fields[1] {
		case "Linker":
			f = 1 << 5
		case "Consonant":
			f = 2 << 5
		case "Extend":
			f = 3 << 5
		}
		for c := r.lo; c <= r.hi; c++ {
			gb[c] |= f
		}
	}
	for c := 0; c < maxRune; c++ {
		if extPict[c] {
			gb[c] |= 1 << 4
		}
	}

	// ---- word ----
	wbNames := []string{"Other", "CR", "LF", "Newline", "Extend", "ZWJ", "Regional_Indicator", "Format", "Katakana", "Hebrew_Letter", "ALetter", "Single_Quote", "Double_Quote", "MidNumLet", "MidLetter", "MidNum", "Numeric", "ExtendNumLet", "WSegSpace"}
	wbIdx := map[string]uint16{}
	for i, n := range wbNames {
		wbIdx[n] = uint16(i)
	}
	wb := make([]uint16, maxRune)
	fill(wb, parse("auxiliary/WordBreakProperty.txt"), func(r rec) (uint16, bool) {
		v, ok := wbIdx[r.fields[0]]
		if !ok {
			log.Fatalf("wb %q", r.fields[0])
		}
		return v, true
	})
	for c := 0; c < maxRune; c++ {
		if extPict[c] {
			wb[c] |= 1 << 5
		}
	}

	// ---- bidi ----
	bcNames := []string{"L", "R", "AL", "EN", "ES", "ET", "AN", "CS", "NSM", "BN", "B", "S", "WS", "ON", "LRE", "LRO", "RLE", "RLO", "PDF", "LRI", "RLI", "FSI", "PDI"}
	long := map[string]string{"Left_To_Right": "L", "Right_To_Left": "R", "Arabic_Letter": "AL", "European_Terminator": "ET",
		"European_Number": "EN", "Boundary_Neutral": "BN"}
	bcIdx := map[string]uint16{}
	for i, n := range bcNames {
		bcIdx[n] = uint16(i)
	}
	bc := make([]uint16, maxRune)
	fill(bc, parse("extracted/DerivedBidiClass.txt"), func(r rec) (uint16, bool) {
		n := r.fields[0]
		if l, ok := long[n]; ok {
			n = l
		}
		v, ok := bcIdx[n]
		if !ok {
			log.Fatalf("bc %q", n)
		}
		return v, true
	})

	var w bytes.Buffer
	w.WriteString("// Code generated by gen_tables.go from the Unicode Character Database 15.1; DO NOT EDIT.\n// Unicode data: Unicode-3.0 licence; see THIRD_PARTY_NOTICES.md.\n\npackage segment\n\n")
	emit(&w, "lbTable", "rng16", compress(lb, lbIdx["AL"]))
	emit(&w, "gbTable", "rng16", compress(gb, 0))
	emit(&w, "wbTable", "rng16", compress(wb, 0))
	emit(&w, "bidiTable", "rng16", compress(bc, 0))

	// brackets
	type br struct {
		r, pair int
		open    bool
	}
	var brs []br
	for _, r := range parse("BidiBrackets.txt") {
		p, _ := strconv.ParseUint(r.fields[0], 16, 32)
		brs = append(brs, br{r.lo, int(p), r.fields[1] == "o"})
	}
	sort.Slice(brs, func(i, j int) bool { return brs[i].r < brs[j].r })
	w.WriteString("var bracketTable = [...]bracket{\n")
	for _, b := range brs {
		fmt.Fprintf(&w, "{0x%X,0x%X,%v},\n", b.r, b.pair, b.open)
	}
	w.WriteString("}\n\n")
	type mp struct{ a, b int }
	var mps []mp
	for _, r := range parse("BidiMirroring.txt") {
		p, _ := strconv.ParseUint(r.fields[0], 16, 32)
		mps = append(mps, mp{r.lo, int(p)})
	}
	sort.Slice(mps, func(i, j int) bool { return mps[i].a < mps[j].a })
	w.WriteString("var mirrorTable = [...][2]rune{\n")
	for i, m := range mps {
		fmt.Fprintf(&w, "{0x%X,0x%X},", m.a, m.b)
		if i%6 == 5 {
			w.WriteByte('\n')
		}
	}
	w.WriteString("\n}\n")
	src, err := format.Source(w.Bytes())
	if err != nil {
		os.WriteFile("tables.go", w.Bytes(), 0o644)
		log.Fatal(err)
	}
	if err := os.WriteFile("tables.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}
