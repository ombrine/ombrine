package vt

import (
	"bytes"
	"reflect"
	"testing"
	"unicode/utf8"
)

func FuzzDecoder(f *testing.F) {
	for _, s := range []string{
		"a", "\x1b", "\x1b[1;5A", "\x1b[<0;10;5M", "\x1b[M !!", "\x1b[200~x\x1b[201~",
		"\x1bOP", "\x1b\x1b[A", "\x1b[27;5;105~", "\x1b[97;5u", "\x1b[[A", "\xe2\x82\xac",
		"\x1b[I", "\x1b[5^", "\x1b[3$", "\x1b[?1;2c", "\x1b[200~\x1b[20", "\xff\x9b\x1b\xc3",
		"\x1b_Gi=31;OK\x1b\\", "\x1bP1+r544E=6B69747479\x1b\\", "\x1b]11;rgb:0/0/0\x07", "\x1b[6;20;10t", "\x1bPabc", "\x1b\x1b[200~",
	} {
		f.Add([]byte(s), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, split uint8) {
		var d Decoder
		whole := d.Feed(in)
		whole = append(whole, d.Flush()...)
		checkEvents(t, in, whole)
		if d.Pending() && !d.inPaste {
			t.Fatal("pending after Flush")
		}

		// Feeding in chunks gives the same events (Flush only at the end).
		var d2 Decoder
		var chunked []Event
		step := int(split%16) + 1
		for i := 0; i < len(in); i += step {
			chunked = append(chunked, d2.Feed(in[i:min(i+step, len(in))])...)
		}
		chunked = append(chunked, d2.Flush()...)
		if !reflect.DeepEqual(whole, chunked) {
			t.Fatalf("chunked (%d) differs:\n%+v\n%+v", step, whole, chunked)
		}
	})
}

func checkEvents(t *testing.T, in []byte, evs []Event) {
	t.Helper()
	if len(evs) > len(in)+1 {
		t.Fatalf("%d events from %d bytes", len(evs), len(in))
	}
	for _, ev := range evs {
		switch ev.Kind {
		case EvKey:
			if ev.Key <= KeyNone || ev.Key > KeyF12 {
				t.Fatalf("bad key %+v", ev)
			}
			if ev.Key == KeyRune && (!utf8.ValidRune(ev.Rune) || ev.Rune < 0x20 && ev.Rune != 0 || ev.Rune == 0x7f || ev.Rune >= 0x80 && ev.Rune <= 0x9f) {
				t.Fatalf("bad rune %+v", ev)
			}
		case EvMouse:
			if ev.X < 0 || ev.Y < 0 || ev.Button < MouseNone || ev.Button > MouseWheelRight ||
				ev.Action < MousePress || ev.Action > MouseMotion {
				t.Fatalf("bad mouse %+v", ev)
			}
		case EvPaste:
			if len(ev.Text) > 3*MaxPaste || !utf8.ValidString(ev.Text) {
				t.Fatalf("bad paste len %d", len(ev.Text))
			}
		case EvFocus:
		case EvReply:
			if len(ev.Text) > MaxReply+64 {
				t.Fatalf("reply too long: %d", len(ev.Text))
			}
		default:
			t.Fatalf("bad kind %+v", ev)
		}
	}
}

func FuzzScreen(f *testing.F) {
	f.Add("hello", "title", int32('x'), "\u0301", uint8(0))
	f.Add("\x1b[2J\u202e\u0085", "\x1b]0;\x07", int32(0x1b), "\x1b\u0302", uint8(1))
	f.Add("日本\u200d\xff", "\u2066\x9c", int32(0xd800), "a", uint8(2))
	f.Fuzz(func(t *testing.T, text, title string, r int32, comb string, mode uint8) {
		var buf bytes.Buffer
		s := NewScreen(&buf, 12, 3, Profile(mode%4))
		s.Enter()
		s.SetTitle(title)
		s.Text(int(mode%5)-1, 0, text, RGB(mode, 2, 3), Indexed(mode), Attr(mode))
		s.Text(0, 1, title, Default, Default, 0)
		for x := 0; x < 12; x++ {
			s.Set(x, 2, Cell{R: rune(r) + rune(x), Comb: comb, W: mode % 3, Attr: Attr(mode)})
		}
		s.ShowCursor(int(mode%13), 1)
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
		s.Text(int(mode%7), 2, text, Default, RGB(1, 1, 1), 0)
		s.Set(int(mode%12), 1, Cell{R: '日'})
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
		s.Leave()
		if err := checkOutput(buf.Bytes()); err != nil {
			t.Fatalf("%v in %q", err, buf.Bytes())
		}
		// Wide cells are always followed by a continuation, and only there.
		for y := 0; y < 3; y++ {
			for x := 0; x < 12; x++ {
				c := s.Get(x, y)
				if c.W == 2 && (x == 11 || s.Get(x+1, y).W != 0) || c.W == 0 && (x == 0 || s.Get(x-1, y).W != 2) {
					t.Fatalf("bad wide pairing at %d,%d", x, y)
				}
				if utf8.RuneCountInString(c.Comb) > maxComb {
					t.Fatalf("too many marks at %d,%d", x, y)
				}
			}
		}
		if got := SafeString(text); checkText([]byte(got)) != nil {
			t.Fatalf("SafeString(%q) = %q unsafe", text, got)
		}
	})
}

// FuzzCaps feeds terminal replies (the answers to ProbeQuery) through the
// decoder into Caps: whatever a hostile terminal or program says, the
// cell size stays sane and the name short and printable.
func FuzzCaps(f *testing.F) {
	for _, s := range []string{"\x1b_Gi=31;OK\x1b\\", "\x1bP>|kitty(0.35)\x1b\\", "\x1bP1+r544E=6B69747479\x1b\\",
		"\x1b[6;20;10t", "\x1b[4;99999999;0t", "\x1b[?62;4;22c", "\x1bP1+r544E=zz\x1b\\", "\x1b[6;1;1t"} {
		f.Add([]byte(s), uint8(80), uint8(24))
	}
	f.Fuzz(func(t *testing.T, in []byte, cols, rows uint8) {
		var d Decoder
		var c Caps
		for _, ev := range append(d.Feed(in), d.Flush()...) {
			c.Reply(ev, int(cols), int(rows))
		}
		if c.CellW < 0 || c.CellW > 512 || c.CellH < 0 || c.CellH > 512 || (c.CellW == 0) != (c.CellH == 0) {
			t.Fatalf("cell size %dx%d", c.CellW, c.CellH)
		}
		if len(c.Name) > 64 {
			t.Fatalf("name of %d bytes", len(c.Name))
		}
		for _, r := range c.Name {
			if r < 0x20 || r >= 0x7f {
				t.Fatalf("name %q", c.Name)
			}
		}
		_ = c.Best()
	})
}
