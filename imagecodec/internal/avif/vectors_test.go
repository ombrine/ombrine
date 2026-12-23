package avif

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// Tests against the AVIF vectors in testdata/avif (see its README.md):
// the AV1 decoder is replaced by one that returns the reference decodes
// (<name>.yuv.gz, <name>.alpha.yuv.gz), so these tests check the container
// handling and the YUV to RGB conversion against the browser-made PNG
// references (<name>.png) independently of the AV1 decoder.

const vectorDir = "../../testdata/avif"

type vector struct {
	file          string
	w, h          int
	depth         int
	chroma        string // 420, 422, 444, 400
	features      string
	expected      string
	refs          []string
	fullRange     bool
	matrix        int
	primaries     int // sequence header CICP (2 = unspecified)
	transfer      int
	hasRangeField bool
}

func readVectors(t *testing.T) []vector {
	f, err := os.Open(filepath.Join(vectorDir, "vectors.tsv"))
	if err != nil {
		t.Skip("no vectors manifest")
	}
	defer f.Close()
	var out []vector
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) < 8 {
			continue
		}
		v := vector{file: c[0], chroma: c[4], features: c[5], expected: c[6]}
		v.w, _ = strconv.Atoi(c[1])
		v.h, _ = strconv.Atoi(c[2])
		v.depth, _ = strconv.Atoi(c[3])
		for _, r := range strings.Split(c[7], ",") {
			if r = strings.TrimSpace(r); r != "" && r != "-" {
				v.refs = append(v.refs, r)
			}
		}
		// The features column carries the sequence header's color config:
		// "range=full|limited" and "cicp=primaries/transfer/matrix".
		for _, tok := range strings.Fields(v.features) {
			switch {
			case strings.HasPrefix(tok, "range="):
				v.fullRange, v.hasRangeField = tok == "range=full", true
			case strings.HasPrefix(tok, "cicp="):
				parts := strings.Split(strings.TrimPrefix(tok, "cicp="), "/")
				if len(parts) == 3 {
					v.primaries, _ = strconv.Atoi(parts[0])
					v.transfer, _ = strconv.Atoi(parts[1])
					v.matrix, _ = strconv.Atoi(parts[2])
				}
			}
		}
		if !strings.Contains(v.features, "cicp=") {
			v.primaries, v.transfer, v.matrix = 2, 2, 2 // unspecified
		}
		out = append(out, v)
	}
	return out
}

