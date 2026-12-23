package av1

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const vectorDir = "../../../testdata/avif"

type vectorInfo struct {
	file          string
	width, height int
	bitDepth      int
	chroma        string
	features      string
	expected      string
	references    string
}

func loadManifest(t testing.TB) []vectorInfo {
	data, err := os.ReadFile(filepath.Join(vectorDir, "vectors.tsv"))
	if err != nil {
		t.Skip("no vector manifest")
	}
	var out []vectorInfo
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		w, _ := strconv.Atoi(f[1])
		h, _ := strconv.Atoi(f[2])
		bd, _ := strconv.Atoi(f[3])
		v := vectorInfo{file: f[0], width: w, height: h, bitDepth: bd, chroma: f[4], features: f[5], expected: f[6]}
		if len(f) > 7 {
			v.references = f[7]
		}
		out = append(out, v)
	}
	return out
}

func readGz(path string) ([]byte, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	zr, err := gzip.NewReader(fh)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// compareFrame compares fr against a raw reference (ffmpeg rawvideo
// layout) and returns a description of the first mismatch per plane.
func compareFrame(fr *Frame, ref []byte) []string {
	var msgs []string
	bps := 1
	if fr.BitDepth > 8 {
		bps = 2
	}
	off := 0
	np := 3
	if fr.Mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		w, h := fr.PlaneWidth(p), fr.PlaneHeight(p)
		bad := 0
		first := ""
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := off + (y*w+x)*bps
				if i+bps > len(ref) {
					return append(msgs, "reference too short")
				}
				want := int(ref[i])
				if bps == 2 {
					want |= int(ref[i+1]) << 8
				}
				got := int(fr.Planes[p][y*fr.Stride[p]+x])
				if got != want {
					if bad == 0 {
						first = "plane " + strconv.Itoa(p) + " first diff at (" + strconv.Itoa(x) + "," + strconv.Itoa(y) +
							") got " + strconv.Itoa(got) + " want " + strconv.Itoa(want)
					}
					bad++
				}
			}
		}
		if bad > 0 {
			msgs = append(msgs, first+" ("+strconv.Itoa(bad)+" of "+strconv.Itoa(w*h)+" differ)")
		}
		off += w * h * bps
	}
	return msgs
}

func TestOBUVectors(t *testing.T) {
	only := os.Getenv("AV1_VECTOR")
	manifest := map[string]vectorInfo{}
	for _, v := range loadManifest(t) {
		manifest[v.file] = v
	}
	files, _ := filepath.Glob(filepath.Join(vectorDir, "obu", "*.obu"))
	for _, path := range files {
		name := "obu/" + filepath.Base(path)
		if only != "" && !strings.Contains(name, only) {
			continue
		}
		v, inManifest := manifest[name]
		if !inManifest {
			v = vectorInfo{file: name, expected: "ok"}
		}
		t.Run(strings.TrimSuffix(filepath.Base(path), ".obu"), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Skip(err)
			}
			fr, err := Decode(data, Options{})
			if v.expected != "ok" {
				if err == nil {
					t.Errorf("expected failure, got %dx%d frame", fr.Width, fr.Height)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode: %v (%s)", err, v.features)
			}
			if inManifest && (fr.Width != v.width || fr.Height != v.height || fr.BitDepth != v.bitDepth) {
				t.Fatalf("got %dx%d %d-bit, want %dx%d %d-bit", fr.Width, fr.Height, fr.BitDepth, v.width, v.height, v.bitDepth)
			}
			ref, err := readGz(strings.TrimSuffix(path, ".obu") + ".yuv.gz")
			if err != nil {
				// Large references are given as a SHA-256 prefix of
				// the raw planes.
				if i := strings.Index(v.references, "sha256(yuv raw planes)="); i >= 0 {
					want := v.references[i+len("sha256(yuv raw planes)="):]
					if got := hex.EncodeToString(rawPlanesHash(fr)); !strings.HasPrefix(got, want) {
						t.Errorf("sha256 %s, want prefix %s", got, want)
					}
					return
				}
				t.Skip(err)
			}
			if msgs := compareFrame(fr, ref); len(msgs) > 0 {
				t.Errorf("%s: %s", v.features, strings.Join(msgs, "; "))
			}
		})
	}
}

// rawPlanesHash returns the SHA-256 of the frame in ffmpeg rawvideo layout.
func rawPlanesHash(fr *Frame) []byte {
	h := sha256.New()
	np := 3
	if fr.Mono {
		np = 1
	}
	var row []byte
	for p := 0; p < np; p++ {
		w := fr.PlaneWidth(p)
		for y := 0; y < fr.PlaneHeight(p); y++ {
			row = row[:0]
			for _, v := range fr.Planes[p][y*fr.Stride[p] : y*fr.Stride[p]+w] {
				if fr.BitDepth > 8 {
					row = append(row, byte(v), byte(v>>8))
				} else {
					row = append(row, byte(v))
				}
			}
			h.Write(row)
		}
	}
	return h.Sum(nil)
}
