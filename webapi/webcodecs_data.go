package webapi

// WebCodecs EncodedVideoChunk, EncodedAudioChunk and AudioData.

import (
	"runtime"

	"browser/js"
	"browser/media"
	"browser/media/webcodecs"
)

// encodedChunkHost is the host of an EncodedVideoChunk or
// EncodedAudioChunk (immutable; Data is never written after creation).
type encodedChunkHost struct {
	audio bool
	c     webcodecs.Chunk
}

func (w *Window) newEncodedChunk(audio bool, c webcodecs.Chunk) js.Value {
	name := "EncodedVideoChunk"
	if audio {
		name = "EncodedAudioChunk"
	}
	cls := w.classes[name]
	if cls == nil {
		return js.Null
	}
	return w.rt.NewHostObject(cls.JS, &encodedChunkHost{audio: audio, c: c}).Value()
}

func (w *Window) installEncodedChunks() {
	for _, audio := range []bool{false, true} {
		name, dict := "EncodedVideoChunk", "EncodedVideoChunkInit"
		if audio {
			name, dict = "EncodedAudioChunk", "EncodedAudioChunkInit"
		}
		isAudio := audio
		ctorPfx := "Failed to construct '" + name + "': "
		cl := w.DefineClass(name, "", func(c *Call) js.Value {
			c.Need(1)
			d := c.wcDict(c.Arg(0), ctorPfx, dict)
			if d == nil {
				c.TypeError("%sFailed to read the 'data' property from '%s': Required member is undefined.", ctorPfx, dict)
			}
			var ch webcodecs.Chunk
			// members in lexicographic order
			dataV := c.wcGet(d, "data")
			c.wcRequired(dataV, ctorPfx, "data", dict)
			data, isBuf, detached := w.wcBuffer(dataV)
			if !isBuf {
				c.TypeError("%sFailed to read the 'data' property from '%s': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", ctorPfx, dict)
			}
			if x := c.wcGet(d, "duration"); !x.IsUndefined() {
				ch.Duration, ch.HasDuration = c.wcULL(x, ctorPfx, "duration", dict), true
			}
			x := c.wcGet(d, "timestamp")
			c.wcRequired(x, ctorPfx, "timestamp", dict)
			ch.Timestamp = c.wcLL(x, ctorPfx, "timestamp", dict)
			transfer := c.wcTransfer(c.wcGet(d, "transfer"), ctorPfx, dict)
			x = c.wcGet(d, "type")
			c.wcRequired(x, ctorPfx, "type", dict)
			ch.Key = c.wcEnum(x, []string{"key", "delta"}, ctorPfx, "type", dict, name+"Type") == "key"
			// getters may have run script: read the bytes now
			data, _, detached = w.wcBuffer(dataV)
			if detached {
				data = nil
			}
			if len(data) > media.MaxSampleSize {
				c.RangeError("%sThe chunk data is too large.", ctorPfx)
			}
			// the copy lives in Go memory, outside the JS heap: charge it
			// to the page's budget (released when the last chunk sharing
			// it, clones included, is collected)
			ch.Data = w.chunkAlloc(c, data, ctorPfx)
			wcDetach(transfer)
			c.This.Object().SetHost(&encodedChunkHost{audio: isAudio, c: ch})
			return js.Undefined
		}, 1)
		hc := func(c *Call) *encodedChunkHost { return HostAs[*encodedChunkHost](c) }
		cl.Getter("type", func(c *Call) js.Value {
			if hc(c).c.Key {
				return Str("key")
			}
			return Str("delta")
		})
		cl.Getter("timestamp", func(c *Call) js.Value { return Num(float64(hc(c).c.Timestamp)) })
		cl.Getter("duration", func(c *Call) js.Value {
			h := hc(c)
			if !h.c.HasDuration {
				return js.Null
			}
			return Num(float64(h.c.Duration))
		})
		cl.Getter("byteLength", func(c *Call) js.Value { return Int(len(hc(c).c.Data)) })
		cl.Method("copyTo", 1, func(c *Call) js.Value {
			h := hc(c)
			c.Need(1)
			pfx := "Failed to execute 'copyTo' on '" + name + "': "
			dst, isBuf, detached := w.wcBuffer(c.Arg(0))
			if !isBuf {
				c.TypeError("%sparameter 1 is not of type '(ArrayBuffer or ArrayBufferView)'.", pfx)
			}
			if detached {
				c.TypeError("%sThe destination buffer is detached.", pfx)
			}
			if len(dst) < len(h.c.Data) {
				c.TypeError("%sThe destination buffer is not large enough.", pfx)
			}
			copy(dst, h.c.Data)
			return js.Undefined
		})
	}
}

