package retain

import (
	"runtime"
	"strings"
	"testing"
)

type leaf struct{ b [64]byte }

type holder struct {
	pad  [3]uintptr
	next *leaf
}

var kept *holder

func TestWhyFindsGlobalPath(t *testing.T) {
	kept = &holder{next: &leaf{}}
	defer func() { kept = nil }()
	a := Addr(kept.next)
	if a == 0 {
		t.Fatal("Addr returned 0")
	}
	s, err := Why(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(s)
	if !strings.Contains(s, "root") || strings.Contains(s, "not reachable") {
		t.Fatalf("no path from a root:\n%s", s)
	}
	// the leaf hangs off the holder at the offset of next
	if !strings.Contains(s, "<-[+24]") {
		t.Errorf("path does not show the holder's next field (+24):\n%s", s)
	}
}

// big objects carry a malloc header: offsets are still Go's
type bigHolder struct {
	pad  [100]uintptr
	next *leaf
}

var keptBig *bigHolder

func TestWhyBigObjectOffsets(t *testing.T) {
	keptBig = &bigHolder{next: &leaf{}}
	defer func() { keptBig = nil }()
	s, err := Why(Addr(keptBig.next))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "<-[+800]") {
		t.Errorf("path does not show the big holder's next field (+800):\n%s", s)
	}
}

func TestAddr(t *testing.T) {
	if Addr(nil) != 0 || Addr((*leaf)(nil)) != 0 || Addr(3) != 0 {
		t.Error("Addr of nil or a non-pointer is not 0")
	}
	m := map[int]int{}
	if Addr(m) == 0 || Addr(&leaf{}) == 0 {
		t.Error("Addr of a map or pointer is 0")
	}
}

type cleanupArg struct {
	pad  [2]uintptr
	next *leaf
}

var cleanupOwner *[16]byte

// An object kept only by a runtime.AddCleanup argument (the dump omits
// cleanup specials) is not reachable from the dumped roots: Why shows
// the chain of referrers up to the argument, the top that nothing in
// the dump references.
func TestWhyCleanupArgument(t *testing.T) {
	cleanupOwner = new([16]byte)
	arg := &cleanupArg{next: &leaf{}}
	a := Addr(arg.next)
	runtime.AddCleanup(cleanupOwner, func(*cleanupArg) {}, arg)
	arg = nil
	defer func() { cleanupOwner = nil }()
	s, err := Why(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(s)
	if !strings.Contains(s, "not reachable") || !strings.Contains(s, "TOP ") || !strings.Contains(s, "-[+16]->") {
		t.Errorf("no referrer chain from the cleanup argument (+16):\n%s", s)
	}
}
