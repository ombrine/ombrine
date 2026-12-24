package vp9

import (
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/video"
)

// TestHeaderParserMatchesDecoder runs the header parser next to the
// decoder on the test clips: every frame's header, dequantisers and loop
// filter levels must be what the decoder used.
func TestHeaderParserMatchesDecoder(t *testing.T) {
	clips, _ := filepath.Glob("testdata/*.ivf")
	if len(clips) == 0 {
		t.Skip("no clips")
	}
	for _, clip := range clips {
		data, err := os.ReadFile(clip)
		if err != nil {
			t.Fatal(err)
		}
		samples, err := readIVF(data)
		if err != nil {
			t.Fatal(err)
		}
		d := New(video.Options{Threads: 1})
		p := NewHeaderParser(video.Options{})
		var frames [][]byte
		nf := 0
		for si, s := range samples {
			frames, err = Frames(frames[:0], s.Data)
			if err != nil {
				t.Fatalf("%s sample %d: %v", clip, si, err)
			}
			for _, fr := range frames {
				var h FrameHeader
				if err := p.Parse(fr, &h); err != nil {
					t.Fatalf("%s sample %d: parse: %v", clip, si, err)
				}
				show, _, err := d.decodeFrame(fr)
				if err != nil {
					t.Fatalf("%s sample %d: decode: %v", clip, si, err)
				}
				if h.ShowExisting {
					if show == nil || show.w != h.Width || show.h != h.Height {
						t.Fatalf("%s sample %d: show_existing size", clip, si)
					}
					show.release()
					continue
				}
				fs := d.fs
				if fs.h.width != h.Width || fs.h.height != h.Height || fs.h.refreshFlags != h.RefreshFlags ||
					fs.h.headerSize != h.HeaderSize || fs.h.compressedSize != h.CompressedSize ||
					fs.h.bitDepth != h.BitDepth || fs.h.interpFilter != h.InterpFilter && !fs.h.isIntra() {
					t.Fatalf("%s sample %d: header differs: %+v vs %+v", clip, si, *fs.h, h)
				}
				if (show != nil) != h.ShowFrame {
					t.Fatalf("%s sample %d: show_frame", clip, si)
				}
				for s := 0; s < maxSegments; s++ {
					for pt := 0; pt < 2; pt++ {
						for k := 0; k < 2; k++ {
							if int32(h.Segments[s].Dequant[pt][k]) != fs.segDQ[s][pt][k] {
								t.Fatalf("%s sample %d seg %d: dequant %v vs %v", clip, si, s, h.Segments[s].Dequant, fs.segDQ[s])
							}
						}
					}
					for r := 0; r < 4; r++ {
						for m := 0; m < 2; m++ {
							if r == refIntra && m == 1 {
								continue // the decoder fills [intra][0] only
							}
							if h.Segments[s].FilterLevel[r][m] != fs.lfLvl[s][r][m] {
								t.Fatalf("%s sample %d seg %d: filter level %v vs %v", clip, si, s, h.Segments[s].FilterLevel, fs.lfLvl[s])
							}
						}
					}
				}
				if show != nil {
					show.release()
				}
				nf++
			}
		}
		d.Close()
		if nf == 0 {
			t.Fatalf("%s: no frames", clip)
		}
	}
}

// TestHeaderParserNeedKey: inter frames before a key frame are refused.
func TestHeaderParserNeedKey(t *testing.T) {
	data, err := os.ReadFile("testdata/tiny-420.ivf")
	if err != nil {
		t.Skip(err)
	}
	samples, err := readIVF(data)
	if err != nil || len(samples) < 3 {
		t.Skip("clip")
	}
	p := NewHeaderParser(video.Options{})
	frames, err := Frames(nil, samples[2].Data)
	if err != nil {
		t.Fatal(err)
	}
	var h FrameHeader
	if err := p.Parse(frames[len(frames)-1], &h); err == nil {
		t.Fatal("inter frame parsed without a key frame")
	}
}

func FuzzHeaderParser(f *testing.F) {
	clips, _ := filepath.Glob("testdata/*.ivf")
	for _, clip := range clips {
		data, err := os.ReadFile(clip)
		if err != nil {
			continue
		}
		samples, _ := readIVF(data)
		for i, s := range samples {
			if i < 4 {
				f.Add(s.Data)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := NewHeaderParser(video.Options{MaxWidth: 4096, MaxHeight: 4096})
		for round := 0; round < 2; round++ {
			frames, err := Frames(nil, data)
			if err != nil {
				return
			}
			for _, fr := range frames {
				var h FrameHeader
				if p.Parse(fr, &h) != nil {
					continue
				}
				if h.ShowExisting {
					continue
				}
				if h.Width <= 0 || h.Height <= 0 || h.Width > 4096 || h.Height > 4096 ||
					h.HeaderSize+h.CompressedSize >= h.Size || h.Log2TileCols > 6 || h.Log2TileRows > 2 {
					t.Fatalf("bad header accepted: %+v", h)
				}
			}
		}
	})
}
