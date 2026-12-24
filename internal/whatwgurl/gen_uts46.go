//go:build ignore

// gen_uts46 generates uts46_tables.go, the UTS #46 (IDNA Compatibility
// Processing) data used by uts46.go, from Unicode Character Database
// files in a local directory. Nothing is downloaded: fetch the files once
// (dev-time only) and point -data at them:
//
//	IdnaMappingTable.txt          https://www.unicode.org/Public/18.0.0/idna/IdnaMappingTable.txt
//	                              (also https://www.unicode.org/Public/idna/latest/)
//	UnicodeData.txt               https://www.unicode.org/Public/18.0.0/ucd/UnicodeData.txt
//	DerivedNormalizationProps.txt https://www.unicode.org/Public/18.0.0/ucd/DerivedNormalizationProps.txt
//	DerivedJoiningType.txt        https://www.unicode.org/Public/18.0.0/ucd/extracted/DerivedJoiningType.txt
//
// Usage (from internal/whatwgurl):
//
//	go run gen_uts46.go -data DIR [-o uts46_tables.go]
//
// The generated table is a sorted list of code point ranges; each range
// carries one 32-bit info word (see uts46.go for the layout): the IDNA
// status for the URL Standard's parameters (deviation counts as valid,
// since Transitional_Processing=false), the mapping for mapped code
// points, and for valid code points the properties the validity criteria
// and NFC need: Bidi_Class, Joining_Type, General_Category=Mark,
// Canonical_Combining_Class, NFC_Quick_Check=Maybe and "has a canonical
// decomposition". Canonical compositions are a separate table of
// (first, second, composite) triples, which also serves decomposition:
// the generator verifies that every valid code point's full canonical
// decomposition is reachable through those triples (plus Hangul), so no
// separate decomposition table is needed. Properties are stored only
// for code points with status valid: any other code point in a label
// makes the label invalid regardless of its properties, and the generator
// checks that NFC never needs them (mapping outputs and decompositions of
// valid code points are valid, and no disallowed code point takes part in
// a composition).
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"flag"
	"fmt"
	"go/format"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxCP = 0x110000

// Status values (info bits 0-1).
const (
	stValid = iota
	stMapped
	stIgnored
	stDisallowed
)

// Bidi classes as encoded in the table (4 bits).
var bidiCodes = map[string]uint32{
	"L": 0, "R": 1, "AL": 2, "AN": 3, "EN": 4, "ES": 5, "CS": 6, "ET": 7,
	"ON": 8, "BN": 9, "NSM": 10,
	// everything else (B, S, WS, LRE, LRO, RLE, RLO, PDF, LRI, RLI, FSI, PDI)
}

const bidiOther = 11

// Joining types (3 bits): U(and C)=0, L=1, R=2, D=3, T=4.
var jtCodes = map[string]uint32{"U": 0, "C": 0, "L": 1, "R": 2, "D": 3, "T": 4}

var (
	dataDir = flag.String("data", "", "directory holding the Unicode data files")
	outFile = flag.String("o", "uts46_tables.go", "output file")
)

type cpData struct {
	assigned bool
	gc       string
	ccc      uint8
	bidi     string
	decomp   []rune // canonical decomposition mapping (one level)
}

var (
	ucd      [maxCP]cpData
	status   [maxCP]uint8
	mapping  [maxCP][]rune
	jt       [maxCP]string
	fce      [maxCP]bool // Full_Composition_Exclusion
	nfcQC    [maxCP]byte // 'Y', 'N', 'M'
	version  string
	versions = map[string]string{}
)

func open(name string) *bufio.Scanner {
	f, err := os.Open(filepath.Join(*dataDir, name))
	if err != nil {
		log.Fatal(err)
	}
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 1<<20)
	return s
}

