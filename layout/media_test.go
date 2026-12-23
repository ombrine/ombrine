package layout

import "testing"

// TestMediaVolatileSigFreshTree: a <video>/<audio> on a tree that was
// never painted still gets a volatile signature (a nil style hash map
// once panicked in styleHash, recovered by the engine as a render panic).
func TestMediaVolatileSigFreshTree(t *testing.T) {
	p := layoutHTML(t, `<body style="margin:0"><video id=v style="width:64px;height:36px"></video><audio controls></audio></body>`, 400, 300)
	n := 0
	for _, v := range p.tr.VolatileItems() {
		if v.Sig == 0 {
			t.Errorf("volatile item %v without signature", v.Rect)
		}
		n++
	}
	if n < 2 {
		t.Errorf("%d volatile media items, want 2", n)
	}
}
