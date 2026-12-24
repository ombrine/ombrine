package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// TestBlinkErrorTexts: messages of platform errors as Chromium 156 words
// them (constructor name and message, measured).
func TestBlinkErrorTexts(t *testing.T) {
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: "https://example.test/"})
	e.Run(`function em(f) { try { f(); return 'no throw' } catch (e) { return e.constructor.name + ': ' + e.message } }`)
	for _, c := range [][2]string{
		{`document.createElement('canvas').getContext('2d').arc(0,0,-1,0,1)`, "DOMException: Failed to execute 'arc' on 'CanvasRenderingContext2D': The radius provided (-1) is negative."},
		{`customElements.define('x', class extends HTMLElement{})`, `DOMException: Failed to execute 'define' on 'CustomElementRegistry': "x" is not a valid custom element name`},
		{`crypto.getRandomValues(new Float32Array(1))`, "DOMException: Failed to execute 'getRandomValues' on 'Crypto': The provided ArrayBufferView is of type 'Float32', which is not an integer array type."},
		{`new AudioContext({sampleRate: 1})`, "DOMException: Failed to construct 'AudioContext': The hardware sample rate provided (1) is outside the range [3000, 768000]."},
		{`CSS.escape()`, "TypeError: Failed to execute 'escape' on 'CSS': 1 argument required, but only 0 present."},
	} {
		e.Expect(`em(function () { `+c[0]+` })`, c[1])
	}
}
