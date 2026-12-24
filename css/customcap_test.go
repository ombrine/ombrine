package css

import (
	"strings"
	"testing"
	"time"
)

// designTokenSheet is shaped like a large design system's theme CSS
// (invented names): :root holds n colour tokens as "-hsl" triplets plus
// hsl() wrappers, two theme classes each define n/2 semantic tokens, and
// an @supports block redefines them with color-mix(). The root element
// carries both theme classes, so it declares about 3n custom properties.
func designTokenSheet(n int) string {
	var b strings.Builder
	b.WriteString(":root{--sat:1;")
	for i := 0; i < n; i++ {
		s := itoa(i)
		b.WriteString("--tone-" + s + "-hsl:" + itoa(i%360) + " calc(var(--sat, 1)*50%) 40%;")
		b.WriteString("--tone-" + s + ":hsl(var(--tone-" + s + "-hsl)/1);")
	}
	b.WriteString("}\n")
	for _, th := range []string{"alpha", "beta"} {
		b.WriteString(".theme-" + th + "{")
		for i := 0; i < n/2; i++ {
			b.WriteString("--" + th + "-role-" + itoa(i) + ":var(--tone-" + itoa(i) + ");")
		}
		b.WriteString("}\n@supports (color:color-mix(in lch,red,blue)){.theme-" + th + "{")
		for i := 0; i < n/2; i++ {
			b.WriteString("--" + th + "-role-" + itoa(i) + ":color-mix(in oklab,var(--tone-" + itoa(i) +
				") 100%,var(--tint,#000) var(--tint-amount,0%));")
		}
		b.WriteString("}}\n")
	}
	last := itoa(n/2 - 1)
	b.WriteString("html{color:var(--beta-role-" + last + ");font-family:var(--font-main)}" +
		":root{--font-main:\"Invented Sans\",sans-serif}" +
		"body{background-color:var(--alpha-role-0)}\n")
	return b.String()
}

// TestCustomPropsDesignTokens: thousands of custom properties on the root
// element (more than the old cap of 4096, which dropped a random set on
// every run: theme colours and the font variable went missing at random).
func TestCustomPropsDesignTokens(t *testing.T) {
	const n = 2000 // 2n on :root + n from the themes = 6001 names
	sheet := ParseStylesheet(designTokenSheet(n), "", OriginAuthor)
	body := E("body", "")
	root := E("html", "class=theme-alpha.theme-beta", body)
	for run := 0; run < 3; run++ {
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{sheet})
		warned := ""
		eng.Warn = func(msg string) { warned = msg }
		hcs := eng.Compute(root, nil, nil, PseudoNone)
		bcs := eng.Compute(body, nil, hcs, PseudoNone)
		if got := hcs.Custom.Len(); got != 3*n+2 {
			t.Fatalf("run %d: %d custom properties on the root, want %d", run, got, 3*n+2)
		}
		for i := 0; i < n; i++ {
			s := itoa(i)
			if hcs.GetPropertyValue("--tone-"+s) == "" {
				t.Fatalf("run %d: --tone-%s missing", run, s)
			}
			if i < n/2 && (hcs.GetPropertyValue("--alpha-role-"+s) == "" || hcs.GetPropertyValue("--beta-role-"+s) == "") {
				t.Fatalf("run %d: role %s missing", run, s)
			}
		}
		if v := hcs.GetPropertyValue("--beta-role-0"); !strings.HasPrefix(v, "color-mix(in oklab,hsl(0 calc(1*50%) 40%/1) 100%") {
			t.Errorf("--beta-role-0 = %q", v)
		}
		if v := hcs.GetPropertyValue("font-family"); !strings.Contains(v, "Invented Sans") {
			t.Errorf("font-family = %q", v)
		}
		if v := bcs.GetPropertyValue("background-color"); v == "rgba(0, 0, 0, 0)" || v == "" {
			t.Errorf("body background-color = %q", v)
		}
		if hcs.GetPropertyValue("color") == bcs.GetPropertyValue("background-color") {
			t.Errorf("color and background resolved to the same value %q", hcs.GetPropertyValue("color"))
		}
		if warned != "" {
			t.Errorf("unexpected limit warning: %s", warned)
		}
		// children share the root's set: no per-element copy
		if bcs.Custom != hcs.Custom {
			t.Errorf("body does not share the root's custom property set")
		}
	}
}

