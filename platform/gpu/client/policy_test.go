package client

import (
	"math/rand"
	"testing"
	"time"

	"browser/platform/gpu/proto"
)

func TestRingBasics(t *testing.T) {
	r := newRing(1024)
	a, ok := r.alloc(100, 1) // 128
	if !ok || a != 0 {
		t.Fatalf("first alloc %d %v", a, ok)
	}
	b, ok := r.alloc(512, 1)
	if !ok || b != 128 {
		t.Fatalf("second alloc %d %v", b, ok)
	}
	if _, ok := r.alloc(512, 2); ok {
		t.Fatal("over-allocation succeeded")
	}
	if _, ok := r.alloc(2048, 2); ok {
		t.Fatal("larger than the ring")
	}
	if _, ok := r.alloc(0, 2); ok {
		t.Fatal("zero-size allocation")
	}
	// Unsent entries are never freed.
	if r.complete(100) {
		t.Fatal("freed unsent entries")
	}
	r.markSent(1, 5)
	if r.complete(4) {
		t.Fatal("freed entries of a later message")
	}
	if !r.complete(5) || r.used != 0 {
		t.Fatalf("complete(5): used %d", r.used)
	}
	// Wrap-around: fill to near the end, free the start, allocate again.
	r = newRing(1024)
	r.alloc(640, 1)
	r.markSent(1, 1)
	r.alloc(256, 2) // [640, 896)
	r.complete(1)   // frees [0, 640)
	off, ok := r.alloc(256, 3)
	if !ok || off != 0 {
		t.Fatalf("wrap alloc at %d %v (head %d tail %d used %d)", off, ok, r.head, r.tail, r.used)
	}
	// The skipped tail [896, 1024) is accounted to the wrapped entry.
	if r.used != 256+128+256 {
		t.Fatalf("used %d", r.used)
	}
	f, _ := r.front()
	if f.owner != 2 || f.seq != 0 {
		t.Fatalf("front %+v", f)
	}
	r.abandon(2, 7)
	r.markSent(3, 8)
	if !r.complete(8) || r.used != 0 {
		t.Fatalf("after abandon+complete: used %d", r.used)
	}
}

// TestRingModel allocates, sends and completes at random and checks that
// live allocations never overlap and the accounting stays consistent.
func TestRingModel(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const size = 1 << 16
	r := newRing(size)
	type live struct {
		off, n uint32
		seq    uint64
		owner  uint32
	}
	var lives []live
	var seq, done uint64
	for step := 0; step < 200000; step++ {
		switch rng.Intn(4) {
		case 0, 1:
			n := uint32(1 + rng.Intn(size/4))
			owner := uint32(1 + rng.Intn(3))
			off, ok := r.alloc(n, owner)
			if !ok {
				continue
			}
			if off+alignUp(n) > size {
				t.Fatalf("allocation [%d,+%d) past the end", off, n)
			}
			for _, l := range lives {
				if off < l.off+alignUp(l.n) && l.off < off+alignUp(n) {
					t.Fatalf("step %d: [%d,+%d) overlaps live [%d,+%d)", step, off, n, l.off, l.n)
				}
			}
			lives = append(lives, live{off, n, 0, owner})
		case 2:
			owner := uint32(1 + rng.Intn(3))
			seq++
			r.markSent(owner, seq)
			for i := range lives {
				if lives[i].owner == owner && lives[i].seq == 0 {
					lives[i].seq = seq
				}
			}
		case 3:
			if done < seq {
				done += uint64(1 + rng.Intn(int(seq-done)))
			}
			r.complete(done)
			// The model frees in FIFO order up to the first unsent or
			// later entry.
			i := 0
			for i < len(lives) && lives[i].seq != 0 && lives[i].seq <= done {
				i++
			}
			lives = lives[i:]
		}
		if (len(lives) == 0) != (r.used == 0) {
			t.Fatalf("step %d: %d live, used %d", step, len(lives), r.used)
		}
		if r.used > size {
			t.Fatalf("used %d", r.used)
		}
	}
}

