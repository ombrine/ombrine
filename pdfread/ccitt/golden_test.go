package ccitt

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"testing"
)

// The testdata streams were produced by an external encoder (libtiff, via
// Ghostscript's tiffg4/tiffg3/tiffg32d/tiffcrle devices) from the same
// pages rendered to PBM, so they check the code tables independently of
// the test encoder. page.* is 300x200 text and shapes; wide.* is 3001x60
// with runs longer than 2560 (extended makeup codes).

func readPBM(t *testing.T, name string) (w, h int, bits []byte) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(bytes.NewReader(b))
	var fields []int
	var magic string
	for len(fields) < 2 {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line[0] == '#' {
			continue
		}
		if magic == "" {
			magic = line[:2]
			continue
		}
		var a, c int
		if n, _ := fmt.Sscan(line, &a, &c); n == 2 {
			fields = append(fields, a, c)
		}
	}
	if magic != "P4" {
		t.Fatalf("%s: not P4", name)
	}
	w, h = fields[0], fields[1]
	bits = make([]byte, (w+7)/8*h)
	if _, err := io.ReadFull(r, bits); err != nil {
		t.Fatal(err)
	}
	return w, h, bits
}

func TestGoldenLibtiff(t *testing.T) {
	for _, img := range []string{"page", "wide"} {
		w, h, want := readPBM(t, "testdata/"+img+".pbm")
		for _, c := range []struct {
			dev string
			p   Params
		}{
			{"tiffg4", Params{K: -1}},
			{"tiffg3", Params{K: 0, EndOfLine: true, EncodedByteAlign: true}},
			{"tiffg3", Params{K: 0}},
			{"tiffg32d", Params{K: 4, EndOfLine: true, EncodedByteAlign: true}},
			{"tiffg32d", Params{K: 1}},
			{"tiffcrle", Params{K: 0, EncodedByteAlign: true}},
		} {
			data, err := os.ReadFile("testdata/" + img + "-" + c.dev + ".bin")
			if err != nil {
				t.Fatal(err)
			}
			for _, rows := range []int{h, 0} {
				p := c.p
				p.Columns = w
				p.Rows = rows
				p.EndOfBlock = true
				got, err := Decode(data, p, 0)
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("%s %s %+v: err=%v, %d bytes (want %d) equal=%v", img, c.dev, p, err, len(got), len(want), bytes.Equal(got, want))
				}
			}
		}
	}
}
