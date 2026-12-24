package pdfread

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
)

// ErrUnsupportedFilter is returned for unknown filters.
var ErrUnsupportedFilter = errors.New("pdf: unsupported filter")

type filterSpec struct {
	name  Name
	parms Dict
	// image size from the stream dictionary (0 if absent): bounds the
	// bilevel decoders (CCITT rows, JBIG2 pixel budget)
	imgW, imgH int
}

// maxFilters bounds a stream's filter chain.
const maxFilters = 8

var filterAbbrev = map[Name]Name{
	"AHx": "ASCIIHexDecode", "A85": "ASCII85Decode", "LZW": "LZWDecode", "Fl": "FlateDecode",
	"RL": "RunLengthDecode", "CCF": "CCITTFaxDecode", "DCT": "DCTDecode",
}

// filterList returns the (resolved, unabbreviated) filters of a stream
// dictionary. Inline image abbreviations (F, DP) are accepted.
func filterList(d *Document, dict Dict) []filterSpec {
	fo := d.Resolve(dict["Filter"])
	if fo == nil {
		fo = d.Resolve(dict["F"])
	}
	po := d.Resolve(dict["DecodeParms"])
	if po == nil {
		po = d.Resolve(dict["DP"])
	}
	var names []Name
	var parms []Dict
	switch f := fo.(type) {
	case Name:
		names = []Name{f}
		parms = []Dict{d.Dict(po)}
	case Array:
		pa, _ := po.(Array)
		for i, e := range f {
			if i >= maxFilters {
				break
			}
			n := d.Name(e)
			names = append(names, n)
			var p Dict
			if i < len(pa) {
				p = d.Dict(pa[i])
			} else if pd, ok := po.(Dict); ok && len(f) == 1 {
				p = pd
			}
			parms = append(parms, p)
		}
	}
	out := make([]filterSpec, 0, len(names))
	for i, n := range names {
		if full, ok := filterAbbrev[n]; ok {
			n = full
		}
		out = append(out, filterSpec{name: n, parms: parms[i]})
	}
	return out
}

// IsImageCodec reports whether a filter produces an image rather than a
// byte sequence the renderer can interpret as samples.
func IsImageCodec(n Name) bool { return n == "DCTDecode" || n == "JPXDecode" }

// Decode returns the fully decoded data of stream s (decrypted, all
// filters applied), charging the output to b. A stream that ends in an
// image codec (DCT, JPX) returns ErrUnsupportedFilter: use
// DecodeImageData. Damaged compressed data yields what could be decoded
// plus an error; callers usually use the partial data.
func (d *Document) Decode(s *Stream, b *Budget) (data []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			data, err = nil, fmt.Errorf("%w: decode panic: %v", ErrFormat, r)
		}
	}()
	return d.decode(s, b, false)
}

// DecodeImageData decodes stream s up to (excluding) a final image codec
// filter and returns the remaining codec name ("" when fully decoded)
// with its parameters.
func (d *Document) DecodeImageData(s *Stream, b *Budget) (data []byte, codec Name, parms Dict, err error) {
	defer func() {
		if r := recover(); r != nil {
			data, err = nil, fmt.Errorf("%w: decode panic: %v", ErrFormat, r)
		}
	}()
	fl := filterList(d, s.Dict)
	if n := len(fl); n > 0 && IsImageCodec(fl[n-1].name) {
		data, err = d.decodeChain(s, fl[:n-1], b)
		return data, fl[n-1].name, fl[n-1].parms, err
	}
	data, err = d.decodeChain(s, fl, b)
	return data, "", nil, err
}

func (d *Document) decode(s *Stream, b *Budget, _ bool) ([]byte, error) {
	fl := filterList(d, s.Dict)
	for _, f := range fl {
		if IsImageCodec(f.name) {
			return nil, fmt.Errorf("%w: %s needs DecodeImageData", ErrUnsupportedFilter, f.name)
		}
	}
	return d.decodeChain(s, fl, b)
}

