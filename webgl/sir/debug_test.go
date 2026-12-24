package sir

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func dumpExec(e *Exec) string {
	var sb strings.Builder
	x := e.code
	fmt.Fprintf(&sb, "stats %+v\n", e.Stats)
	for i, xi := range x.pro {
		fmt.Fprintf(&sb, "pro %d: %s d=%d a=%d b=%d c=%d imm=%d/%d\n", i, xi.sop, xi.d, xi.a, xi.b, xi.c, xi.imm, xi.imm2)
	}
	for _, c := range x.consts {
		fmt.Fprintf(&sb, "const slot %d file %d = %#x\n", c.slot, c.file, c.val)
	}
	for _, s := range x.proSplat {
		fmt.Fprintf(&sb, "prosplat row %d <- slot %d file %d\n", s.row, s.slot, s.file)
	}
	for _, s := range x.cSplat {
		fmt.Fprintf(&sb, "csplat row %d <- slot %d file %d\n", s.row, s.slot, s.file)
	}
	for i, xi := range x.body {
		name := ""
		if xi.op < xop(NumOps) {
			name = Op(xi.op).String()
		} else {
			name = fmt.Sprintf("x%d(%s)", xi.op-xScalar, xi.sop)
		}
		fmt.Fprintf(&sb, "%d: %s fl=%d d=%d a=%d b=%d c=%d sp=%d imm=%d/%d\n", i, name, xi.fl, xi.d, xi.a, xi.b, xi.c, xi.sp, xi.imm, xi.imm2)
	}
	fmt.Fprintf(&sb, "inF %v inI %v outF %v outI %v\n", x.inF, x.inI, x.outF, x.outI)
	for i, t := range x.tex {
		fmt.Fprintf(&sb, "tex %d: %+v\n", i, t)
	}
	return sb.String()
}

// TestDebugSeed dumps the program and exec form for SIR_SEED (debugging aid).
func TestDebugSeed(t *testing.T) {
	v := os.Getenv("SIR_SEED")
	if v == "" {
		t.Skip("set SIR_SEED")
	}
	i, _ := strconv.Atoi(v)
	s := newSrc([]byte{byte(i), byte(i >> 8), 0xA5})
	p := genProgram(s, i%2 == 1, false, false)
	for k, in := range p.Inputs {
		t.Logf("input %d %s %v regs %v", k, in.Name, in.File, in.Regs)
	}
	for k, in := range p.Outputs {
		t.Logf("output %d %s %v regs %v", k, in.Name, in.File, in.Regs)
	}
	for _, to := range p.TexOps {
		t.Logf("texop %+v", to)
	}
	t.Log("\n" + dumpProgram(p))
	debugAlloc = t.Logf
	defer func() { debugAlloc = nil }()
	e, err := Prepare(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + dumpExec(e))
	checkDiff(t, p, s, true)
}
