//go:build ignore

// gen.go writes filter_gen.go: the loop filter kernels of filter.go
// specialised by filter width (4, 8, 16), edge orientation (vertical edges
// with contiguous taps, any other addressing) and sample depth (8-bit
// uint8 with constant thresholds scaling, or any supported depth). The
// specialisation keeps each loop small enough for the registers; the
// arithmetic is the same as libvpx loopfilter.c (see filter.go).
//
// Run with: go run gen.go (from this directory).
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"log"
	"os"
	"strings"
)

type variant struct {
	w        int
	vertical bool
	depth8   bool
}

func (v variant) name() string {
	o := "H"
	if v.vertical {
		o = "V"
	}
	d := "N"
	if v.depth8 {
		d = "8"
	}
	return fmt.Sprintf("filter%d%s%s", v.w, o, d)
}

func gen(b *bytes.Buffer, v variant) {
	var out strings.Builder
	e := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	typ, sig := "[P Pixel](s []P", ", bd int"
	conv := "P"
	if v.depth8 {
		typ, sig, conv = "(s []uint8", "", "uint8"
	}
	e("func %s%s, off, across, along, n int, blimit, limit, thresh uint8%s) {", v.name(), typ, sig)
	if v.depth8 {
		e("lim, blim, thr := int(limit), int(blimit), int(thresh)")
		e("const one, bias, lo, hi = 1, 128, -128, 127")
	} else {
		e("sh := uint(bd - 8)")
		e("lim, blim, thr := int(limit)<<sh, int(blimit)<<sh, int(thresh)<<sh")
		if v.w >= 8 {
			e("one := 1 << sh")
		}
		e("bias := 128 << sh")
		e("lo, hi := -bias, bias-1")
	}
	if v.vertical {
		e("_ = across")
	} else {
		e("a2, a3, a4 := 2*across, 3*across, 4*across")
	}
	e("for i, o := 0, off; i < n; i, o = i+1, o+along {")
	if v.vertical {
		e("t := s[o-4 : o+4 : o+4]")
		e("p3, p2, p1, p0 := int(t[0]), int(t[1]), int(t[2]), int(t[3])")
		e("q0, q1, q2, q3 := int(t[4]), int(t[5]), int(t[6]), int(t[7])")
	} else {
		e("p3, p2, p1, p0 := int(s[o-a4]), int(s[o-a3]), int(s[o-a2]), int(s[o-across])")
		e("q0, q1, q2, q3 := int(s[o]), int(s[o+across]), int(s[o+a2]), int(s[o+a3])")
	}
	e("// filter_mask")
	e("if max(abs(p3-p2), abs(p2-p1), abs(p1-p0), abs(q1-q0), abs(q2-q1), abs(q3-q2)) > lim ||")
	e("abs(p0-q0)*2+abs(p1-q1)/2 > blim {")
	e("continue")
	e("}")
	if v.w >= 8 {
		e("if max(abs(p1-p0), abs(q1-q0), abs(p2-p0), abs(q2-q0), abs(p3-p0), abs(q3-q0)) <= one { // flat_mask4")
		if v.w == 16 {
			if v.vertical {
				e("t = s[o-8 : o+8 : o+8]")
				e("p7, p6, p5, p4 := int(t[0]), int(t[1]), int(t[2]), int(t[3])")
				e("q4, q5, q6, q7 := int(t[12]), int(t[13]), int(t[14]), int(t[15])")
			} else {
				e("p7, p6, p5, p4 := int(s[o-8*across]), int(s[o-7*across]), int(s[o-6*across]), int(s[o-5*across])")
				e("q4, q5, q6, q7 := int(s[o+a4]), int(s[o+5*across]), int(s[o+6*across]), int(s[o+7*across])")
			}
			e("if max(abs(p4-p0), abs(q4-q0), abs(p5-p0), abs(q5-q0), abs(p6-p0), abs(q6-q0), abs(p7-p0), abs(q7-q0)) <= one { // flat_mask5")
			e("// 15-tap filter as a running sum")
			steps := []string{
				"p7*7 + p6*2 + p5 + p4 + p3 + p2 + p1 + p0 + q0",
				"-p7 - p6 + p5 + q1", "-p7 - p5 + p4 + q2", "-p7 - p4 + p3 + q3",
				"-p7 - p3 + p2 + q4", "-p7 - p2 + p1 + q5", "-p7 - p1 + p0 + q6",
				"-p7 - p0 + q0 + q7", "-p6 - q0 + q1 + q7", "-p5 - q1 + q2 + q7",
				"-p4 - q2 + q3 + q7", "-p3 - q3 + q4 + q7", "-p2 - q4 + q5 + q7",
				"-p1 - q5 + q6 + q7",
			}
			for k, st := range steps {
				if k == 0 {
					e("sum := %s", st)
				} else {
					e("sum += %s", st)
				}
				e("f%d := (sum + 8) >> 4", k)
			}
			if v.vertical {
				e("t = s[o-7 : o+7 : o+7]")
				for k := 0; k < 14; k++ {
					e("t[%d] = %s(f%d)", k, conv, k)
				}
			} else {
				for k := 0; k < 14; k++ {
					e("s[o+%d*across] = %s(f%d)", k-7, conv, k)
				}
			}
			e("continue")
			e("}")
		}
		e("// 7-tap filter")
		e("sum := p3*3 + p2*2 + p1 + p0 + q0")
		e("op2 := (sum + 4) >> 3")
		e("sum += -p3 - p2 + p1 + q1")
		e("op1 := (sum + 4) >> 3")
		e("sum += -p3 - p1 + p0 + q2")
		e("op0 := (sum + 4) >> 3")
		e("sum += -p3 - p0 + q0 + q3")
		e("oq0 := (sum + 4) >> 3")
		e("sum += -p2 - q0 + q1 + q3")
		e("oq1 := (sum + 4) >> 3")
		e("sum += -p1 - q1 + q2 + q3")
		e("oq2 := (sum + 4) >> 3")
		if v.vertical {
			e("t = s[o-3 : o+3 : o+3]")
			e("t[0], t[1], t[2], t[3], t[4], t[5] = %[1]s(op2), %[1]s(op1), %[1]s(op0), %[1]s(oq0), %[1]s(oq1), %[1]s(oq2)", conv)
		} else {
			e("s[o-a3], s[o-a2], s[o-across] = %[1]s(op2), %[1]s(op1), %[1]s(op0)", conv)
			e("s[o], s[o+across], s[o+a2] = %[1]s(oq0), %[1]s(oq1), %[1]s(oq2)", conv)
		}
		e("continue")
		e("}")
	}
	e("// filter4")
	e("ps1, ps0, qs0, qs1 := p1-bias, p0-bias, q0-bias, q1-bias")
	e("hev := abs(p1-p0) > thr || abs(q1-q0) > thr")
	e("f := 0")
	e("if hev {")
	e("f = min(max(ps1-qs1, lo), hi)")
	e("}")
	e("f = min(max(f+3*(qs0-ps0), lo), hi)")
	e("f1 := min(f+4, hi) >> 3")
	e("f2 := min(f+3, hi) >> 3")
	e("oq0 := min(max(qs0-f1, lo), hi) + bias")
	e("op0 := min(max(ps0+f2, lo), hi) + bias")
	e("if hev {")
	if v.vertical {
		e("t = s[o-1 : o+1 : o+1]")
		e("t[0], t[1] = %[1]s(op0), %[1]s(oq0)", conv)
	} else {
		e("s[o-across], s[o] = %[1]s(op0), %[1]s(oq0)", conv)
	}
	e("continue")
	e("}")
	e("f = (f1 + 1) >> 1")
	e("oq1 := min(max(qs1-f, lo), hi) + bias")
	e("op1 := min(max(ps1+f, lo), hi) + bias")
	if v.vertical {
		e("t = s[o-2 : o+2 : o+2]")
		e("t[0], t[1], t[2], t[3] = %[1]s(op1), %[1]s(op0), %[1]s(oq0), %[1]s(oq1)", conv)
	} else {
		e("s[o-a2], s[o-across], s[o], s[o+across] = %[1]s(op1), %[1]s(op0), %[1]s(oq0), %[1]s(oq1)", conv)
	}
	e("}")
	e("}")
	b.WriteString("\n" + out.String())
}

func main() {
	var b bytes.Buffer
	b.WriteString("// Code generated by gen.go; DO NOT EDIT.\n\npackage lf\n")
	for _, w := range []int{4, 8, 16} {
		for _, vert := range []bool{true, false} {
			for _, d8 := range []bool{true, false} {
				v := variant{w, vert, d8}
				gen(&b, v)
			}
		}
	}
	src, err := format.Source(b.Bytes())
	if err != nil {
		os.Stdout.Write(b.Bytes())
		log.Fatal(err)
	}
	if err := os.WriteFile("filter_gen.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}
