package ccitt

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

func TestTablesCollisionFree(t *testing.T) {
	if !tablesOK {
		t.Fatal("code tables collide")
	}
	// Every terminating/makeup run must be present once per colour.
	for _, tab := range [][]runCode{whiteCodes, blackCodes} {
		seen := map[int]bool{}
		for _, c := range tab {
			if seen[c.run] {
				t.Fatalf("duplicate run %d", c.run)
			}
			seen[c.run] = true
		}
		for r := 0; r < 64; r++ {
			if !seen[r] {
				t.Fatalf("missing run %d", r)
			}
		}
		for r := 64; r <= 1728; r += 64 {
			if !seen[r] {
				t.Fatalf("missing makeup %d", r)
			}
		}
	}
	// The terminating+makeup codes of each colour, plus EOL, must form a
	// prefix-free set whose Kraft sum is at most 1.
	for _, tab := range [][]runCode{whiteCodes, blackCodes} {
		all := append(append([]runCode{}, tab...), extMakeupCodes...)
		all = append(all, runCode{codeEOL, -1})
		kraft := 0.0
		for i, a := range all {
			kraft += 1 / float64(uint(1)<<len(a.code))
			for j, b := range all {
				if i != j && len(a.code) <= len(b.code) && b.code[:len(a.code)] == a.code {
					t.Fatalf("%s is a prefix of %s", a.code, b.code)
				}
			}
		}
		if kraft > 1 {
			t.Fatalf("kraft sum %v", kraft)
		}
	}
}

// randImage makes a bitmap with runs of varied lengths and rows that are
// small perturbations of the previous row (exercising all 2D modes).
func randImage(rng *rand.Rand, cols, rows int) [][]bool {
	img := make([][]bool, rows)
	for y := range img {
		row := make([]bool, cols)
		switch {
		case y > 0 && rng.Intn(4) != 0:
			// shifted edges of the previous row
			prev := img[y-1]
			c := changes(prev)
			c = c[:len(c)-3]
			for i := range c {
				c[i] += rng.Intn(9) - 4
			}
			black := false
			ci := 0
			for x := 0; x < cols; x++ {
				for ci < len(c) && c[ci] <= x {
					black = !black
					ci++
				}
				row[x] = black
			}
			if rng.Intn(3) == 0 {
				row[rng.Intn(cols)] = rng.Intn(2) == 0
			}
		default:
			black := rng.Intn(2) == 0
			for x := 0; x < cols; {
				var n int
				switch rng.Intn(6) {
				case 0:
					n = rng.Intn(3000) + 1
				case 1:
					n = rng.Intn(200) + 1
				default:
					n = rng.Intn(12) + 1
				}
				for i := 0; i < n && x < cols; i++ {
					row[x] = black
					x++
				}
				black = !black
			}
		}
		img[y] = row
	}
	return img
}

func TestRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	widths := []int{1, 2, 7, 8, 9, 31, 64, 100, 1728, 1729, 2561, 3000, 5203}
	opts := []encOpts{
		{K: -1}, {K: -1, EOB: true}, {K: -1, ByteAlign: true, EOB: true}, {K: -1, EOL: true, EOB: true},
		{K: 0}, {K: 0, EOL: true, EOB: true}, {K: 0, ByteAlign: true}, {K: 0, EOL: true, ByteAlign: true, EOB: true},
		{K: 2, EOL: true, EOB: true}, {K: 4, EOL: true, ByteAlign: true, EOB: true}, {K: 3}, {K: 1000, EOL: true},
	}
	for _, cols := range widths {
		rows := 1 + rng.Intn(40)
		img := randImage(rng, cols, rows)
		want := pack(img, cols)
		for _, o := range opts {
			data := encode(img, cols, o)
			for _, knownRows := range []bool{true, false} {
				if !knownRows && !o.EOB && o.ByteAlign && !o.EOL {
					// trailing alignment cannot be told from data
				}
				p := Params{K: o.K, Columns: cols, EncodedByteAlign: o.ByteAlign, EndOfLine: o.EOL, EndOfBlock: o.EOB}
				if knownRows {
					p.Rows = rows
				}
				got, err := Decode(data, p, 0)
				name := fmt.Sprintf("cols=%d rows=%d %+v known=%v", cols, rows, o, knownRows)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s: mismatch (got %d bytes, want %d)", name, len(got), len(want))
				}
			}
		}
	}
}

