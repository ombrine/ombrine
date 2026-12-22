package gif

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	stdgif "image/gif"
	stdpng "image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

const testdata = "../../testdata/gif"

func opts() common.Options { return common.Options{}.Norm() }

func samePixels(t *testing.T, name string, got, want image.Image) {
	t.Helper()
	gb, wb := got.Bounds(), want.Bounds()
	if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
		t.Fatalf("%s: bounds %v want %v", name, gb, wb)
	}
	for y := 0; y < gb.Dy(); y++ {
		for x := 0; x < gb.Dx(); x++ {
			r1, g1, b1, a1 := got.At(gb.Min.X+x, gb.Min.Y+y).RGBA()
			r2, g2, b2, a2 := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
			if r1>>8 != r2>>8 || g1>>8 != g2>>8 || b1>>8 != b2>>8 || a1>>8 != a2>>8 {
				t.Fatalf("%s: (%d,%d) = %d,%d,%d,%d want %d,%d,%d,%d", name, x, y,
					r1>>8, g1>>8, b1>>8, a1>>8, r2>>8, g2>>8, b2>>8, a2>>8)
			}
		}
	}
}

// refCompose composes stdlib-decoded GIF frames with browser semantics
// (transparent canvas, disposal 2 clears to transparent, 3 restores).
func refCompose(g *stdgif.GIF) []*image.RGBA {
	W, H := g.Config.Width, g.Config.Height
	canvas := image.NewRGBA(image.Rect(0, 0, W, H))
	var out []*image.RGBA
	var saved *image.RGBA
	prevDisp := byte(0)
	var prevRect image.Rectangle
	for i, fr := range g.Image {
		switch prevDisp {
		case 2:
			draw.Draw(canvas, prevRect, image.Transparent, image.Point{}, draw.Src)
		case 3:
			if saved != nil {
				draw.Draw(canvas, prevRect, saved, prevRect.Min, draw.Src)
			}
		}
		d := g.Disposal[i]
		if d == 3 && i == 0 {
			d = 2
		}
		if d == 3 {
			saved = image.NewRGBA(canvas.Rect)
			copy(saved.Pix, canvas.Pix)
		}
		// Opaque palette colors replace; the transparent index is skipped.
		b := fr.Bounds().Intersect(canvas.Rect)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c := fr.Palette[fr.ColorIndexAt(x, y)]
				if _, _, _, a := c.RGBA(); a == 0 {
					continue
				}
				canvas.Set(x, y, c)
			}
		}
		cp := image.NewRGBA(canvas.Rect)
		copy(cp.Pix, canvas.Pix)
		out = append(out, cp)
		prevDisp = d
		prevRect = fr.Bounds()
	}
	return out
}

func TestStdlibTestdata(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*.gif"))
	if len(files) < 5 {
		t.Fatal("missing testdata")
	}
	for _, fn := range files {
		data, _ := os.ReadFile(fn)
		base := filepath.Base(fn)
		want, err := stdgif.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: stdlib: %v", base, err)
		}
		got, err := Decode(data, opts())
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		if want.Bounds().Min == (image.Point{}) && want.Bounds().Size() == got.Bounds().Size() {
			samePixels(t, base, got, want)
		}
		cfg, err := DecodeConfig(data, opts())
		if err != nil || cfg.Width != got.Bounds().Dx() || cfg.Height != got.Bounds().Dy() {
			t.Fatalf("%s: config %+v %v", base, cfg, err)
		}
		g, err := stdgif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		anim, err := DecodeAll(data, opts())
		if err != nil {
			t.Fatalf("%s: DecodeAll: %v", base, err)
		}
		ref := refCompose(g)
		if len(ref) != len(anim.Frames) {
			t.Fatalf("%s: %d frames want %d", base, len(anim.Frames), len(ref))
		}
		for i := range ref {
			samePixels(t, fmt.Sprintf("%s frame %d", base, i), anim.Frames[i], ref[i])
		}
		// Reference PNG for video-001.
		if base == "video-001.gif" || base == "video-001.interlaced.gif" {
			rf, _ := os.ReadFile(filepath.Join(testdata, "video-001.reference.png"))
			rm, err := stdpng.Decode(bytes.NewReader(rf))
			if err == nil {
				_ = rm // GIF is quantized; only check dims
				if rm.Bounds().Size() != got.Bounds().Size() {
					t.Errorf("%s: size differs from reference", base)
				}
			}
		}
	}
}

