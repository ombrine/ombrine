package windows

import "testing"

// The default window icon is the product logo: exact renderings at the
// sizes the logo has (small 16/24/32, big 32/48/64 at 100–200%), scaled
// from the next larger one in between.
func TestDefaultIconIsLogo(t *testing.T) {
	for _, n := range []int{16, 20, 24, 32, 40, 48, 64, 256} {
		p := defaultIconPixels(n)
		if len(p) != n*n*4 {
			t.Fatalf("%d: %d bytes", n, len(p))
		}
		// corner transparent; top of the Ink disc (#102B40) opaque
		if p[3] != 0 {
			t.Errorf("%d: corner alpha %d", n, p[3])
		}
		o := ((n/8)*n + n/2) * 4
		if b, g, r, a := p[o], p[o+1], p[o+2], p[o+3]; a != 255 || absd(r, 0x10) > 3 || absd(g, 0x2b) > 3 || absd(b, 0x40) > 3 {
			t.Errorf("%d: disc pixel BGRA %d %d %d %d", n, b, g, r, a)
		}
	}
}