// customFlood is a :root rule with n custom properties --pN: N.
func customFlood(n int) string {
	var b strings.Builder
	b.Grow(n * 14)
	b.WriteString(":root{")
	for i := 0; i < n; i++ {
		b.WriteString("--p" + itoa(i) + ":" + itoa(i) + ";")
	}
	b.WriteString("}")
	return b.String()
}

// TestCustomPropsCapDeterministic: past maxCustomProps the last declared
// properties are dropped, the same ones on every run, with one warning.
func TestCustomPropsCapDeterministic(t *testing.T) {
	n := maxCustomProps + 500
	sheet := ParseStylesheet(customFlood(n), "", OriginAuthor)
	for run := 0; run < 2; run++ {
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{sheet})
		warns := 0
		eng.Warn = func(string) { warns++ }
		root := E("html", "", E("body", ""))
		cs := eng.Compute(root, nil, nil, PseudoNone)
		if got := cs.Custom.Len(); got != maxCustomProps {
			t.Fatalf("run %d: %d custom properties, want %d", run, got, maxCustomProps)
		}
		if cs.GetPropertyValue("--p0") != "0" || cs.GetPropertyValue("--p"+itoa(maxCustomProps-1)) == "" {
			t.Errorf("run %d: an early property was dropped", run)
		}
		if cs.GetPropertyValue("--p"+itoa(maxCustomProps)) != "" || cs.GetPropertyValue("--p"+itoa(n-1)) != "" {
			t.Errorf("run %d: a property past the cap was kept", run)
		}
		eng.Compute(root.kids[0], nil, cs, PseudoNone)
		eng.Compute(root, nil, nil, PseudoNone)
		if warns != 1 {
			t.Errorf("run %d: %d warnings, want 1", run, warns)
		}
	}
}

// TestCustomPropsHostile: a million custom properties, a long var()
// chain, a doubling chain and a huge value finish quickly and stay
// bounded (invalid at computed-value time where a budget is exceeded).
func TestCustomPropsHostile(t *testing.T) {
	if testing.Short() {
		t.Skip("large inputs")
	}
	check := func(name, src string, verify func(cs *ComputedStyle)) {
		t.Helper()
		start := time.Now()
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{ParseStylesheet(src, "", OriginAuthor)})
		body := E("body", "")
		root := E("html", "", body)
		cs := eng.Compute(root, nil, nil, PseudoNone)
		bcs := eng.Compute(body, nil, cs, PseudoNone)
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("%s: %v", name, d)
		}
		verify(bcs)
	}
	check("1M properties", customFlood(1<<20), func(cs *ComputedStyle) {
		if cs.Custom.Len() != maxCustomProps {
			t.Errorf("1M properties: %d kept", cs.Custom.Len())
		}
	})
	var b strings.Builder
	b.WriteString(":root{--c0:1px;")
	for i := 1; i < 20000; i++ {
		b.WriteString("--c" + itoa(i) + ":var(--c" + itoa(i-1) + ");")
	}
	b.WriteString("--d0:x;")
	for i := 1; i < 64; i++ {
		b.WriteString("--d" + itoa(i) + ":var(--d" + itoa(i-1) + ") var(--d" + itoa(i-1) + ");")
	}
	b.WriteString("--huge:" + strings.Repeat("a ", 1<<21) + ";--huge2:var(--huge) var(--huge) var(--huge);}")
	check("chains", b.String(), func(cs *ComputedStyle) {
		if cs.GetPropertyValue("--c10") != "1px" {
			t.Errorf("--c10 = %q", cs.GetPropertyValue("--c10"))
		}
		if cs.GetPropertyValue("--c19999") != "" {
			t.Errorf("a 20000-long var() chain resolved")
		}
		if cs.GetPropertyValue("--d63") != "" {
			t.Errorf("a 2^63-token doubling chain resolved")
		}
		if cs.GetPropertyValue("--huge2") != "" {
			t.Errorf("a 12 MB substituted value resolved")
		}
	})
}
