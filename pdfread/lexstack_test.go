package pdfread

import (
	"bytes"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// Stray ')' and lone '>' used to make lexer.next recurse once per byte:
// a few MB of them overflowed the goroutine stack, which is fatal. Parse
// them on a small stack (if the recursion comes back, the test binary
// dies of a stack overflow, which is the regression signal).
func TestLexerStrayDelimitersIterative(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(256 << 10))
	for _, junk := range []string{")", "> ", ")\n", "%c\n)", ") > "} {
		data := []byte(strings.Repeat(junk, (4<<20)/len(junk)) + " 1 0 0 rg")
		done := make(chan struct{})
		var op string
		var args int
		go func() {
			defer close(done)
			p := NewContentParser(data)
			o, a, ok := p.Next()
			if ok {
				op, args = string(o), len(a)
			}
		}()
		<-done
		if op != "rg" || args != 3 {
			t.Errorf("%q: got %q with %d operands, want rg with 3", junk, op, args)
		}
	}
	// the object parser shares the lexer
	data := []byte("<< /A " + strings.Repeat(")", 4<<20) + " 1 >>")
	o, err := newParser(data, 0).object()
	if err != nil || o.(Dict)["A"] != 1 {
		t.Errorf("dict after stray bytes: %v %v", o, err)
	}
	// ">>" still closes a dictionary right after a lone '>'
	o, err = newParser([]byte("<< /A 1 > >>"), 0).object()
	if d, ok := o.(Dict); err != nil || !ok || d["A"] != 1 {
		t.Errorf("lone '>' before '>>': %v %v", o, err)
	}
}

// Long malformed runs poll the budget: a stopped budget ends the stream.
func TestContentParserPollsBudget(t *testing.T) {
	for _, junk := range []string{")", "]", "} ", "> "} {
		data := []byte(strings.Repeat(junk, (8<<20)/len(junk)) + " 1 0 0 rg")
		b := &Budget{Deadline: time.Now().Add(-time.Second)}
		p := NewContentParser(data)
		p.SetBudget(b)
		if op, _, ok := p.Next(); ok {
			t.Errorf("%q: stopped budget still returned %q", junk, op)
		}
		if p.Pos() != len(data) {
			t.Errorf("%q: parser not at end (%d of %d)", junk, p.Pos(), len(data))
		}
		// without a budget the operator after the junk is found
		if op, _, ok := NewContentParser(data).Next(); !ok || !bytes.Equal(op, []byte("rg")) {
			t.Errorf("%q: no budget: %q %v", junk, op, ok)
		}
	}
}
