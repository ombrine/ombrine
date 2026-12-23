package cn

import (
	"bytes"
	"testing"
)

// FuzzCNDecode parses arbitrary payloads, re-encodes them and drives the
// generator: no panic, bounded order, output finite and within [-1, 1].
func FuzzCNDecode(f *testing.F) {
	f.Add([]byte{40})
	f.Add([]byte{0xff, 0, 254, 255, 127, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := Parse(data)
		if err != nil {
			if len(data) != 0 {
				t.Fatal(err)
			}
			return
		}
		if len(p.K) > MaxOrder || p.Level < 0 || p.Level > 127 {
			t.Fatalf("params %+v", p)
		}
		b := p.AppendPayload(nil)
		want := bytes.Clone(data[:1+len(p.K)])
		want[0] &= 0x7f
		for i := 1; i < len(want); i++ {
			if want[i] == 255 {
				want[i] = 127
			}
		}
		if !bytes.Equal(b, want) {
			t.Fatalf("re-encode %x, want %x", b, want)
		}
		for _, rate := range []int{8000, 48000} {
			g := NewGenerator(rate, 1)
			g.Update(p)
			y := make([]float32, 960)
			g.Generate(y)
			g.Update(Params{Level: int(data[0] % 128)})
			g.Generate(y)
			for _, v := range y {
				if !(v >= -1 && v <= 1) {
					t.Fatalf("sample %v", v)
				}
			}
		}
	})
}
