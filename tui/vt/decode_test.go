package vt

import (
	"reflect"
	"strings"
	"testing"
)

func k(key Key, m Mod) Event    { return keyEv(key, m) }
func r(ch rune, m Mod) Event    { return runeEv(ch, m) }
func feedAll(in string) []Event { var d Decoder; return append(d.Feed([]byte(in)), d.Flush()...) }

func TestDecodeKeys(t *testing.T) {
	tests := []struct {
		in   string
		want []Event
	}{
		{"a", []Event{r('a', 0)}},
		{"aZ1", []Event{r('a', 0), r('Z', 0), r('1', 0)}},
		{"é€😀", []Event{r('é', 0), r('€', 0), r('😀', 0)}},
		{"\r", []Event{k(KeyEnter, 0)}},
		{"\n", []Event{k(KeyEnter, 0)}},
		{"\t", []Event{k(KeyTab, 0)}},
		{"\x7f", []Event{k(KeyBackspace, 0)}},
		{"\x08", []Event{k(KeyBackspace, 0)}},
		{"\x01", []Event{r('a', ModCtrl)}},
		{"\x03", []Event{r('c', ModCtrl)}},
		{"\x1a", []Event{r('z', ModCtrl)}},
		{"\x00", []Event{r(' ', ModCtrl)}},
		{"\x1c\x1f", []Event{r('\\', ModCtrl), r('_', ModCtrl)}},
		{"\x1b", []Event{k(KeyEscape, 0)}},
		{"\x1b\x1b", []Event{k(KeyEscape, 0), k(KeyEscape, 0)}},
		{"\x1ba", []Event{r('a', ModAlt)}},
		{"\x1bé", []Event{r('é', ModAlt)}},
		{"\x1b\x01", []Event{r('a', ModAlt|ModCtrl)}},
		{"\x1b\x7f", []Event{k(KeyBackspace, ModAlt)}},
		{"\x1b[", []Event{r('[', ModAlt)}},
		{"\x1bO", []Event{r('O', ModAlt)}},
		{"\x1b[A\x1b[B\x1b[C\x1b[D", []Event{k(KeyUp, 0), k(KeyDown, 0), k(KeyRight, 0), k(KeyLeft, 0)}},
		{"\x1bOA\x1bOD\x1bOH\x1bOF", []Event{k(KeyUp, 0), k(KeyLeft, 0), k(KeyHome, 0), k(KeyEnd, 0)}},
		{"\x1b[H\x1b[F", []Event{k(KeyHome, 0), k(KeyEnd, 0)}},
		{"\x1b[1;5A", []Event{k(KeyUp, ModCtrl)}},
		{"\x1b[1;2B", []Event{k(KeyDown, ModShift)}},
		{"\x1b[1;3C", []Event{k(KeyRight, ModAlt)}},
		{"\x1b[1;8D", []Event{k(KeyLeft, ModShift|ModAlt|ModCtrl)}},
		{"\x1b[1;9H", []Event{k(KeyHome, ModAlt)}}, // meta
		{"\x1b[1~\x1b[7~\x1b[4~\x1b[8~", []Event{k(KeyHome, 0), k(KeyHome, 0), k(KeyEnd, 0), k(KeyEnd, 0)}},
		{"\x1b[2~\x1b[3~\x1b[5~\x1b[6~", []Event{k(KeyInsert, 0), k(KeyDelete, 0), k(KeyPgUp, 0), k(KeyPgDn, 0)}},
		{"\x1b[3;5~", []Event{k(KeyDelete, ModCtrl)}},
		{"\x1b[11~\x1b[15~\x1b[17~\x1b[21~\x1b[23~\x1b[24~", []Event{k(KeyF1, 0), k(KeyF5, 0), k(KeyF6, 0), k(KeyF10, 0), k(KeyF11, 0), k(KeyF12, 0)}},
		{"\x1b[15;2~", []Event{k(KeyF5, ModShift)}},
		{"\x1bOP\x1bOQ\x1bOR\x1bOS", []Event{k(KeyF1, 0), k(KeyF2, 0), k(KeyF3, 0), k(KeyF4, 0)}},
		{"\x1b[1;5P\x1b[1;2S", []Event{k(KeyF1, ModCtrl), k(KeyF4, ModShift)}},
		{"\x1bO5P", []Event{k(KeyF1, ModCtrl)}},
		{"\x1b[[A\x1b[[E", []Event{k(KeyF1, 0), k(KeyF5, 0)}},
		{"\x1b[Z", []Event{k(KeyBacktab, 0)}},
		{"\x1b[1;2Z", []Event{k(KeyBacktab, 0)}},
		// rxvt
		{"\x1b[a\x1b[d", []Event{k(KeyUp, ModShift), k(KeyLeft, ModShift)}},
		{"\x1bOa\x1bOc", []Event{k(KeyUp, ModCtrl), k(KeyRight, ModCtrl)}},
		{"\x1b[5^\x1b[3$\x1b[2@", []Event{k(KeyPgUp, ModCtrl), k(KeyDelete, ModShift), k(KeyInsert, ModCtrl|ModShift)}},
		{"\x1b\x1b[A", []Event{k(KeyUp, ModAlt)}},
		{"\x1b\x1bOB", []Event{k(KeyDown, ModAlt)}},
		// keypad
		{"\x1bOM\x1bOk\x1bOp\x1bOy\x1bOX", []Event{k(KeyEnter, 0), r('+', 0), r('0', 0), r('9', 0), r('=', 0)}},
		// kitty / modifyOtherKeys
		{"\x1b[97;5u", []Event{r('a', ModCtrl)}},
		{"\x1b[13;2u", []Event{k(KeyEnter, ModShift)}},
		{"\x1b[9;2u", []Event{k(KeyBacktab, 0)}},
		{"\x1b[27;5;105~", []Event{r('i', ModCtrl)}},
		{"\x1b[27;6;65~", []Event{r('a', ModCtrl|ModShift)}},
		{"\x1b[57399u", nil}, // kitty functional key in the PUA: dropped
		// focus
		{"\x1b[I\x1b[O", []Event{{Kind: EvFocus, Focused: true}, {Kind: EvFocus, Focused: false}}},
		// unknown / malformed sequences are dropped without eating input
		{"\x1b[99~x", []Event{r('x', 0)}},
		{"\x1b[?1;2cx", []Event{{Kind: EvReply, Rune: 'c', Text: "?1;2"}, r('x', 0)}},
		{"\x1b[1;2\x1b[A", []Event{k(KeyUp, 0)}},
		{"\x1b[12\x03", []Event{r('c', ModCtrl)}},
		{"\x1bO\x01", []Event{r('O', ModAlt), r('a', ModCtrl)}},
		{"\x1b[[\x01", []Event{r('a', ModCtrl)}},
		{"\x1b[" + strings.Repeat("1", 200) + "~x", []Event{r('x', 0)}},
		{"\x1b[" + strings.Repeat(";", 100) + "Ax", []Event{r('x', 0)}},
		{"\x1b[1;2;3;4;5;6;7;8;9;10Ax", []Event{r('x', 0)}},
		{"\x1b[99999999999999999999~x", []Event{r('x', 0)}},
		// invalid UTF-8 and C1 are dropped
		{"\xffa\xc3", []Event{r('a', 0)}},
		{"\xc2\x9bA", []Event{r('A', 0)}},
		{"\x9b", nil},
		{"\x1b\xff", []Event{k(KeyEscape, 0)}},
		{"\x1b\xc3", []Event{k(KeyEscape, 0)}},
	}
	for _, tt := range tests {
		got := feedAll(tt.in)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tt.in, got, tt.want)
		}
	}
}

