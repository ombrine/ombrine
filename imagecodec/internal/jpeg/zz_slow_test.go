package jpeg

import (
	"errors"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
)

type bitWriter struct {
	out  []byte
	acc  uint32
	nacc uint
}

func (w *bitWriter) put(v uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		w.acc = w.acc<<1 | (v>>uint(i))&1
		w.nacc++
		if w.nacc == 8 {
			b := byte(w.acc)
			w.out = append(w.out, b)
			if b == 0xFF {
				w.out = append(w.out, 0)
			}
			w.acc, w.nacc = 0, 0
		}
	}
}

func (w *bitWriter) flush() []byte {
	for w.nacc != 0 {
		w.put(1, 1)
	}
	return w.out
}

func seg(m byte, payload ...byte) []byte {
	n := len(payload) + 2
	return append([]byte{0xFF, m, byte(n >> 8), byte(n)}, payload...)
}

// pathologicalProgressive builds a gray progressive JPEG of size w x h
// with one DC scan followed by `scans` AC refinement scans that each cover
// the whole image with EOB runs (a few bytes of input, maximal work).
func pathologicalProgressive(w, h, scans int) []byte {
	out := []byte{0xFF, 0xD8}
	q := make([]byte, 65)
	for i := 1; i < 65; i++ {
		q[i] = 1
	}
	out = append(out, seg(0xDB, q...)...)
	out = append(out, seg(0xC2, 8, byte(h>>8), byte(h), byte(w>>8), byte(w), 1, 1, 0x11, 0)...)
	dht := []byte{0x00, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x00}
	out = append(out, seg(0xC4, dht...)...)
	aht := []byte{0x10, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xE0}
	out = append(out, seg(0xC4, aht...)...)
	blocks := ((w + 7) / 8) * ((h + 7) / 8)
	// DC first scan: every block gets symbol 0 ("0").
	out = append(out, seg(0xDA, 1, 1, 0x00, 0, 0, 0x01)...)
	bw := &bitWriter{}
	for i := 0; i < blocks; i++ {
		bw.put(0, 1)
	}
	out = append(out, bw.flush()...)
	for s := 0; s < scans; s++ {
		out = append(out, seg(0xDA, 1, 1, 0x00, 1, 63, 0x10)...)
		bw := &bitWriter{}
		for left := blocks; left > 0; left -= 32767 {
			bw.put(0, 1)
			bw.put(0x3FFF, 14)
		}
		out = append(out, bw.flush()...)
	}
	return append(out, 0xFF, 0xD9)
}

func TestPathologicalScans(t *testing.T) {
	data := pathologicalProgressive(4096, 4096, 990)
	t.Logf("input %d bytes", len(data))
	st := time.Now()
	img, err := Decode(data, common.Options{}.Norm())
	d := time.Since(st)
	t.Logf("took %v, err %v", d, err)
	if img == nil || !errors.Is(err, common.ErrLimit) {
		t.Errorf("want partial image + ErrLimit, got %v", err)
	}
	if d > raceSlowdown*3*time.Second {
		t.Errorf("too slow: %v", d)
	}
	// A few refinement scans are legitimate and must decode cleanly.
	if _, err := Decode(pathologicalProgressive(512, 512, 5), common.Options{}.Norm()); err != nil {
		t.Errorf("5 scans: %v", err)
	}
}
