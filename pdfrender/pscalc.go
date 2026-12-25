package pdfrender

import (
	"errors"
	"math"
)

// PostScript calculator functions (PDF 32000-1 7.10.5). The program is
// compiled into a flat instruction list with forward jumps for if and
// ifelse; there are no loops or procedures to call, so a run executes at
// most len(code) instructions. The operand stack holds 100 entries
// (overflow and underflow end the run). Booleans are tracked with a
// parallel type flag so that not/and/or/xor work on both kinds.

const (
	psStackMax   = 100
	psMaxCode    = 1 << 16
	psMaxNesting = 64
)

type psOp uint8

const (
	opPush psOp = iota
	opJmp       // unconditional jump to arg
	opJz        // pop bool; jump to arg if false
	opAbs
	opAdd
	opAtan
	opCeiling
	opCos
	opCvi
	opCvr
	opDiv
	opExp
	opFloor
	opIdiv
	opLn
	opLog
	opMod
	opMul
	opNeg
	opRound
	opSin
	opSqrt
	opSub
	opTruncate
	opAnd
	opBitshift
	opEq
	opFalse
	opGe
	opGt
	opLe
	opLt
	opNe
	opNot
	opOr
	opTrue
	opXor
	opCopy
	opDup
	opExch
	opIndex
	opPop
	opRoll
)

var psOps = map[string]psOp{
	"abs": opAbs, "add": opAdd, "atan": opAtan, "ceiling": opCeiling, "cos": opCos, "cvi": opCvi, "cvr": opCvr,
	"div": opDiv, "exp": opExp, "floor": opFloor, "idiv": opIdiv, "ln": opLn, "log": opLog, "mod": opMod,
	"mul": opMul, "neg": opNeg, "round": opRound, "sin": opSin, "sqrt": opSqrt, "sub": opSub, "truncate": opTruncate,
	"and": opAnd, "bitshift": opBitshift, "eq": opEq, "false": opFalse, "ge": opGe, "gt": opGt, "le": opLe,
	"lt": opLt, "ne": opNe, "not": opNot, "or": opOr, "true": opTrue, "xor": opXor, "copy": opCopy, "dup": opDup,
	"exch": opExch, "index": opIndex, "pop": opPop, "roll": opRoll,
}

type psInstr struct {
	op  psOp
	arg float64 // push value or jump target
}

type psProg struct {
	code []psInstr
}

var errPS = errors.New("pdf: bad PostScript calculator function")

// compilePS compiles the text of a type 4 function ("{ ... }").
func compilePS(src []byte) (*psProg, error) {
	toks, err := psTokens(src)
	if err != nil {
		return nil, err
	}
	if len(toks) == 0 || toks[0].kind != psTokOpen {
		return nil, errPS
	}
	c := &psCompiler{toks: toks, pos: 1}
	if err := c.block(0); err != nil {
		return nil, err
	}
	return &psProg{code: c.code}, nil
}

type psTokKind uint8

const (
	psTokNum psTokKind = iota
	psTokOp
	psTokOpen
	psTokClose
)

type psTok struct {
	kind psTokKind
	num  float64
	op   string
}

func psTokens(src []byte) ([]psTok, error) {
	var out []psTok
	i := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == '{':
			out = append(out, psTok{kind: psTokOpen})
			i++
		case c == '}':
			out = append(out, psTok{kind: psTokClose})
			i++
		case c == '%':
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == 0:
			i++
		default:
			j := i
			for j < len(src) && !(src[j] == '{' || src[j] == '}' || src[j] == ' ' || src[j] == '\t' || src[j] == '\n' ||
				src[j] == '\r' || src[j] == '\f' || src[j] == 0 || src[j] == '%') {
				j++
			}
			word := string(src[i:j])
			i = j
			if v, ok := parsePSNumber(word); ok {
				out = append(out, psTok{kind: psTokNum, num: v})
			} else {
				out = append(out, psTok{kind: psTokOp, op: word})
			}
		}
		if len(out) > psMaxCode {
			return nil, errPS
		}
	}
	return out, nil
}