func TestImageMagickCoalesce(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(testdata, "pil_disp*.gif"))
	if len(files) == 0 {
		t.Skip("no vectors")
	}
	for _, fn := range files {
		data, _ := os.ReadFile(fn)
		base := strings.TrimSuffix(filepath.Base(fn), ".gif")
		anim, err := DecodeAll(data, opts())
		if err != nil {
			t.Fatal(err)
		}
		if anim.LoopCount != 3 {
			t.Errorf("%s: loop count %d, want 3 (NETSCAPE 2 repeats)", base, anim.LoopCount)
		}
		for i, fr := range anim.Frames {
			rf, err := os.ReadFile(filepath.Join(testdata, fmt.Sprintf("%s.coal.%d.png", base, i)))
			if err != nil {
				t.Fatal(err)
			}
			rm, _ := stdpng.Decode(bytes.NewReader(rf))
			samePixels(t, fmt.Sprintf("%s frame %d", base, i), fr, rm)
			if want := time.Duration(30+10*i) * time.Millisecond; anim.Delays[i] != want {
				t.Errorf("%s frame %d delay %v want %v", base, i, anim.Delays[i], want)
			}
		}
	}
}

func randPalette(r *rand.Rand, n int, transparent int) color.Palette {
	p := make(color.Palette, n)
	for i := range p {
		p[i] = color.RGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), 255}
	}
	if transparent >= 0 && transparent < n {
		p[transparent] = color.RGBA{}
	}
	return p
}

