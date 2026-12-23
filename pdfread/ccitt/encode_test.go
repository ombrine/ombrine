package ccitt

// A small T.4/T.6 encoder used to round-trip bitmaps through the decoder.

type bitWriter struct {
	buf []byte
	n   int // bits written
}

func (w *bitWriter) bit(b int) {
	if w.n&7 == 0 {
		w.buf = append(w.buf, 0)
	}
	if b != 0 {
		w.buf[len(w.buf)-1] |= 0x80 >> uint(w.n&7)
	}
	w.n++
}

func (w *bitWriter) code(s string) {
	for i := 0; i < len(s); i++ {
		w.bit(int(s[i] - '0'))
	}
}

func (w *bitWriter) align() {
	for w.n&7 != 0 {
		w.bit(0)
	}
}

// eol writes an EOL; with alignEnd the EOL is preceded by fill so that it
// ends on a byte boundary.
func (w *bitWriter) eol(alignEnd bool) {
	if alignEnd {
		for (w.n+12)&7 != 0 {
			w.bit(0)
		}
	}
	w.code(codeEOL)
}

var (
	whiteByRun = map[int]string{}
	blackByRun = map[int]string{}
	extByRun   = map[int]string{}
)

func init() {
	for _, c := range whiteCodes {
		whiteByRun[c.run] = c.code
	}
	for _, c := range blackCodes {
		blackByRun[c.run] = c.code
	}
	for _, c := range extMakeupCodes {
		extByRun[c.run] = c.code
	}
}

func (w *bitWriter) run(n int, black bool) {
	tab := whiteByRun
	if black {
		tab = blackByRun
	}
	for n >= 2560 {
		w.code(extByRun[2560])
		n -= 2560
	}
	if n >= 64 {
		m := n / 64 * 64
		if m <= 1728 {
			w.code(tab[m])
		} else {
			w.code(extByRun[m])
		}
		n -= m
	}
	w.code(tab[n])
}

// changes returns the colour-change positions of a row (bool per pixel,
// true = black) followed by sentinels.
func changes(row []bool) []int {
	var c []int
	prev := false
	for i, b := range row {
		if b != prev {
			c = append(c, i)
			prev = b
		}
	}
	n := len(row)
	return append(c, n, n, n)
}

func encode1D(w *bitWriter, row []bool) {
	if len(row) == 0 {
		return
	}
	pos, black := 0, false
	for _, x := range changes(row) {
		if x >= len(row) {
			break
		}
		w.run(x-pos, black)
		pos = x
		black = !black
	}
	w.run(len(row)-pos, black)
}

func encode2D(w *bitWriter, row []bool, ref []int) {
	cols := len(row)
	cl := changes(row)
	a0, color := -1, 0
	ai, bi := 0, 0
	for a0 < cols {
		for ai < len(cl)-2 && (cl[ai] <= a0 || ai&1 != color) {
			ai++
		}
		a1, a2 := cl[ai], cl[ai+1]
		if bi > 0 {
			bi--
		}
		for bi < len(ref)-2 && (ref[bi] <= a0 || bi&1 != color) {
			bi++
		}
		b1, b2 := ref[bi], ref[bi+1]
		switch {
		case b2 < a1:
			w.code("0001")
			a0 = b2
		case a1-b1 >= -3 && a1-b1 <= 3:
			w.code([]string{"0000010", "000010", "010", "1", "011", "000011", "0000011"}[a1-b1+3])
			a0 = a1
			color ^= 1
		default:
			w.code("001")
			s := a0
			if s < 0 {
				s = 0
			}
			w.run(a1-s, color == 1)
			w.run(a2-a1, color == 0)
			a0 = a2
		}
		if ai > 0 {
			ai--
		}
	}
}

type encOpts struct {
	K         int
	EOL       bool
	ByteAlign bool
	EOB       bool
}

func encode(img [][]bool, cols int, o encOpts) []byte {
	w := &bitWriter{}
	ref := []int{cols, cols, cols}
	for y, row := range img {
		oneD := o.K == 0 || (o.K > 0 && y%o.K == 0)
		if o.EOL {
			w.eol(o.ByteAlign)
		} else if o.ByteAlign {
			w.align()
		}
		if o.K > 0 {
			if oneD {
				w.bit(1)
			} else {
				w.bit(0)
			}
		}
		if o.K < 0 || !oneD {
			encode2D(w, row, ref)
		} else {
			encode1D(w, row)
		}
		ref = changes(row)
	}
	if o.EOB {
		if o.K < 0 {
			w.code(codeEOL)
			w.code(codeEOL)
		} else {
			for i := 0; i < 6; i++ {
				w.code(codeEOL)
				if o.K > 0 {
					w.bit(1)
				}
			}
		}
	}
	return w.buf
}

func pack(img [][]bool, cols int) []byte {
	stride := (cols + 7) / 8
	out := make([]byte, stride*len(img))
	for y, row := range img {
		for x, b := range row {
			if b {
				out[y*stride+x/8] |= 0x80 >> uint(x%8)
			}
		}
	}
	return out
}