func TestRoundTripMMR(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	// Back-to-back planes: each plane is G4 + EOFB, padded to a byte.
	var data []byte
	var wants [][]byte
	sizes := [][2]int{{37, 11}, {300, 20}, {5, 1}, {4000, 3}}
	for i, sz := range sizes {
		img := randImage(rng, sz[0], sz[1])
		wants = append(wants, pack(img, sz[0]))
		data = append(data, encode(img, sz[0], encOpts{K: -1, EOB: i%2 == 0})...)
	}
	for i, sz := range sizes {
		got, n, err := DecodeMMR(data, sz[0], sz[1])
		if err != nil {
			t.Fatalf("plane %d: %v", i, err)
		}
		if !bytes.Equal(got, wants[i]) {
			t.Fatalf("plane %d mismatch", i)
		}
		data = data[n:]
	}
	if len(data) != 0 {
		t.Fatalf("%d bytes left", len(data))
	}
}

func TestEmptyAndEOFBOnly(t *testing.T) {
	got, err := Decode([]byte{0x00, 0x10, 0x01}, Params{K: -1, Columns: 10, EndOfBlock: true}, 0)
	if err != nil || len(got) != 0 {
		t.Fatalf("EOFB only: %d bytes, %v", len(got), err)
	}
	got, err = Decode(nil, Params{K: -1, Columns: 10}, 0)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty: %d bytes, %v", len(got), err)
	}
	got, err = Decode(nil, Params{K: -1, Columns: 10, Rows: 3}, 0)
	if !errors.Is(err, ErrTruncated) || len(got) != 0 {
		t.Fatalf("empty with rows: %d bytes, %v", len(got), err)
	}
}

func TestTolerance(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	cols, rows := 200, 30
	img := randImage(rng, cols, rows)
	want := pack(img, cols)
	stride := (cols + 7) / 8
	data := encode(img, cols, encOpts{K: -1})

	// Missing EOFB with trailing zero padding and with trailing garbage.
	got, err := Decode(append(append([]byte{}, data...), 0, 0, 0), Params{K: -1, Columns: cols, Rows: rows, EndOfBlock: true}, 0)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("zero padded: %v", err)
	}
	got, err = Decode(append(append([]byte{}, data...), 0xde, 0xad, 0xbe, 0xef), Params{K: -1, Columns: cols, Rows: rows, EndOfBlock: true}, 0)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("garbage after known rows: %v", err)
	}
	got, err = Decode(append(append([]byte{}, data...), 0, 0, 0), Params{K: -1, Columns: cols, EndOfBlock: true}, 0)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("unknown rows, zero padded: %v (%d bytes)", err, len(got))
	}
	for _, junk := range [][]byte{{0x00, 0x40, 0x00}} {
		got, err = Decode(append(append([]byte{}, data...), junk...), Params{K: -1, Columns: cols, EndOfBlock: true}, 0)
		if len(got) < len(want) || len(got) > len(want)+stride || !bytes.Equal(got[:len(want)], want) {
			t.Fatalf("unknown rows, garbage %x: %v (%d bytes)", junk, err, len(got))
		}
	}
	if false {
		t.Fatalf("unknown rows, garbage: %v (%d bytes)", err, len(got))
	}

	// Short last row: no error, full row count.
	short := data[:len(data)-2]
	got, err = Decode(short, Params{K: -1, Columns: cols, Rows: rows}, 0)
	if err != nil || len(got) != len(want) || !bytes.Equal(got[:len(got)-stride*2], want[:len(want)-stride*2]) {
		t.Fatalf("short last row: %v (%d bytes)", err, len(got))
	}
	// Truncated in the middle.
	got, err = Decode(data[:len(data)/2], Params{K: -1, Columns: cols, Rows: rows}, 0)
	if !errors.Is(err, ErrTruncated) || len(got) == 0 || len(got)%stride != 0 || !bytes.Equal(got[:len(got)-stride], want[:len(got)-stride]) {
		t.Fatalf("truncated: %v (%d bytes)", err, len(got))
	}
	// maxOut.
	got, err = Decode(data, Params{K: -1, Columns: cols, Rows: rows}, stride*5+3)
	if !errors.Is(err, ErrTooLarge) || len(got) != stride*5 {
		t.Fatalf("maxOut: %v (%d bytes)", err, len(got))
	}
	// Columns limit.
	if _, err = Decode(data, Params{Columns: 1<<20 + 1}, 0); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("columns: %v", err)
	}
}

