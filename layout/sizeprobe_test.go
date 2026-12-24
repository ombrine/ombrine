package layout

import (
	"math"
	"testing"
	"unsafe"
)

// The inline formatting contexts of a page keep an item per text run and
// inline box edge, and its lines a fragment per word: keep both structs
// from growing unnoticed (group small fields rather than raising the
// bounds).
func TestInlineSizes(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(inlineItem{}); s > 192 {
		t.Errorf("inlineItem is %d bytes, want <= 192", s)
	}
	if s := unsafe.Sizeof(frag{}); s > 176 {
		t.Errorf("frag is %d bytes, want <= 176 (a size class)", s)
	}
}

// Boxes are the bulk of what a relayout allocates (the builder makes one
// per element and text node it does not reuse), and of what the layout
// of a page keeps: keep the struct from growing unnoticed. Move rarely
// used fields to side structs (replaced, boxRare, gridData, mmCache) and
// put small fields in the packed groups rather than raising the bound.
// 568 bytes is the 576-byte size class: the allocator adds an 8-byte
// header to objects over 512 bytes that hold pointers, so 576 bytes
// would take 640.
func TestBoxSize(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(Box{}); s > 568 {
		t.Fatalf("Box is %d bytes, want <= 568", s)
	}
	// boxRare is allocated for one box in ten to twenty
	if s := unsafe.Sizeof(boxRare{}); s > 240 {
		t.Fatalf("boxRare is %d bytes, want <= 240", s)
	}
}

// The data of a box kept in boxRare reads as zero while the struct is
// not allocated, a zero value does not allocate it, and what is set
// reads back bit for bit (a negative zero too).
func TestBoxRareData(t *testing.T) {
	b := &Box{}
	b.setGutters(0, 0)
	b.setScrollPos(0, 0)
	b.setScrollSize(0, 0)
	b.setMarker(nil)
	b.setMC(nil)
	b.setAnc(nil)
	b.setDomOff(0)
	b.setFLStyle(nil)
	b.setEscMark(0)
	if b.rare != nil {
		t.Fatal("zero rare data was allocated")
	}
	if b.sbW() != 0 || b.sbH() != 0 || b.scrollX() != 0 || b.scrollY() != 0 || b.scrollW() != 0 || b.scrollH() != 0 ||
		b.marker() != nil || b.mc() != nil || b.grid() != nil || b.anc() != nil || b.domOff() != 0 || b.flStyle() != nil || b.escMark() != 0 {
		t.Fatal("rare data of a new box is not zero")
	}
	b.setScrollPos(math.Copysign(0, -1), 0)
	if b.rare == nil || !math.Signbit(b.scrollX()) || math.Signbit(b.scrollY()) {
		t.Fatal("a negative zero scroll offset was not kept")
	}
	b.setGutters(15, 0)
	b.setScrollSize(300, 200)
	b.setDomOff(7)
	if b.sbW() != 15 || b.sbH() != 0 || b.scrollW() != 300 || b.scrollH() != 200 || b.domOff() != 7 {
		t.Fatal("rare data read back")
	}
	if g := b.gridOrNew(); g == nil || b.grid() != g {
		t.Fatal("gridOrNew")
	}
}

// A flex or grid item, or a table cell, keeps an itemMemo: it was 1 KB
// (two inline arrays of six entries) when most items use two or three
// entries of one of them. TestItemMemoGrowth checks the storage policy.
func TestItemMemoSize(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if s := unsafe.Sizeof(itemMemo{}); s > 80 {
		t.Errorf("itemMemo is %d bytes, want <= 80", s)
	}
	if s := unsafe.Sizeof(layoutCacheEntry{}); s > 72 {
		t.Errorf("layoutCacheEntry is %d bytes, want <= 72", s)
	}
}

func TestItemMemoGrowth(t *testing.T) {
	l := &lctx{gen: 1, pass: 7}
	b := &Box{memo: &itemMemo{pass: 7}}
	m := b.memo
	if e := m.entry(0); e != (layoutCacheEntry{}) {
		t.Fatalf("empty memo: entry(0) = %+v", e)
	}
	for i := 1; i <= memoSlots; i++ {
		l.storeEntry(b, layoutCacheEntry{gen: 1, pass: 7, w: float64(i)})
		if len(m.cache) != i || m.cur != i || m.cache[i-1].w != float64(i) {
			t.Fatalf("store %d: len %d cur %d", i, len(m.cache), m.cur)
		}
		want := memoSlots / 2
		if i > want {
			want = memoSlots
		}
		if cap(m.cache) != want {
			t.Fatalf("store %d: cap %d, want %d", i, cap(m.cache), want)
		}
	}
	// full: round robin after the current entry
	l.storeEntry(b, layoutCacheEntry{gen: 1, pass: 7, w: 100})
	if len(m.cache) != memoSlots || m.cur != 1 || m.cache[0].w != 100 {
		t.Fatalf("round robin: len %d cur %d w %v", len(m.cache), m.cur, m.cache[0].w)
	}
	m.cur = 4
	l.storeEntry(b, layoutCacheEntry{gen: 1, pass: 7, w: 101})
	if m.cur != 5 || m.cache[4].w != 101 {
		t.Fatalf("round robin after 4: cur %d", m.cur)
	}
	// a new pass: the entries become prev, the cache is empty and
	// reuses the storage of the old prev
	m.nextPass()
	if len(m.cache) != 0 || len(m.prev) != memoSlots || m.prev[4].w != 101 || m.cur != 0 {
		t.Fatalf("nextPass: cache %d prev %d cur %d", len(m.cache), len(m.prev), m.cur)
	}
	if e := m.entry(3); e != (layoutCacheEntry{}) {
		t.Fatalf("entry past the length = %+v", e)
	}
	l.storeEntry(b, layoutCacheEntry{gen: 1, pass: 7, w: 5})
	if len(m.cache) != 1 || m.prev[0].w != 100 || m.prev[4].w != 101 {
		t.Fatalf("store after nextPass: cache %d, prev overwritten: %v %v", len(m.cache), m.prev[0].w, m.prev[4].w)
	}
	m.nextPass()
	if len(m.prev) != 1 || m.prev[0].w != 5 || len(m.cache) != 0 || cap(m.cache) != memoSlots {
		t.Fatalf("second nextPass: prev %d cache %d/%d", len(m.prev), len(m.cache), cap(m.cache))
	}
	m.reset()
	if len(m.cache) != 0 || len(m.prev) != 0 || m.cur != 0 {
		t.Fatal("reset")
	}
}
