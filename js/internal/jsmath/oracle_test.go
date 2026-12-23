package jsmath

import (
	"bufio"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestV8Results checks results recorded in Chromium 156 on Linux x86-64
// (testdata/v8.txt: lines "fn arg-hex... result-hex", the bits of
// Math[fn](args), or of x ** y for pow). The arguments were chosen to
// separate glibc's algorithms from fdlibm's (which older V8 used) and
// include the special cases; arguments where glibc's sin, cos, tan, asin,
// acos, atan and atan2 are not correctly rounded (about 1 in 1000, where
// ours are) are left out.
func TestV8Results(t *testing.T) { checkOracle(t, "testdata/v8.txt", 20, "") }

// TestOracleFile compares against a larger dump in the same format, named
// by JSMATH_ORACLE; JSMATH_ORACLE_KEEP names a file that receives the lines
// that match.
func TestOracleFile(t *testing.T) {
	path := os.Getenv("JSMATH_ORACLE")
	if path == "" {
		t.Skip("JSMATH_ORACLE not set")
	}
	checkOracle(t, path, 20, os.Getenv("JSMATH_ORACLE_KEEP"))
}

func h2d(s string) float64 {
	u, _ := strconv.ParseUint(s, 16, 64)
	return math.Float64frombits(u)
}

func checkOracle(t *testing.T, path string, maxLog int, keep string) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var kept strings.Builder
	tot, bad := map[string]int{}, map[string]int{}
	sc := bufio.NewScanner(f)
	logged := 0
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 3 {
			continue
		}
		fn := p[0]
		var args []float64
		for _, h := range p[1 : len(p)-1] {
			args = append(args, h2d(h))
		}
		want := h2d(p[len(p)-1])
		got, ok := call(fn, args)
		if !ok {
			continue
		}
		tot[fn]++
		if got == want && math.Signbit(got) == math.Signbit(want) || got != got && want != want {
			kept.WriteString(sc.Text() + "\n")
		} else {
			bad[fn]++
			if logged < maxLog {
				logged++
				t.Errorf("%s(%v) = %v (%016x), want %v (%016x)", fn, args, got, math.Float64bits(got), want, math.Float64bits(want))
			}
		}
	}
	if keep != "" {
		if err := os.WriteFile(keep, []byte(kept.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	for k := range tot {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if bad[k] > 0 {
			t.Logf("%-6s %5d/%5d mismatches", k, bad[k], tot[k])
		}
	}
}

var unary = map[string]func(float64) float64{}

func call(fn string, a []float64) (float64, bool) {
	if f, ok := unary[fn]; ok && len(a) == 1 {
		return f(a[0]), true
	}
	if len(a) == 2 {
		switch fn {
		case "pow":
			if f, ok := binary["pow"]; ok {
				return f(a[0], a[1]), true
			}
		default:
			if f, ok := binary[fn]; ok {
				return f(a[0], a[1]), true
			}
		}
	}
	return 0, false
}

var binary = map[string]func(float64, float64) float64{}

func init() {
	unary["exp"] = Exp
	unary["log"] = Log
	unary["log2"] = Log2
	unary["expm1"] = Expm1
	unary["log1p"] = Log1p
	unary["sinh"] = Sinh
	unary["cosh"] = Cosh
	unary["tanh"] = Tanh
	unary["asinh"] = Asinh
	unary["acosh"] = Acosh
	unary["atanh"] = Atanh
	unary["log10"] = Log10
	unary["sin"] = Sin
	unary["cos"] = Cos
	unary["tan"] = Tan
	unary["atan"] = Atan
	unary["asin"] = Asin
	unary["acos"] = Acos
	unary["cbrt"] = Cbrt
	binary["atan2"] = Atan2
	binary["hypot"] = func(a, b float64) float64 { return Hypot([]float64{a, b}) }
	unary["sqrt"] = math.Sqrt
	binary["pow"] = Pow
}

// TestSunSpiderCube: JetStream's SunSpider 3d-cube validates a sum over
// rotations by 1, 3 and 5 degrees; Go's math.Cos(5*pi/180) is one ulp
// below V8's (correctly rounded) 0.9961946980917455.
func TestSunSpiderCube(t *testing.T) {
	for _, c := range []struct {
		deg      float64
		sin, cos float64
	}{
		{1, 0.01745240643728351, 0.9998476951563913},
		{3, 0.05233595624294383, 0.9986295347545738},
		{5, 0.08715574274765817, 0.9961946980917455},
	} {
		a := c.deg * math.Pi / 180 // as the benchmark computes it
		if s, co := Sin(a), Cos(a); s != c.sin || co != c.cos {
			t.Errorf("sin/cos(%v deg) = %v, %v; want %v, %v", c.deg, s, co, c.sin, c.cos)
		}
	}
}