func TestRoundTripGenerated(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	sizes := [][2]int{{1, 1}, {2, 2}, {7, 3}, {16, 16}, {33, 17}, {100, 70}, {257, 3}}
	for _, s := range sizes {
		for _, ncol := range []int{2, 4, 16, 64, 256} {
			W, H := s[0], s[1]
			g := &stdgif.GIF{Config: image.Config{Width: W, Height: H}, LoopCount: r.Intn(3)}
			nf := 1 + r.Intn(5)
			for i := 0; i < nf; i++ {
				x0, y0 := r.Intn(W), r.Intn(H)
				x1, y1 := x0+1+r.Intn(W-x0), y0+1+r.Intn(H-y0)
				if i == 0 {
					x0, y0, x1, y1 = 0, 0, W, H
				}
				tr := -1
				if r.Intn(2) == 0 {
					tr = r.Intn(ncol)
				}
				pal := randPalette(r, ncol, tr)
				m := image.NewPaletted(image.Rect(x0, y0, x1, y1), pal)
				for j := range m.Pix {
					if r.Intn(3) == 0 {
						m.Pix[j] = uint8(r.Intn(ncol))
					} else if j > 0 {
						m.Pix[j] = m.Pix[j-1]
					}
				}
				g.Image = append(g.Image, m)
				g.Delay = append(g.Delay, r.Intn(50))
				g.Disposal = append(g.Disposal, byte(r.Intn(4)))
			}
			var buf bytes.Buffer
			if err := stdgif.EncodeAll(&buf, g); err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()
			name := fmt.Sprintf("%dx%d-%dcol", W, H, ncol)
			ref, err := stdgif.DecodeAll(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			anim, err := DecodeAll(data, opts())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want := refCompose(ref)
			if len(want) != len(anim.Frames) {
				t.Fatalf("%s: frames %d want %d", name, len(anim.Frames), len(want))
			}
			for i := range want {
				samePixels(t, fmt.Sprintf("%s f%d", name, i), anim.Frames[i], want[i])
				if anim.Delays[i] != time.Duration(ref.Delay[i])*10*time.Millisecond {
					t.Fatalf("%s: delay", name)
				}
			}
			wantLoop := ref.LoopCount
			if wantLoop > 0 {
				wantLoop++
			}
			if anim.LoopCount != wantLoop {
				t.Fatalf("%s: loop %d want %d", name, anim.LoopCount, wantLoop)
			}
			m, err := Decode(data, opts())
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := m.(*image.Paletted); !ok {
				t.Fatalf("%s: Decode returned %T", name, m)
			}
			samePixels(t, name+" decode", m, ref.Image[0])
		}
	}
}

func TestInterlaced(t *testing.T) {
	// Build an interlaced GIF by hand: encode with the stdlib, then
	// rewrite the image data in interlaced row order and set the flag.
	r := rand.New(rand.NewSource(2))
	for _, h := range []int{1, 2, 3, 4, 5, 7, 8, 9, 15, 16, 17, 33} {
		W := 11
		pal := randPalette(r, 16, -1)
		m := image.NewPaletted(image.Rect(0, 0, W, h), pal)
		for i := range m.Pix {
			m.Pix[i] = uint8(r.Intn(16))
		}
		// Reorder rows into interlaced transmission order.
		il := image.NewPaletted(m.Rect, pal)
		row := 0
		for p := 0; p < 4; p++ {
			for y := ilStart[p]; y < h; y += ilStep[p] {
				copy(il.Pix[row*W:(row+1)*W], m.Pix[y*W:(y+1)*W])
				row++
			}
		}
		var buf bytes.Buffer
		if err := stdgif.Encode(&buf, il, &stdgif.Options{NumColors: 16}); err != nil {
			t.Fatal(err)
		}
		data := buf.Bytes()
		// Set the interlace flag in the image descriptor.
		i := bytes.IndexByte(data[13+3*16:], imgSeparator) + 13 + 3*16
		data[i+9] |= 0x40
		got, err := Decode(data, opts())
		if err != nil {
			t.Fatal(err)
		}
		samePixels(t, fmt.Sprintf("interlaced h=%d", h), got, m)
	}
}

func TestTruncated(t *testing.T) {
	data, _ := os.ReadFile(filepath.Join(testdata, "video-001.gif"))
	partial := 0
	for cut := 0; cut < len(data); cut += 3 {
		m, err := Decode(data[:cut], opts())
		if err == nil {
			if cut < len(data)-2 {
				t.Fatalf("cut %d: no error", cut)
			}
			continue
		}
		if m != nil {
			partial++
			if !errors.Is(err, common.ErrTruncated) {
				t.Fatalf("cut %d: %v", cut, err)
			}
		}
		DecodeAll(data[:cut], opts())
		DecodeConfig(data[:cut], opts())
	}
	if partial == 0 {
		t.Fatal("no partial images")
	}
}

func TestLimits(t *testing.T) {
	// A frame larger than the limit.
	g := []byte("GIF89a\x10\x00\x10\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff" +
		",\x00\x00\x00\x00\xff\xff\xff\xff\x00\x02\x02\x44\x01\x00;")
	if _, err := Decode(g, opts()); !errors.Is(err, common.ErrLimit) {
		t.Fatalf("want limit error: %v", err)
	}
	// Many frames.
	var buf bytes.Buffer
	gg := &stdgif.GIF{}
	pal := color.Palette{color.Black, color.White}
	for i := 0; i < 20; i++ {
		gg.Image = append(gg.Image, image.NewPaletted(image.Rect(0, 0, 4, 4), pal))
		gg.Delay = append(gg.Delay, 1)
	}
	stdgif.EncodeAll(&buf, gg)
	o := opts()
	o.Limits.MaxFrames = 5
	anim, err := DecodeAll(buf.Bytes(), o)
	if !errors.Is(err, common.ErrLimit) || anim == nil || len(anim.Frames) != 5 {
		t.Fatalf("frame limit: %v", err)
	}
}

func TestLZWEdgeCases(t *testing.T) {
	// Stream that fills the code table (4096 entries) and keeps going
	// without a clear code (deferred clear), then a clear, then more data.
	r := rand.New(rand.NewSource(3))
	W, H := 300, 300
	pal := randPalette(r, 256, -1)
	m := image.NewPaletted(image.Rect(0, 0, W, H), pal)
	for i := range m.Pix {
		m.Pix[i] = uint8(r.Intn(256))
	}
	var buf bytes.Buffer
	stdgif.Encode(&buf, m, nil)
	got, err := Decode(buf.Bytes(), opts())
	if err != nil {
		t.Fatal(err)
	}
	samePixels(t, "noise", got, m)
}

func fuzzOpts() common.Options {
	return common.Options{Limits: common.Limits{MaxPixels: 1 << 22, MaxWidth: 4096, MaxHeight: 4096, MaxFrames: 50, MaxTotalFramePixels: 1 << 23}}.Norm()
}

func FuzzGIF(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(testdata, "*.gif"))
	for _, fn := range files {
		if d, err := os.ReadFile(fn); err == nil {
			f.Add(d)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			o := fuzzOpts()
			cfg, cerr := DecodeConfig(data, o)
			m, err := Decode(data, o)
			if err == nil && m == nil {
				t.Fatal("nil image without error")
			}
			if m != nil && cerr == nil && (m.Bounds().Dx() != cfg.Width || m.Bounds().Dy() != cfg.Height) {
				t.Fatalf("config %dx%d vs %v", cfg.Width, cfg.Height, m.Bounds())
			}
			a, _ := DecodeAll(data, o)
			if a != nil && len(a.Frames) != len(a.Delays) {
				t.Fatal("delays")
			}
		}, data)
	})
}

func BenchmarkDecode1000(b *testing.B) {
	r := rand.New(rand.NewSource(4))
	m := image.NewPaletted(image.Rect(0, 0, 1000, 1000), randPalette(r, 256, -1))
	for i := range m.Pix {
		m.Pix[i] = uint8(i/1000 + r.Intn(3))
	}
	var buf bytes.Buffer
	stdgif.Encode(&buf, m, nil)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(buf.Bytes(), opts()); err != nil {
			b.Fatal(err)
		}
	}
}
