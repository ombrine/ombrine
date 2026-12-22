package compose

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/keysym"
	"browser/platform/internal/ptypes"
)

func ks(name string) uint32 {
	k, ok := keysym.FromName(name)
	if !ok {
		panic(name)
	}
	return k
}

func TestSystemCompose(t *testing.T) {
	data, err := os.ReadFile("/usr/share/X11/locale/en_US.UTF-8/Compose")
	if err != nil {
		t.Skip("no system Compose file")
	}
	start := time.Now()
	tb, err := Parse(data, &Options{Locale: "en_US.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d sequences in %v", tb.Len(), time.Since(start))
	if tb.Len() < 1000 {
		t.Fatalf("only %d sequences", tb.Len())
	}
	for _, tc := range []struct {
		seq  []string
		want string
	}{
		{[]string{"dead_acute", "e"}, "é"},
		{[]string{"Multi_key", "a", "e"}, "æ"},
		{[]string{"Multi_key", "o", "c"}, "©"},
		{[]string{"dead_diaeresis", "space"}, "\""},
		{[]string{"dead_tilde", "n"}, "ñ"},
	} {
		var seq []uint32
		for _, n := range tc.seq {
			seq = append(seq, ks(n))
		}
		if got, ok := tb.Lookup(seq...); !ok || got != tc.want {
			t.Errorf("%v = %q,%v want %q", tc.seq, got, ok, tc.want)
		}
	}
	// Load resolves the same table through compose.dir.
	lt, err := Load(&Options{Locale: "en_US.UTF-8", Home: "/nonexistent-home"})
	if err != nil || lt.Len() != tb.Len() {
		t.Fatalf("Load: %v %d", err, lt.Len())
	}
	lt, err = Load(&Options{Locale: "en_US.utf8", Home: "/nonexistent-home"})
	if err != nil || lt.Len() != tb.Len() {
		t.Fatalf("Load utf8 alias: %v", err)
	}
}

func TestParseSyntax(t *testing.T) {
	src := `# comment
<Multi_key> <a> <e> : "æ" ae # AE
<dead_acute> <e> : "é"
<dead_acute> <x> : "\x41\102\"\\\n"
<Multi_key> <bogus_keysym> <a> : "no"
<Multi_key> <U20AC> : "€"
<Multi_key> <0x61> <b> : "ab"
!Ctrl ~Shift <Multi_key> <q> : "q!"
<Multi_key> <c> : cent
<Multi_key> <d>  "missing colon"
<Multi_key> <s> : "short"
<Multi_key> <s> <s> : "longer"
<Multi_key> <t> <t> : "long"
<Multi_key> <t> : "prefix ignored"
<dead_acute> <e> : "E2"
`
	tb, err := Parse([]byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string, ok bool, seq ...string) {
		t.Helper()
		var s []uint32
		for _, n := range seq {
			s = append(s, ks(n))
		}
		got, gok := tb.Lookup(s...)
		if gok != ok || got != want {
			t.Errorf("%v = %q,%v want %q,%v", seq, got, gok, want, ok)
		}
	}
	check("æ", true, "Multi_key", "a", "e")
	check("E2", true, "dead_acute", "e")
	check("AB\"\\\n", true, "dead_acute", "x")
	check("€", true, "Multi_key", "EuroSign")
	check("ab", true, "Multi_key", "a", "b")
	check("q!", true, "Multi_key", "q")
	check("¢", true, "Multi_key", "c")
	check("", false, "Multi_key", "d")
	check("", false, "Multi_key", "s")
	check("longer", true, "Multi_key", "s", "s")
	check("long", true, "Multi_key", "t", "t")
	check("", false, "Multi_key", "t")
}

func TestIncludes(t *testing.T) {
	files := map[string]string{
		"/home/u/.XCompose":                "include \"%L\"\ninclude \"%H/extra\"\n<Multi_key> <z> : \"Z!\"\n",
		"/home/u/extra":                    "<Multi_key> <y> : \"Y!\"\ninclude \"%H/extra\"\ninclude \"%H/loop1\"\n",
		"/home/u/loop1":                    "include \"%H/loop2\"\n<Multi_key> <1> : \"one\"\n",
		"/home/u/loop2":                    "include \"%H/loop1\"\ninclude \"%H/deep1\"\n",
		"/home/u/deep1":                    "include \"%H/deep2\"\n<Multi_key> <2> : \"two\"\n",
		"/home/u/deep2":                    "include \"%H/deep3\"\n<Multi_key> <3> : \"three\"\n",
		"/home/u/deep3":                    "<Multi_key> <4> : \"four\"\n",
		SystemDir + "/compose.dir":         "xx_XX.UTF-8/Compose:\txx_XX.UTF-8\n",
		SystemDir + "/locale.alias":        "xx_XX:\txx_XX.UTF-8\n",
		SystemDir + "/xx_XX.UTF-8/Compose": "<dead_acute> <a> : \"á\"\ninclude \"%S/xx_XX.UTF-8/Compose\"\n",
	}
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("nope")
	}
	tb, err := Load(&Options{Locale: "xx_XX", Home: "/home/u", ReadFile: read})
	if err != nil {
		t.Fatal(err)
	}
	for seq, want := range map[[2]string]string{
		{"dead_acute", "a"}: "á", {"Multi_key", "z"}: "Z!", {"Multi_key", "y"}: "Y!",
		{"Multi_key", "1"}: "one", {"Multi_key", "2"}: "two",
	} {
		if got, ok := tb.Lookup(ks(seq[0]), ks(seq[1])); !ok || got != want {
			t.Errorf("%v = %q want %q", seq, got, want)
		}
	}
	// deep3 is beyond MaxIncludeDepth (.XCompose -> extra -> loop1 -> loop2 -> deep1 -> deep2 -> deep3).
	if _, ok := tb.Lookup(ks("Multi_key"), ks("4")); ok {
		t.Error("include depth not bounded")
	}
}

