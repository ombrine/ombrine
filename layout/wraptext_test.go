package layout

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// wrapTextAll is the unbounded wrapping wrapText must agree with: words
// (a run of non-spaces with the spaces after it, UAX #14's break after
// spaces) placed greedily, trailing spaces hanging, a word wider than the
// line kept whole (overflow-wrap normal).
func wrapTextAll(p *painter, s string, w float64, wrap func(string) float64) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		var words []string
		for rest := para; rest != ""; {
			i := strings.IndexByte(rest, ' ')
			if i < 0 {
				words = append(words, rest)
				break
			}
			j := i
			for j < len(rest) && rest[j] == ' ' {
				j++
			}
			words = append(words, rest[:j])
			rest = rest[j:]
		}
		line := ""
		for _, wd := range words {
			if line != "" && wrap(strings.TrimRight(line+wd, " ")) > w {
				out = append(out, line)
				line = ""
			}
			line += wd
		}
		out = append(out, line)
	}
	return out
}

// TestWrapTextBounded checks that wrapText gives the first lines of the
// unbounded wrapping.
func TestWrapTextBounded(t *testing.T) {
	pt := layoutHTML(t, reset+`<textarea>x</textarea>`, 400, 300)
	p := &painter{t: pt.tr}
	cs := pt.tr.Root.Style
	rng := rand.New(rand.NewSource(1))
	words := []string{"a", "word", "longerword", "", " ", "\n", "x y", "\n\n"}
	for i := 0; i < 200; i++ {
		var b strings.Builder
		for j := rng.Intn(40); j > 0; j-- {
			b.WriteString(words[rng.Intn(len(words))])
			if rng.Intn(2) == 0 {
				b.WriteByte(' ')
			}
		}
		s := b.String()
		w := float64(10 + rng.Intn(200))
		all := wrapTextAll(p, s, w, func(x string) float64 { return p.labelWidth(cs, x) })
		for _, max := range []int{1, 2, 3, 7, maxWrapLines} {
			got := wrapText(p, cs, s, w, max)
			want := all
			if len(want) > max {
				want = want[:max]
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("wrapText(%q, %v, %d) = %q, want %q", s, w, max, got, want)
			}
		}
	}
}
