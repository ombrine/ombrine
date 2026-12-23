package opus

import (
	"bytes"
	"testing"
)

func TestREDPackParse(t *testing.T) {
	r := NewREDEncoder(111, 2)
	dst := make([]byte, 1500)
	var pk [][]byte
	for i := 0; i < 6; i++ {
		p := bytes.Repeat([]byte{byte(i + 1)}, 20+i)
		pk = append(pk, p)
		ts := uint32(1000 + 960*i)
		if i >= 4 {
			ts += 960 * 20 // a gap longer than the 14-bit offset allows
		}
		n, err := r.Pack(dst, p, ts)
		if err != nil {
			t.Fatal(err)
		}
		blocks, err := ParseRED(dst[:n], nil)
		if err != nil {
			t.Fatal(err)
		}
		want := min(i, 2)
		if i == 4 {
			want = 0
		}
		if i == 5 {
			want = 1 // packet 3 is out of reach, packet 4 is not
		}
		if len(blocks) != want+1 {
			t.Fatalf("packet %d: %d blocks, want %d", i, len(blocks), want+1)
		}
		prim := blocks[len(blocks)-1]
		if prim.PT != 111 || prim.TSOffset != 0 || !bytes.Equal(prim.Data, p) {
			t.Fatalf("packet %d: bad primary %+v", i, prim)
		}
		for k := 0; k < want; k++ {
			b := blocks[k]
			src := i - want + k
			if !bytes.Equal(b.Data, pk[src]) || b.TSOffset != uint32(960*(i-src)) || b.PT != 111 {
				t.Fatalf("packet %d block %d: got offset %d len %d", i, k, b.TSOffset, len(b.Data))
			}
		}
	}
	// Redundancy that does not fit is dropped, the primary always fits.
	n, err := r.Pack(dst[:60], bytes.Repeat([]byte{9}, 50), 1000+960*25)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := ParseRED(dst[:n], nil); len(b) != 1 {
		t.Fatalf("%d blocks in a tight buffer", len(b))
	}
	if _, err := r.Pack(dst[:10], bytes.Repeat([]byte{9}, 50), 0); err == nil {
		t.Fatal("primary larger than dst accepted")
	}
	allocs := testing.AllocsPerRun(20, func() { r.Pack(dst, pk[0], 5) })
	if allocs != 0 {
		t.Errorf("Pack allocates %.0f times", allocs)
	}
}

func FuzzOpusREDParse(f *testing.F) {
	f.Add([]byte{0xef, 0x0f, 0x00, 0x02, 0x6f, 1, 2, 3})
	f.Add([]byte{0x6f})
	f.Fuzz(func(t *testing.T, data []byte) {
		blocks, err := ParseRED(data, nil)
		if err != nil {
			return
		}
		total := 0
		for _, b := range blocks {
			total += len(b.Data)
		}
		if total > len(data) || len(blocks) > 16 {
			t.Fatalf("%d blocks, %d bytes from %d", len(blocks), total, len(data))
		}
	})
}