// fields splits a data line (comment removed) on ';', trimming spaces.
func fields(line string) []string {
	if i := strings.IndexByte(line, '#'); i >= 0 {
		line = line[:i]
	}
	if strings.TrimSpace(line) == "" {
		return nil
	}
	f := strings.Split(line, ";")
	for i := range f {
		f[i] = strings.TrimSpace(f[i])
	}
	return f
}

func hex(s string) rune {
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil || v >= maxCP {
		log.Fatalf("bad code point %q", s)
	}
	return rune(v)
}

func cpRange(s string) (rune, rune) {
	if a, b, ok := strings.Cut(s, ".."); ok {
		return hex(a), hex(b)
	}
	c := hex(s)
	return c, c
}

func cps(s string) []rune {
	var r []rune
	for _, f := range strings.Fields(s) {
		r = append(r, hex(f))
	}
	return r
}

// headerVersion records the version from a "# Name-18.0.0.txt" first line
// or a "# Version: 18.0.0" line.
func headerVersion(name, line string) {
	if v, ok := strings.CutPrefix(line, "# Version: "); ok {
		versions[name] = strings.TrimSpace(v)
	}
	base := strings.TrimSuffix(name, ".txt") + "-"
	if v, ok := strings.CutPrefix(line, "# "+base); ok {
		versions[name] = strings.TrimSuffix(strings.TrimSpace(v), ".txt")
	}
}

func readIDNA() {
	s := open("IdnaMappingTable.txt")
	seen := make([]bool, maxCP)
	for s.Scan() {
		line := s.Text()
		headerVersion("IdnaMappingTable.txt", line)
		f := fields(line)
		if f == nil {
			continue
		}
		lo, hi := cpRange(f[0])
		var st uint8
		var m []rune
		switch f[1] {
		case "valid", "deviation":
			// Nontransitional processing: deviations stay and are valid.
			st = stValid
		case "mapped":
			st = stMapped
			m = cps(f[2])
			if len(m) == 0 {
				log.Fatalf("mapped without mapping: %s", line)
			}
		case "ignored":
			st = stIgnored
		case "disallowed":
			st = stDisallowed
		default:
			// disallowed_STD3_* no longer exist since Unicode 16; the
			// table's encoding has no room for them.
			log.Fatalf("unexpected status %q", f[1])
		}
		for c := lo; c <= hi; c++ {
			if seen[c] {
				log.Fatalf("duplicate %U", c)
			}
			seen[c] = true
			status[c] = st
			mapping[c] = m
		}
	}
	for c, ok := range seen {
		if !ok {
			log.Fatalf("IdnaMappingTable misses %U", c)
		}
	}
	version = versions["IdnaMappingTable.txt"]
	if version == "" {
		log.Fatal("IdnaMappingTable.txt: no version line")
	}
}

func readUnicodeData() {
	s := open("UnicodeData.txt")
	var first rune = -1
	for s.Scan() {
		f := strings.Split(s.Text(), ";")
		if len(f) < 15 {
			continue
		}
		c := hex(f[0])
		ccc, err := strconv.Atoi(f[3])
		if err != nil {
			log.Fatal(err)
		}
		d := cpData{assigned: true, gc: f[2], ccc: uint8(ccc), bidi: f[4]}
		if f[5] != "" && !strings.HasPrefix(f[5], "<") {
			d.decomp = cps(f[5])
		}
		switch {
		case strings.HasSuffix(f[1], ", First>"):
			first = c
			continue
		case strings.HasSuffix(f[1], ", Last>"):
			if first < 0 || d.decomp != nil {
				log.Fatalf("bad range at %U", c)
			}
			for x := first; x <= c; x++ {
				ucd[x] = d
			}
			first = -1
			continue
		}
		ucd[c] = d
	}
}

func readJoiningType() {
	s := open("DerivedJoiningType.txt")
	for c := range jt {
		jt[c] = "U"
	}
	for s.Scan() {
		line := s.Text()
		headerVersion("DerivedJoiningType.txt", line)
		f := fields(line)
		if f == nil {
			continue
		}
		if _, ok := jtCodes[f[1]]; !ok {
			log.Fatalf("unknown joining type %q", f[1])
		}
		lo, hi := cpRange(f[0])
		for c := lo; c <= hi; c++ {
			jt[c] = f[1]
		}
	}
}