func TestDecodeSplit(t *testing.T) {
	// Every split of the input must give the same events as feeding it at once.
	in := "a\x1b[1;5A€\x1b[<0;10;5M\x1b[200~p\x1b[201~\x1bOP\x1bx😀\x1b[M !!\x1b\x1b[B"
	want := feedAll(in)
	for i := 0; i <= len(in); i++ {
		var d Decoder
		got := d.Feed([]byte(in[:i]))
		got = append(got, d.Feed([]byte(in[i:]))...)
		got = append(got, d.Flush()...)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("split at %d:\n got %+v\nwant %+v", i, got, want)
		}
	}
	var d Decoder
	var got []Event
	for i := 0; i < len(in); i++ {
		got = append(got, d.Feed([]byte{in[i]})...)
	}
	got = append(got, d.Flush()...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bytewise:\n got %+v\nwant %+v", got, want)
	}
}

func TestDecodePending(t *testing.T) {
	var d Decoder
	if evs := d.Feed([]byte("\x1b")); len(evs) != 0 || !d.Pending() {
		t.Fatalf("lone ESC: %v pending=%v", evs, d.Pending())
	}
	if evs := d.Feed([]byte("[")); len(evs) != 0 || !d.Pending() {
		t.Fatalf("ESC [: %v", evs)
	}
	if evs := d.Feed([]byte("A")); !reflect.DeepEqual(evs, []Event{k(KeyUp, 0)}) || d.Pending() {
		t.Fatalf("ESC [ A: %v", evs)
	}
	d.Feed([]byte("\xe2\x82"))
	if !d.Pending() {
		t.Fatal("split UTF-8 not pending")
	}
	if evs := d.Feed([]byte("\xac")); !reflect.DeepEqual(evs, []Event{r('€', 0)}) {
		t.Fatalf("split euro: %v", evs)
	}
	d.Feed([]byte("\xe2\x82"))
	if evs := d.Flush(); len(evs) != 0 || d.Pending() {
		t.Fatalf("flushed partial UTF-8: %v", evs)
	}
	d.Feed([]byte("\x1b[1;5"))
	if evs := d.Flush(); len(evs) != 0 || d.Pending() {
		t.Fatalf("flushed partial CSI: %v", evs)
	}
}

