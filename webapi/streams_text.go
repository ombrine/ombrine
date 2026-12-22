package webapi

// TextEncoderStream and TextDecoderStream (Encoding Standard §7.4-7.5),
// built on the TextDecoder decoding code (network_encoding.go).

import (
	"unicode/utf16"
	"unicode/utf8"

	"browser/js"
)

type textEncoderStream struct {
	ts      *transformStream
	pending uint16 // a leading surrogate carried to the next chunk (0: none)
}

type textDecoderStream struct {
	ts  *transformStream
	dec *textDecoder
}

// encodeUnits converts UTF-16 code units to UTF-8, carrying a trailing
// lead surrogate in *pending; lone surrogates become U+FFFD.
func encodeUnits(units []uint16, pending *uint16) []byte {
	out := make([]byte, 0, len(units)+len(units)/2+4)
	var buf [4]byte
	put := func(r rune) {
		n := utf8.EncodeRune(buf[:], r)
		out = append(out, buf[:n]...)
	}
	for _, u := range units {
		if *pending != 0 {
			lead := *pending
			*pending = 0
			if u >= 0xdc00 && u < 0xe000 {
				put(utf16.DecodeRune(rune(lead), rune(u)))
				continue
			}
			put(0xfffd)
		}
		switch {
		case u >= 0xd800 && u < 0xdc00:
			*pending = u
		case u >= 0xdc00 && u < 0xe000:
			put(0xfffd)
		default:
			put(rune(u))
		}
	}
	return out
}

func (st *streamsRT) installTextStreams() {
	w := st.w
	tes := w.DefineClass("TextEncoderStream", "", func(c *Call) js.Value {
		h := &textEncoderStream{}
		h.ts = st.newGoTransform(goTransformer{
			transform: func(ct *tsController, chunk js.Value) (*js.Object, error) {
				var units []uint16
				if chunk.IsString() {
					units = chunk.UTF16()
				} else {
					s, err := st.rt.ToString(chunk)
					if err != nil {
						return nil, err
					}
					units = utf16.Encode([]rune(s))
				}
				out := encodeUnits(units, &h.pending)
				if len(out) == 0 {
					return nil, nil
				}
				return nil, ct.enqueue(st.rt.NewUint8Array(out).Value())
			},
			flush: func(ct *tsController) (*js.Object, error) {
				if h.pending != 0 {
					h.pending = 0
					return nil, ct.enqueue(st.rt.NewUint8Array([]byte{0xef, 0xbf, 0xbd}).Value())
				}
				return nil, nil
			},
		})
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 0)
	teh := func(c *Call) *textEncoderStream { return HostAs[*textEncoderStream](c) }
	tes.Getter("encoding", func(c *Call) js.Value { teh(c); return Str("utf-8") })
	tes.Getter("readable", func(c *Call) js.Value { return teh(c).ts.readable.obj.Value() })
	tes.Getter("writable", func(c *Call) js.Value { return teh(c).ts.writable.obj.Value() })

	tds := w.DefineClass("TextDecoderStream", "", func(c *Call) js.Value {
		label := c.StrOr(0, "utf-8")
		enc, name, ok := decodeLabel(label)
		if !ok {
			c.RangeError("Failed to construct 'TextDecoderStream': The encoding label provided ('%s') is invalid.", label)
		}
		d := &textDecoder{name: name, enc: enc}
		if o := c.Obj(1); o != nil {
			d.fatal = c.RT.ToBoolean(c.Get(o, "fatal"))
			d.ignoreBOM = c.RT.ToBoolean(c.Get(o, "ignoreBOM"))
		} else if !c.Arg(1).IsNullish() {
			c.TypeError("Failed to construct 'TextDecoderStream': The provided value is not of type 'TextDecoderOptions'.")
		}
		h := &textDecoderStream{dec: d}
		emit := func(ct *tsController, s string) error {
			if s == "" {
				return nil
			}
			return ct.enqueue(js.String(s))
		}
		h.ts = st.newGoTransform(goTransformer{
			transform: func(ct *tsController, chunk js.Value) (*js.Object, error) {
				b, ok := w.bufferSource(chunk)
				if !ok {
					return nil, TypeErr("Failed to execute 'transform' on 'TextDecoderStream': chunk is not of type '(ArrayBuffer or ArrayBufferView)'.")
				}
				s, err := d.decodeChunk(b, false)
				if err != nil {
					return nil, TypeErr("The encoded data was not valid for encoding %s", d.name)
				}
				return nil, emit(ct, s)
			},
			flush: func(ct *tsController) (*js.Object, error) {
				s, err := d.decodeChunk(nil, true)
				if err != nil {
					return nil, TypeErr("The encoded data was not valid for encoding %s", d.name)
				}
				return nil, emit(ct, s)
			},
		})
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 0)
	tdh := func(c *Call) *textDecoderStream { return HostAs[*textDecoderStream](c) }
	tds.Getter("encoding", func(c *Call) js.Value { return Str(tdh(c).dec.name) })
	tds.Getter("fatal", func(c *Call) js.Value { return Bool(tdh(c).dec.fatal) })
	tds.Getter("ignoreBOM", func(c *Call) js.Value { return Bool(tdh(c).dec.ignoreBOM) })
	tds.Getter("readable", func(c *Call) js.Value { return tdh(c).ts.readable.obj.Value() })
	tds.Getter("writable", func(c *Call) js.Value { return tdh(c).ts.writable.obj.Value() })
}
