package xml

import (
	"errors"
	"strings"
	"testing"

	"browser/dom"
)

func TestParseAbortAndInterruptWithoutScript(t *testing.T) {
	// A document with many elements and no <script> must still honour
	// Options.Abort and dom.Document.InterruptHook.
	in := "<r>" + strings.Repeat("<a/>", 20000) + "</r>"

	t.Run("Options.Abort", func(t *testing.T) {
		polls := 0
		doc, err := ParseString(in, Options{
			Abort: func() bool {
				polls++
				return polls >= 2
			},
		})
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("got err=%v, want ErrAborted", err)
		}
		if got := len(doc.GetElementsByTagName("a")); got >= 20000 {
			t.Errorf("parsed all %d elements despite Abort", got)
		}
	})

	t.Run("Document.InterruptHook", func(t *testing.T) {
		doc := dom.NewXMLDocument()
		polls := 0
		doc.InterruptHook = func() bool {
			polls++
			return polls >= 2
		}
		_, err := ParseString(in, Options{Document: doc})
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("got err=%v, want ErrAborted", err)
		}
		if got := len(doc.GetElementsByTagName("a")); got >= 20000 {
			t.Errorf("parsed all %d elements despite InterruptHook", got)
		}
	})

	t.Run("DOMBudget", func(t *testing.T) {
		doc := dom.NewXMLDocument()
		b := dom.NewBudget()
		defer b.Close()
		b.SetLimits(0, 500)
		doc.SetBudget(b)
		_, err := ParseString(in, Options{Document: doc})
		if !errors.Is(err, ErrAborted) {
			t.Fatalf("got err=%v, want ErrAborted", err)
		}
		if got := len(doc.GetElementsByTagName("a")); got >= 20000 {
			t.Errorf("parsed all %d elements despite DOM budget", got)
		}
	})
}

func TestTextChunkBoundaryCDATAEnd(t *testing.T) {
	// Ensure chunking large text runs at 64 KiB still rejects "]]>" straddling the boundary.
	for _, off := range []int{(1 << 16) - 2, (1 << 16) - 1, 1 << 16} {
		in := "<a>" + strings.Repeat("x", off) + "]]>y</a>"
		_, err := ParseString(in, Options{})
		var se *SyntaxError
		if !errors.As(err, &se) || !strings.Contains(se.Msg, "']]>'") {
			t.Errorf("offset %d: got %v, want ']]>' error", off, err)
		}
	}
}