// chunkAlloc copies the payload of a script-built EncodedVideoChunk or
// EncodedAudioChunk into a buffer charged to the page's memory budget
// (the one script-built Blob bytes use: netBudget.allocCharged) until
// the buffer is garbage. Script can build any number of chunks from
// one reused ArrayBuffer, so without the charge they would hold Go
// memory that no budget sees. Over budget it throws a
// QuotaExceededError (Chromium fails the allocation).
func (w *Window) chunkAlloc(c *Call, data []byte, pfx string) []byte {
	if len(data) == 0 {
		return []byte{}
	}
	buf, ok := w.netBudget().allocCharged(len(data))
	if !ok {
		c.DOMError("QuotaExceededError", pfx+"Out of memory: the page's memory budget is exhausted.")
	}
	copy(buf, data)
	return buf
}

// ---------------------------------------------------------------------------
// AudioData

type audioDataHost struct {
	a  *webcodecs.Audio // nil when closed
	ts int64
}

func (h *audioDataHost) close() { h.a = nil }

func (w *Window) newAudioData(a *webcodecs.Audio, ts int64) js.Value {
	return w.rt.NewHostObject(w.classes["AudioData"].JS, &audioDataHost{a: a, ts: ts}).Value()
}

// chargeAudio charges a new AudioData resource until it is collected.
func (w *Window) chargeAudio(a *webcodecs.Audio) bool {
	b := w.wcBudget()
	n := a.Bytes()
	if !b.charge(n) {
		return false
	}
	runtime.AddCleanup(a, b.release, n)
	return true
}