func readNormProps() {
	s := open("DerivedNormalizationProps.txt")
	for c := range nfcQC {
		nfcQC[c] = 'Y'
	}
	for s.Scan() {
		line := s.Text()
		headerVersion("DerivedNormalizationProps.txt", line)
		f := fields(line)
		if f == nil {
			continue
		}
		lo, hi := cpRange(f[0])
		switch {
		case f[1] == "Full_Composition_Exclusion":
			for c := lo; c <= hi; c++ {
				fce[c] = true
			}
		case f[1] == "NFC_QC" && len(f) > 2:
			for c := lo; c <= hi; c++ {
				nfcQC[c] = f[2][0]
			}
		}
	}
}

// Hangul constants.
const (
	sBase, lBase, vBase, tBase = 0xAC00, 0x1100, 0x1161, 0x11A7
	lCount, vCount, tCount     = 19, 21, 28
	sCount                     = lCount * vCount * tCount
)

func fullDecompUCD(c rune, out []rune) []rune {
	if c >= sBase && c < sBase+sCount {
		i := c - sBase
		out = append(out, lBase+i/(vCount*tCount), vBase+i%(vCount*tCount)/tCount)
		if t := i % tCount; t != 0 {
			out = append(out, tBase+t)
		}
		return out
	}
	if d := ucd[c].decomp; d != nil {
		for _, x := range d {
			out = fullDecompUCD(x, out)
		}
		return out
	}
	return append(out, c)
}

type triple struct{ a, b, c rune }

