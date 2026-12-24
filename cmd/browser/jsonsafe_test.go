package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestJSONTerminalSafe: -dump -format=json on a terminal escapes DEL, C1,
// bidi and other format characters (and all non-ASCII in a non-UTF-8
// locale) as \uXXXX, keeping the same JSON value (review nx4 #3).
func TestJSONTerminalSafe(t *testing.T) {
	in := map[string]string{"title": "T\x1b]52;c;x\x07\u009b31m\u009d52;c\u009c\x7f\u202eSPOOF \u011d52 é 😀 \u2028"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, ascii := range []bool{false, true} {
		out := jsonTerminalSafe(b, ascii)
		for _, bad := range [][]byte{{0x1b}, {0x7f}, []byte("\u009b"), []byte("\u009d"), []byte("\u202e"), []byte("\u2028")} {
			if bytes.Contains(out, bad) {
				t.Fatalf("ascii=%v: raw %q in %s", ascii, bad, out)
			}
		}
		if ascii {
			for _, c := range out {
				if c >= 0x80 {
					t.Fatalf("non-ASCII byte in %s", out)
				}
			}
		} else if !bytes.Contains(out, []byte("é")) {
			t.Fatalf("UTF-8 text escaped needlessly: %s", out)
		}
		var back map[string]string
		if err := json.Unmarshal(out, &back); err != nil || back["title"] != in["title"] {
			t.Fatalf("ascii=%v: value changed (%v): %q", ascii, err, back["title"])
		}
	}
}