func TestDecodeMouse(t *testing.T) {
	m := func(b MouseButton, a MouseAction, x, y int, mod Mod) Event {
		return Event{Kind: EvMouse, Button: b, Action: a, X: x, Y: y, Mod: mod}
	}
	tests := []struct {
		in   string
		want []Event
	}{
		{"\x1b[<0;10;5M", []Event{m(MouseLeft, MousePress, 9, 4, 0)}},
		{"\x1b[<0;10;5m", []Event{m(MouseLeft, MouseRelease, 9, 4, 0)}},
		{"\x1b[<1;1;1M", []Event{m(MouseMiddle, MousePress, 0, 0, 0)}},
		{"\x1b[<2;3;4M", []Event{m(MouseRight, MousePress, 2, 3, 0)}},
		{"\x1b[<32;7;8M", []Event{m(MouseLeft, MouseMotion, 6, 7, 0)}},
		{"\x1b[<35;7;8M", []Event{m(MouseNone, MouseMotion, 6, 7, 0)}},
		{"\x1b[<64;5;5M\x1b[<65;5;5M\x1b[<66;5;5M\x1b[<67;5;5M", []Event{
			m(MouseWheelUp, MousePress, 4, 4, 0), m(MouseWheelDown, MousePress, 4, 4, 0),
			m(MouseWheelLeft, MousePress, 4, 4, 0), m(MouseWheelRight, MousePress, 4, 4, 0)}},
		{"\x1b[<20;2;2M", []Event{m(MouseLeft, MousePress, 1, 1, ModShift|ModCtrl)}},
		{"\x1b[<8;2;2M", []Event{m(MouseLeft, MousePress, 1, 1, ModAlt)}},
		{"\x1b[<0;0;0M", []Event{m(MouseLeft, MousePress, 0, 0, 0)}},
		{"\x1b[<0;99999999999;3M", []Event{m(MouseLeft, MousePress, maxParamValue-1, 2, 0)}},
		{"\x1b[<128;1;1Mx", []Event{r('x', 0)}},
		{"\x1b[<0;1Mx", []Event{r('x', 0)}},
		{"\x1b[<0;1;1;1Mx", []Event{r('x', 0)}},
		// X10
		{"\x1b[M !!", []Event{m(MouseLeft, MousePress, 0, 0, 0)}},
		{"\x1b[M#*+", []Event{m(MouseNone, MouseRelease, 9, 10, 0)}},
		{"\x1b[M`!!", []Event{m(MouseWheelUp, MousePress, 0, 0, 0)}},
		{"\x1b[M\xff\xff\xff", nil},
		{"\x1b[M \xff\xff", []Event{m(MouseLeft, MousePress, 222, 222, 0)}},
		{"\x1b[M  !x", []Event{r('x', 0)}},
	}
	for _, tt := range tests {
		got := feedAll(tt.in)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tt.in, got, tt.want)
		}
	}
}

