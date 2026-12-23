package regexp

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// plain returns a copy of re with the leading-loop skip and the follow
// sets disabled (the reference behaviour).
func plain(re *Regexp) *Regexp {
	cp := &Regexp{source: re.source, flags: re.flags, nslots: re.nslots, ncap: re.ncap,
		names: re.names, named: re.named, nameIdx: re.nameIdx, unicode: re.unicode,
		stepLimit: re.stepLimit, stackLim: re.stackLim, prefix: re.prefix,
		firstSet: re.firstSet, anchored: re.anchored}
	cp.prog = append([]inst(nil), re.prog...)
	for i := range cp.prog {
		cp.prog[i].followSet = nil
	}
	return cp
}

// TestScanSkipDifferential checks that the leading-loop skip and the
// follow sets never change a result.
func TestScanSkipDifferential(t *testing.T) {
	pats := []string{
		`\S+@\S+\.\S+`, `\S+(@|%40)\S+\.\S+`, `(\S+)(@|%40)(\S+)`, `[ab]*c`, `[ab]+?c`,
		`.*x`, `.+x`, `\S*@`, `[^,]+,\d`, `(\w+)=\1`, `(?:\S+x)+y`, `\w+?@`, `(\w*)\b`,
		`a*(?=b)`, `a*(?!b)c`, `\w+(?<=ab)`, `[a-c]{2,}d`, `[a-c]*$`, `\w+(x|yz|)`,
		`(a+)(b|\1)`, `\S+\s?@`, `a*b*c`, `(?:a|b)*c`, `[^x]*x[^x]*y`, `\d+(\.\d+)?%`,
		`(?<n>\w+)-\k<n>`, `\w*(?:@|$)`, `.*?b`, `[ab]+(c|d)e`, `(ab|a)*c`,
	}
	r := rand.New(rand.NewSource(1))
	alpha := []string{"a", "b", "c", "d", "x", "y", "z", "@", "%40", ".", ",", " ", "1", "=", "-", "\n", "\U0001F600", "LONE"}
	for _, flags := range []string{"", "i", "u", "m", "s", "g"} {
		for _, p := range pats {
			f, _ := ParseFlags(flags)
			re, err := Compile(FromString(p), f)
			if err != nil {
				continue
			}
			ref := plain(re)
			for k := 0; k < 300; k++ {
				var sb strings.Builder
				var in []uint16
				for j := r.Intn(24); j > 0; j-- {
					a := alpha[r.Intn(len(alpha))]
					sb.WriteString(a)
					if a == "LONE" {
						in = append(in, 0xD800) // lone surrogate
					} else {
						in = append(in, FromString(a)...)
					}
				}
				for _, st := range []int{0, 1} {
					m1, e1 := re.ExecErr(in, st)
					m2, e2 := ref.ExecErr(in, st)
					var i1, i2 [][2]int
					if m1 != nil {
						i1 = m1.Indices
					}
					if m2 != nil {
						i2 = m2.Indices
					}
					if e1 != e2 || !reflect.DeepEqual(i1, i2) {
						t.Fatalf("/%s/%s on %q from %d: got %v %v, want %v %v", p, flags, sb.String(), st, i1, e1, i2, e2)
					}
				}
			}
		}
	}
}

func TestLeadingStarDetection(t *testing.T) {
	for _, c := range []struct {
		pat  string
		want bool
	}{
		{`\S+@`, true}, {`(\S+)@`, true}, {`.*x`, true}, {`a*?b`, true},
		{`(\S+)@\1`, false}, {`a{2,5}b`, false}, {`(?:a+b)+`, true}, {`(?:(a+)b)+`, false},
		{`x\S+@`, false}, {`(\S+x)@`, false}, {`(?<=a)b*`, false},
	} {
		re := MustCompile(c.pat, "")
		if got := re.leadStar != nil; got != c.want {
			t.Errorf("/%s/: leadStar %v, want %v", c.pat, got, c.want)
		}
	}
}

// longTargeting is an ad library's targeting string: no spaces, no '@'.
func longTargeting(n int) []uint16 {
	var sb strings.Builder
	for i := 1; sb.Len() < n; i++ {
		fmt.Fprintf(&sb, "list_%d,", i)
	}
	return FromString(sb.String()[:n])
}

// TestQuadraticEmailCheck: patterns that are O(n^2) in a plain
// backtracker (V8 included, which just runs them fast) must finish well
// within the JS step budget (50M) on long inputs.
func TestQuadraticEmailCheck(t *testing.T) {
	in := longTargeting(64 << 10)
	pct := FromString(strings.Repeat("a%2Cb.c,", 8<<10))
	for _, c := range []struct {
		pat string
		in  []uint16
	}{
		{`\S+(@|%40)\S+\.\S+`, in}, {`\S+(@|%40)\S+\.\S+`, pct}, {`(\S+)(@|%40)\S+\.\S+`, in},
		{`\S+@\S+\.\S+`, in}, {`[^\s@]+@[^\s@]+\.[^\s@]+`, in}, {`.*foo`, in}, {`\w+?@`, in},
	} {
		re := MustCompile(c.pat, "")
		re.SetStepLimit(int64(40 * len(c.in)))
		if m, err := re.ExecErr(c.in, 0); m != nil || err != nil {
			t.Errorf("/%s/ on %d units: %v %v", c.pat, len(c.in), m, err)
		}
	}
	// A non-leading loop still backtracks quadratically, but the follow set
	// lets each give-back cost one step instead of a full alternation try.
	re := MustCompile(`,\S+(@|%40)\S+`, "")
	in = longTargeting(4088)
	re.SetStepLimit(int64(len(in)) * int64(len(in)))
	if m, err := re.ExecErr(in, 0); m != nil || err != nil {
		t.Errorf("non-leading: %v %v", m, err)
	}
}

func BenchmarkQuadraticEmailCheck(b *testing.B) {
	re := MustCompile(`\S+(@|%40)\S+\.\S+`, "")
	in := longTargeting(4088)
	re.SetStepLimit(0)
	for i := 0; i < b.N; i++ {
		if m, err := re.ExecErr(in, 0); m != nil || err != nil {
			b.Fatal(m, err)
		}
	}
}

func BenchmarkQuadraticNonLeading(b *testing.B) {
	re := MustCompile(`,\S+(@|%40)\S+`, "")
	in := longTargeting(4088)
	re.SetStepLimit(0)
	for i := 0; i < b.N; i++ {
		if m, err := re.ExecErr(in, 0); m != nil || err != nil {
			b.Fatal(m, err)
		}
	}
}
