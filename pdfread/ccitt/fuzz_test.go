package ccitt

import (
	"math/rand"
	"testing"
	"time"
)

func fuzzParams(pb []byte) (Params, int, int) {
	get := func(i int) int {
		if i < len(pb) {
			return int(pb[i])
		}
		return 0
	}
	p := Params{
		K:                      int(int8(get(0))) % 6,
		Columns:                (get(1)<<8 | get(2)) % 6000,
		Rows:                   get(3),
		EncodedByteAlign:       get(4)&1 != 0,
		EndOfLine:              get(4)&2 != 0,
		EndOfBlock:             get(4)&4 == 0,
		DamagedRowsBeforeError: get(5) % 4,
	}
	w := (get(6)<<8|get(7))%5000 + 1
	h := get(8) + 1
	return p, w, h
}

func FuzzCCITT(f *testing.F) {
	rng := rand.New(rand.NewSource(7))
	for i, o := range []encOpts{{K: -1, EOB: true}, {K: 0, EOL: true}, {K: 2, EOL: true, ByteAlign: true, EOB: true}, {K: 0, ByteAlign: true}} {
		cols := []int{17, 300, 2700, 64}[i]
		img := randImage(rng, cols, 8)
		k := byte(o.K)
		flags := byte(0)
		if o.ByteAlign {
			flags |= 1
		}
		if o.EOL {
			flags |= 2
		}
		f.Add(encode(img, cols, o), []byte{k, byte(cols >> 8), byte(cols), 8, flags, 0, byte(cols >> 8), byte(cols), 7})
	}
	f.Add([]byte{0x00, 0x10, 0x01}, []byte{0xff, 0, 10, 0, 0})
	f.Add([]byte{0x02, 0xf0, 0x55}, []byte{0, 0, 16, 1, 0}) // uncompressed mode
	f.Fuzz(func(t *testing.T, data, pb []byte) {
		p, w, h := fuzzParams(pb)
		const maxOut = 1 << 20
		start := time.Now()
		out, _ := Decode(data, p, maxOut)
		cols := p.Columns
		if cols <= 0 {
			cols = defaultColumns
		}
		if len(out) > maxOut || len(out)%((cols+7)/8) != 0 {
			t.Fatalf("bad output length %d", len(out))
		}
		if p.Rows > 0 && len(out) > p.Rows*((cols+7)/8) {
			t.Fatalf("too many rows: %d", len(out))
		}
		bits, n, _ := DecodeMMR(data, w, h)
		if len(bits) != (w+7)/8*h || n < 0 || n > len(data) {
			t.Fatalf("mmr: %d bytes, n=%d", len(bits), n)
		}
		if el := time.Since(start); el > time.Second {
			t.Fatalf("slow input: %v", el)
		}
	})
}
