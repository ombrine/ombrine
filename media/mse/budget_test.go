package mse

import (
	"runtime"
	"testing"
	"time"

	"browser/media/internal/fakemedia"
)

// appendSeg runs PrepareAppend and Append as appendBuffer does.
func appendSeg(sb *SourceBuffer, data []byte) error {
	if err := sb.PrepareAppend(len(data)); err != nil {
		return err
	}
	return sb.Append(data)
}

// TestBudgetShared: SourceBuffers sharing a page budget cannot hold more
// than it together (security re-audit MR-2); removal, Release and
// collection give bytes back.
func TestBudgetShared(t *testing.T) {
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 10 * time.Second}
	seg := fakemedia.EncodeSamples(spec.Samples(0, time.Second))
	b := NewBudget()
	newBudgeted := func() *SourceBuffer {
		sb := newSB(t)
		sb.SetBudget(b)
		if err := appendSeg(sb, fakemedia.Header(spec)); err != nil {
			t.Fatal(err)
		}
		return sb
	}
	a := newBudgeted()
	if err := appendSeg(a, seg); err != nil {
		t.Fatal(err)
	}
	one := b.Used()
	if one != int64(a.Bytes()) || a.Charged() != one {
		t.Fatalf("charged %d (sb %d), holds %d", b.Used(), a.Charged(), a.Bytes())
	}
	limit := 2*one + int64(len(seg))/2
	b.SetLimit(limit)
	c := newBudgeted()
	if err := appendSeg(c, seg); err != nil {
		t.Fatalf("second buffer: %v", err)
	}
	d := newBudgeted()
	if err := appendSeg(d, seg); err != ErrQuota {
		t.Fatalf("third buffer over the budget: %v", err)
	}
	if b.Used() > limit {
		t.Fatalf("budget holds %d over its %d limit", b.Used(), limit)
	}
	// removal frees bytes
	c.Remove(0, Infinity)
	if b.Used() != one {
		t.Fatalf("after remove: %d, want %d", b.Used(), one)
	}
	if err := appendSeg(d, seg); err != nil {
		t.Fatalf("after remove: %v", err)
	}
	// a cancelled append returns its reservation
	if err := c.PrepareAppend(len(seg)); err == nil {
		t.Fatal("reservation over the budget accepted")
	}
	c.Remove(0, Infinity)
	before := b.Used()
	d.Release()
	if d.Bytes() != 0 || b.Used() != before-one {
		t.Fatalf("release: sb holds %d, budget %d (was %d)", d.Bytes(), b.Used(), before)
	}
	if err := c.PrepareAppend(len(seg)); err != nil {
		t.Fatal(err)
	}
	c.CancelAppend(len(seg))
	if b.Used() != one {
		t.Fatalf("after cancel: %d, want %d", b.Used(), one)
	}
	// a SourceBuffer that is collected returns its charge (the three
	// stay reachable until here)
	runtime.KeepAlive(a)
	runtime.KeepAlive(c)
	runtime.KeepAlive(d)
	for i := 0; i < 50 && b.Used() != 0; i++ {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	if b.Used() != 0 {
		t.Fatalf("collected buffers still charge %d", b.Used())
	}
}

// TestBudgetAppendAmplification: frames cost more than their bytes
// (frameOverhead per frame), so one append of tiny frames stops at the
// budget instead of charging several times its size.
func TestBudgetAppendAmplification(t *testing.T) {
	spec := fakemedia.Spec{Video: true, FPS: 100, Duration: 100 * time.Second}
	seg := fakemedia.EncodeSamples(spec.Samples(0, 100*time.Second))
	b := NewBudget()
	sb := newSB(t)
	sb.SetBudget(b)
	if err := appendSeg(sb, fakemedia.Header(spec)); err != nil {
		t.Fatal(err)
	}
	limit := int64(len(seg)) * 3 / 2
	b.SetLimit(limit)
	if err := appendSeg(sb, seg); err != ErrQuota {
		t.Fatalf("append of tiny frames past the budget: %v", err)
	}
	if b.Used() > limit {
		t.Fatalf("budget holds %d over its %d limit", b.Used(), limit)
	}
}