func (d *Document) decodeChain(s *Stream, fl []filterSpec, b *Budget) ([]byte, error) {
	if s == nil {
		return nil, ErrFormat
	}
	data := s.raw
	if m := d.streamMethod(s); m != cmNone {
		if d.crypt.locked {
			return nil, ErrPassword
		}
		data = d.crypt.decryptBytes(data, s.ref, m)
	}
	var firstErr error
	imgW, _ := d.Int(s.Dict["Width"])
	imgH, _ := d.Int(s.Dict["Height"])
	if s.plain { // inline image abbreviations
		if v, ok := d.Int(s.Dict["W"]); ok && imgW == 0 {
			imgW = v
		}
		if v, ok := d.Int(s.Dict["H"]); ok && imgH == 0 {
			imgH = v
		}
	}
	for _, f := range fl {
		f.imgW, f.imgH = imgW, imgH
		if err := b.Err(); err != nil {
			return nil, err
		}
		maxOut := int(b.RemainingDecoded())
		out, err := d.applyFilter(f, data, maxOut, b)
		if err != nil {
			if errors.Is(err, ErrBudget) || errors.Is(err, ErrInterrupted) || errors.Is(err, ErrUnsupportedFilter) {
				return nil, err
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		// Every stage obeys maxOut (MaxStreamBytes without a budget), also
		// a filter that passes data through.
		if len(out) > maxOut {
			return nil, fmt.Errorf("%w: %s output larger than %d bytes", ErrBudget, f.name, maxOut)
		}
		if err := b.ChargeDecoded(int64(len(out))); err != nil {
			return nil, err
		}
		data = out
	}
	return data, firstErr
}

func (d *Document) applyFilter(f filterSpec, data []byte, maxOut int, b *Budget) ([]byte, error) {
	switch f.name {
	case "FlateDecode":
		out, err := inflate(data, maxOut)
		if err != nil && len(out) == 0 {
			return nil, err
		}
		pout, perr := d.predict(out, f.parms, maxOut)
		if perr != nil {
			return pout, perr
		}
		return pout, err
	case "LZWDecode":
		early := 1
		if v, ok := d.Int(f.parms["EarlyChange"]); ok {
			early = v
		}
		out, err := lzwDecode(data, early != 0, maxOut)
		pout, perr := d.predict(out, f.parms, maxOut)
		if perr != nil {
			return pout, perr
		}
		return pout, err
	case "ASCIIHexDecode":
		return asciiHexDecodeMax(data, maxOut)
	case "ASCII85Decode":
		return ascii85DecodeMax(data, maxOut)
	case "RunLengthDecode":
		return runLengthDecode(data, maxOut)
	case "CCITTFaxDecode":
		return d.ccittDecode(data, f.parms, maxOut, f.imgH)
	case "JBIG2Decode":
		return d.jbig2Decode(data, f.parms, maxOut, b, f.imgW, f.imgH)
	case "Crypt":
		return data, nil // handled by streamMethod
	case "":
		return data, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnsupportedFilter, f.name)
}

// inflate decompresses zlib or raw deflate data, returning partial
// output on errors (truncated streams are common).
func inflate(data []byte, maxOut int) ([]byte, error) {
	var r io.Reader
	if len(data) >= 2 && data[0]&0x0f == 8 && (uint16(data[0])<<8|uint16(data[1]))%31 == 0 {
		zr, err := zlib.NewReader(bytes.NewReader(data))
		if err == nil {
			r = zr
		}
	}
	if r == nil {
		r = flate.NewReader(bytes.NewReader(data))
	}
	out, err := readLimited(r, maxOut, len(data))
	if err != nil && len(out) == 0 && len(data) > 2 {
		// zlib header present but deflate data is raw at offset 0, or
		// vice versa: try the other way
		out2, err2 := readLimited(flate.NewReader(bytes.NewReader(data[2:])), maxOut, len(data))
		if len(out2) > 0 {
			return out2, err2
		}
	}
	return out, err
}

// readLimited reads r until EOF, failing with ErrBudget past maxOut.
// Errors other than the budget keep the bytes read so far.
func readLimited(r io.Reader, maxOut, hint int) ([]byte, error) {
	capHint := min(max(hint*4, 4096), maxOut, 64<<20)
	buf := make([]byte, 0, max(capHint, 0))
	for {
		if len(buf) == cap(buf) {
			if len(buf) >= maxOut {
				var one [1]byte
				if n, _ := r.Read(one[:]); n > 0 {
					return buf, fmt.Errorf("%w: decoded stream larger than %d bytes", ErrBudget, maxOut)
				}
				return buf, nil
			}
			nc := min(max(2*cap(buf), 4096), maxOut)
			nb := make([]byte, len(buf), nc)
			copy(nb, buf)
			buf = nb
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
		if n == 0 {
			// a reader making no progress without error: stop
			var one [1]byte
			if n, err := r.Read(one[:]); n == 0 {
				if err == io.EOF || err == nil {
					return buf, err
				}
				return buf, err
			} else {
				buf = append(buf, one[0])
			}
		}
	}
}

// predict applies the PNG/TIFF predictor of a Flate/LZW stream.
func (d *Document) predict(data []byte, parms Dict, maxOut int) ([]byte, error) {
	if parms == nil {
		return data, nil
	}
	pred, _ := d.Int(parms["Predictor"])
	if pred <= 1 {
		return data, nil
	}
	colors, bpc, cols := 1, 8, 1
	if v, ok := d.Int(parms["Colors"]); ok && v >= 1 && v <= 32 {
		colors = v
	}
	if v, ok := d.Int(parms["BitsPerComponent"]); ok {
		switch v {
		case 1, 2, 4, 8, 16:
			bpc = v
		}
	}
	if v, ok := d.Int(parms["Columns"]); ok && v >= 1 && v <= 1<<24 {
		cols = v
	}
	bits := int64(colors) * int64(bpc) * int64(cols)
	rowBytes := int((bits + 7) / 8)
	bpp := max(1, (colors*bpc+7)/8)
	if pred == 2 {
		return tiffPredict(data, rowBytes, colors, bpc), nil
	}
	if len(data) == 0 {
		return data, nil
	}
	// A single (partial) row never needs more than the data it has: the
	// row buffers below must not be sized from a hostile /Columns when
	// the decoded data is tiny (up to 1 GiB per row otherwise).
	rowBytes = min(rowBytes, len(data))
	// PNG: each row is prefixed by its filter type byte
	nrows := len(data) / (rowBytes + 1)
	if len(data)%(rowBytes+1) != 0 {
		nrows++
	}
	if int64(nrows)*int64(rowBytes) > int64(maxOut) {
		return nil, fmt.Errorf("%w: predictor output", ErrBudget)
	}
	out := make([]byte, 0, nrows*rowBytes)
	prev := make([]byte, rowBytes)
	cur := make([]byte, rowBytes)
	for p := 0; p < len(data); p += rowBytes + 1 {
		ft := data[p]
		row := data[p+1 : min(p+1+rowBytes, len(data))]
		clear(cur)
		copy(cur, row)
		switch ft {
		case 0:
		case 1:
			for i := bpp; i < rowBytes; i++ {
				cur[i] += cur[i-bpp]
			}
		case 2:
			for i := 0; i < rowBytes; i++ {
				cur[i] += prev[i]
			}
		case 3:
			for i := 0; i < rowBytes; i++ {
				var left byte
				if i >= bpp {
					left = cur[i-bpp]
				}
				cur[i] += byte((int(left) + int(prev[i])) / 2)
			}
		case 4:
			for i := 0; i < rowBytes; i++ {
				var a, c byte
				if i >= bpp {
					a, c = cur[i-bpp], prev[i-bpp]
				}
				cur[i] += paeth(a, prev[i], c)
			}
		default:
			// unknown filter type: keep the row as is (pdf.js)
		}
		n := len(row)
		out = append(out, cur[:n]...)
		prev, cur = cur, prev
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func tiffPredict(data []byte, rowBytes, colors, bpc int) []byte {
	out := append([]byte(nil), data...)
	for r := 0; r+rowBytes <= len(out) || r < len(out); r += rowBytes {
		row := out[r:min(r+rowBytes, len(out))]
		switch bpc {
		case 8:
			for i := colors; i < len(row); i++ {
				row[i] += row[i-colors]
			}
		case 16:
			for i := 2 * colors; i+1 < len(row); i += 2 {
				v := uint16(row[i])<<8 | uint16(row[i+1])
				pv := uint16(row[i-2*colors])<<8 | uint16(row[i-2*colors+1])
				v += pv
				row[i], row[i+1] = byte(v>>8), byte(v)
			}
		default: // 1, 2, 4 bits
			n := len(row) * 8 / bpc
			mask := byte(1<<bpc - 1)
			get := func(i int) byte {
				bit := i * bpc
				return row[bit/8] >> (8 - bpc - bit%8) & mask
			}
			set := func(i int, v byte) {
				bit := i * bpc
				sh := 8 - bpc - bit%8
				row[bit/8] = row[bit/8]&^(mask<<sh) | (v&mask)<<sh
			}
			for i := colors; i < n; i++ {
				set(i, get(i)+get(i-colors))
			}
		}
		if rowBytes <= 0 {
			break
		}
	}
	return out
}

// lzwDecode decodes LZW data (PDF/TIFF variant, MSB-first codes).
func lzwDecode(data []byte, early bool, maxOut int) ([]byte, error) {
	const maxCodes = 4096
	var prefix [maxCodes]uint16
	var suffix [maxCodes]byte
	var length [maxCodes]uint16
	for i := 0; i < 256; i++ {
		suffix[i] = byte(i)
		length[i] = 1
	}
	out := make([]byte, 0, min(len(data)*3, maxOut))
	next := 258
	width := 9
	prev := -1
	var acc uint32
	nbits := 0
	pos := 0
	var tmp [maxCodes]byte
	e := 0
	if early {
		e = 1
	}
	for {
		for nbits < width && pos < len(data) {
			acc = acc<<8 | uint32(data[pos])
			pos++
			nbits += 8
		}
		if nbits < width {
			return out, nil
		}
		code := int(acc>>(nbits-width)) & (1<<width - 1)
		nbits -= width
		switch {
		case code == 256:
			next, width, prev = 258, 9, -1
			continue
		case code == 257:
			return out, nil
		}
		var entry int
		if code < next && (code < 256 || code >= 258) {
			entry = code
		} else if code == next && prev >= 0 {
			entry = -1 // KwKwK
		} else {
			return out, errors.New("pdf: bad LZW code")
		}
		// emit
		var first byte
		if entry >= 0 {
			n := int(length[entry])
			c := entry
			for i := n - 1; i >= 0; i-- {
				tmp[i] = suffix[c]
				c = int(prefix[c])
			}
			first = tmp[0]
			if len(out)+n > maxOut {
				return out, fmt.Errorf("%w: LZW output", ErrBudget)
			}
			out = append(out, tmp[:n]...)
		} else {
			n := int(length[prev])
			c := prev
			for i := n - 1; i >= 0; i-- {
				tmp[i] = suffix[c]
				c = int(prefix[c])
			}
			first = tmp[0]
			tmp[n] = first
			if len(out)+n+1 > maxOut {
				return out, fmt.Errorf("%w: LZW output", ErrBudget)
			}
			out = append(out, tmp[:n+1]...)
		}
		if prev >= 0 && next < maxCodes {
			prefix[next] = uint16(prev)
			suffix[next] = first
			length[next] = length[prev] + 1
			if length[next] >= maxCodes-1 {
				length[next] = maxCodes - 2
			}
			next++
		}
		prev = code
		if next+e >= 1<<width && width < 12 {
			width++
		}
	}
}

func asciiHexDecode(data []byte) []byte {
	out, _ := asciiHexDecodeMax(data, math.MaxInt)
	return out
}

// asciiHexDecodeMax decodes ASCIIHexDecode data, failing with ErrBudget
// before allocating when the output would pass maxOut. The output is
// sized from the hex digits before the '>' end marker, not from the raw
// length (whitespace, junk and data after '>' allocate nothing).
func asciiHexDecodeMax(data []byte, maxOut int) ([]byte, error) {
	if i := bytes.IndexByte(data, '>'); i >= 0 {
		data = data[:i]
	}
	digits := 0
	for _, c := range data {
		if unhex(c) >= 0 {
			digits++
		}
	}
	n := (digits + 1) / 2
	if n > maxOut {
		return nil, fmt.Errorf("%w: ASCIIHexDecode output", ErrBudget)
	}
	out := make([]byte, 0, n)
	hi := -1
	for _, c := range data {
		if c == '>' {
			break
		}
		v := unhex(c)
		if v < 0 {
			continue
		}
		if hi < 0 {
			hi = v
		} else {
			out = append(out, byte(hi<<4|v))
			hi = -1
		}
	}
	if hi >= 0 {
		out = append(out, byte(hi<<4))
	}
	return out, nil
}

func ascii85Decode(data []byte) ([]byte, error) { return ascii85DecodeMax(data, math.MaxInt) }

// ascii85DecodeMax stops with ErrBudget past maxOut bytes ('z' expands
// one input byte to four).
func ascii85DecodeMax(data []byte, maxOut int) ([]byte, error) {
	out := make([]byte, 0, min(len(data)*4/5, maxOut)+4)
	var group [5]byte
	n := 0
	i := 0
	if bytes.HasPrefix(data, []byte("<~")) {
		i = 2
	}
	for ; i < len(data); i++ {
		c := data[i]
		if isWhite(c) {
			continue
		}
		if c == '~' {
			break
		}
		if c == 'z' && n == 0 {
			if len(out)+4 > maxOut {
				return nil, fmt.Errorf("%w: ASCII85Decode output", ErrBudget)
			}
			out = append(out, 0, 0, 0, 0)
			continue
		}
		if c < '!' || c > 'u' {
			break // invalid: stop (pdf.js ignores the rest)
		}
		group[n] = c - '!'
		n++
		if n == 5 {
			var v uint32
			for _, g := range group {
				v = v*85 + uint32(g)
			}
			if len(out)+4 > maxOut {
				return nil, fmt.Errorf("%w: ASCII85Decode output", ErrBudget)
			}
			out = append(out, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
			n = 0
		}
	}
	if n > 1 {
		for k := n; k < 5; k++ {
			group[k] = 84
		}
		var v uint32
		for _, g := range group {
			v = v*85 + uint32(g)
		}
		if len(out)+n-1 > maxOut {
			return nil, fmt.Errorf("%w: ASCII85Decode output", ErrBudget)
		}
		b := []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
		out = append(out, b[:n-1]...)
	}
	return out, nil
}

func runLengthDecode(data []byte, maxOut int) ([]byte, error) {
	out := make([]byte, 0, min(len(data)*2, maxOut))
	for i := 0; i < len(data); {
		l := int(data[i])
		i++
		switch {
		case l < 128:
			n := l + 1
			end := min(i+n, len(data))
			if len(out)+(end-i) > maxOut {
				return out, fmt.Errorf("%w: RunLength output", ErrBudget)
			}
			out = append(out, data[i:end]...)
			i = end
		case l > 128:
			if i >= len(data) {
				return out, nil
			}
			n := 257 - l
			if len(out)+n > maxOut {
				return out, fmt.Errorf("%w: RunLength output", ErrBudget)
			}
			c := data[i]
			i++
			for k := 0; k < n; k++ {
				out = append(out, c)
			}
		default:
			return out, nil
		}
	}
	return out, nil
}