func TestKeyDown(t *testing.T) {
	tb, _ := Parse([]byte("<dead_acute> <e> : \"é\"\n<Multi_key> <a> <e> : \"æ\"\n<Multi_key> <l> <l> : \"two\"\n"), nil)
	s := NewState(tb)
	type step struct {
		ks        string
		mods      ptypes.Mods
		key, text string
	}
	run := func(steps ...step) {
		t.Helper()
		for i, st := range steps {
			k, tx := s.KeyDown(ks(st.ks), st.mods)
			if k != st.key || tx != st.text {
				t.Errorf("step %d %s: got %q,%q want %q,%q", i, st.ks, k, tx, st.key, st.text)
			}
		}
	}
	run(step{"a", 0, "a", "a"}, step{"dead_acute", 0, "Dead", ""}, step{"Shift_L", ptypes.ModShift, "Shift", ""},
		step{"e", 0, "é", "é"}, step{"e", 0, "e", "e"})
	run(step{"Multi_key", 0, "Compose", ""}, step{"a", 0, "a", ""}, step{"e", 0, "æ", "æ"})
	run(step{"Multi_key", 0, "Compose", ""}, step{"q", 0, "q", ""}, step{"q", 0, "q", "q"})
	run(step{"Multi_key", 0, "Compose", ""}, step{"l", 0, "l", ""}, step{"l", 0, "l", "two"})
	run(step{"a", ptypes.ModCtrl, "a", ""}, step{"dead_acute", ptypes.ModCtrl, "Dead", ""}, step{"e", 0, "e", "e"})
	run(step{"Return", 0, "Enter", ""})
	var nilState *State
	if k, tx := nilState.KeyDown(ks("dead_acute"), 0); k != "Dead" || tx != "" {
		t.Error("nil state dead key")
	}
	if k, tx := nilState.KeyDown(ks("b"), ptypes.ModShift); k != "b" || tx != "b" {
		t.Error("nil state")
	}
	s.KeyDown(ks("dead_acute"), 0)
	if !s.Composing() {
		t.Fatal("not composing")
	}
	s.Reset()
	if s.Composing() {
		t.Fatal("reset")
	}
}

func TestPathological(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 50000; i++ {
		sb.WriteString("<Multi_key> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> <a> : \"x\"\n")
	}
	sb.WriteString(strings.Repeat("<", 100000) + "\n")
	sb.WriteString("\"" + strings.Repeat("\\", 3000) + "\n")
	start := time.Now()
	if _, err := Parse([]byte(sb.String()), nil); err != nil && !errors.Is(err, errTooLarge) {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("slow: %v", d)
	}
	if _, err := Parse(make([]byte, MaxFileBytes+1), nil); err == nil {
		t.Fatal("oversized accepted")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("<Multi_key> <a> <e> : \"æ\" ae\n"))
	f.Add([]byte("include \"%H/x\"\n<dead_acute> <e> : \"\\351\\x41\" eacute\n"))
	f.Add([]byte("!Ctrl <a> <b> : \"c\"\n<a> : \"\n<a> <b> : U20AC\n%%%"))
	f.Add([]byte("include \"%L\"\n<dead_grave> <space> : \"`\" grave\n<dead_grave> <dead_grave> : \"`\"\n"))
	f.Add([]byte("<Multi_key> <a> : \"\\x\"\n<Multi_key> <a> <b> : \"ab\"\n<U1F600> : \"\\777\"\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			read := func(p string) ([]byte, error) { return data, nil }
			tb, err := Parse(data, &Options{Home: "/h", Locale: "C", ReadFile: read})
			if err != nil {
				return
			}
			s := NewState(tb)
			for _, b := range data {
				s.KeyDown(uint32(b), 0)
			}
			// Real keysyms too (Multi_key, dead keys, letters).
			for i := 0; i+1 < len(data) && i < 256; i += 2 {
				s.KeyDown(0xfe00|uint32(data[i]), 0)
				s.KeyDown(uint32(data[i+1]), 0)
				s.KeyDown(0xff20, 0)
			}
		}, data)
	})
}
