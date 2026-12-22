package webapi

// TextEncoder / TextDecoder (Encoding Standard).

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"

	"browser/js"
	"browser/netload"
)

type textEncoder struct{}

type textDecoder struct {
	name      string // canonical lowercase name
	enc       encoding.Encoding
	fatal     bool
	ignoreBOM bool

	// streaming state
	pending []byte
	bomSeen bool
	dec     *encoding.Decoder
}

// decodeLabel looks up an encoding label for TextDecoder.
func decodeLabel(label string) (encoding.Encoding, string, bool) {
	l := strings.ToLower(strings.Trim(label, " \t\n\f\r"))
	switch l {
	case "unicode-1-1-utf-8", "unicode11utf8", "unicode20utf8", "utf-8", "utf8", "x-unicode20utf8":
		return nil, "utf-8", true
	case "unicodefffe", "utf-16be":
		return nil, "utf-16be", true
	case "csunicode", "iso-10646-ucs-2", "ucs-2", "unicode", "unicodefeff", "utf-16", "utf-16le":
		return nil, "utf-16le", true
	}
	enc, name, ok := netload.LookupEncoding(label)
	if !ok {
		return nil, "", false
	}
	name = strings.ToLower(name)
	switch name {
	case "utf-8":
		return nil, "utf-8", true
	case "utf-16le", "utf-16be":
		return nil, name, true
	case "replacement":
		return nil, "", false
	}
	if enc == nil {
		return nil, "", false
	}
	return enc, name, true
}

// utf8IncompleteTail returns the number of trailing bytes of b that form
// a valid but incomplete UTF-8 sequence prefix.
func utf8IncompleteTail(b []byte) int {
	for n := 1; n <= 3 && n <= len(b); n++ {
		i := len(b) - n
		c := b[i]
		if c < 0x80 {
			return 0
		}
		if c < 0xc0 {
			continue // continuation byte; look further back
		}
		need := 0
		lo, hi := byte(0x80), byte(0xbf)
		switch {
		case c >= 0xc2 && c <= 0xdf:
			need = 2
		case c >= 0xe0 && c <= 0xef:
			need = 3
			if c == 0xe0 {
				lo = 0xa0
			} else if c == 0xed {
				hi = 0x9f
			}
		case c >= 0xf0 && c <= 0xf4:
			need = 4
			if c == 0xf0 {
				lo = 0x90
			} else if c == 0xf4 {
				hi = 0x8f
			}
		default:
			return 0
		}
		if n >= need {
			return 0
		}
		for k := i + 1; k < len(b); k++ {
			if k == i+1 {
				if b[k] < lo || b[k] > hi {
					return 0
				}
			} else if b[k] < 0x80 || b[k] > 0xbf {
				return 0
			}
		}
		return n
	}
	return 0
}

