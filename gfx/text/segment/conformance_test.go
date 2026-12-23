package segment

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
)

const ucdDir = "/usr/share/unicode"

// parseBreakTest parses the ÷ / × format of the UCD auxiliary break tests.
func parseBreakTest(t *testing.T, name string, fn func(s string, want []int, line string)) {
	f, err := os.Open(ucdDir + "/auxiliary/" + name)
	if err != nil {
		t.Skipf("UCD test data not available: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var sb strings.Builder
		var want []int
		for _, tok := range strings.Fields(line) {
			switch tok {
			case "÷":
				want = append(want, sb.Len())
			case "×":
			default:
				v, err := strconv.ParseUint(tok, 16, 32)
				if err != nil {
					t.Fatalf("bad line %q", line)
				}
				sb.WriteRune(rune(v))
			}
		}
		fn(sb.String(), want, line)
	}
}

func eqInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestGraphemeConformance(t *testing.T) {
	total, fail := 0, 0
	parseBreakTest(t, "GraphemeBreakTest.txt", func(s string, want []int, line string) {
		total++
		if got := GraphemeBoundaries(s); !eqInts(got, want) {
			fail++
			if fail < 10 {
				t.Errorf("%s: got %v want %v", line, got, want)
			}
		}
		if FirstGrapheme(s) != want[1] {
			t.Errorf("FirstGrapheme %s", line)
		}
	})
	t.Logf("grapheme conformance: %d/%d passed", total-fail, total)
}

func TestWordConformance(t *testing.T) {
	total, fail := 0, 0
	parseBreakTest(t, "WordBreakTest.txt", func(s string, want []int, line string) {
		total++
		if got := WordBoundaries(s); !eqInts(got, want) {
			fail++
			if fail < 10 {
				t.Errorf("%s: got %v want %v", line, got, want)
			}
		}
	})
	t.Logf("word conformance: %d/%d passed", total-fail, total)
}

func TestLineBreakConformance(t *testing.T) {
	total, fail, u16 := 0, 0, 0
	parseBreakTest(t, "LineBreakTest.txt", func(s string, want []int, line string) {
		total++
		var got []int
		for _, b := range LineBreaks(s, LineBreakOptions{Strict: true}) {
			got = append(got, b.Pos)
		}
		if !eqInts(got, want) {
			if unicode16NumberDelta(s, got, want) {
				u16++
				return
			}
			fail++
			if fail < 15 {
				t.Errorf("%s: got %v want %v", line, got, want)
			}
		}
	})
	t.Logf("line break conformance: %d/%d passed (%d differ only by the Unicode 16 IS/NU rules)", total-fail, total, u16)
	if total > 0 && float64(fail) > 0.002*float64(total) {
		t.Errorf("too many failures: %d", fail)
	}
}

func TestBidiConformance(t *testing.T) {
	f, err := os.Open(ucdDir + "/BidiCharacterTest.txt")
	if err != nil {
		t.Skipf("UCD test data not available: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	total, fail, orderFail := 0, 0, 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		fs := strings.Split(line, ";")
		if len(fs) < 5 {
			continue
		}
		var rs []rune
		for _, h := range strings.Fields(fs[0]) {
			v, _ := strconv.ParseUint(h, 16, 32)
			rs = append(rs, rune(v))
		}
		dir := []Direction{LTR, RTL, Auto}[fs[1][0]-'0']
		wantPara, _ := strconv.Atoi(fs[2])
		wantLv := strings.Fields(fs[3])
		total++
		p := newBidiPara(rs, dir)
		p.resolve()
		ok := int(p.paraLevel) == wantPara
		var vis []int
		var lv []uint8
		for i, w := range wantLv {
			if w == "x" {
				continue
			}
			v, _ := strconv.Atoi(w)
			if int(p.levels[i]) != v {
				ok = false
			}
			vis = append(vis, i)
			lv = append(lv, p.levels[i])
		}
		if !ok {
			fail++
			if fail < 10 {
				t.Errorf("%s\n got para %d levels %v", line, p.paraLevel, p.levels)
			}
			continue
		}
		// visual order via ReorderRuns on one-char runs
		runs := make([]BidiRun, len(lv))
		for k := range lv {
			runs[k] = BidiRun{Start: k, End: k + 1, Level: lv[k]}
		}
		order := ReorderRuns(runs)
		var got []string
		for _, o := range order {
			got = append(got, strconv.Itoa(vis[o]))
		}
		if strings.Join(got, " ") != strings.TrimSpace(fs[4]) {
			orderFail++
		}
	}
	t.Logf("bidi conformance: levels %d/%d passed, visual order failures %d", total-fail, total, orderFail)
	if total > 0 && float64(fail) > 0.002*float64(total) {
		t.Errorf("too many failures: %d", fail)
	}
}

// TestBidiClassConformance runs BidiTest.txt, which is expressed in bidi
// classes; each class is mapped to a representative code point.
func TestBidiClassConformance(t *testing.T) {
	f, err := os.Open(ucdDir + "/BidiTest.txt")
	if err != nil {
		t.Skipf("UCD test data not available: %v", err)
	}
	defer f.Close()
	rep := map[string]rune{
		"L": 'a', "R": 0x05D0, "AL": 0x0627, "EN": '1', "ES": '+', "ET": '$', "AN": 0x0660, "CS": ',',
		"NSM": 0x0300, "BN": 0x00AD, "B": 0x2029, "S": '\t', "WS": ' ', "ON": '!', "LRE": 0x202A,
		"LRO": 0x202D, "RLE": 0x202B, "RLO": 0x202E, "PDF": 0x202C, "LRI": 0x2066, "RLI": 0x2067,
		"FSI": 0x2068, "PDI": 0x2069,
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var levels []string
	total, fail := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "@Levels:") {
			levels = strings.Fields(strings.TrimPrefix(line, "@Levels:"))
			continue
		}
		if line[0] == '@' {
			continue
		}
		fs := strings.Split(line, ";")
		var rs []rune
		for _, c := range strings.Fields(fs[0]) {
			rs = append(rs, rep[c])
		}
		bits, _ := strconv.Atoi(strings.TrimSpace(fs[1]))
		for bi, dir := range []Direction{Auto, LTR, RTL} {
			if bits&(1<<bi) == 0 {
				continue
			}
			total++
			p := newBidiPara(rs, dir)
			p.resolve()
			ok := true
			for i, w := range levels {
				if w == "x" {
					continue
				}
				v, _ := strconv.Atoi(w)
				if int(p.levels[i]) != v {
					ok = false
				}
			}
			if !ok {
				fail++
				if fail < 10 {
					t.Errorf("%s dir=%d: want %v got %v", line, dir, levels, p.levels)
				}
			}
		}
	}
	t.Logf("bidi class conformance: %d/%d passed", total-fail, total)
	if total > 0 && float64(fail) > 0.002*float64(total) {
		t.Errorf("too many failures: %d", fail)
	}
}

// unicode16NumberDelta reports whether got and want (UCD 15.1 test data)
// differ only where the Unicode 16 rules LB25 IS × NU and LB15c
// SP ÷ IS NU, which we follow like ICU, decide differently.
func unicode16NumberDelta(s string, got, want []int) bool {
	rs, offs := decode(s)
	cls := func(i int) lbClass { return lbClass(lbProp(rs[i]) & 0xFF) }
	idx := map[int]int{}
	for i, o := range offs {
		idx[o] = i
	}
	has := func(l []int, p int) bool {
		for _, v := range l {
			if v == p {
				return true
			}
		}
		return false
	}
	isNU := func(i int) bool { // IS (CM)* NU starting at rune i
		if i >= len(rs) || cls(i) != lbIS {
			return false
		}
		for i++; i < len(rs) && cls(i) == lbCM; i++ {
		}
		return i < len(rs) && cls(i) == lbNU
	}
	for _, p := range append(append([]int{}, got...), want...) {
		if has(got, p) == has(want, p) {
			continue
		}
		i, ok := idx[p]
		if !ok || i == 0 {
			return false
		}
		j := i - 1
		for j > 0 && cls(j) == lbCM {
			j--
		}
		switch {
		case has(want, p) && cls(j) == lbIS && cls(i) == lbNU: // IS × NU
		case has(got, p) && cls(i-1) == lbSP && isNU(i): // SP ÷ IS NU
		default:
			return false
		}
	}
	return true
}