func (w *Window) installAudioData() {
	const ctorPfx = "Failed to construct 'AudioData': "
	const dict = "AudioDataInit"
	cl := w.DefineClass("AudioData", "", func(c *Call) js.Value {
		c.Need(1)
		d := c.wcDict(c.Arg(0), ctorPfx, dict)
		if d == nil {
			c.TypeError("%sFailed to read the 'data' property from '%s': Required member is undefined.", ctorPfx, dict)
		}
		dataV := c.wcGet(d, "data")
		c.wcRequired(dataV, ctorPfx, "data", dict)
		if _, isBuf, _ := w.wcBuffer(dataV); !isBuf {
			c.TypeError("%sFailed to read the 'data' property from '%s': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", ctorPfx, dict)
		}
		x := c.wcGet(d, "format")
		c.wcRequired(x, ctorPfx, "format", dict)
		fs := w.toStr(x)
		format, ok := webcodecs.ParseSampleFormat(fs)
		if !ok {
			c.TypeError("%sFailed to read the 'format' property from '%s': The provided value '%s' is not a valid enum value of type AudioSampleFormat.", ctorPfx, dict, fs)
		}
		x = c.wcGet(d, "numberOfChannels")
		c.wcRequired(x, ctorPfx, "numberOfChannels", dict)
		chans := c.wcUL(x, ctorPfx, "numberOfChannels", dict)
		x = c.wcGet(d, "numberOfFrames")
		c.wcRequired(x, ctorPfx, "numberOfFrames", dict)
		frames := c.wcUL(x, ctorPfx, "numberOfFrames", dict)
		x = c.wcGet(d, "sampleRate")
		c.wcRequired(x, ctorPfx, "sampleRate", dict)
		rate := float64(float32(c.wcDouble(x, ctorPfx, "sampleRate", dict)))
		x = c.wcGet(d, "timestamp")
		c.wcRequired(x, ctorPfx, "timestamp", dict)
		ts := c.wcLL(x, ctorPfx, "timestamp", dict)
		transfer := c.wcTransfer(c.wcGet(d, "transfer"), ctorPfx, dict)
		data, _, detached := w.wcBuffer(dataV)
		if detached {
			c.TypeError("%sThe data buffer is detached.", ctorPfx)
		}
		a, err := webcodecs.NewAudio(format, rate, frames, chans, data)
		if err != nil {
			c.Throw(wcGoErr(err, ctorPfx))
		}
		if !w.chargeAudio(a) {
			c.DOMError("QuotaExceededError", ctorPfx+"Insufficient resources to allocate the AudioData.")
		}
		wcDetach(transfer)
		c.This.Object().SetHost(&audioDataHost{a: a, ts: ts})
		return js.Undefined
	}, 1)
	ha := func(c *Call) *audioDataHost { return HostAs[*audioDataHost](c) }
	cl.Getter("format", func(c *Call) js.Value {
		if a := ha(c).a; a != nil {
			return Str(a.Format.String())
		}
		return js.Null
	})
	cl.Getter("sampleRate", func(c *Call) js.Value {
		if a := ha(c).a; a != nil {
			return Num(float64(float32(a.SampleRate)))
		}
		return Num(0)
	})
	cl.Getter("numberOfFrames", func(c *Call) js.Value {
		if a := ha(c).a; a != nil {
			return Int(a.Frames)
		}
		return Num(0)
	})
	cl.Getter("numberOfChannels", func(c *Call) js.Value {
		if a := ha(c).a; a != nil {
			return Int(a.Channels)
		}
		return Num(0)
	})
	cl.Getter("duration", func(c *Call) js.Value {
		if a := ha(c).a; a != nil {
			return Num(float64(a.DurationMicros()))
		}
		return Num(0)
	})
	cl.Getter("timestamp", func(c *Call) js.Value { return Num(float64(ha(c).ts)) })
	opts := func(c *Call, v js.Value, pfx string) webcodecs.AudioCopyOptions {
		const od = "AudioDataCopyToOptions"
		o := webcodecs.AudioCopyOptions{FrameCount: -1}
		d := c.wcDict(v, pfx, od)
		// members in lexicographic order
		if x := c.wcGet(d, "format"); !x.IsUndefined() {
			s := w.toStr(x)
			f, ok := webcodecs.ParseSampleFormat(s)
			if !ok {
				c.TypeError("%sFailed to read the 'format' property from '%s': The provided value '%s' is not a valid enum value of type AudioSampleFormat.", pfx, od, s)
			}
			o.Format = f
		}
		if x := c.wcGet(d, "frameCount"); !x.IsUndefined() {
			o.FrameCount = c.wcUL(x, pfx, "frameCount", od)
		}
		if x := c.wcGet(d, "frameOffset"); !x.IsUndefined() {
			o.FrameOffset = c.wcUL(x, pfx, "frameOffset", od)
		}
		x := c.wcGet(d, "planeIndex")
		c.wcRequired(x, pfx, "planeIndex", od)
		o.Plane = c.wcUL(x, pfx, "planeIndex", od)
		return o
	}
	cl.Method("allocationSize", 1, func(c *Call) js.Value {
		const pfx = "Failed to execute 'allocationSize' on 'AudioData': "
		c.Need(1)
		o := opts(c, c.Arg(0), pfx)
		a := ha(c).a
		if a == nil {
			c.DOMError("InvalidStateError", pfx+"AudioData is closed.")
		}
		n, err := a.CopySize(o)
		if err != nil {
			c.Throw(wcGoErr(err, pfx))
		}
		return Int(n)
	})
	cl.Method("copyTo", 2, func(c *Call) js.Value {
		const pfx = "Failed to execute 'copyTo' on 'AudioData': "
		c.Need(2)
		if _, isBuf, _ := w.wcBuffer(c.Arg(0)); !isBuf {
			c.TypeError("%sparameter 1 is not of type '(ArrayBuffer or ArrayBufferView)'.", pfx)
		}
		o := opts(c, c.Arg(1), pfx)
		a := ha(c).a
		if a == nil {
			c.DOMError("InvalidStateError", pfx+"AudioData is closed.")
		}
		n, err := a.CopySize(o)
		if err != nil {
			c.Throw(wcGoErr(err, pfx))
		}
		dst, _, detached := w.wcBuffer(c.Arg(0))
		if detached || len(dst) < n {
			c.RangeError("%sThe destination buffer is too small (%d bytes, %d needed).", pfx, len(dst), n)
		}
		if err := a.CopyTo(dst, o); err != nil {
			c.Throw(wcGoErr(err, pfx))
		}
		return js.Undefined
	})
	cl.Method("clone", 0, func(c *Call) js.Value {
		h := ha(c)
		if h.a == nil {
			c.DOMError("InvalidStateError", "Failed to execute 'clone' on 'AudioData': Cannot clone closed AudioData.")
		}
		return w.newAudioData(h.a, h.ts)
	})
	cl.Method("close", 0, func(c *Call) js.Value {
		ha(c).close()
		return js.Undefined
	})
}
