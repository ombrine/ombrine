package av1

import (
	"os"
	"path/filepath"
	"testing"
)

// syntaxClips are the IVF streams the header parser is checked on: the
// media tree's small clips and, with $AV1_VECTORS, the libaom vectors.
func syntaxClips(t testing.TB) []string {
	clips, _ := filepath.Glob("../../../../media/codec/video/av1/testdata/*.ivf")
	if dir := os.Getenv("AV1_VECTORS"); dir != "" {
		more, _ := filepath.Glob(filepath.Join(dir, "*.ivf"))
		clips = append(clips, more...)
	}
	return clips
}

// TestHeaderParserMatchesDecoder runs the header parser next to the
// video decoder: the same frames are shown, with the same sizes, and the
// tiles cover the frame.
func TestHeaderParserMatchesDecoder(t *testing.T) {
	clips := syntaxClips(t)
	if len(clips) == 0 {
		t.Skip("no clips")
	}
	for _, clip := range clips {
		data, err := os.ReadFile(clip)
		if err != nil {
			t.Fatal(err)
		}
		tus, err := readIVF(data)
		if err != nil {
			t.Logf("%s: %v", clip, err)
			continue
		}
		v := NewVideoDecoder(VideoOptions{})
		p := NewHeaderParser(Options{})
		for i, tu := range tus {
			res, perr := p.Parse(tu)
			frames, derr := v.Decode(tu)
			if (perr == nil) != (derr == nil) {
				t.Fatalf("%s TU %d: parser error %v, decoder error %v", clip, i, perr, derr)
			}
			if perr != nil {
				for _, f := range frames {
					f.Release()
				}
				continue
			}
			var shown []*FrameHeader
			for j := range res.Frames {
				h := &res.Frames[j].Header
				if h.ShowFrame || h.ShowExistingFrame {
					shown = append(shown, h)
				}
				if !h.ShowExistingFrame {
					if len(res.Frames[j].Tiles) != h.TileCols*h.TileRows {
						t.Fatalf("%s TU %d: %d tiles for %dx%d", clip, i, len(res.Frames[j].Tiles), h.TileCols, h.TileRows)
					}
					for _, tl := range res.Frames[j].Tiles {
						if tl.Offset < 0 || tl.Size <= 0 || tl.Offset+tl.Size > len(tu) {
							t.Fatalf("%s TU %d: tile %+v outside the unit", clip, i, tl)
						}
					}
				}
			}
			if len(shown) != len(frames) && !(len(frames) == 1 && len(shown) > 1) {
				t.Fatalf("%s TU %d: parser shows %d frames, decoder %d", clip, i, len(shown), len(frames))
			}
			if len(frames) > 0 {
				h, f := shown[len(shown)-1], frames[len(frames)-1]
				if h.UpscaledWidth != f.Width || h.FrameHeight != f.Height || h.RenderWidth != f.RenderWidth {
					t.Fatalf("%s TU %d: size %dx%d, decoder %dx%d", clip, i, h.UpscaledWidth, h.FrameHeight, f.Width, f.Height)
				}
			}
			for _, f := range frames {
				f.Release()
			}
		}
		v.Close()
	}
}

func FuzzHeaderParser(f *testing.F) {
	for _, clip := range syntaxClips(f) {
		data, err := os.ReadFile(clip)
		if err != nil {
			continue
		}
		tus, _ := readIVF(data)
		for i, tu := range tus {
			if i < 3 {
				f.Add(tu)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := NewHeaderParser(Options{})
		for round := 0; round < 2; round++ {
			res, err := p.Parse(data)
			if err != nil {
				continue
			}
			for _, fr := range res.Frames {
				for _, tl := range fr.Tiles {
					if tl.Offset < 0 || tl.Size <= 0 || tl.Offset+tl.Size > len(data) {
						t.Fatalf("tile %+v outside %d bytes", tl, len(data))
					}
				}
			}
		}
	})
}