func main() {
	log.SetFlags(0)
	flag.Parse()
	if *dataDir == "" {
		log.Fatal("usage: go run gen_uts46.go -data DIR [-o file]")
	}
	readIDNA()
	readUnicodeData()
	readJoiningType()
	readNormProps()
	for name, v := range versions {
		if v != version {
			log.Fatalf("%s is version %s, IdnaMappingTable.txt is %s", name, v, version)
		}
	}
	for _, n := range []string{"DerivedJoiningType.txt", "DerivedNormalizationProps.txt"} {
		if versions[n] == "" {
			log.Fatalf("%s: no version header", n)
		}
	}

	// Canonical composition pairs (primary composites).
	var triples []triple
	comp := map[[2]rune]rune{}
	second := make([]bool, maxCP)
	for c := rune(0); c < maxCP; c++ {
		d := ucd[c].decomp
		if len(d) == 2 && !fce[c] {
			triples = append(triples, triple{d[0], d[1], c})
			comp[[2]rune{d[0], d[1]}] = c
			second[d[1]] = true
		}
	}
	byComposite := map[rune]triple{}
	for _, t := range triples {
		byComposite[t.c] = t
	}
	var fullDecompTriples func(c rune, out []rune) []rune
	fullDecompTriples = func(c rune, out []rune) []rune {
		if c >= sBase && c < sBase+sCount {
			return fullDecompUCD(c, out)
		}
		if t, ok := byComposite[c]; ok {
			out = fullDecompTriples(t.a, out)
			return append(out, t.b)
		}
		return append(out, c)
	}
	isHangulVT := func(c rune) bool {
		return c >= vBase && c < vBase+vCount || c > tBase && c < tBase+tCount
	}

	// Checks that justify the table design (see uts46.go).
	nValid := 0
	for c := rune(0); c < maxCP; c++ {
		switch status[c] {
		case stMapped:
			for _, x := range mapping[c] {
				if status[x] != stValid {
					log.Fatalf("mapping of %U contains non-valid %U", c, x)
				}
			}
		case stValid:
			nValid++
			if !ucd[c].assigned {
				log.Fatalf("valid %U is unassigned", c)
			}
			if nfcQC[c] == 'N' {
				log.Fatalf("valid %U has NFC_QC=No", c)
			}
			if !slices.Equal(fullDecompUCD(c, nil), fullDecompTriples(c, nil)) {
				log.Fatalf("valid %U: canonical decomposition not reachable via compositions", c)
			}
			// NFC_QC=Maybe: second elements of compositions, and (Tulu-Tigalari
			// AI/OO) composites whose decomposition starts with one.
			if maybe := second[c] || isHangulVT(c) || ucd[c].decomp != nil && nfcQC[ucd[c].decomp[0]] == 'M'; maybe != (nfcQC[c] == 'M') {
				log.Fatalf("valid %U: NFC_QC=Maybe mismatch", c)
			}
			// NFC reads the properties of what it decomposes to.
			for _, x := range fullDecompUCD(c, nil) {
				if status[x] != stValid {
					log.Fatalf("valid %U decomposes to non-valid %U", c, x)
				}
			}
			if _, ok := bidiCodes[ucd[c].bidi]; !ok {
				switch ucd[c].bidi {
				case "B", "S", "WS", "LRE", "LRO", "RLE", "RLO", "PDF", "LRI", "RLI", "FSI", "PDI":
				default:
					log.Fatalf("valid %U: unknown bidi class %q", c, ucd[c].bidi)
				}
			}
		}
	}
	// NFC removes code points only by composing them into a starter, so
	// if no disallowed code point takes part in a composition, a string
	// with a disallowed code point still has one after NFC; uts46ToASCII
	// relies on this to fail early.
	for _, t := range triples {
		if status[t.a] == stDisallowed || status[t.b] == stDisallowed {
			log.Fatalf("disallowed code point in composition %U %U -> %U", t.a, t.b, t.c)
		}
	}
	// Mapping strings, deduplicated, concatenated as UTF-8.
	var mdata strings.Builder
	mOff := map[string]int{}
	mapStr := func(m []rune) (int, int) {
		s := string(m)
		if o, ok := mOff[s]; ok {
			return o, len(s)
		}
		if o := strings.Index(mdata.String(), s); o >= 0 {
			mOff[s] = o
			return o, len(s)
		}
		o := mdata.Len()
		mdata.WriteString(s)
		mOff[s] = o
		return o, len(s)
	}

	// Info words. Layout (must match uts46.go):
	//   bits 0-1  status
	//   valid:    bits 2-5 bidi, 6-8 joining type, 9 mark, 10 NFC_QC=Maybe,
	//             11 has canonical decomposition, 12-19 ccc
	//   mapped:   bit 2 = 0: single code point, bits 3-31 = signed delta
	//             bit 2 = 1: bits 3-8 byte length, bits 9-31 offset into
	//             uts46Mappings
	props := func(c rune) uint32 {
		d := ucd[c]
		b, ok := bidiCodes[d.bidi]
		if !ok {
			b = bidiOther
		}
		v := b<<2 | jtCodes[jt[c]]<<6
		if strings.HasPrefix(d.gc, "M") {
			v |= 1 << 9
		}
		if nfcQC[c] == 'M' || second[c] || isHangulVT(c) {
			v |= 1 << 10
		}
		if d.decomp != nil || c >= sBase && c < sBase+sCount {
			v |= 1 << 11
		}
		return v | uint32(d.ccc)<<12
	}
	info := make([]uint32, maxCP)
	for c := rune(0); c < maxCP; c++ {
		switch status[c] {
		case stValid:
			info[c] = stValid | props(c)
		case stMapped:
			m := mapping[c]
			if len(m) == 1 {
				info[c] = stMapped | uint32(int32(m[0]-c))<<3
			} else {
				o, l := mapStr(m)
				if l >= 64 || o >= 1<<23 {
					log.Fatalf("mapping of %U too long", c)
				}
				info[c] = stMapped | 1<<2 | uint32(l)<<3 | uint32(o)<<9
			}
		case stIgnored:
			info[c] = stIgnored
		case stDisallowed:
			info[c] = stDisallowed
		}
	}

	// Ranges: a new range starts where the info word changes.
	var starts, infos []uint32
	for c := rune(0); c < maxCP; c++ {
		if c == 0 || info[c] != info[c-1] {
			starts = append(starts, uint32(c))
			infos = append(infos, info[c])
		}
	}
	if len(starts) >= 1<<16 {
		log.Fatal("too many ranges for uts46.go's uint16 page index")
	}
	// Self-check: reconstruct every code point.
	for c, j := rune(0), 0; c < maxCP; c++ {
		for j+1 < len(starts) && starts[j+1] <= uint32(c) {
			j++
		}
		if infos[j] != info[c] {
			log.Fatalf("range self-check failed at %U", c)
		}
	}

	// Encode: ranges as 7 bytes each (start: 3 bytes, info: 4 bytes)
	// big-endian, base64 so the source stays compact; triples as 3×3 bytes.
	var rb []byte
	for i := range starts {
		s, v := starts[i], infos[i]
		rb = append(rb, byte(s>>16), byte(s>>8), byte(s), byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
	slices.SortFunc(triples, func(x, y triple) int { return int(x.c - y.c) })
	var tb []byte
	for _, t := range triples {
		for _, r := range []rune{t.a, t.b, t.c} {
			tb = append(tb, byte(r>>16), byte(r>>8), byte(r))
		}
	}

	var w bytes.Buffer
	fmt.Fprintf(&w, "// Code generated by gen_uts46.go from Unicode %s data; DO NOT EDIT.\n// Unicode data: Unicode-3.0 licence; see THIRD_PARTY_NOTICES.md.\n\n", version)
	fmt.Fprintf(&w, "package whatwgurl\n\n")
	fmt.Fprintf(&w, "// uts46UnicodeVersion is the Unicode version of the UTS #46 tables.\nconst uts46UnicodeVersion = %q\n\n", version)
	fmt.Fprintf(&w, "// uts46RangeCount ranges of 7 bytes: start (3 bytes), info (4 bytes), big-endian.\nconst uts46RangeCount = %d\n\n", len(starts))
	fmt.Fprintf(&w, "const uts46RangesB64 = ")
	writeLongString(&w, base64.StdEncoding.EncodeToString(rb))
	fmt.Fprintf(&w, "\n\n// uts46CompositionCount canonical compositions (first, second, composite), 3 bytes each, sorted by composite.\nconst uts46CompositionCount = %d\n\n", len(triples))
	fmt.Fprintf(&w, "const uts46CompositionsB64 = ")
	writeLongString(&w, base64.StdEncoding.EncodeToString(tb))
	fmt.Fprintf(&w, "\n\n// uts46Mappings holds the multi-code-point mappings (UTF-8).\nconst uts46Mappings = ")
	ms := mdata.String()
	if !utf8.ValidString(ms) {
		log.Fatal("mapping data not UTF-8")
	}
	writeLongString(&w, ms)
	w.WriteString("\n")
	src, err := format.Source(w.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*outFile, src, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("Unicode %s: %d valid code points, %d ranges, %d compositions, %d bytes of mappings; wrote %s (%d bytes)",
		version, nValid, len(starts), len(triples), len(ms), *outFile, len(src))
}

// writeLongString writes s as a concatenation of quoted lines.
func writeLongString(w *bytes.Buffer, s string) {
	const chunk = 96
	if s == "" {
		w.WriteString(`""`)
		return
	}
	for len(s) > 0 {
		n := min(chunk, len(s))
		for n < len(s) && !utf8.RuneStart(s[n]) {
			n++
		}
		w.WriteString(strconv.Quote(s[:n]))
		s = s[n:]
		if len(s) > 0 {
			w.WriteString(" +\n\t")
		}
	}
}
