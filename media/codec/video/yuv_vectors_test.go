package video

import (
	"bufio"
	"encoding/binary"
	"image"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"browser/media"
)

// TestYUVVectors compares ToRGBA with ffmpeg/swscale output, when
// YUV_VECTORS names a directory holding manifest.txt (skipped otherwise).
//
// The vectors are made offline on a lab machine by a shell script (not in
// the repo) using ffmpeg's zscale filter (zimg: float pipeline, bilinear
// chroma resampling honouring the chroma location, no dither) as the
// oracle. For three sources (the first frame of the Xiph derf clip
// park_joy_1080p50 area-scaled to 322x182 and 320x180, and ffmpeg's
// testsrc2 at 256x144), matrices bt709, smpte170m, bt470bg, bt2020nc, fcc,
// smpte240m and ycgco, limited and full range, and pixel formats yuv420p,
// yuv422p, yuv444p, yuv440p, yuv420p10le, yuv420p12le, yuv422p10le and
// yuv444p10le, it runs
//
//	ffmpeg -f rawvideo -pix_fmt rgb24 ... -vf "zscale=matrix=M:range=R:chromal=left:filter=bilinear:dither=none,format=PIX" X.yuv
//	ffmpeg -f rawvideo -pix_fmt PIX ... -i X.yuv -vf "zscale=matrixin=M:rangein=R:chromalin=left:filter=bilinear:dither=none:range=full,format=gbrp,format=rgba" X.rgba
//
// zimg rejects odd sizes with subsampling, so 321x181 vectors are made by
// dropping the last luma column and row of the 322x182 ones (chroma planes
// keep their size; the RGB of the remaining pixels does not change). The
// script writes one manifest line per vector:
//
//	name w h pixfmt bitdepth shiftx shifty matrixcode full(0/1) yuvfile rgbafile
func TestYUVVectors(t *testing.T) {
	dir := os.Getenv("YUV_VECTORS")
	if dir == "" {
		t.Skip("YUV_VECTORS not set")
	}
	mf, err := os.Open(filepath.Join(dir, "manifest.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	sc := bufio.NewScanner(mf)
	total, worstAll := 0, 0
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) != 11 {
			continue
		}
		num := func(i int) int {
			v, err := strconv.Atoi(fl[i])
			if err != nil {
				t.Fatalf("manifest %q: %v", sc.Text(), err)
			}
			return v
		}
		w, h, bd, sx, sy, mc, full := num(1), num(2), num(4), num(5), num(6), num(7), num(8)
		raw, err := os.ReadFile(filepath.Join(dir, fl[9]))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(dir, fl[10]))
		if err != nil || len(want) != w*h*4 {
			t.Fatalf("%s: rgba file: %v (len %d)", fl[0], err, len(want))
		}
		f := &Frame{Width: w, Height: h, BitDepth: bd, ChromaShiftX: sx, ChromaShiftY: sy, YStride: w}
		f.Color = media.ColorInfo{Matrix: media.MatrixCoefficients(mc), FullRange: full == 1}
		mono := strings.HasPrefix(fl[3], "gray")
		cw, ch := f.ChromaSize()
		f.UVStride = cw
		ysz, csz := w*h, cw*ch
		if mono {
			csz = 0
		}
		if bd > 8 {
			if len(raw) != 2*(ysz+2*csz) {
				t.Fatalf("%s: yuv size %d", fl[0], len(raw))
			}
			p := make([]uint16, len(raw)/2)
			for i := range p {
				p[i] = binary.LittleEndian.Uint16(raw[2*i:])
			}
			f.Y16 = p[:ysz]
			if !mono {
				f.U16, f.V16 = p[ysz:ysz+csz], p[ysz+csz:]
			}
		} else {
			if len(raw) != ysz+2*csz {
				t.Fatalf("%s: yuv size %d", fl[0], len(raw))
			}
			f.Y = raw[:ysz]
			if !mono {
				f.U, f.V = raw[ysz:ysz+csz], raw[ysz+csz:]
			}
		}
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		ToRGBA(img, f)
		// zimg scales YCgCo chroma like luma (219) in limited range; we
		// follow the H.273 quantisation equations (224 for Cg/Co), which
		// differs by up to ~5 on strongly coloured pixels.
		tol := 2
		if mc == 8 && full == 0 {
			tol = 6
		}
		worst, over := 0, 0
		for i := range want {
			d := int(img.Pix[i]) - int(want[i])
			if d < 0 {
				d = -d
			}
			worst = max(worst, d)
			if d > tol {
				if over < 4 && os.Getenv("YUV_VECTORS_DEBUG") != "" {
					t.Logf("%s: (%d,%d) ch %d: got %d want %d", fl[0], i/4%w, i/4/w, i%4, img.Pix[i], want[i])
				}
				over++
			}
		}
		total++
		worstAll = max(worstAll, worst)
		if over > 0 {
			t.Errorf("%s: %d channel values differ by more than %d (max %d)", fl[0], over, tol, worst)
		} else if testing.Verbose() {
			t.Logf("%s: max diff %d", fl[0], worst)
		}
	}
	t.Logf("%d vectors, worst channel difference %d", total, worstAll)
}
