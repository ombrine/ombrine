package webapi

import "testing"

func TestDeviceMemoryGB(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		bytes  int64
		mobile bool
		want   float64
	}{
		{0, false, 8},
		{1 * gib, false, 2},
		{7 * gib, false, 8}, // nearest power of two
		{5 * gib, false, 4},
		{31 * gib, false, 32},
		{58 * gib, false, 32},
		{125 * gib, false, 32},
		{512 << 20, true, 1},
		{12 * gib, true, 8},
	} {
		if got := deviceMemoryGB(c.bytes, c.mobile); got != c.want {
			t.Errorf("deviceMemoryGB(%d, %v) = %v, want %v", c.bytes, c.mobile, got, c.want)
		}
	}
}
