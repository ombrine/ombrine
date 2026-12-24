package webapi

// Networking and data APIs: fetch, XMLHttpRequest, URL, URLSearchParams,
// TextEncoder/TextDecoder, Blob, File, FileReader, FormData, Headers,
// Request, Response, WebSocket and blob: URLs.
//
// Threading: network loads run on worker goroutines that only touch Go
// data (netload requests/responses); results are delivered to JS with
// Window.Post on the event-loop goroutine.

import (
	"browser/js"
)

// netState holds per-window state of the network bindings.
type netState struct {
	helpers *js.Object
}

// installNetwork defines the network/data interfaces.
func (w *Window) installNetwork() {
	w.net = &netState{}
	w.initNetHelpers()
	w.installURL()
	w.installURLPattern()
	w.installEncoding()
	w.installBlob()
	w.installFormData()
	w.installHeaders()
	w.installFetch()
	w.installXHR()
	w.installWebSocket()
	w.installEventSource() // eventsource.go
}

const netHelperSrc = `(function(){
"use strict";
const U8 = Uint8Array;
return {
  u8len: (u) => (u instanceof U8) ? u.length : -1,
};
})()`

func (w *Window) initNetHelpers() {
	v, err := w.rt.RunScript("webapi:net", netHelperSrc)
	if err != nil {
		panic("webapi: net helper script failed: " + err.Error())
	}
	w.net.helpers = v.Object()
}

// netHelper calls one of the network helper functions.
func (w *Window) netHelper(name string, args ...js.Value) (js.Value, error) {
	f, err := w.net.helpers.Get(w.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return w.rt.Call(f, js.Undefined, args...)
}

// latin1 converts bytes to a string with one code point per byte
// (ByteString → JS string).
func latin1(b []byte) string {
	ascii := true
	for _, c := range b {
		if c >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return string(b)
	}
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// byteString converts a JS string to bytes (WebIDL ByteString); ok is
// false if a code point is above U+00FF.
func byteString(s string) (string, bool) {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return s, true
	}
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xff {
			return "", false
		}
		b = append(b, byte(r))
	}
	return string(b), true
}

// ByteStr converts argument i to a ByteString (TypeError if a character
// is above U+00FF). The result holds one byte per character.
func (c *Call) ByteStr(i int) string {
	s, ok := byteString(c.Str(i))
	if !ok {
		c.TypeError("Cannot convert argument to a ByteString because the character at some index has a value which is greater than 255.")
	}
	return s
}