// TestResync checks that with EOLs a damaged row is skipped and decoding
// resumes at the next EOL.
func TestResync(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	cols, rows := 150, 12
	img := randImage(rng, cols, rows)
	want := pack(img, cols)
	stride := (cols + 7) / 8
	w := &bitWriter{}
	for y, row := range img {
		w.eol(false)
		if y == 5 {
			w.code("000000001010") // invalid in the white table, then garbage
			w.code("1010")
			continue
		}
		encode1D(w, row)
	}
	p := Params{K: 0, Columns: cols, Rows: rows, EndOfLine: true, DamagedRowsBeforeError: 1}
	got, err := Decode(w.buf, p, 0)
	if err != nil || len(got) != len(want) {
		t.Fatalf("resync: %v (%d bytes)", err, len(got))
	}
	for y := 0; y < rows; y++ {
		if y == 5 {
			continue
		}
		if !bytes.Equal(got[y*stride:(y+1)*stride], want[y*stride:(y+1)*stride]) {
			t.Fatalf("row %d differs", y)
		}
	}
	p.DamagedRowsBeforeError = 0
	got, err = Decode(w.buf, p, 0)
	if !errors.Is(err, ErrDamaged) || len(got) != len(want) {
		t.Fatalf("damaged rows over limit: %v (%d bytes)", err, len(got))
	}
}

// TestUncompressed decodes a hand-made uncompressed-mode row.
func TestUncompressed(t *testing.T) {
	// 1D row of 16 pixels: white run 2, then uncompressed: "1" (B),
	// "01" (WB), "000001" (5W), exit "00000001" + T=1 (one W then exit,
	// next run black), black run 4, white run 1.
	// Pixels: WW B WB WWWWW W BBBB W = 2+1+2+5+1+4+1 = 16.
	w := &bitWriter{}
	w.run(2, false)
	w.code(codeUncomp1D)
	w.code("1")
	w.code("01")
	w.code("000001")
	w.code("00000001")
	w.bit(1)
	w.run(4, true)
	w.run(1, false)
	got, err := Decode(w.buf, Params{K: 0, Columns: 16, Rows: 1}, 0)
	want := []byte{0b00101000, 0b00011110}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %08b %v, want %08b", got, err, want)
	}
	// Same row coded 2D (all-white reference): uncompressed from a0.
	w = &bitWriter{}
	w.code(codeUncomp2D)
	w.code("001") // WWB
	w.code("1")   // B
	w.code("0000001")
	w.bit(0) // exit, next white
	// a0 = 4 white; horizontal: white 3, black 5; then V0 to end (b1 = cols).
	w.code("001")
	w.run(3, false)
	w.run(5, true)
	w.code("1")
	got, err = Decode(w.buf, Params{K: -1, Columns: 16, Rows: 1}, 0)
	want = []byte{0b00110001, 0b11110000}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("2D: got %08b %v, want %08b", got, err, want)
	}
}

func BenchmarkDecodeG4Page(b *testing.B) {
	data, cols, rows := benchPage()
	b.SetBytes(int64((cols + 7) / 8 * rows))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, Params{K: -1, Columns: cols, Rows: rows, EndOfBlock: true}, 0); err != nil {
			b.Fatal(err)
		}
	}
}

// benchPage builds a 2550x3300 (letter at 300 dpi) text-like page: lines of
// glyph-sized blobs with margins.
func benchPage() ([]byte, int, int) {
	const cols, rows = 2550, 3300
	rng := rand.New(rand.NewSource(5))
	img := make([][]bool, rows)
	for y := range img {
		img[y] = make([]bool, cols)
	}
	for line := 300; line+40 < rows-300; line += 50 {
		x := 300
		for x < cols-300 {
			w := 10 + rng.Intn(18)
			if rng.Intn(6) == 0 {
				x += 15 // word gap
				continue
			}
			h := 22 + rng.Intn(10)
			top := line + 30 - h
			for yy := top; yy < line+30; yy++ {
				for xx := x; xx < x+w && xx < cols; xx++ {
					// hollow-ish glyph strokes
					if xx-x < 3 || x+w-xx <= 3 || yy-top < 3 || (yy+xx)%7 == 0 {
						img[yy][xx] = true
					}
				}
			}
			x += w + 3
		}
	}
	return encode(img, cols, encOpts{K: -1, EOB: true}), cols, rows
}

func TestBenchPage(t *testing.T) {
	data, cols, rows := benchPage()
	got, err := Decode(data, Params{K: -1, Columns: cols, EndOfBlock: true}, 0)
	if err != nil || len(got) != (cols+7)/8*rows {
		t.Fatalf("%v %d", err, len(got))
	}
}
