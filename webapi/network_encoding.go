package webapi

// TextEncoder / TextDecoder (Encoding Standard).

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

type textEncoder struct{}

type textDecoder struct {
	name      string // lower-case canonical name (TextDecoder.encoding)
	enc       string // canonical name (netload)
	fatal     bool
	ignoreBOM bool

	// streaming state
	pending []byte
	bomSeen bool
	dec     *netload.Decoder // every encoding but UTF-8
}

// decodeLabel looks up an encoding label for TextDecoder: the exact WHATWG
// label table (netload.EncodingForLabel); the replacement encoding is
// rejected. It returns the canonical name and the lower-case name.
func decodeLabel(label string) (string, string, bool) {
	enc, ok := netload.EncodingForLabel(label)
	if !ok || enc == "replacement" {
		return "", "", false
	}
	return enc, strings.ToLower(enc), true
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
	default:
		if d.dec == nil {
			d.dec = netload.NewDecoder(d.enc)
			if d.dec == nil {
				return "", RangeErr("unsupported encoding")
			}
		}
		buf, ok := d.dec.Decode(make([]byte, 0, len(in)+len(in)/2+4), in, flush, d.fatal)
		if !ok {
			d.dec = nil
			return "", TypeErr("Failed to execute 'decode' on 'TextDecoder': The encoded data was not valid.")
		}
		out = string(buf)
		if (d.name == "utf-16le" || d.name == "utf-16be") && !d.bomSeen && out != "" {
			d.bomSeen = true
			if !d.ignoreBOM && strings.HasPrefix(out, "\uFEFF") {
				out = out[len("\uFEFF"):]
			}
		}
	}
	if flush {
		d.bomSeen = false
		d.pending = nil
	}
	return out, nil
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
			if data != nil {
				// the options getter may have detached the buffer:
				// read the bytes after converting the options
				if b, ok, err := w.BytesOf(c.Arg(0)); err == nil && ok {
					data = b
				} else {
					data = nil
				}
			}
		}
		s, err := d.decodeChunk(data, !stream)
		if err != nil {
			d.pending, d.bomSeen, d.dec = nil, false, nil
			c.Throw(err)
		}
		return Str(s)
	})
}

// resolveURLEnc is resolveURL with the document's encoding ("encoding-parse
// a URL"): the query of ref is encoded with the document's character
// encoding (netload.ResolveEncoding).
func (w *Window) resolveURLEnc(ref string) (*url.URL, error) {
	enc := ""
	if w.doc != nil {
		enc = w.doc.CharacterSet
	}
	return netload.ResolveEncoding(w.baseURL(), ref, enc)
}

// nodeDocEncoding is the character encoding of n's node document.
func nodeDocEncoding(n *dom.Node) string {
	if n != nil && n.OwnerDocument != nil {
		return n.OwnerDocument.CharacterSet
	}
	return ""
}

// encodeRecQuery re-encodes the query of rec, parsed from input with the
// UTF-8 URL parser, with the document's encoding (XMLHttpRequest.open
// "encoding-parses" its URL).
func (w *Window) encodeRecQuery(rec *urlRec, input string) {
	if w.doc == nil || rec == nil || !rec.hasQuery || !rec.special() || rec.scheme == "ws" || rec.scheme == "wss" {
		return
	}
	enc := netload.OutputEncoding(w.doc.CharacterSet)
	if enc == "UTF-8" {
		return
	}
	input = strings.TrimFunc(input, func(r rune) bool { return r <= 0x20 })
	input = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(input)
	if i := strings.IndexByte(input, '#'); i >= 0 {
		input = input[:i]
	}
	i := strings.IndexByte(input, '?')
	if i < 0 {
		return
	}
	rec.query = netload.PercentEncodeAfterEncoding(enc, input[i+1:], func(c byte) bool { return inSpecialQuerySet(rune(c)) }, false)
}
