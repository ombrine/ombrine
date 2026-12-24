//go:build windows

package helper

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// atStackDepths runs fn at depths 0..n-1 of a recursion, collecting
// garbage first so that the stack shrinks back: fn's frames then sit at a
// different distance from the next stack-growth check each time, and some
// runs grow (and move) the stack between building native arguments and
// the native calls.
func atStackDepths(n int, fn func(depth int)) {
	for d := range n {
		runtime.GC()
		recurseThen(d, func() { fn(d) })
	}
}

//go:noinline
func recurseThen(d int, fn func()) int {
	var pad [8]int
	pad[d%8] = d
	if d == 0 {
		fn()
		return pad[0]
	}
	return recurseThen(d-1, fn) + pad[d%8]
}

// tokenShape is what helperToken's native setup leaves in a token.
type tokenShape struct {
	integrity  string
	daclACEs   int
	restricted int
	denyOnly   int
}

func readTokenShape(t *testing.T, tok syscall.Token) tokenShape {
	t.Helper()
	var s tokenShape
	b, err := tokenInfo(tok, tokenIntegrityLevel)
	if err != nil {
		t.Fatalf("integrity level: %v", err)
	}
	s.integrity = sidString((*tokenMandatoryLabel)(unsafe.Pointer(&b[0])).Label.Sid)
	b, err = tokenInfo(tok, tokenDefaultDacl)
	if err != nil {
		t.Fatalf("default DACL: %v", err)
	}
	if acl := (*tokenDefaultDACL)(unsafe.Pointer(&b[0])).dacl; acl != nil {
		s.daclACEs = int(*(*uint16)(unsafe.Add(acl, 4))) // ACL.AceCount
	}
	b, err = tokenInfo(tok, tokenRestrictedSids)
	if err != nil {
		t.Fatalf("restricted SIDs: %v", err)
	}
	s.restricted = len(groups(b))
	b, err = tokenInfo(tok, tokenGroups)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	for _, g := range groups(b) {
		if g.Attributes&seGroupUseForDenyOnly != 0 {
			s.denyOnly++
		}
	}
	return s
}

// TestHelperTokenStackDepths builds the restricted helper token with the
// stack moving around its native calls and checks every run yields the
// same groups, restricting SIDs, default DACL and low integrity label.
func TestHelperTokenStackDepths(t *testing.T) {
	spec := tokenSpec{restricting: true}
	tok, _, err := helperToken(spec)
	if err != nil {
		t.Fatal(err)
	}
	want := readTokenShape(t, tok)
	tok.Close()
	if want.integrity != sidLowIL || want.daclACEs < 3 || want.restricted < 2 {
		t.Fatalf("baseline token %+v: want low integrity, >= 3 DACL ACEs, >= 2 restricting SIDs", want)
	}
	atStackDepths(200, func(d int) {
		tok, _, err := helperToken(spec)
		if err != nil {
			t.Fatalf("depth %d: %v", d, err)
		}
		defer tok.Close()
		if got := readTokenShape(t, tok); got != want {
			t.Fatalf("depth %d: token %+v, want %+v", d, got, want)
		}
	})
}