func readYUV(t *testing.T, name string) []byte {
	f, err := os.Open(filepath.Join(vectorDir, name))
	if err != nil {
		t.Fatalf("reference %s: %v", name, err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("reference %s: %v", name, err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("reference %s: %v", name, err)
	}
	return b
}

// yuvFrame builds an av1.Frame from raw planes in ffmpeg rawvideo layout.
// If mono is false but the data holds only luma (alpha references), the
// chroma planes are filled with the neutral value.
func yuvFrame(t *testing.T, raw []byte, w, h, depth int, subX, subY int, mono bool) *av1.Frame {
	fr := &av1.Frame{Width: w, Height: h, BitDepth: depth, Mono: mono, SubX: subX, SubY: subY}
	bps := 1
	if depth > 8 {
		bps = 2
	}
	pos := 0
	for p := 0; p < 3; p++ {
		if mono && p > 0 {
			break
		}
		pw, ph := fr.PlaneWidth(p), fr.PlaneHeight(p)
		pl := make([]uint16, pw*ph)
		if pos+pw*ph*bps > len(raw) {
			if p == 0 {
				t.Fatalf("reference too short: %d bytes for %dx%d", len(raw), w, h)
			}
			for i := range pl {
				pl[i] = uint16(1 << (depth - 1))
			}
		} else {
			for i := range pl {
				if bps == 1 {
					pl[i] = uint16(raw[pos+i])
				} else {
					pl[i] = uint16(raw[pos+2*i]) | uint16(raw[pos+2*i+1])<<8
				}
			}
			pos += pw * ph * bps
		}
		fr.Planes[p], fr.Stride[p] = pl, pw
	}
	return fr
}

func subsampling(chroma string) (int, int, bool) {
	switch chroma {
	case "444":
		return 0, 0, false
	case "422":
		return 1, 0, false
	case "400":
		return 1, 1, true
	}
	return 1, 1, false
}

// vectorDecoder returns a fake AV1 decoder that yields the reference
// frames of v: the color item first, then the alpha item. It returns nil
// when the references do not describe what Decode decodes (the alpha
// reference is of the alpha item but the file is decoded from its tracks).
func vectorDecoder(t *testing.T, v vector, data []byte) func([]byte, av1.Options) (*av1.Frame, error) {
	subX, subY, mono := subsampling(v.chroma)
	base := strings.TrimSuffix(v.file, ".avif")
	color := yuvFrame(t, readYUV(t, base+".yuv.gz"), v.w, v.h, v.depth, subX, subY, mono)
	color.FullRange, color.MatrixCoefficients = v.fullRange, v.matrix
	frames := []*av1.Frame{color}
	for _, r := range v.refs {
		if strings.HasSuffix(r, ".alpha.yuv.gz") {
			// The alpha frame must agree with the alpha item's av1C.
			d, err := newDecoder(data, common.Options{})
			if err != nil {
				t.Fatal(err)
			}
			desc, err := d.describe()
			var cfg av1Config
			switch {
			case err != nil:
				t.Fatalf("%s: %v", v.file, err)
			case desc.alphaTrack != nil:
				return nil
			case desc.alpha != nil:
				cfg = d.f.meta.prop(desc.alpha, "av1C").av1
			default:
				t.Fatalf("%s: alpha reference but no alpha item or track", v.file)
			}
			a := yuvFrame(t, readYUV(t, r), v.w, v.h, cfg.bitDepth(), cfg.subX, cfg.subY, cfg.mono)
			a.FullRange = true
			frames = append(frames, a)
		}
	}
	return func([]byte, av1.Options) (*av1.Frame, error) {
		if len(frames) == 0 {
			t.Fatalf("%s: more AV1 decodes than reference frames", v.file)
		}
		f := frames[0]
		frames = frames[1:]
		return f, nil
	}
}

func TestVectorsColorConversion(t *testing.T) {
	old := decodeAV1
	defer func() { decodeAV1 = old }()
	n := 0
	for _, v := range readVectors(t) {
		if strings.HasPrefix(v.file, "obu/") || !strings.HasSuffix(v.file, ".avif") || v.expected != "ok" {
			continue
		}
		hasYUV := false
		for _, r := range v.refs {
			hasYUV = hasYUV || r == strings.TrimSuffix(v.file, ".avif")+".yuv.gz"
		}
		if !hasYUV {
			continue
		}
		data, err := os.ReadFile(filepath.Join(vectorDir, v.file))
		if err != nil {
			t.Fatal(err)
		}
		decodeAV1 = vectorDecoder(t, v, data)
		if decodeAV1 == nil {
			continue
		}
		m, err := Decode(data, common.Options{})
		if err != nil {
			t.Errorf("%s: %v", v.file, err)
			continue
		}
		n++
		pngName := strings.TrimSuffix(v.file, ".avif") + ".png"
		pf, err := os.ReadFile(filepath.Join(vectorDir, pngName))
		if err != nil {
			continue
		}
		ref, err := png.Decode(bytes.NewReader(pf))
		if err != nil {
			t.Fatalf("%s: %v", pngName, err)
		}
		compareImages(t, v.file, m, ref, colorManaged(v, data))
	}
	if n == 0 {
		t.Skip("no AVIF vectors with reference decodes")
	}
}

// colorManaged reports how Chromium's colour management (which we do not
// have) affects a file: 0 not at all (sRGB-like nclx or none), 1 a little
// (other SDR transfer functions or primaries), 2 a lot (PQ or HLG); 3
// means the reference is not comparable at all (referenceMismatch). The
// container's nclx wins over the sequence header's CICP from the manifest.
// referenceMismatch lists vectors whose browser PNG is not what a still
// decode produces, with the reason.
var referenceMismatch = map[string]string{}

func colorManaged(v vector, data []byte) int {
	if referenceMismatch[v.file] != "" {
		return 3
	}
	prim, tc := v.primaries, v.transfer
	if d, err := newDecoder(data, common.Options{}); err == nil {
		if desc, err := d.describe(); err == nil && desc.colr.nclx {
			prim, tc = int(desc.colr.primaries), int(desc.colr.transfer)
		}
	}
	switch {
	case tc == 16 || tc == 18:
		return 2
	case (tc != 2 && tc != 13) || (prim != 1 && prim != 2):
		return 1
	}
	return 0
}

// compareImages compares the decoded image with a browser-made reference.
// Tolerance: the YUV to RGB step (fixed-point here, libyuv in Chromium)
// may differ by up to 3 levels per channel, 1 level on average.
func compareImages(t *testing.T, name string, m, ref image.Image, managed int) {
	t.Helper()
	b := m.Bounds()
	if b.Size() != ref.Bounds().Size() {
		t.Errorf("%s: size %v, reference %v", name, b.Size(), ref.Bounds().Size())
		return
	}
	var sum, maxd, cnt int
	rb := ref.Bounds()
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r1, g1, b1, a1 := m.At(x, y).RGBA()
			r2, g2, b2, a2 := ref.At(rb.Min.X+x, rb.Min.Y+y).RGBA()
			for _, d := range [4][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}, {a1, a2}} {
				// Compare premultiplied 8-bit values, so fully transparent
				// pixels compare equal whatever their color.
				diff := int(d[0]>>8) - int(d[1]>>8)
				if diff < 0 {
					diff = -diff
				}
				sum += diff
				maxd = max(maxd, diff)
				cnt++
			}
		}
	}
	mean := float64(sum) / float64(cnt)
	t.Logf("%s: max diff %d, mean %.3f", name, maxd, mean)
	// Colour-managed references are compared loosely, or not at all for
	// HDR transfer functions (Chromium tone-maps those).
	if managed >= 2 || managed == 1 && maxd <= 12 && mean <= 3 {
		return
	}
	if maxd > 3 || mean > 1 {
		t.Errorf("%s: differs from the reference: max %d, mean %.3f", name, maxd, mean)
	}
}

// TestVectorsEndToEnd decodes every AVIF vector that has a browser PNG
// reference with the real AV1 decoder and compares the result (same
// tolerances as TestVectorsColorConversion). Files the AV1 decoder does not
// support yet are skipped.
func TestVectorsEndToEnd(t *testing.T) {
	n := 0
	for _, v := range readVectors(t) {
		if strings.HasPrefix(v.file, "obu/") || !strings.HasSuffix(v.file, ".avif") || v.expected != "ok" {
			continue
		}
		pf, err := os.ReadFile(filepath.Join(vectorDir, strings.TrimSuffix(v.file, ".avif")+".png"))
		if err != nil || len(pf) == 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(vectorDir, v.file))
		if err != nil {
			t.Fatal(err)
		}
		m, err := Decode(data, common.Options{})
		if errors.Is(err, common.ErrUnsupported) {
			t.Logf("%s: %v", v.file, err)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", v.file, err)
			continue
		}
		ref, err := png.Decode(bytes.NewReader(pf))
		if err != nil {
			t.Fatalf("%s: reference: %v", v.file, err)
		}
		compareImages(t, v.file, m, ref, colorManaged(v, data))
		n++
	}
	if n == 0 {
		t.Skip("no AVIF vectors with PNG references")
	}
}
