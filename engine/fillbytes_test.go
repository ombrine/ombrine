package engine

import "testing"

func TestFillBytes(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3, 7, 64, 1000, 4*640 + 3} {
		b := make([]byte, n+2)
		fillBytes(b[1:n+1], 0xab)
		if b[0] != 0 || b[n+1] != 0 {
			t.Fatalf("n=%d: wrote outside", n)
		}
		for i := 1; i <= n; i++ {
			if b[i] != 0xab {
				t.Fatalf("n=%d: byte %d = %#x", n, i, b[i])
			}
		}
	}
}
