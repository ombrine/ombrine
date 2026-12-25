package regexp

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

// TestSecRegexpStringPropRace checks that compiling v-mode regexes with
// string properties and /i concurrently does not mutate shared global slices.
func TestSecRegexpStringPropRace(t *testing.T) {
	pat := utf16.Encode([]rune(`\p{Emoji_Keycap_Sequence}`))
	flags := Flags{UnicodeSets: true, IgnoreCase: true}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := Compile(pat, flags); err != nil {
					t.Errorf("Compile failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestSecRegexpIndexFromQuadratic checks that literal-prefix matching does not
// hang quadratically bypassing stepLimit/interrupt.
func TestSecRegexpIndexFromQuadratic(t *testing.T) {
	pat := utf16.Encode([]rune(strings.Repeat("a", 50000) + "b"))
	re, err := Compile(pat, Flags{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	re.SetStepLimit(1_000_000)
	input := utf16.Encode([]rune(strings.Repeat("a", 200000)))
	start := time.Now()
	m, err := re.ExecErr(input, 0)
	d := time.Since(start)
	if m != nil {
		t.Fatalf("expected no match")
	}
	if d > 500*time.Millisecond {
		t.Fatalf("literal-prefix ExecErr took %v (quadratic uninterruptible scan, err=%v)", d, err)
	}
}

// TestSecRegexpCompileQuadratic checks that compiling descending alternations
// or v-mode classes does not blow up in O(N^2 log N).
func TestSecRegexpCompileQuadratic(t *testing.T) {
	t.Run("v_class", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteByte('[')
		for i := 0; i < 22000; i++ {
			r := rune(0xD7FE - i*2)
			sb.WriteRune(r)
		}
		sb.WriteByte(']')
		pat := utf16.Encode([]rune(sb.String()))
		start := time.Now()
		if _, err := Compile(pat, Flags{UnicodeSets: true}); err != nil {
			t.Fatalf("Compile v-class: %v", err)
		}
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("v-mode class compile took %v (O(N^2 log N))", d)
		}
	})

	t.Run("alternation", func(t *testing.T) {
		var alt strings.Builder
		for i := 0; i < 20000; i++ {
			if i > 0 {
				alt.WriteByte('|')
			}
			alt.WriteRune(rune(0xD7FE - i*2))
		}
		patAlt := utf16.Encode([]rune(alt.String()))
		start := time.Now()
		if _, err := Compile(patAlt, Flags{}); err != nil {
			t.Fatalf("Compile alt: %v", err)
		}
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("alternation compile took %v (O(N^2 log N))", d)
		}
	})
}

// TestSecRegexpBackrefStepBudget checks that opBackref charges work to the
// step limit instead of running many comparisons as 1 step per backreference.
func TestSecRegexpBackrefStepBudget(t *testing.T) {
	pat := utf16.Encode([]rune(`^([a-z]{500})` + strings.Repeat(`\1`, 50)))
	re, err := Compile(pat, Flags{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	re.SetStepLimit(10_000)
	input := utf16.Encode([]rune(strings.Repeat("a", 26000)))
	start := time.Now()
	_, err = re.ExecErr(input, 0)
	d := time.Since(start)
	if err != ErrStepLimit {
		t.Fatalf("expected ErrStepLimit on long backref chain, got err=%v in %v", err, d)
	}
	if d > 500*time.Millisecond {
		t.Fatalf("backref step-limit enforcement took %v", d)
	}

	// Also verify /iu Unicode case-insensitive backref charges steps on mismatch.
	patIU := utf16.Encode([]rune(`^([a-z]{200})` + strings.Repeat(`(?:\1|x)?`, 30)))
	reIU, err := Compile(patIU, Flags{IgnoreCase: true, Unicode: true})
	if err != nil {
		t.Fatalf("Compile /iu: %v", err)
	}
	reIU.SetStepLimit(3_000)
	inputIU := utf16.Encode([]rune(strings.Repeat("a", 200) + strings.Repeat("A", 199) + "b"))
	if _, err := reIU.ExecErr(inputIU, 0); err != ErrStepLimit {
		t.Fatalf("expected ErrStepLimit on /iu backref mismatches, got err=%v", err)
	}
}
