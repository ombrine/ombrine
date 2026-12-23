package netload

// WHATWG Encoding Standard decoders and encoders.
//
// golang.org/x/text implements the same encodings but differs from the
// Encoding Standard in error recovery (which bytes are consumed by an
// invalid sequence), in a few index entries (gb18030 Private Use and
// GB18030-2022 code points, single-byte C1 controls) and in its encoders
// (x/text's EUC-JP encodes JIS X 0212, its Shift_JIS and Big5 encoders pick
// other pointers, GBK has no euro byte). Browsers follow the standard, and
// so do WPT's encoding tests, so the decoders and encoders here implement
// the standard's algorithms directly. The multi-byte indexes are derived
// once, lazily, from x/text's decoders (whose tables are linked in anyway)
// and corrected with whatwgenc_tables.go; whatwgenc_test.go checks the
// result against the standard's index files when they are available.

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

// EncodingForLabel implements the Encoding Standard's "get an encoding":
// it strips leading and trailing ASCII whitespace (TAB, LF, FF, CR and
// SPACE, nothing else), matches the label ASCII case-insensitively against
// the standard's label table, and returns the canonical encoding name
// ("UTF-8", "windows-1252", "Shift_JIS", "replacement", ...).
func EncodingForLabel(label string) (string, bool) {
	label = strings.Trim(label, "\t\n\f\r ")
	if label == "" || len(label) > 32 {
		return "", false
	}
	var buf [32]byte
	for i := 0; i < len(label); i++ {
		c := label[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[i] = c
	}
	name, ok := whatwgLabels[string(buf[:len(label)])]
	return name, ok
}

// OutputEncoding implements "get an output encoding": replacement,
// UTF-16BE and UTF-16LE become UTF-8 (URL parsing and form submission).
func OutputEncoding(name string) string {
	switch name {
	case "replacement", "UTF-16BE", "UTF-16LE", "":
		return "UTF-8"
	}
	return name
}

// ---------------------------------------------------------------------------
// Indexes

// mbIndex is a multi-byte index: pointer → code point (0 = no mapping) and
// the sorted reverse map (code point << 32 | pointer, first pointer only).
type mbIndex struct {
	once sync.Once
	fwd  []rune
	rev  []uint64
}

func (x *mbIndex) codePoint(p int) rune {
	if p < 0 || p >= len(x.fwd) {
		return 0
	}
	return x.fwd[p]
}

// pointer returns the index pointer for cp (the first one), or -1.
func (x *mbIndex) pointer(cp rune) int {
	return revLookup(x.rev, cp)
}

func revLookup(rev []uint64, cp rune) int {
	k := uint64(cp) << 32
	i, _ := slices.BinarySearch(rev, k)
	if i < len(rev) && rev[i]>>32 == uint64(cp) {
		return int(uint32(rev[i]))
	}
	return -1
}

// buildRev builds a reverse map over the pointers for which keep is true
// (nil keeps all), keeping the first pointer of each code point.
func buildRev(fwd []rune, keep func(p int) bool) []uint64 {
	rev := make([]uint64, 0, len(fwd))
	for p, cp := range fwd {
		if cp != 0 && (keep == nil || keep(p)) {
			rev = append(rev, uint64(cp)<<32|uint64(p))
		}
	}
	slices.Sort(rev)
	out := rev[:0]
	for _, v := range rev {
		if len(out) > 0 && out[len(out)-1]>>32 == v>>32 {
			continue
		}
		out = append(out, v)
	}
	return slices.Clip(out)
}

// deriveIndex decodes n pointers with an x/text decoder; seq writes the
// byte sequence of pointer p into b and returns its length.
func deriveIndex(t transform.Transformer, n int, seq func(p int, b []byte) int) []rune {
	fwd := make([]rune, n)
	var src [4]byte
	var dst [16]byte
	for p := 0; p < n; p++ {
		k := seq(p, src[:])
		if k == 0 {
			continue
		}
		t.Reset()
		nd, _, err := t.Transform(dst[:], src[:k], true)
		if err != nil {
			continue
		}
		r, size := utf8.DecodeRune(dst[:nd])
		if size != nd || r == utf8.RuneError {
			continue
		}
		fwd[p] = r
	}
	return fwd
}

var (
	idxGB18030 mbIndex
	idxBig5    mbIndex
	idxJIS0208 mbIndex
	idxJIS0212 mbIndex
	idxEUCKR   mbIndex

	revShiftJIS []uint64 // index jis0208 without pointers 8272..8835
	revBig5Enc  []uint64 // index Big5 without pointers below 5024
)

func gb18030Index() *mbIndex {
	x := &idxGB18030
	x.once.Do(func() {
		x.fwd = deriveIndex(simplifiedchinese.GB18030.NewDecoder(), 23940, func(p int, b []byte) int {
			t := p % 190
			if t < 0x3F {
				t += 0x40
			} else {
				t += 0x41
			}
			b[0], b[1] = byte(p/190+0x81), byte(t)
			return 2
		})
		for _, r := range gb18030Patches {
			for i := 0; i < int(r[2]); i++ {
				x.fwd[int(r[0])+i] = rune(r[1]) + rune(i)
			}
		}
		x.rev = buildRev(x.fwd, nil)
	})
	return x
}

func big5Index() *mbIndex {
	x := &idxBig5
	x.once.Do(func() {
		x.fwd = deriveIndex(traditionalchinese.Big5.NewDecoder(), 19782, func(p int, b []byte) int {
			t := p % 157
			if t < 0x3F {
				t += 0x40
			} else {
				t += 0x62
			}
			b[0], b[1] = byte(p/157+0x81), byte(t)
			return 2
		})
		x.rev = buildRev(x.fwd, nil)
		revBig5Enc = buildRev(x.fwd, func(p int) bool { return p >= (0xA1-0x81)*157 })
	})
	return x
}

func jis0208Index() *mbIndex {
	x := &idxJIS0208
	x.once.Do(func() {
		x.fwd = deriveIndex(japanese.ShiftJIS.NewDecoder(), 11104, func(p int, b []byte) int {
			if p >= 8836 && p <= 10715 {
				return 0 // EUDC: handled by the Shift_JIS decoder, not in the index
			}
			l, t := p/188, p%188
			if l < 0x1F {
				l += 0x81
			} else {
				l += 0xC1
			}
			if t < 0x3F {
				t += 0x40
			} else {
				t += 0x41
			}
			b[0], b[1] = byte(l), byte(t)
			return 2
		})
		x.rev = buildRev(x.fwd, nil)
		revShiftJIS = buildRev(x.fwd, func(p int) bool { return p < 8272 || p > 8835 })
	})
	return x
}

func jis0212Index() *mbIndex {
	x := &idxJIS0212
	x.once.Do(func() {
		x.fwd = deriveIndex(japanese.EUCJP.NewDecoder(), 94*94, func(p int, b []byte) int {
			b[0], b[1], b[2] = 0x8F, byte(p/94+0xA1), byte(p%94+0xA1)
			return 3
		})
	})
	return x
}

func eucKRIndex() *mbIndex {
	x := &idxEUCKR
	x.once.Do(func() {
		x.fwd = deriveIndex(korean.EUCKR.NewDecoder(), 23940, func(p int, b []byte) int {
			b[0], b[1] = byte(p/190+0x81), byte(p%190+0x41)
			return 2
		})
		x.rev = buildRev(x.fwd, nil)
	})
	return x
}

// gb18030RangesCodePoint implements "index gb18030 ranges code point"
// (-1 = null).
func gb18030RangesCodePoint(p int) rune {
	if p > 39419 && p < 189000 || p > 1237575 {
		return -1
	}
	if p == 7457 {
		return 0xE7C7
	}
	i := len(gb18030Ranges) - 1
	for lo, hi := 0, len(gb18030Ranges); lo < hi; {
		m := (lo + hi) / 2
		if int(gb18030Ranges[m][0]) <= p {
			i, lo = m, m+1
		} else {
			hi = m
		}
	}
	return rune(int(gb18030Ranges[i][1]) + p - int(gb18030Ranges[i][0]))
}

// gb18030RangesPointer implements "index gb18030 ranges pointer".
func gb18030RangesPointer(cp rune) int {
	if cp == 0xE7C7 {
		return 7457
	}
	i := 0
	for lo, hi := 0, len(gb18030Ranges); lo < hi; {
		m := (lo + hi) / 2
		if rune(gb18030Ranges[m][1]) <= cp {
			i, lo = m, m+1
		} else {
			hi = m
		}
	}
	return int(gb18030Ranges[i][0]) + int(cp) - int(gb18030Ranges[i][1])
}

// gb18030EncoderPUA is the gb18030 encoder's side table for the Private
// Use code points that GB18030-2022 moved off two-byte sequences.
var gb18030EncoderPUA = map[rune][2]byte{
	0xE78D: {0xA6, 0xD9}, 0xE78E: {0xA6, 0xDA}, 0xE78F: {0xA6, 0xDB}, 0xE790: {0xA6, 0xDC},
	0xE791: {0xA6, 0xDD}, 0xE792: {0xA6, 0xDE}, 0xE793: {0xA6, 0xDF}, 0xE794: {0xA6, 0xEC},
	0xE795: {0xA6, 0xED}, 0xE796: {0xA6, 0xF3}, 0xE81E: {0xFE, 0x59}, 0xE826: {0xFE, 0x61},
	0xE82B: {0xFE, 0x66}, 0xE82C: {0xFE, 0x67}, 0xE832: {0xFE, 0x6D}, 0xE843: {0xFE, 0x7E},
	0xE854: {0xFE, 0x90}, 0xE864: {0xFE, 0xA0},
}

// isoKatakana is index ISO-2022-JP katakana (U+FF61..U+FF9F → fullwidth).
var isoKatakana = [63]uint16{
	0x3002, 0x300C, 0x300D, 0x3001, 0x30FB, 0x30F2, 0x30A1, 0x30A3, 0x30A5, 0x30A7, 0x30A9, 0x30E3, 0x30E5, 0x30E7, 0x30C3, 0x30FC,
	0x30A2, 0x30A4, 0x30A6, 0x30A8, 0x30AA, 0x30AB, 0x30AD, 0x30AF, 0x30B1, 0x30B3, 0x30B5, 0x30B7, 0x30B9, 0x30BB, 0x30BD, 0x30BF,
	0x30C1, 0x30C4, 0x30C6, 0x30C8, 0x30CA, 0x30CB, 0x30CC, 0x30CD, 0x30CE, 0x30CF, 0x30D2, 0x30D5, 0x30D8, 0x30DB, 0x30DE, 0x30DF,
	0x30E0, 0x30E1, 0x30E2, 0x30E4, 0x30E6, 0x30E8, 0x30E9, 0x30EA, 0x30EB, 0x30EC, 0x30ED, 0x30EF, 0x30F3, 0x309B, 0x309C,
}

// ---------------------------------------------------------------------------
// Decoders

type encKind uint8

const (
	kindNone encKind = iota
	kindUTF8
	kindUTF16BE
	kindUTF16LE
	kindSingleByte
	kindXUserDefined
	kindGB18030 // also GBK (same decoder)
	kindBig5
	kindEUCJP
	kindISO2022JP
	kindShiftJIS
	kindEUCKR
	kindReplacement
)

func kindOf(name string) (encKind, *[128]uint16) {
	switch name {
	case "UTF-8":
		return kindUTF8, nil
	case "UTF-16BE":
		return kindUTF16BE, nil
	case "UTF-16LE":
		return kindUTF16LE, nil
	case "x-user-defined":
		return kindXUserDefined, nil
	case "GBK", "gb18030":
		return kindGB18030, nil
	case "Big5":
		return kindBig5, nil
	case "EUC-JP":
		return kindEUCJP, nil
	case "ISO-2022-JP":
		return kindISO2022JP, nil
	case "Shift_JIS":
		return kindShiftJIS, nil
	case "EUC-KR":
		return kindEUCKR, nil
	case "replacement":
		return kindReplacement, nil
	case "ISO-8859-8-I":
		return kindSingleByte, singleByteIndex["ISO-8859-8"]
	}
	if t := singleByteIndex[name]; t != nil {
		return kindSingleByte, t
	}
	return kindNone, nil
}

// ISO-2022-JP decoder states.
const (
	isoASCII = iota
	isoRoman
	isoKatakanaSt
	isoLeadByte
	isoTrailByte
	isoEscStart
	isoEsc
)

// Decoder is a streaming WHATWG decoder for one encoding. It implements
// every encoding but UTF-8 (use DecodeUTF8 or a UTF-8 decoder of your own)
// and does no BOM handling: callers strip a BOM as the standard's "decode"
// or TextDecoder require. The zero value is not usable; use NewDecoder.
type Decoder struct {
	kind encKind
	sb   *[128]uint16

	// gb18030 first/second/third; the leading byte of Big5, EUC-JP,
	// Shift_JIS, EUC-KR and ISO-2022-JP.
	first, second, third byte
	jis0212              bool

	isoState, isoOutState uint8
	isoOutput             bool

	u16Lead    int  // -1: none
	u16LeadSur rune // 0: none
	replErr    bool
	finished   bool
}

// NewDecoder returns a decoder for a canonical encoding name, or nil for
// UTF-8 and unknown names.
func NewDecoder(name string) *Decoder {
	k, sb := kindOf(name)
	if k == kindNone || k == kindUTF8 {
		return nil
	}
	d := &Decoder{kind: k, sb: sb, u16Lead: -1}
	switch k {
	case kindGB18030:
		gb18030Index()
	case kindBig5:
		big5Index()
	case kindEUCJP:
		jis0208Index()
		jis0212Index()
	case kindISO2022JP, kindShiftJIS:
		jis0208Index()
	case kindEUCKR:
		eucKRIndex()
	}
	return d
}

// Reset returns the decoder to its initial state.
func (d *Decoder) Reset() {
	*d = Decoder{kind: d.kind, sb: d.sb, u16Lead: -1}
}

// handler results besides code points.
const (
	resCont     = -1
	resErr      = -2
	resFinished = -3
	eoq         = -1 // end-of-queue "byte"
)

// pushback is the "restore to ioQueue" stack (LIFO; the last element is
// read next).
type pushback struct {
	b [3]byte
	n int
}

func (q *pushback) restore(bs ...byte) {
	for i := len(bs) - 1; i >= 0; i-- {
		if q.n < len(q.b) {
			q.b[q.n] = bs[i]
			q.n++
		}
	}
}

// Decode appends the UTF-8 decoding of src to dst. With flush, the end of
// the stream is processed (pending partial sequences become errors) and
// the decoder is reset. Errors append U+FFFD, or, with fatal, stop decoding
// and return ok=false (the decoder state is then unspecified; Reset it).
func (d *Decoder) Decode(dst, src []byte, flush, fatal bool) (out []byte, ok bool) {
	var q pushback
	i := 0
	var extra rune
	for {
		b := eoq
		switch {
		case q.n > 0:
			q.n--
			b = int(q.b[q.n])
		case i < len(src):
			b = int(src[i])
			i++
		case !flush:
			return dst, true
		}
		if d.finished {
			if b == eoq {
				d.Reset()
				return dst, true
			}
			continue // replacement: input after the error is ignored
		}
		r := d.handle(b, &q, &extra)
		switch {
		case r >= 0:
			dst = utf8.AppendRune(dst, r)
			if extra != 0 {
				dst = utf8.AppendRune(dst, extra)
				extra = 0
			}
		case r == resErr:
			if fatal {
				return dst, false
			}
			dst = append(dst, "\uFFFD"...)
		case r == resFinished:
			if b == eoq {
				d.Reset()
				return dst, true
			}
			d.finished = true
		}
		if b == eoq && r != resErr {
			d.Reset()
			return dst, true
		}
	}
}

func isASCIIByte(b int) bool { return b >= 0 && b <= 0x7F }

func (d *Decoder) handle(b int, q *pushback, extra *rune) rune {
	switch d.kind {
	case kindSingleByte:
		if b == eoq {
			return resFinished
		}
		if b < 0x80 {
			return rune(b)
		}
		if cp := d.sb[b-0x80]; cp != 0 {
			return rune(cp)
		}
		return resErr
	case kindXUserDefined:
		if b == eoq {
			return resFinished
		}
		if b < 0x80 {
			return rune(b)
		}
		return rune(0xF780 + b - 0x80)
	case kindReplacement:
		if b == eoq {
			return resFinished
		}
		if !d.replErr {
			d.replErr = true
			d.finished = true
			return resErr
		}
		return resFinished
	case kindUTF16BE, kindUTF16LE:
		return d.utf16(b, q)
	case kindGB18030:
		return d.gb18030(b, q)
	case kindBig5:
		return d.big5(b, q, extra)
	case kindEUCJP:
		return d.eucJP(b, q)
	case kindISO2022JP:
		return d.iso2022JP(b, q)
	case kindShiftJIS:
		return d.shiftJIS(b, q)
	case kindEUCKR:
		return d.eucKR(b, q)
	}
	return resFinished
}

func (d *Decoder) utf16(b int, q *pushback) rune {
	if b == eoq {
		if d.u16Lead >= 0 || d.u16LeadSur != 0 {
			d.u16Lead, d.u16LeadSur = -1, 0
			return resErr
		}
		return resFinished
	}
	if d.u16Lead < 0 {
		d.u16Lead = b
		return resCont
	}
	var cu rune
	if d.kind == kindUTF16BE {
		cu = rune(d.u16Lead)<<8 | rune(b)
	} else {
		cu = rune(b)<<8 | rune(d.u16Lead)
	}
	d.u16Lead = -1
	if ls := d.u16LeadSur; ls != 0 {
		d.u16LeadSur = 0
		if cu >= 0xDC00 && cu <= 0xDFFF {
			return 0x10000 + (ls-0xD800)<<10 + (cu - 0xDC00)
		}
		b1, b2 := byte(cu>>8), byte(cu)
		if d.kind == kindUTF16BE {
			q.restore(b1, b2)
		} else {
			q.restore(b2, b1)
		}
		return resErr
	}
	if cu >= 0xD800 && cu <= 0xDBFF {
		d.u16LeadSur = cu
		return resCont
	}
	if cu >= 0xDC00 && cu <= 0xDFFF {
		return resErr
	}
	return cu
}

func (d *Decoder) gb18030(b int, q *pushback) rune {
	if b == eoq {
		if d.first == 0 && d.second == 0 && d.third == 0 {
			return resFinished
		}
		d.first, d.second, d.third = 0, 0, 0
		return resErr
	}
	if d.third != 0 {
		if b < 0x30 || b > 0x39 {
			q.restore(d.second, d.third, byte(b))
			d.first, d.second, d.third = 0, 0, 0
			return resErr
		}
		p := (int(d.first)-0x81)*(10*126*10) + (int(d.second)-0x30)*(10*126) + (int(d.third)-0x81)*10 + b - 0x30
		d.first, d.second, d.third = 0, 0, 0
		cp := gb18030RangesCodePoint(p)
		if cp < 0 {
			return resErr
		}
		return cp
	}
	if d.second != 0 {
		if b >= 0x81 && b <= 0xFE {
			d.third = byte(b)
			return resCont
		}
		q.restore(d.second, byte(b))
		d.first, d.second = 0, 0
		return resErr
	}
	if d.first != 0 {
		if b >= 0x30 && b <= 0x39 {
			d.second = byte(b)
			return resCont
		}
		lead := int(d.first)
		d.first = 0
		off := 0x41
		if b < 0x7F {
			off = 0x40
		}
		if b >= 0x40 && b <= 0x7E || b >= 0x80 && b <= 0xFE {
			if cp := idxGB18030.codePoint((lead-0x81)*190 + b - off); cp != 0 {
				return cp
			}
		}
		if isASCIIByte(b) {
			q.restore(byte(b))
		}
		return resErr
	}
	if isASCIIByte(b) {
		return rune(b)
	}
	if b == 0x80 {
		return 0x20AC
	}
	if b >= 0x81 && b <= 0xFE {
		d.first = byte(b)
		return resCont
	}
	return resErr
}

func (d *Decoder) big5(b int, q *pushback, extra *rune) rune {
	if b == eoq {
		if d.first != 0 {
			d.first = 0
			return resErr
		}
		return resFinished
	}
	if d.first != 0 {
		lead := int(d.first)
		d.first = 0
		off := 0x62
		if b < 0x7F {
			off = 0x40
		}
		if b >= 0x40 && b <= 0x7E || b >= 0xA1 && b <= 0xFE {
			p := (lead-0x81)*157 + b - off
			switch p {
			case 1133:
				*extra = 0x0304
				return 0x00CA
			case 1135:
				*extra = 0x030C
				return 0x00CA
			case 1164:
				*extra = 0x0304
				return 0x00EA
			case 1166:
				*extra = 0x030C
				return 0x00EA
			}
			if cp := idxBig5.codePoint(p); cp != 0 {
				return cp
			}
		}
		if isASCIIByte(b) {
			q.restore(byte(b))
		}
		return resErr
	}
	if isASCIIByte(b) {
		return rune(b)
	}
	if b >= 0x81 && b <= 0xFE {
		d.first = byte(b)
		return resCont
	}
	return resErr
}

func (d *Decoder) eucJP(b int, q *pushback) rune {
	if b == eoq {
		if d.first != 0 {
			d.first = 0
			d.jis0212 = false
			return resErr
		}
		return resFinished
	}
	if d.first == 0x8E && b >= 0xA1 && b <= 0xDF {
		d.first = 0
		return rune(0xFF61 - 0xA1 + b)
	}
	if d.first == 0x8F && b >= 0xA1 && b <= 0xFE {
		d.jis0212 = true
		d.first = byte(b)
		return resCont
	}
	if d.first != 0 {
		lead := int(d.first)
		d.first = 0
		var cp rune
		if lead >= 0xA1 && lead <= 0xFE && b >= 0xA1 && b <= 0xFE {
			p := (lead-0xA1)*94 + b - 0xA1
			if d.jis0212 {
				cp = idxJIS0212.codePoint(p)
			} else {
				cp = idxJIS0208.codePoint(p)
			}
		}
		d.jis0212 = false
		if cp != 0 {
			return cp
		}
		if isASCIIByte(b) {
			q.restore(byte(b))
		}
		return resErr
	}
	if isASCIIByte(b) {
		return rune(b)
	}
	if b == 0x8E || b == 0x8F || b >= 0xA1 && b <= 0xFE {
		d.first = byte(b)
		return resCont
	}
	return resErr
}

func (d *Decoder) iso2022JP(b int, q *pushback) rune {
	switch d.isoState {
	case isoASCII, isoRoman, isoKatakanaSt, isoLeadByte:
		if b == 0x1B {
			d.isoState = isoEscStart
			return resCont
		}
		if b == eoq {
			return resFinished
		}
		d.isoOutput = false
		switch d.isoState {
		case isoASCII:
			if b <= 0x7F && b != 0x0E && b != 0x0F {
				return rune(b)
			}
		case isoRoman:
			switch {
			case b == 0x5C:
				return 0xA5
			case b == 0x7E:
				return 0x203E
			case b <= 0x7F && b != 0x0E && b != 0x0F:
				return rune(b)
			}
		case isoKatakanaSt:
			if b >= 0x21 && b <= 0x5F {
				return rune(0xFF61 - 0x21 + b)
			}
		case isoLeadByte:
			if b >= 0x21 && b <= 0x7E {
				d.first = byte(b)
				d.isoState = isoTrailByte
				return resCont
			}
		}
		return resErr
	case isoTrailByte:
		if b == 0x1B {
			d.isoState = isoEscStart
			return resErr
		}
		d.isoState = isoLeadByte
		if b >= 0x21 && b <= 0x7E {
			cp := idxJIS0208.codePoint((int(d.first)-0x21)*94 + b - 0x21)
			if cp == 0 {
				return resErr
			}
			return cp
		}
		return resErr
	case isoEscStart:
		if b == 0x24 || b == 0x28 {
			d.first = byte(b)
			d.isoState = isoEsc
			return resCont
		}
		if b != eoq {
			q.restore(byte(b))
		}
		d.isoOutput = false
		d.isoState = d.isoOutState
		return resErr
	case isoEsc:
		lead := d.first
		d.first = 0
		st := -1
		switch {
		case lead == 0x28 && b == 0x42:
			st = isoASCII
		case lead == 0x28 && b == 0x4A:
			st = isoRoman
		case lead == 0x28 && b == 0x49:
			st = isoKatakanaSt
		case lead == 0x24 && (b == 0x40 || b == 0x42):
			st = isoLeadByte
		}
		if st >= 0 {
			d.isoState, d.isoOutState = uint8(st), uint8(st)
			out := d.isoOutput
			d.isoOutput = true
			if !out {
				return resCont
			}
			return resErr
		}
		if b == eoq {
			q.restore(lead)
		} else {
			q.restore(lead, byte(b))
		}
		d.isoOutput = false
		d.isoState = d.isoOutState
		return resErr
	}
	return resErr
}

func (d *Decoder) shiftJIS(b int, q *pushback) rune {
	if b == eoq {
		if d.first != 0 {
			d.first = 0
			return resErr
		}
		return resFinished
	}
	if d.first != 0 {
		lead := int(d.first)
		d.first = 0
		off := 0x41
		if b < 0x7F {
			off = 0x40
		}
		loff := 0xC1
		if lead < 0xA0 {
			loff = 0x81
		}
		if b >= 0x40 && b <= 0x7E || b >= 0x80 && b <= 0xFC {
			p := (lead-loff)*188 + b - off
			if p >= 8836 && p <= 10715 {
				return rune(0xE000 - 8836 + p)
			}
			if cp := idxJIS0208.codePoint(p); cp != 0 {
				return cp
			}
		}
		if isASCIIByte(b) {
			q.restore(byte(b))
		}
		return resErr
	}
	if isASCIIByte(b) || b == 0x80 {
		return rune(b)
	}
	if b >= 0xA1 && b <= 0xDF {
		return rune(0xFF61 - 0xA1 + b)
	}
	if b >= 0x81 && b <= 0x9F || b >= 0xE0 && b <= 0xFC {
		d.first = byte(b)
		return resCont
	}
	return resErr
}

func (d *Decoder) eucKR(b int, q *pushback) rune {
	if b == eoq {
		if d.first != 0 {
			d.first = 0
			return resErr
		}
		return resFinished
	}
	if d.first != 0 {
		lead := int(d.first)
		d.first = 0
		if b >= 0x41 && b <= 0xFE {
			if cp := idxEUCKR.codePoint((lead-0x81)*190 + b - 0x41); cp != 0 {
				return cp
			}
		}
		if isASCIIByte(b) {
			q.restore(byte(b))
		}
		return resErr
	}
	if isASCIIByte(b) {
		return rune(b)
	}
	if b >= 0x81 && b <= 0xFE {
		d.first = byte(b)
		return resCont
	}
	return resErr
}

// DecodeBytes decodes a whole buffer with a canonical encoding name (no BOM
// handling), replacing errors with U+FFFD. ok is false for unknown names.
func DecodeBytes(b []byte, name string) (string, bool) {
	if name == "UTF-8" {
		return DecodeUTF8(b), true
	}
	d := NewDecoder(name)
	if d == nil {
		return "", false
	}
	out, _ := d.Decode(make([]byte, 0, len(b)+len(b)/2+4), b, true, false)
	return string(out), true
}

// ---------------------------------------------------------------------------
// Encoders

// Encoder is a WHATWG encoder for one output encoding. The zero value is
// not usable; use NewEncoder.
type Encoder struct {
	kind     encKind
	sb       *[128]uint16
	gbk      bool
	isoState uint8 // ISO-2022-JP encoder state: isoASCII, isoRoman or isoLeadByte (jis0208)
}

// NewEncoder returns an encoder for a canonical encoding name, or nil for
// names that have no encoder (replacement, UTF-16BE/LE: use
// OutputEncoding first) and unknown names.
func NewEncoder(name string) *Encoder {
	k, sb := kindOf(name)
	switch k {
	case kindNone, kindReplacement, kindUTF16BE, kindUTF16LE:
		return nil
	case kindGB18030:
		gb18030Index()
	case kindBig5:
		big5Index()
	case kindEUCJP, kindISO2022JP, kindShiftJIS:
		jis0208Index()
	case kindEUCKR:
		eucKRIndex()
	}
	return &Encoder{kind: k, sb: sb, gbk: name == "GBK"}
}

// Encode appends the encoding of s to dst. For each code point the
// encoding cannot represent, it appends the result of onErr(dst, cp) (the
// bytes onErr adds must be ASCII other than 0x0E, 0x0F, 0x1B, 0x5C and
// 0x7E, see "encode or fail"). The end of the stream is processed after s,
// so an ISO-2022-JP encoder returns to ASCII. Invalid UTF-8 in s is
// treated as U+FFFD.
func (e *Encoder) Encode(dst []byte, s string, onErr func(dst []byte, cp rune) []byte) []byte {
	for _, r := range s {
		dst = e.encodeRune(dst, r, onErr)
	}
	if e.kind == kindISO2022JP && e.isoState != isoASCII {
		e.isoState = isoASCII
		dst = append(dst, 0x1B, 0x28, 0x42)
	}
	return dst
}

func (e *Encoder) encodeRune(dst []byte, r rune, onErr func([]byte, rune) []byte) []byte {
	if r < 0x80 && e.kind != kindISO2022JP {
		return append(dst, byte(r))
	}
	switch e.kind {
	case kindUTF8:
		return utf8.AppendRune(dst, r)
	case kindSingleByte:
		for i, cp := range e.sb {
			if rune(cp) == r {
				return append(dst, byte(0x80+i))
			}
		}
	case kindXUserDefined:
		if r >= 0xF780 && r <= 0xF7FF {
			return append(dst, byte(r-0xF780+0x80))
		}
	case kindGB18030:
		if r == 0xE5E5 {
			break
		}
		if e.gbk && r == 0x20AC {
			return append(dst, 0x80)
		}
		if b, ok := gb18030EncoderPUA[r]; ok {
			return append(dst, b[0], b[1])
		}
		if p := idxGB18030.pointer(r); p >= 0 {
			t := p % 190
			off := 0x41
			if t < 0x3F {
				off = 0x40
			}
			return append(dst, byte(p/190+0x81), byte(t+off))
		}
		if e.gbk || r >= 0xD800 && r <= 0xDFFF {
			break
		}
		p := gb18030RangesPointer(r)
		b1 := p / (10 * 126 * 10)
		p %= 10 * 126 * 10
		b2 := p / (10 * 126)
		p %= 10 * 126
		return append(dst, byte(b1+0x81), byte(b2+0x30), byte(p/10+0x81), byte(p%10+0x30))
	case kindBig5:
		p := -1
		switch r {
		case 0x2550, 0x255E, 0x2561, 0x256A, 0x5341, 0x5345:
			for q := len(idxBig5.fwd) - 1; q >= (0xA1-0x81)*157; q-- {
				if idxBig5.fwd[q] == r {
					p = q
					break
				}
			}
		default:
			p = revLookup(revBig5Enc, r)
		}
		if p >= 0 {
			t := p % 157
			off := 0x62
			if t < 0x3F {
				off = 0x40
			}
			return append(dst, byte(p/157+0x81), byte(t+off))
		}
	case kindEUCJP:
		switch {
		case r == 0xA5:
			return append(dst, 0x5C)
		case r == 0x203E:
			return append(dst, 0x7E)
		case r >= 0xFF61 && r <= 0xFF9F:
			return append(dst, 0x8E, byte(r-0xFF61+0xA1))
		case r == 0x2212:
			r = 0xFF0D
		}
		if p := idxJIS0208.pointer(r); p >= 0 {
			return append(dst, byte(p/94+0xA1), byte(p%94+0xA1))
		}
	case kindShiftJIS:
		switch {
		case r == 0x80:
			return append(dst, 0x80)
		case r == 0xA5:
			return append(dst, 0x5C)
		case r == 0x203E:
			return append(dst, 0x7E)
		case r >= 0xFF61 && r <= 0xFF9F:
			return append(dst, byte(r-0xFF61+0xA1))
		case r == 0x2212:
			r = 0xFF0D
		}
		if p := revLookup(revShiftJIS, r); p >= 0 {
			l, t := p/188, p%188
			loff, off := 0xC1, 0x41
			if l < 0x1F {
				loff = 0x81
			}
			if t < 0x3F {
				off = 0x40
			}
			return append(dst, byte(l+loff), byte(t+off))
		}
	case kindEUCKR:
		if p := idxEUCKR.pointer(r); p >= 0 {
			return append(dst, byte(p/190+0x81), byte(p%190+0x41))
		}
	case kindISO2022JP:
		return e.iso2022JP(dst, r, onErr)
	}
	return onErr(dst, r)
}

func (e *Encoder) iso2022JP(dst []byte, r rune, onErr func([]byte, rune) []byte) []byte {
	// Each "restore codePoint to ioQueue" switches state, so the loop runs
	// at most three times.
	for range 4 {
		if (e.isoState == isoASCII || e.isoState == isoRoman) && (r == 0x0E || r == 0x0F || r == 0x1B) {
			return onErr(dst, 0xFFFD)
		}
		if e.isoState == isoASCII && r < 0x80 {
			return append(dst, byte(r))
		}
		if e.isoState == isoRoman {
			switch {
			case r < 0x80 && r != 0x5C && r != 0x7E:
				return append(dst, byte(r))
			case r == 0xA5:
				return append(dst, 0x5C)
			case r == 0x203E:
				return append(dst, 0x7E)
			}
		}
		if r < 0x80 && e.isoState != isoASCII {
			e.isoState = isoASCII
			dst = append(dst, 0x1B, 0x28, 0x42)
			continue
		}
		if (r == 0xA5 || r == 0x203E) && e.isoState != isoRoman {
			e.isoState = isoRoman
			dst = append(dst, 0x1B, 0x28, 0x4A)
			continue
		}
		cp := r
		if cp == 0x2212 {
			cp = 0xFF0D
		}
		if cp >= 0xFF61 && cp <= 0xFF9F {
			cp = rune(isoKatakana[cp-0xFF61])
		}
		p := idxJIS0208.pointer(cp)
		if p < 0 {
			if e.isoState == isoLeadByte {
				e.isoState = isoASCII
				dst = append(dst, 0x1B, 0x28, 0x42)
				continue
			}
			return onErr(dst, r)
		}
		if e.isoState != isoLeadByte {
			e.isoState = isoLeadByte
			dst = append(dst, 0x1B, 0x24, 0x42)
			continue
		}
		return append(dst, byte(p/94+0x21), byte(p%94+0x21))
	}
	return onErr(dst, r)
}

// EncodeHTML encodes s with a canonical output encoding name, writing
// unencodable code points as "&#N;" (the standard's "html" error mode, used
// for multipart/form-data and text/plain form submission). Unknown names
// and encodings without an encoder use UTF-8.
func EncodeHTML(name, s string) []byte {
	e := NewEncoder(OutputEncoding(name))
	if e == nil || e.kind == kindUTF8 {
		return []byte(s)
	}
	return e.Encode(make([]byte, 0, len(s)), s, func(dst []byte, cp rune) []byte {
		dst = append(dst, "&#"...)
		dst = strconv.AppendInt(dst, int64(cp), 10)
		return append(dst, ';')
	})
}

// PercentEncodeAfterEncoding implements the URL Standard's "percent-encode
// after encoding": s is encoded with the canonical output encoding name
// (UTF-8 for unknown names), bytes in the percent-encode set (inSet) are
// percent-encoded, a space becomes "+" with spaceAsPlus, and each code
// point the encoding cannot represent becomes "%26%23N%3B" ("&#N;").
func PercentEncodeAfterEncoding(name, s string, inSet func(c byte) bool, spaceAsPlus bool) string {
	const hex = "0123456789ABCDEF"
	var sb strings.Builder
	sb.Grow(len(s) + len(s)/2)
	pct := func(raw []byte) {
		for _, c := range raw {
			switch {
			case spaceAsPlus && c == ' ':
				sb.WriteByte('+')
			case c < 0x20 || c > 0x7E || inSet(c):
				sb.WriteByte('%')
				sb.WriteByte(hex[c>>4])
				sb.WriteByte(hex[c&15])
			default:
				sb.WriteByte(c)
			}
		}
	}
	e := NewEncoder(OutputEncoding(name))
	if e == nil || e.kind == kindUTF8 {
		pct([]byte(s))
		return sb.String()
	}
	var num [12]byte
	rest := e.Encode(make([]byte, 0, min(len(s), 4096)), s, func(dst []byte, cp rune) []byte {
		pct(dst)
		sb.WriteString("%26%23")
		sb.Write(strconv.AppendInt(num[:0], int64(cp), 10))
		sb.WriteString("%3B")
		return dst[:0]
	})
	pct(rest)
	return sb.String()
}

// ResolveEncoding is Resolve for a document whose encoding is enc (a
// canonical name): the HTML "encoding-parse a URL". For special schemes
// other than ws and wss, the query of ref is encoded with the output
// encoding of enc, and characters that encoding cannot represent become
// "%26%23N%3B", as the URL parser's query state requires. A query
// inherited from base is kept as is.
func ResolveEncoding(base *url.URL, ref, enc string) (*url.URL, error) {
	u, err := Resolve(base, ref)
	enc = OutputEncoding(enc)
	if err != nil || enc == "UTF-8" || !specialSchemes[u.Scheme] || u.Scheme == "ws" || u.Scheme == "wss" {
		return u, err
	}
	p := preprocessURL(ref)
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p = p[:i]
	}
	i := strings.IndexByte(p, '?')
	if i < 0 {
		return u, nil
	}
	u.RawQuery = PercentEncodeAfterEncoding(enc, p[i+1:], isSpecialQueryByte, false)
	u.ForceQuery = u.RawQuery == ""
	return u, nil
}

// isSpecialQueryByte reports whether c is in the special-query
// percent-encode set (besides C0 controls and non-ASCII, which
// PercentEncodeAfterEncoding always encodes).
func isSpecialQueryByte(c byte) bool {
	return c == ' ' || c == '"' || c == '#' || c == '<' || c == '>' || c == '\''
}
