package jbig2

// MQ arithmetic decoder (T.88 Annex E) and the integer / symbol ID decoding
// procedures built on it (Annex A).

type qeEntry struct {
	qe         uint32
	nmps, nlps uint8
	sw         uint8
}

// qeTable is Table E.1.
var qeTable = [47]qeEntry{
	{0x5601, 1, 1, 1}, {0x3401, 2, 6, 0}, {0x1801, 3, 9, 0}, {0x0AC1, 4, 12, 0},
	{0x0521, 5, 29, 0}, {0x0221, 38, 33, 0}, {0x5601, 7, 6, 1}, {0x5401, 8, 14, 0},
	{0x4801, 9, 14, 0}, {0x3801, 10, 14, 0}, {0x3001, 11, 17, 0}, {0x2401, 12, 18, 0},
	{0x1C01, 13, 20, 0}, {0x1601, 29, 21, 0}, {0x5601, 15, 14, 1}, {0x5401, 16, 14, 0},
	{0x5101, 17, 15, 0}, {0x4801, 18, 16, 0}, {0x3801, 19, 17, 0}, {0x3401, 20, 18, 0},
	{0x3001, 21, 19, 0}, {0x2801, 22, 19, 0}, {0x2401, 23, 20, 0}, {0x2201, 24, 21, 0},
	{0x1C01, 25, 22, 0}, {0x1801, 26, 23, 0}, {0x1601, 27, 24, 0}, {0x1401, 28, 25, 0},
	{0x1201, 29, 26, 0}, {0x1101, 30, 27, 0}, {0x0AC1, 31, 28, 0}, {0x09C1, 32, 29, 0},
	{0x08A1, 33, 30, 0}, {0x0521, 34, 31, 0}, {0x0441, 35, 32, 0}, {0x02A1, 36, 33, 0},
	{0x0221, 37, 34, 0}, {0x0141, 38, 35, 0}, {0x0111, 39, 36, 0}, {0x0085, 40, 37, 0},
	{0x0049, 41, 38, 0}, {0x0025, 42, 39, 0}, {0x0015, 43, 40, 0}, {0x0009, 44, 41, 0},
	{0x0005, 45, 42, 0}, {0x0001, 45, 43, 0}, {0x5601, 46, 46, 0},
}

// mq is the MQ decoder state. Context states are bytes holding
// index<<1 | MPS. Reads past the end of data behave as 0xFF bytes, so
// decoding never fails; callers bound the number of decisions.
type mq struct {
	data []byte
	pos  int
	c    uint32
	a    uint32
	ct   int
}

func newMQ(data []byte) *mq {
	m := &mq{data: data}
	m.c = uint32(m.byteAt(0)) << 16
	m.byteIn()
	m.c <<= 7
	m.ct -= 7
	m.a = 0x8000
	return m
}

func (m *mq) byteAt(i int) byte {
	if i < len(m.data) {
		return m.data[i]
	}
	return 0xff
}

func (m *mq) byteIn() {
	if m.byteAt(m.pos) == 0xff {
		b1 := m.byteAt(m.pos + 1)
		if b1 > 0x8f {
			m.c += 0xff00
			m.ct = 8
		} else {
			m.pos++
			m.c += uint32(b1) << 9
			m.ct = 7
		}
	} else {
		m.pos++
		m.c += uint32(m.byteAt(m.pos)) << 8
		m.ct = 8
	}
}

// qeByState maps a context state byte to its Qe value (states past the
// table never occur).
var qeByState = func() (t [256]uint32) {
	for i := range t {
		if i>>1 < len(qeTable) {
			t[i] = qeTable[i>>1].qe
		}
	}
	return
}()

// decode decodes one binary decision in context cx[i]. Hot loops inline
// the common MPS case (see decodeGenericArith) and call decode otherwise.
func (m *mq) decode(cx []byte, i int) int {
	st := cx[i]
	q := &qeTable[st>>1]
	mps := int(st & 1)
	a := m.a - q.qe
	var d int
	if m.c>>16 < q.qe {
		// LPS sub-interval, with conditional exchange.
		if a < q.qe {
			d = mps
			cx[i] = q.nmps<<1 | byte(mps)
		} else {
			d = 1 - mps
			if q.sw != 0 {
				mps = 1 - mps
			}
			cx[i] = q.nlps<<1 | byte(mps)
		}
		a = q.qe
	} else {
		m.c -= q.qe << 16
		if a&0x8000 != 0 {
			m.a = a
			return mps
		}
		if a < q.qe {
			d = 1 - mps
			if q.sw != 0 {
				mps = 1 - mps
			}
			cx[i] = q.nlps<<1 | byte(mps)
		} else {
			d = mps
			cx[i] = q.nmps<<1 | byte(mps)
		}
	}
	for {
		if m.ct == 0 {
			m.byteIn()
		}
		a <<= 1
		m.c <<= 1
		m.ct--
		if a&0x8000 != 0 {
			break
		}
	}
	m.a = a
	return d
}

// intCtx is the context array of one integer arithmetic decoding procedure
// (IADH, IADW, ...): 512 contexts indexed by PREV.
type intCtx [512]byte

// decodeInt runs the integer arithmetic decoding procedure (A.2). ok is
// false for OOB.
func (m *mq) decodeInt(cx *intCtx) (v int64, ok bool) {
	prev := 1
	bit := func() int {
		d := m.decode(cx[:], prev)
		if prev < 256 {
			prev = prev<<1 | d
		} else {
			prev = (prev<<1|d)&511 | 256
		}
		return d
	}
	s := bit()
	var n uint
	var off int64
	switch {
	case bit() == 0:
		n, off = 2, 0
	case bit() == 0:
		n, off = 4, 4
	case bit() == 0:
		n, off = 6, 20
	case bit() == 0:
		n, off = 8, 84
	case bit() == 0:
		n, off = 12, 340
	default:
		n, off = 32, 4436
	}
	for i := uint(0); i < n; i++ {
		v = v<<1 | int64(bit())
	}
	v += off
	if s == 1 {
		if v == 0 {
			return 0, false
		}
		v = -v
	}
	return v, true
}

// decodeIAID runs the symbol ID decoding procedure (A.3) with codeLen bits;
// cx must have 1<<codeLen entries at least.
func (m *mq) decodeIAID(cx []byte, codeLen int) int {
	prev := 1
	for i := 0; i < codeLen; i++ {
		prev = prev<<1 | m.decode(cx, prev)
	}
	return prev - 1<<uint(codeLen)
}