func TestDecodePaste(t *testing.T) {
	got := feedAll("a\x1b[200~hello\r\nworld\x1b[A\x03\x1b[201~b")
	want := []Event{r('a', 0), {Kind: EvPaste, Text: "hello\nworld\x1b[A\x03"}, r('b', 0)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// Terminator split over feeds, ESC inside the paste.
	var d Decoder
	var evs []Event
	for _, part := range []string{"\x1b[20", "0~x\x1b", "\x1b[20", "1", "~y"} {
		evs = append(evs, d.Feed([]byte(part))...)
	}
	want = []Event{{Kind: EvPaste, Text: "x\x1b"}, r('y', 0)}
	if !reflect.DeepEqual(evs, want) {
		t.Fatalf("split: got %+v", evs)
	}
	// Oversized paste: capped, terminator still found.
	big := strings.Repeat("x", MaxPaste+12345)
	evs = feedAll("\x1b[200~" + big + "\x1b[201~z")
	if len(evs) != 2 || evs[0].Kind != EvPaste || len(evs[0].Text) != MaxPaste || evs[1] != r('z', 0) {
		t.Fatalf("big paste: %d events, len %d", len(evs), len(evs[0].Text))
	}
	// Invalid UTF-8 inside a paste becomes U+FFFD.
	evs = feedAll("\x1b[200~a\xffb\x1b[201~")
	if len(evs) != 1 || evs[0].Text != "a\uFFFDb" {
		t.Fatalf("invalid paste: %+v", evs)
	}
	// Unterminated paste: Flush keeps waiting, then gives up.
	d = Decoder{}
	d.Feed([]byte("\x1b[200~abc\x1b[20"))
	for i := 0; i < pasteIdleFlushes-1; i++ {
		if evs := d.Flush(); evs != nil {
			t.Fatalf("flush %d ended paste: %v", i, evs)
		}
	}
	evs = d.Flush()
	if len(evs) != 1 || evs[0].Text != "abc\x1b[20" || d.Pending() {
		t.Fatalf("idle end: %+v pending=%v", evs, d.Pending())
	}
	if evs := d.Feed([]byte("q")); !reflect.DeepEqual(evs, []Event{r('q', 0)}) {
		t.Fatalf("after paste: %v", evs)
	}
	// Stray paste end is dropped.
	if evs := feedAll("\x1b[201~q"); !reflect.DeepEqual(evs, []Event{r('q', 0)}) {
		t.Fatalf("stray end: %v", evs)
	}
}

func TestDecodeOversizedSkip(t *testing.T) {
	// The tail of an over-long CSI sequence must not leak as keystrokes.
	in := "\x1b[" + strings.Repeat("1;", 100) + "5~q"
	if got := feedAll(in); !reflect.DeepEqual(got, []Event{r('q', 0)}) {
		t.Fatalf("got %+v", got)
	}
	in = "\x1b[" + strings.Repeat("1", 100) + "\x1b[Bq"
	if got := feedAll(in); !reflect.DeepEqual(got, []Event{k(KeyDown, 0), r('q', 0)}) {
		t.Fatalf("got %+v", got)
	}
}

func TestKeyString(t *testing.T) {
	if KeyF12.String() != "F12" || KeyRune.String() != "Rune" || Key(999).String() != "Key?" {
		t.Fatal("Key.String")
	}
}

func TestDecodeLarge(t *testing.T) {
	// Big mixed input, whole and in chunks: must stay linear and agree.
	var sb strings.Builder
	seed := uint32(1)
	parts := []string{"a", "\x1b", "[", "1;5", "A", "\x1b[<0;3;4M", "\x1b[200~", "\x1b[201~", "é", "\xff", "O", "~", ";", "\x1b[M"}
	for sb.Len() < 2<<20 {
		seed = seed*1664525 + 1013904223
		sb.WriteString(parts[seed>>16%uint32(len(parts))])
	}
	in := []byte(sb.String())
	var d1, d2 Decoder
	whole := append(d1.Feed(in), d1.Flush()...)
	var chunked []Event
	for i := 0; i < len(in); i += 4093 {
		chunked = append(chunked, d2.Feed(in[i:min(i+4093, len(in))])...)
	}
	chunked = append(chunked, d2.Flush()...)
	if !reflect.DeepEqual(whole, chunked) {
		t.Fatal("chunked decode differs")
	}
	checkEvents(t, in, whole)
}