// decodeChunk decodes data (appended to pending input). flush is true
// when the stream ends. err is non-nil (TypeError) for fatal errors.
func (d *textDecoder) decodeChunk(data []byte, flush bool) (string, error) {
	in := append(d.pending, data...)
	d.pending = nil
	if len(in) > 1<<30 {
		return "", RangeErr("input too large")
	}
	var out string
	switch d.name {
	case "utf-8":
		keep := 0
		if !flush {
			keep = utf8IncompleteTail(in)
		}
		chunk := in[:len(in)-keep]
		d.pending = append([]byte(nil), in[len(in)-keep:]...)
		if !d.bomSeen && len(chunk) > 0 {
			if len(chunk) < 3 && !flush && len(d.pending) == 0 && isPrefix(chunk, []byte{0xef, 0xbb, 0xbf}) {
				d.pending = append([]byte(nil), chunk...)
				return "", nil
			}
			d.bomSeen = true
			if !d.ignoreBOM && len(chunk) >= 3 && chunk[0] == 0xef && chunk[1] == 0xbb && chunk[2] == 0xbf {
				chunk = chunk[3:]
			}
		}
		if d.fatal && !utf8.Valid(chunk) {
			return "", TypeErr("Failed to execute 'decode' on 'TextDecoder': The encoded data was not valid.")
		}
		out = netload.DecodeUTF8(chunk)
		if flush && keep == 0 && len(d.pending) > 0 {
			d.pending = nil
		}
	case "utf-16le", "utf-16be":
		be := d.name == "utf-16be"
		n := len(in) &^ 1
		units := make([]uint16, 0, n/2)
		for i := 0; i+1 < n; i += 2 {
			if be {
				units = append(units, uint16(in[i])<<8|uint16(in[i+1]))
			} else {
				units = append(units, uint16(in[i+1])<<8|uint16(in[i]))
			}
		}
		rest := in[n:]
		// keep a trailing high surrogate for the next chunk
		if !flush && len(units) > 0 && units[len(units)-1] >= 0xd800 && units[len(units)-1] < 0xdc00 {
			u := units[len(units)-1]
			units = units[:len(units)-1]
			if be {
				rest = append([]byte{byte(u >> 8), byte(u)}, rest...)
			} else {
				rest = append([]byte{byte(u), byte(u >> 8)}, rest...)
			}
		}
		if !d.bomSeen && len(units) > 0 {
			d.bomSeen = true
			if !d.ignoreBOM && units[0] == 0xfeff {
				units = units[1:]
			}
		}
		if d.fatal {
			for i := 0; i < len(units); i++ {
				u := units[i]
				if u >= 0xd800 && u < 0xdc00 && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] < 0xe000 {
					i++
					continue
				}
				if u >= 0xd800 && u < 0xe000 {
					return "", TypeErr("Failed to execute 'decode' on 'TextDecoder': The encoded data was not valid.")
				}
			}
			if flush && len(rest) > 0 {
				return "", TypeErr("Failed to execute 'decode' on 'TextDecoder': The encoded data was not valid.")
			}
		}
		out = string(utf16.Decode(units))
		if flush {
			if len(rest) > 0 {
				out += "\uFFFD"
			}
		} else {
			d.pending = append([]byte(nil), rest...)
		}
	case "windows-1252":
		// x/text maps the five undefined bytes (0x81, 0x8D, 0x8F, 0x90,
		// 0x9D) to U+FFFD; the WHATWG index maps them to C1 controls.
		var sb strings.Builder
		sb.Grow(len(in))
		for _, c := range in {
			if c >= 0x80 && c < 0xa0 {
				sb.WriteRune(rune(win1252C1[c-0x80]))
			} else {
				sb.WriteRune(rune(c))
			}
		}
		out = sb.String()
	default:
		if d.dec == nil {
			d.dec = d.enc.NewDecoder()
		}
		dst := make([]byte, 0, len(in)*3+16)
		buf := make([]byte, 4096)
		src := in
		for guard := 0; guard < 1<<22; guard++ {
			nDst, nSrc, err := d.dec.Transform(buf, src, flush)
			dst = append(dst, buf[:nDst]...)
			src = src[nSrc:]
			if err == transform.ErrShortDst {
				continue
			}
			if err == transform.ErrShortSrc && !flush {
				d.pending = append([]byte(nil), src...)
				break
			}
			if err != nil || len(src) == 0 {
				break
			}
			if nSrc == 0 && nDst == 0 {
				break
			}
		}
		if flush {
			d.dec = nil
		}
		out = netload.DecodeUTF8(dst)
		if d.fatal && strings.ContainsRune(out, utf8.RuneError) {
			return "", TypeErr("Failed to execute 'decode' on 'TextDecoder': The encoded data was not valid.")
		}
	}
	if flush {
		d.bomSeen = false
		d.pending = nil
	}
	return out, nil
}

// win1252C1 is the WHATWG windows-1252 index for bytes 0x80..0x9F.
var win1252C1 = [32]uint16{
	0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
	0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
}

