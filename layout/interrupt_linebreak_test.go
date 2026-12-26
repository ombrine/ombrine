package layout

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"browser/dom"
	"browser/gfx/text"
)

// TestLineBreaksLongPollsNonLetters verifies that lineBreaksLong splits and
// polls the interrupt hook on huge runs that contain no ASCII letters,
// spaces or newlines (digits, punctuation, CJK, emoji).
func TestLineBreaksLongPollsNonLetters(t *testing.T) {
	for _, tc := range []struct {
		name string
		ch   string
		n    int
	}{
		{"digits", "0", 512 << 10},
		{"punctuation", "!", 512 << 10},
		{"cjk", "漢", 180 << 10},
		{"emoji", "😀", 140 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := dom.NewDocument()
			var polls atomic.Int64
			doc.InterruptHook = func() bool {
				return polls.Add(1) >= 2
			}
			tr := &Tree{doc: doc}
			tr.initPoll(doc)
			s := strings.Repeat(tc.ch, tc.n)
			interrupted := false
			func() {
				defer func() {
					if e := recover(); e != nil {
						if _, ok := e.(layoutInterrupted); ok {
							interrupted = true
							return
						}
						panic(e)
					}
				}()
				_ = tr.lineBreaksLong(s, text.LineBreakOptions{})
			}()
			if !interrupted {
				t.Errorf("%s: lineBreaksLong did not poll/interrupt on %d-byte run (polls=%d)", tc.name, len(s), polls.Load())
			}
		})
	}
}

// TestLineBreaksLongFallbackMatches verifies that context-overlapped fallback
// splits on non-letter runs produce the same breaks as whole-string LineBreaks.
func TestLineBreaksLongFallbackMatches(t *testing.T) {
	oldChunk, oldScan := lineBreakChunk, lineBreakScanLimit
	defer func() {
		lineBreakChunk, lineBreakScanLimit = oldChunk, oldScan
	}()
	lineBreakChunk = 64
	lineBreakScanLimit = 16
	tr := &Tree{}
	opts := []text.LineBreakOptions{
		{},
		{Anywhere: true},
		{WordBreak: text.WordBreakBreakAll},
		{WordBreak: text.WordBreakKeepAll},
	}
	inputs := []struct {
		name, s string
	}{
		{"digits", strings.Repeat("0123456789", 80)},
		{"digits_punct", strings.Repeat("123,456.78! ", 50)},
		{"punctuation", strings.Repeat("!?,.;:()[]", 60)},
		{"cjk", strings.Repeat("漢字ひらがなカタカナ。、", 30)},
		{"emoji", strings.Repeat("😀😁😂👍", 50)},
	}
	for _, in := range inputs {
		for _, o := range opts {
			want := text.LineBreaks(in.s, o)
			got := tr.lineBreaksLong(in.s, o)
			if !slices.Equal(got, want) {
				t.Errorf("%s %+v: got %d breaks, want %d", in.name, o, len(got), len(want))
			}
		}
	}
}