func parsePSNumber(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	neg := false
	i := 0
	if s[0] == '+' || s[0] == '-' {
		neg = s[0] == '-'
		i++
	}
	if i == len(s) {
		return 0, false
	}
	v := 0.0
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		v = v*10 + float64(s[i]-'0')
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		scale := 0.1
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			v += float64(s[i]-'0') * scale
			scale /= 10
			i++
			digits++
		}
	}
	if digits == 0 {
		return 0, false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		eneg := false
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			eneg = s[i] == '-'
			i++
		}
		e := 0
		ed := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			if e < 400 {
				e = e*10 + int(s[i]-'0')
			}
			i++
			ed++
		}
		if ed == 0 {
			return 0, false
		}
		if eneg {
			e = -e
		}
		v *= math.Pow(10, float64(e))
	}
	if i != len(s) || math.IsInf(v, 0) || v != v {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

type psCompiler struct {
	toks []psTok
	pos  int
	code []psInstr
}

// block compiles tokens up to the matching '}'.
func (c *psCompiler) block(depth int) error {
	if depth > psMaxNesting {
		return errPS
	}
	for c.pos < len(c.toks) {
		t := c.toks[c.pos]
		c.pos++
		switch t.kind {
		case psTokNum:
			c.code = append(c.code, psInstr{op: opPush, arg: t.num})
		case psTokClose:
			return nil
		case psTokOpen:
			// "{ A } if" or "{ A } { B } ifelse"
			jz := len(c.code)
			c.code = append(c.code, psInstr{op: opJz})
			if err := c.block(depth + 1); err != nil {
				return err
			}
			if c.pos < len(c.toks) && c.toks[c.pos].kind == psTokOpen {
				c.pos++
				jmp := len(c.code)
				c.code = append(c.code, psInstr{op: opJmp})
				c.code[jz].arg = float64(len(c.code))
				if err := c.block(depth + 1); err != nil {
					return err
				}
				c.code[jmp].arg = float64(len(c.code))
				if c.pos >= len(c.toks) || c.toks[c.pos].kind != psTokOp || c.toks[c.pos].op != "ifelse" {
					return errPS
				}
				c.pos++
			} else {
				c.code[jz].arg = float64(len(c.code))
				if c.pos >= len(c.toks) || c.toks[c.pos].kind != psTokOp || c.toks[c.pos].op != "if" {
					return errPS
				}
				c.pos++
			}
		case psTokOp:
			op, ok := psOps[t.op]
			if !ok {
				return errPS
			}
			c.code = append(c.code, psInstr{op: op})
		}
		if len(c.code) > psMaxCode {
			return errPS
		}
	}
	return nil // unterminated: accept what we have
}

// run executes the program on stack[:n] and returns the new depth.
func (p *psProg) run(stack []float64, n int) int {
	var isBool [psStackMax]bool
	code := p.code
	pc := 0
	steps := 0
	b2f := func(b bool) float64 {
		if b {
			return 1
		}
		return 0
	}
	for pc < len(code) {
		steps++
		if steps > psMaxCode*2 {
			break
		}
		in := code[pc]
		pc++
		need := 0
		switch in.op {
		case opPush, opJmp, opTrue, opFalse:
		case opJz, opAbs, opCeiling, opCos, opCvi, opCvr, opFloor, opLn, opLog, opNeg, opRound, opSin, opSqrt,
			opTruncate, opNot, opDup, opPop:
			need = 1
		default:
			need = 2
		}
		if in.op == opCopy || in.op == opIndex {
			need = 1
		}
		if n < need {
			return n
		}
		switch in.op {
		case opPush:
			if n >= psStackMax {
				return n
			}
			stack[n], isBool[n] = in.arg, false
			n++
		case opJmp:
			pc = int(in.arg)
		case opJz:
			n--
			if stack[n] == 0 {
				pc = int(in.arg)
			}
		case opTrue, opFalse:
			if n >= psStackMax {
				return n
			}
			stack[n], isBool[n] = b2f(in.op == opTrue), true
			n++
		case opAbs:
			stack[n-1] = math.Abs(stack[n-1])
		case opNeg:
			stack[n-1] = -stack[n-1]
		case opCeiling:
			stack[n-1] = math.Ceil(stack[n-1])
		case opFloor:
			stack[n-1] = math.Floor(stack[n-1])
		case opRound:
			stack[n-1] = math.Floor(stack[n-1] + 0.5)
		case opTruncate, opCvi:
			stack[n-1] = math.Trunc(stack[n-1])
		case opCvr:
		case opSqrt:
			if stack[n-1] < 0 {
				stack[n-1] = 0
			}
			stack[n-1] = math.Sqrt(stack[n-1])
		case opSin:
			stack[n-1] = math.Sin(stack[n-1] * math.Pi / 180)
		case opCos:
			stack[n-1] = math.Cos(stack[n-1] * math.Pi / 180)
		case opLn:
			stack[n-1] = math.Log(stack[n-1])
		case opLog:
			stack[n-1] = math.Log10(stack[n-1])
		case opNot:
			if isBool[n-1] {
				stack[n-1] = b2f(stack[n-1] == 0)
			} else {
				stack[n-1] = float64(^int64(stack[n-1]))
			}
		case opDup:
			if n >= psStackMax {
				return n
			}
			stack[n], isBool[n] = stack[n-1], isBool[n-1]
			n++
		case opPop:
			n--
		case opCopy:
			k := int(stack[n-1])
			n--
			if k < 0 || k > n || n+k > psStackMax {
				return n
			}
			copy(stack[n:n+k], stack[n-k:n])
			copy(isBool[n:n+k], isBool[n-k:n])
			n += k
		case opIndex:
			k := int(stack[n-1])
			if k < 0 || k >= n-1 {
				return n
			}
			stack[n-1], isBool[n-1] = stack[n-2-k], isBool[n-2-k]
		default:
			a, b := stack[n-2], stack[n-1]
			ab := isBool[n-2] && isBool[n-1]
			n--
			var r float64
			rb := false
			switch in.op {
			case opAdd:
				r = a + b
			case opSub:
				r = a - b
			case opMul:
				r = a * b
			case opDiv:
				if b == 0 {
					r = 0
				} else {
					r = a / b
				}
			case opIdiv:
				ib := int64(b)
				if ib == 0 {
					r = 0
				} else {
					r = float64(int64(a) / ib)
				}
			case opMod:
				ib := int64(b)
				if ib == 0 {
					r = 0
				} else {
					r = float64(int64(a) % ib)
				}
			case opAtan:
				r = math.Atan2(a, b) * 180 / math.Pi
				if r < 0 {
					r += 360
				}
			case opExp:
				r = math.Pow(a, b)
			case opAnd:
				if ab {
					r, rb = b2f(a != 0 && b != 0), true
				} else {
					r = float64(int64(a) & int64(b))
				}
			case opOr:
				if ab {
					r, rb = b2f(a != 0 || b != 0), true
				} else {
					r = float64(int64(a) | int64(b))
				}
			case opXor:
				if ab {
					r, rb = b2f((a != 0) != (b != 0)), true
				} else {
					r = float64(int64(a) ^ int64(b))
				}
			case opBitshift:
				s := int64(b)
				ia := int64(a)
				switch {
				case s > 63 || s < -63:
					r = 0
				case s >= 0:
					r = float64(int32(ia << uint(s)))
				default:
					r = float64(int32(ia >> uint(-s)))
				}
			case opEq:
				r, rb = b2f(a == b), true
			case opNe:
				r, rb = b2f(a != b), true
			case opGe:
				r, rb = b2f(a >= b), true
			case opGt:
				r, rb = b2f(a > b), true
			case opLe:
				r, rb = b2f(a <= b), true
			case opLt:
				r, rb = b2f(a < b), true
			case opExch:
				stack[n-1], stack[n] = b, a
				isBool[n-1], isBool[n] = isBool[n], isBool[n-1]
				n++
				continue
			case opRoll:
				j := int(b)
				k := int(a)
				n-- // both operands consumed
				if k < 0 || k > n {
					return n
				}
				if k > 0 {
					j %= k
					if j < 0 {
						j += k
					}
					seg := stack[n-k : n]
					segB := isBool[n-k : n]
					rotate(seg, j)
					rotateB(segB, j)
				}
				continue
			}
			if r != r || math.IsInf(r, 0) {
				r = 0
			}
			stack[n-1], isBool[n-1] = r, rb
		}
		if n > 0 {
			if v := stack[n-1]; v != v || math.IsInf(v, 0) {
				stack[n-1] = 0
			}
		}
	}
	return n
}

func rotate(s []float64, j int) {
	if j == 0 || len(s) == 0 || len(s) > psStackMax {
		return
	}
	var tmp [psStackMax]float64
	for i := range s {
		tmp[(i+j)%len(s)] = s[i]
	}
	copy(s, tmp[:len(s)])
}

func rotateB(s []bool, j int) {
	if j == 0 || len(s) == 0 || len(s) > psStackMax {
		return
	}
	var tmp [psStackMax]bool
	for i := range s {
		tmp[(i+j)%len(s)] = s[i]
	}
	copy(s, tmp[:len(s)])
}