func isPrefix(b, of []byte) bool {
	if len(b) > len(of) {
		return false
	}
	for i := range b {
		if b[i] != of[i] {
			return false
		}
	}
	return true
}

func (w *Window) installEncoding() {
	te := w.DefineClass("TextEncoder", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&textEncoder{})
		return js.Undefined
	}, 0)
	te.Getter("encoding", func(c *Call) js.Value { HostAs[*textEncoder](c); return Str("utf-8") })
	te.Method("encode", 0, func(c *Call) js.Value {
		HostAs[*textEncoder](c)
		s := ""
		if c.Has(0) {
			s = c.Str(0)
		}
		return w.rt.NewUint8Array([]byte(s)).Value()
	})
	te.Method("encodeInto", 2, func(c *Call) js.Value {
		HostAs[*textEncoder](c)
		c.Need(2)
		src := c.Str(0)
		dest := c.Arg(1)
		// the live bytes of the destination (no script runs while writing)
		var out []byte
		if o := dest.Object(); o != nil {
			b, kind, ok := o.TypedArrayBytes()
			switch {
			case ok && kind == js.TypedUint8:
				out = b
			case ok:
				o = nil
			default:
				// detached: a Uint8Array of length 0
				if lv, err := w.netHelper("u8len", dest); err != nil || lv.Float() < 0 {
					o = nil
				}
			}
			if o == nil {
				dest = js.Undefined
			}
		}
		if !dest.IsObject() {
			c.TypeError("Failed to execute 'encodeInto' on 'TextEncoder': parameter 2 is not of type 'Uint8Array'.")
		}
		read, written := 0, 0
		for _, r := range src {
			l := utf8.RuneLen(r)
			if written+l > len(out) {
				break
			}
			utf8.EncodeRune(out[written:], r)
			written += l
			if r >= 0x10000 {
				read += 2
			} else {
				read++
			}
		}
		return w.PlainObject("read", read, "written", written).Value()
	})

	td := w.DefineClass("TextDecoder", "", func(c *Call) js.Value {
		label := c.StrOr(0, "utf-8")
		enc, name, ok := decodeLabel(label)
		if !ok {
			c.RangeError("Failed to construct 'TextDecoder': The encoding label provided ('%s') is invalid.", label)
		}
		d := &textDecoder{name: name, enc: enc}
		if o := c.Obj(1); o != nil {
			d.fatal = c.RT.ToBoolean(c.Get(o, "fatal"))
			d.ignoreBOM = c.RT.ToBoolean(c.Get(o, "ignoreBOM"))
		} else if !c.Arg(1).IsNullish() {
			c.TypeError("Failed to construct 'TextDecoder': The provided value is not of type 'TextDecoderOptions'.")
		}
		c.This.Object().SetHost(d)
		return js.Undefined
	}, 0)
	tdh := func(c *Call) *textDecoder { return HostAs[*textDecoder](c) }
	td.Getter("encoding", func(c *Call) js.Value { return Str(tdh(c).name) })
	td.Getter("fatal", func(c *Call) js.Value { return Bool(tdh(c).fatal) })
	td.Getter("ignoreBOM", func(c *Call) js.Value { return Bool(tdh(c).ignoreBOM) })
	td.Method("decode", 0, func(c *Call) js.Value {
		d := tdh(c)
		var data []byte
		if c.Has(0) && !c.Arg(0).IsNull() {
			b, ok, err := w.BytesOf(c.Arg(0))
			c.Check(err)
			if !ok {
				c.TypeError("Failed to execute 'decode' on 'TextDecoder': parameter 1 is not of type '(ArrayBuffer or ArrayBufferView)'.")
			}
			data = b
		}
		stream := false
		if o := c.Obj(1); o != nil {
			stream = c.RT.ToBoolean(c.Get(o, "stream"))
		}
		s, err := d.decodeChunk(data, !stream)
		if err != nil {
			d.pending, d.bomSeen, d.dec = nil, false, nil
			c.Throw(err)
		}
		return Str(s)
	})
}
