package vt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"io"
	"strconv"
	"strings"
	"testing"
)

// testImage is a w x h image: red left half, blue right half, a
// transparent bottom-right pixel.
func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= w/2 {
				c = color.RGBA{0, 0, 255, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	img.SetRGBA(w-1, h-1, color.RGBA{})
	return img
}

// decodeSixel is a small sixel interpreter (DCS P1;P2;P3 q "Pan;Pad;Ph;Pv
// #reg;2;r;g;b ... $ - ST): the image it draws, nil pixels unset.
func decodeSixel(t *testing.T, seq []byte) (w, h int, px map[[2]int]color.RGBA) {
	t.Helper()
	s := string(seq)
	if !strings.HasPrefix(s, "\x1bP") || !strings.HasSuffix(s, "\x1b\\") {
		t.Fatalf("not a DCS: %q", s[:min(len(s), 20)])
	}
	body := s[2 : len(s)-2]
	q := strings.IndexByte(body, 'q')
	if q < 0 {
		t.Fatal("no q")
	}
	body = body[q+1:]
	pal := map[int]color.RGBA{}
	px = map[[2]int]color.RGBA{}
	num := func(i int) (int, int) {
		j := i
		for j < len(body) && body[j] >= '0' && body[j] <= '9' {
			j++
		}
		v, _ := strconv.Atoi(body[i:j])
		return v, j
	}
	x, band, cur := 0, 0, 0
	for i := 0; i < len(body); {
		c := body[i]
		switch {
		case c == '"':
			var v [4]int
			i++
			for k := 0; k < 4; k++ {
				v[k], i = num(i)
				if i < len(body) && body[i] == ';' {
					i++
				}
			}
			w, h = v[2], v[3]
		case c == '#':
			var reg int
			reg, i = num(i + 1)
			if i < len(body) && body[i] == ';' {
				var sys, r, g, b int
				sys, i = num(i + 1)
				r, i = num(i + 1)
				g, i = num(i + 1)
				b, i = num(i + 1)
				if sys != 2 {
					t.Fatalf("colour system %d", sys)
				}
				pal[reg] = color.RGBA{uint8(r * 255 / 100), uint8(g * 255 / 100), uint8(b * 255 / 100), 255}
			}
			cur = reg
		case c == '$':
			x = 0
			i++
		case c == '-':
			x = 0
			band++
			i++
		case c == '!':
			var n int
			n, i = num(i + 1)
			ch := body[i]
			for k := 0; k < n; k++ {
				put(px, x, band, ch, pal[cur])
				x++
			}
			i++
		case c >= 63 && c <= 126:
			put(px, x, band, c, pal[cur])
			x++
			i++
		default:
			t.Fatalf("unexpected byte %q at %d", c, i)
		}
	}
	return w, h, px
}

func put(px map[[2]int]color.RGBA, x, band int, ch byte, c color.RGBA) {
	bits := ch - 63
	for k := 0; k < 6; k++ {
		if bits&(1<<k) != 0 {
			px[[2]int{x, band*6 + k}] = c
		}
	}
}

func TestSixel(t *testing.T) {
	img := testImage(20, 13)
	seq := EncodeSixel(img)
	w, h, px := decodeSixel(t, seq.b)
	if w != 20 || h != 12 { // cut to whole bands
		t.Fatalf("raster %dx%d", w, h)
	}
	for y := 0; y < 12; y++ {
		for x := 0; x < 20; x++ {
			got, ok := px[[2]int{x, y}]
			want := color.RGBA{255, 0, 0, 255}
			if x >= 10 {
				want = color.RGBA{0, 0, 255, 255}
			}
			if !ok || got != want {
				t.Fatalf("pixel %d,%d = %v %v, want %v", x, y, got, ok, want)
			}
		}
	}
	for k := range px {
		if k[1] >= 12 || k[0] >= 20 {
			t.Fatalf("pixel outside the image: %v", k)
		}
	}
	if err := checkImageSeq(seq.b); err != nil {
		t.Fatal(err)
	}
	// run-length encoding keeps flat images small
	if big := EncodeSixel(image.NewUniform(color.RGBA{1, 2, 3, 255})); !big.Empty() {
		t.Fatal("unbounded image encoded")
	}
	flat := image.NewRGBA(image.Rect(0, 0, 600, 60))
	for i := range flat.Pix {
		flat.Pix[i] = 0xff
	}
	if n := EncodeSixel(flat).Len(); n > 2000 {
		t.Fatalf("flat 600x60 sixel is %d bytes", n)
	}
}

func TestKitty(t *testing.T) {
	img := testImage(64, 64) // more than one chunk
	seq := KittyTransmit(7, img)
	s := string(seq.b)
	var payload strings.Builder
	var first string
	n := 0
	for len(s) > 0 {
		if !strings.HasPrefix(s, "\x1b_G") {
			t.Fatalf("not an APC G: %q", s[:min(20, len(s))])
		}
		end := strings.Index(s, "\x1b\\")
		ctl, data, _ := strings.Cut(s[3:end], ";")
		if n == 0 {
			first = ctl
		}
		if len(data) > kittyChunk {
			t.Fatalf("chunk of %d", len(data))
		}
		payload.WriteString(data)
		last := strings.Contains(ctl, "m=0")
		s = s[end+2:]
		n++
		if last != (s == "") {
			t.Fatalf("m=0 on chunk %d with %d bytes left", n, len(s))
		}
	}
	for _, kv := range []string{"a=t", "f=32", "o=z", "q=2", "i=7", "s=64", "v=64"} {
		if !strings.Contains(","+first+",", ","+kv+",") {
			t.Fatalf("first chunk %q lacks %s", first, kv)
		}
	}
	z, err := base64.StdEncoding.DecodeString(payload.String())
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	if len(raw) != 64*64*4 {
		t.Fatalf("%d bytes of pixels", len(raw))
	}
	if raw[0] != 255 || raw[2] != 0 || raw[32*4+2] != 255 || raw[len(raw)-1] != 0 {
		t.Fatalf("pixels wrong: %v %v", raw[:4], raw[32*4:32*4+4])
	}
	pl := string(KittyPlace(7, image.Rect(0, 8, 64, 40), 8, 2).b)
	if pl != "\x1b_Ga=p,q=2,C=1,i=7,x=0,y=8,w=64,h=32,c=8,r=2\x1b\\" {
		t.Fatalf("place %q", pl)
	}
	if !KittyPlace(0, image.Rect(0, 0, 1, 1), 1, 1).Empty() || !KittyTransmit(0, img).Empty() {
		t.Fatal("id 0 accepted")
	}
}

func TestITerm2(t *testing.T) {
	img := testImage(16, 8)
	s := string(EncodeITerm2(img, 4, 2).b)
	if !strings.HasPrefix(s, "\x1b]1337;File=") || !strings.HasSuffix(s, "\a") {
		t.Fatalf("not OSC 1337: %q", s[:20])
	}
	args, data, _ := strings.Cut(s[len("\x1b]1337;File="):len(s)-1], ":")
	for _, kv := range []string{"inline=1", "width=4", "height=2", "preserveAspectRatio=0"} {
		if !strings.Contains(";"+args+";", ";"+kv+";") {
			t.Fatalf("args %q lack %s", args, kv)
		}
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "size="+strconv.Itoa(len(b))) {
		t.Fatalf("size wrong in %q (%d)", args, len(b))
	}
	p, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if p.Bounds().Dx() != 16 || p.Bounds().Dy() != 8 {
		t.Fatalf("png %v", p.Bounds())
	}
	if r, _, b, _ := p.At(15, 0).RGBA(); r != 0 || b != 0xffff {
		t.Fatal("png pixels wrong")
	}
}

// checkImageSeq checks that an encoded image holds no byte that could end
// its string early or start another sequence: printable ASCII only between
// its introducer and its terminator.
func checkImageSeq(b []byte) error {
	s := string(b)
	for len(s) > 0 {
		if len(s) < 3 || s[0] != 0x1b {
			return io.ErrUnexpectedEOF
		}
		var end int
		switch s[1] {
		case 'P', '_':
			end = strings.Index(s, "\x1b\\")
		case ']':
			end = strings.IndexByte(s, '\a')
		default:
			return io.ErrUnexpectedEOF
		}
		if end < 0 {
			return io.ErrUnexpectedEOF
		}
		for _, c := range []byte(s[2:end]) {
			if c < 0x20 || c > 0x7e {
				return io.ErrUnexpectedEOF
			}
		}
		if s[1] == ']' {
			s = s[end+1:]
		} else {
			s = s[end+2:]
		}
	}
	return nil
}

func TestImageSeqsAreClean(t *testing.T) {
	img := testImage(33, 17)
	for _, seq := range []ImageSeq{EncodeSixel(img), KittyTransmit(1, img), KittyPlace(1, img.Bounds(), 3, 1),
		EncodeITerm2(img, 3, 1), KittyClear(), KittyFree()} {
		if err := checkImageSeq(seq.b); err != nil {
			t.Fatalf("%q: %v", seq.b[:min(len(seq.b), 30)], err)
		}
	}
}

func TestWriteImages(t *testing.T) {
	var buf bytes.Buffer
	s := NewScreen(&buf, 20, 5, TrueColor)
	s.Flush()
	buf.Reset()
	s.WriteImages([]ImageSeq{KittyClear()}, []ImagePlacement{{X: 2, Y: 1, Seq: KittyPlace(3, image.Rect(0, 0, 8, 16), 1, 1)},
		{X: 25, Y: 1, Seq: KittyPlace(3, image.Rect(0, 0, 8, 16), 1, 1)}})
	got := buf.String()
	want := "\x1b[?2026h\x1b_Ga=d,d=a,q=2\x1b\\\x1b[2;3H\x1b_Ga=p,q=2,C=1,i=3,x=0,y=0,w=8,h=16,c=1,r=1\x1b\\\x1b[?2026l"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// the next Flush positions the cursor again
	buf.Reset()
	s.Text(0, 0, "x", Default, Default, 0)
	s.Flush()
	if !strings.Contains(buf.String(), "\x1b[1;1H") {
		t.Fatalf("no CUP after images: %q", buf.String())
	}
}

func TestCaps(t *testing.T) {
	var c Caps
	for _, ev := range feedAll("\x1b_Gi=31;OK\x1b\\\x1bP>|kitty(0.35)\x1b\\\x1b[6;20;10t\x1b[?62;4;22c") {
		if !c.Reply(ev, 80, 24) {
			t.Fatalf("not a reply: %+v", ev)
		}
	}
	if !c.Done || !c.Kitty || !c.Sixel || c.CellW != 10 || c.CellH != 20 || c.Name != "kitty(0.35)" || c.Best() != ImageKitty {
		t.Fatalf("caps %+v", c)
	}
	c = Caps{}
	for _, ev := range feedAll("\x1b_Gi=31;ENOTSUPPORTED:x\x1b\\\x1bP1+r544E=57657A5465726D\x1b\\\x1b[4;480;800t\x1b[?62;22c") {
		c.Reply(ev, 80, 24)
	}
	if c.Kitty || c.Sixel || !c.ITerm2 || c.CellW != 10 || c.CellH != 20 || c.Best() != ImageITerm2 {
		t.Fatalf("caps %+v", c)
	}
	c = Caps{}
	for _, ev := range feedAll("\x1b[?1;2c") {
		c.Reply(ev, 80, 24)
	}
	if !c.Done || c.Best() != ImageNone {
		t.Fatalf("plain vt100: %+v", c)
	}
	if c.Reply(r('a', 0), 80, 24) {
		t.Fatal("a key taken as a reply")
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, tt := range []struct {
		env   map[string]string
		known ImageProto
		probe bool
	}{
		{map[string]string{"TERM": "xterm-256color"}, ImageNone, true},
		{map[string]string{"TERM": "xterm-kitty"}, ImageKitty, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "iTerm.app"}, ImageITerm2, true},
		{map[string]string{"TERM": "screen-256color", "TMUX": "/tmp/x"}, ImageNone, false},
		{map[string]string{"TERM": "linux"}, ImageNone, false},
		{map[string]string{"TERM": "dumb"}, ImageNone, false},
		{map[string]string{}, ImageNone, false},
	} {
		k, p := EnvImages(env(tt.env))
		if k != tt.known || p != tt.probe {
			t.Errorf("%v: %v %v", tt.env, k, p)
		}
	}
	if q := ProbeQuery(); !bytes.HasSuffix(q, []byte("\x1b[c")) {
		t.Fatal("DA1 must come last")
	}
}

// TestUnpremulClamps: colour above alpha (not premultiplied) saturates
// instead of wrapping (review nx4 suspected #4).
func TestUnpremulClamps(t *testing.T) {
	if unpremul(200, 150) != 255 || unpremul(75, 150) != 127 || unpremul(9, 0) != 0 {
		t.Fatal(unpremul(200, 150), unpremul(75, 150), unpremul(9, 0))
	}
}