func TestDownloadAlloc(t *testing.T) {
	d := dlAlloc{size: 1024}
	a, _ := d.alloc(100, 1) // 0..128
	b, _ := d.alloc(100, 2) // 128..256
	c, _ := d.alloc(500, 1) // 256..768
	if a != 0 || b != 128 || c != 256 {
		t.Fatalf("offsets %d %d %d", a, b, c)
	}
	if _, ok := d.alloc(300, 3); ok {
		t.Fatal("over-allocation")
	}
	d.free(b)
	if x, ok := d.alloc(64, 3); !ok || x != 128 {
		t.Fatalf("first fit: %d %v", x, ok)
	}
	d.freeOwner(1)
	if x, ok := d.alloc(700, 4); !ok || x != 192 {
		t.Fatalf("after freeOwner: %d %v", x, ok)
	}
	d = dlAlloc{size: 1 << 30}
	for i := 0; i < maxDownloads; i++ {
		if _, ok := d.alloc(1, 1); !ok {
			t.Fatal("alloc failed before the cap")
		}
	}
	if _, ok := d.alloc(1, 1); ok {
		t.Fatal("allocation count not capped")
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func TestPolicyBackoffAndDisable(t *testing.T) {
	clk := &fakeClock{time.Unix(1000, 0)}
	p := newPolicy(clk.now)
	if p.backoff() != 0 {
		t.Fatal("backoff without losses")
	}
	for i, want := range []time.Duration{100, 200, 400} {
		p.loss(lossCrash, "")
		if got := p.backoff(); got != want*time.Millisecond {
			t.Errorf("after loss %d: backoff %v, want %vms", i+1, got, want)
		}
		clk.add(50 * time.Millisecond)
		if got := p.backoff(); got != want*time.Millisecond-50*time.Millisecond {
			t.Errorf("backoff does not count from the loss: %v", got)
		}
		clk.add(time.Second)
	}
	if ok, _ := p.allowed("a.example"); !ok {
		t.Fatal("disabled after 3 losses")
	}
	p.loss(lossSpawn, "")
	if ok, why := p.allowed("a.example"); ok || why == "" {
		t.Fatal("not disabled after 4 losses in 60 s")
	}
	// Losses spread over more than the window do not disable.
	p = newPolicy(clk.now)
	for i := 0; i < 8; i++ {
		p.loss(lossCrash, "")
		clk.add(21 * time.Second)
	}
	if ok, _ := p.allowed(""); !ok {
		t.Fatal("disabled by losses spread over minutes")
	}
	// Idle stops and shutdowns are not losses.
	p = newPolicy(clk.now)
	for i := 0; i < 10; i++ {
		p.loss(lossIdle, "")
		p.loss(lossShutdown, "")
	}
	if ok, _ := p.allowed(""); !ok || p.backoff() != 0 {
		t.Fatal("idle/shutdown counted as losses")
	}
}

func TestPolicySiteBlocking(t *testing.T) {
	clk := &fakeClock{time.Unix(1000, 0)}
	p := newPolicy(clk.now)
	p.loss(lossCrash, "crash.example") // crashes blame nobody
	if ok, _ := p.allowed("crash.example"); !ok {
		t.Fatal("crash blocked a site")
	}
	p.loss(lossHang, "hang.example")
	if ok, _ := p.allowed("hang.example"); ok {
		t.Fatal("guilty site of a hang not blocked")
	}
	if ok, _ := p.allowed("other.example"); !ok {
		t.Fatal("innocent site blocked")
	}
	clk.add(time.Hour)
	if ok, _ := p.allowed("hang.example"); ok {
		t.Fatal("site block must last the session")
	}
	// Three reset clusters within 2 minutes block every site for a while;
	// resets closer than clusterMerge count once.
	p = newPolicy(clk.now)
	p.loss(lossReset, "a.example")
	clk.add(time.Second)
	p.loss(lossReset, "b.example") // same cluster
	clk.add(30 * time.Second)
	p.loss(lossHang, "c.example")
	if ok, _ := p.allowed("d.example"); !ok {
		t.Fatal("blocked everything after two clusters")
	}
	clk.add(30 * time.Second)
	p.losses = nil // keep the loss-count rule out of this test
	p.loss(lossReset, "")
	if ok, _ := p.allowed("d.example"); ok {
		t.Fatal("three clusters in 2 minutes did not block all sites")
	}
	clk.add(blockAllFor + time.Second)
	if ok, _ := p.allowed("d.example"); !ok {
		t.Fatal("block-all did not expire")
	}
	if ok, _ := p.allowed("a.example"); ok {
		t.Fatal("guilty site unblocked")
	}
}

func TestRequiredFeatures(t *testing.T) {
	r := &proto.Ready{Extensions: append([]string{"GL_KHR_robustness"}, requiredExtensions...)}
	if m := missingFeature(r); m != "" {
		t.Fatalf("complete driver reported missing %q", m)
	}
	r.Extensions = []string{"GL_EXT_color_buffer_float", "GL_EXT_color_buffer_half_float", "GL_OES_texture_float_linear"}
	if m := missingFeature(r); m != "GL_EXT_float_blend" {
		t.Errorf("missing = %q, want GL_EXT_float_blend", m)
	}
	if !softwareRenderer(&proto.Ready{GLRenderer: "llvmpipe (LLVM 19.1.7, 256 bits)"}) ||
		softwareRenderer(&proto.Ready{GLRenderer: "AMD Radeon RX 7800 XT (radeonsi, navi32, LLVM 19.1.7, DRM 3.61)"}) {
		t.Error("softwareRenderer")
	}
}
