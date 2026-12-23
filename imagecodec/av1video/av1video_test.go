package av1video

import (
	"errors"
	"testing"
)

func TestParseConfigRecord(t *testing.T) {
	for _, tc := range []struct {
		in             []byte
		profile, depth int
		mono           bool
		sx, sy, csp    int
		delay          int
		obus           int
	}{
		{[]byte{0x81, 0x08, 0x0c, 0x00}, 0, 8, false, 1, 1, 0, -1, 0},
		{[]byte{0x81, 0x08, 0x4c, 0x00, 0x0a, 0x00}, 0, 10, false, 1, 1, 0, -1, 2},
		{[]byte{0x81, 0x48, 0x60, 0x1f}, 2, 12, false, 0, 0, 0, 16, 0},
		{[]byte{0x81, 0x28, 0x00, 0x00}, 1, 8, false, 0, 0, 0, -1, 0},
		{[]byte{0x81, 0x08, 0x1d, 0x10}, 0, 8, true, 1, 1, 1, 1, 0},
		{[]byte{0x81, 0x48, 0x48, 0x00}, 2, 10, false, 1, 0, 0, -1, 0},
	} {
		c, err := ParseConfigRecord(tc.in)
		if err != nil {
			t.Errorf("%x: %v", tc.in, err)
			continue
		}
		if c.Profile != tc.profile || c.BitDepth != tc.depth || c.Mono != tc.mono || c.SubX != tc.sx ||
			c.SubY != tc.sy || c.ChromaSamplePosition != tc.csp || c.InitialPresentationDelay != tc.delay ||
			len(c.ConfigOBUs) != tc.obus {
			t.Errorf("%x: %+v", tc.in, c)
		}
	}
	for _, bad := range [][]byte{nil, {0x81, 0, 0}, {0x01, 0, 0, 0}, {0x82, 0, 0, 0}} {
		if _, err := ParseConfigRecord(bad); !errors.Is(err, ErrFormat) {
			t.Errorf("%x: %v, want ErrFormat", bad, err)
		}
	}
}

func TestDecoderGarbage(t *testing.T) {
	d := New(Options{MaxWidth: 64, MaxHeight: 64, Threads: 2})
	defer d.Close()
	if d.SequenceInfo() != nil {
		t.Fatal("sequence info before any header")
	}
	inputs := [][]byte{nil, {}, {0x12, 0x00}, {0x0a, 0x05, 0, 0, 0, 0x24, 0xc4}, {0xff, 0xff, 0xff, 0xff}}
	for _, in := range inputs {
		frs, _ := d.Decode(in)
		for _, f := range frs {
			f.Release()
			f.Release()
		}
		_ = d.SetConfigOBUs(in)
	}
	d.Reset()
}
