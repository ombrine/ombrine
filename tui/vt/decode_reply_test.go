package vt

import (
	"reflect"
	"strings"
	"testing"
)

func reply(intro rune, text string) Event { return Event{Kind: EvReply, Rune: intro, Text: text} }

func TestDecodeReplies(t *testing.T) {
	tests := []struct {
		in   string
		want []Event
	}{
		// DA1 with sixel (4), DA2
		{"\x1b[?62;4;22cx", []Event{reply('c', "?62;4;22"), r('x', 0)}},
		{"\x1b[>1;4000;0c", []Event{reply('c', ">1;4000;0")}},
		// kitty graphics answer (APC), XTGETTCAP and XTVERSION (DCS)
		{"\x1b_Gi=31;OK\x1b\\", []Event{reply('_', "Gi=31;OK")}},
		{"\x1bP1+r544E=6B69747479\x1b\\a", []Event{reply('P', "1+r544E=6B69747479"), r('a', 0)}},
		{"\x1bP>|WezTerm 2024\x1b\\", []Event{reply('P', ">|WezTerm 2024")}},
		// OSC with BEL
		{"\x1b]11;rgb:0000/0000/0000\x07", []Event{reply(']', "11;rgb:0000/0000/0000")}},
		// cell and window size reports
		{"\x1b[6;20;10t", []Event{reply('t', "6;20;10")}},
		{"\x1b[4;600;800t", []Event{reply('t', "4;600;800")}},
		{"\x1b[5;1;1t", nil}, // not a size report
		// a cancelled string and one cut by a new sequence
		{"\x1bPabc\x18x", []Event{r('x', 0)}},
		{"\x1bPab\x1b[A", []Event{k(KeyUp, 0)}},
		// unterminated: the user's Alt+P, Alt+_ ...
		{"\x1bP", []Event{r('P', ModAlt)}},
		{"\x1b_", []Event{r('_', ModAlt)}},
		{"\x1b]ab", []Event{r(']', ModAlt), r('a', 0), r('b', 0)}},
		{"\x1bPx\x1b", []Event{r('P', ModAlt), r('x', 0), k(KeyEscape, 0)}},
		// Esc before a paste, mouse or focus event is kept
		{"\x1b\x1b[200~hi\x1b[201~", []Event{k(KeyEscape, 0), {Kind: EvPaste, Text: "hi"}}},
		{"\x1b\x1b[<0;3;4M", []Event{k(KeyEscape, 0), {Kind: EvMouse, X: 2, Y: 3, Button: MouseLeft, Action: MousePress}}},
		{"\x1b\x1b[I", []Event{k(KeyEscape, 0), {Kind: EvFocus, Focused: true}}},
	}
	for _, tt := range tests {
		got := feedAll(tt.in)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q:\n got %+v\nwant %+v", tt.in, got, tt.want)
		}
	}
}

func TestDecodeReplyOversized(t *testing.T) {
	// an endless reply string is dropped up to its terminator and the
	// keys after it still arrive
	in := "\x1b_G" + strings.Repeat("A", 3*MaxReply) + "\x1b\\q"
	if got := feedAll(in); !reflect.DeepEqual(got, []Event{r('q', 0)}) {
		t.Fatalf("got %+v", got)
	}
	for _, step := range []int{1, 7, 1000, 4097} {
		var d Decoder
		var got []Event
		for i := 0; i < len(in); i += step {
			got = append(got, d.Feed([]byte(in[i:min(i+step, len(in))]))...)
		}
		got = append(got, d.Flush()...)
		if !reflect.DeepEqual(got, []Event{r('q', 0)}) {
			t.Fatalf("step %d: got %+v", step, got)
		}
	}
	// never terminated: Flush ends the skipping, input works again
	var d Decoder
	d.Feed([]byte("\x1bP" + strings.Repeat("x", 2*MaxReply)))
	if !d.Pending() {
		t.Fatal("not pending while skipping")
	}
	d.Flush()
	if got := d.Feed([]byte("q")); !reflect.DeepEqual(got, []Event{r('q', 0)}) {
		t.Fatalf("after flush: %+v", got)
	}
}

func TestDecodeReplySplit(t *testing.T) {
	in := "\x1b_Gi=31;OK\x1b\\a\x1bP1+r544E=78\x1b\\\x1b[?62;4c\x1b[6;16;8tb"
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
}
