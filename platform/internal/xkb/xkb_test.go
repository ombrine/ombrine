package xkb

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/keysym"
	"browser/platform/internal/ptypes"
)

// XKB keycodes (evdev + 8) used below.
const (
	kcEsc  = 9
	kcAE01 = 10
	kcAE02 = 11
	kcAD01 = 24 // q
	kcAD03 = 26 // e
	kcAD06 = 29 // y (us) / z (de)
	kcLCTL = 37
	kcAC01 = 38 // a
	kcAC10 = 47 // ; (us) / ö (de)
	kcAC11 = 48
	kcLFSH = 50
	kcLALT = 64
	kcCAPS = 66
	kcNMLK = 77
	kcKP7  = 79
	kcLVL3 = 92
	kcRALT = 108
)

const (
	mShift = 1 << 0
	mLock  = 1 << 1
	mCtrl  = 1 << 2
	mMod1  = 1 << 3
	mMod2  = 1 << 4
	mMod4  = 1 << 6
	mMod5  = 1 << 7
)

func load(t testing.TB, name string) *Keymap {
	t.Helper()
	src, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	km, err := Parse(src)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return km
}

func sym(t testing.TB, name string) uint32 {
	t.Helper()
	ks, ok := keysym.FromName(name)
	if !ok {
		t.Fatalf("unknown keysym %q", name)
	}
	return ks
}

type symCase struct {
	kc   uint32
	mods uint32
	grp  uint32
	want string
}

func checkSyms(t *testing.T, km *Keymap, cases []symCase) {
	t.Helper()
	for _, c := range cases {
		want := uint32(0)
		if c.want != "" {
			want = sym(t, c.want)
		}
		if got := km.KeySym(c.kc, c.mods, c.grp); got != want {
			t.Errorf("KeySym(%d, %#x, %d) = %#x (%s), want %s", c.kc, c.mods, c.grp, got, keysym.Name(got), c.want)
		}
	}
}

func TestUS(t *testing.T) {
	km := load(t, "us.xkb")
	checkSyms(t, km, []symCase{
		{kcAC01, 0, 0, "a"},
		{kcAC01, mShift, 0, "A"},
		{kcAC01, mLock, 0, "A"},
		{kcAC01, mShift | mLock, 0, "a"},
		{kcAC01, mCtrl, 0, "a"},
		{kcAC01, mMod1, 0, "a"},
		{kcAE01, 0, 0, "1"},
		{kcAE01, mShift, 0, "exclam"},
		{kcAE01, mLock, 0, "1"},
		{kcAE02, mShift, 0, "at"},
		{kcAC10, 0, 0, "semicolon"},
		{kcAC10, mShift, 0, "colon"},
		{kcEsc, mShift, 0, "Escape"},
		{kcKP7, 0, 0, "KP_Home"},
		{kcKP7, mMod2, 0, "KP_7"},
		{kcKP7, mMod2 | mShift, 0, "KP_Home"},
		{kcKP7, mShift, 0, "KP_Home"}, // modern KEYPAD type has no Shift level
		{kcLFSH, 0, 0, "Shift_L"},
		{kcCAPS, 0, 0, "Caps_Lock"},
		{kcLVL3, 0, 0, "ISO_Level3_Shift"},
		{kcAC01, 0, 1, "a"}, // only one group: wraps
		{5000, 0, 0, ""},
	})
	// Virtual modifier bits: NumLock is the first declared vmod (bit 8).
	if i := km.ModIndex("NumLock"); i != 8 {
		t.Fatalf("ModIndex(NumLock) = %d", i)
	}
	if km.ModMask("NumLock") != mMod2 || km.ModMask("Alt") != mMod1 || km.ModMask("LevelThree") != mMod5 ||
		km.ModMask("Super") != mMod4 || km.ModMask("Shift") != mShift || km.ModMask("bogus") != 0 {
		t.Errorf("ModMask: num %#x alt %#x l3 %#x super %#x", km.ModMask("NumLock"), km.ModMask("Alt"),
			km.ModMask("LevelThree"), km.ModMask("Super"))
	}
	checkSyms(t, km, []symCase{{kcKP7, 1 << 8, 0, "KP_7"}})

	m := km.Mods(mShift | mCtrl | mMod1 | mMod2 | mLock)
	want := ptypes.ModShift | ptypes.ModCtrl | ptypes.ModAlt | ptypes.ModNumLock | ptypes.ModCapsLock
	if m != want {
		t.Errorf("Mods = %v, want %v", m, want)
	}
	if m := km.Mods(mMod4 | mMod5); m != ptypes.ModMeta|ptypes.ModAltGraph {
		t.Errorf("Mods(Mod4|Mod5) = %v", m)
	}
	if m := km.Mods(1 << uint(km.ModIndex("Alt"))); m != ptypes.ModAlt {
		t.Errorf("Mods(vmod Alt) = %v", m)
	}

	if !km.Repeats(kcAC01) || km.Repeats(kcLFSH) || km.Repeats(kcCAPS) || km.Repeats(kcLCTL) || km.Repeats(5000) {
		t.Error("Repeats")
	}
	kc, mods, ok := km.KeycodeFor(sym(t, "A"))
	if !ok || kc != kcAC01 || km.KeySym(kc, mods, 0) != 'A' {
		t.Errorf("KeycodeFor(A) = %d %#x %v", kc, mods, ok)
	}
	if kc, _, ok := km.KeycodeFor(sym(t, "Escape")); !ok || kc != kcEsc {
		t.Errorf("KeycodeFor(Escape) = %d", kc)
	}
}

func TestDE(t *testing.T) {
	km := load(t, "de.xkb")
	l3 := uint32(1) << uint(km.ModIndex("LevelThree"))
	checkSyms(t, km, []symCase{
		{kcAD06, 0, 0, "z"},
		{kcAD01, mMod5, 0, "at"},
		{kcAD01, l3, 0, "at"}, // vmod bit instead of the real one
		{kcAD01, mMod5 | mShift, 0, "Greek_OMEGA"},
		{kcAD03, mMod5, 0, "EuroSign"},
		{kcAE02, 0, 0, "2"},
		{kcAE02, mShift, 0, "quotedbl"},
		{kcAE02, mMod5, 0, "twosuperior"},
		{kcAC10, 0, 0, "odiaeresis"},
		{kcAC10, mLock, 0, "Odiaeresis"},
		{kcAC10, mMod5, 0, "dead_doubleacute"},
		{kcRALT, 0, 0, "ISO_Level3_Shift"},
	})
	if km.Mods(mMod5)&ptypes.ModAltGraph == 0 || km.Mods(l3)&ptypes.ModAltGraph == 0 {
		t.Error("AltGraph")
	}
}

func TestIntlAndGroups(t *testing.T) {
	km := load(t, "intl.xkb")
	checkSyms(t, km, []symCase{
		{kcAC01, mMod5, 0, "aacute"},
		{kcAC01, mMod5 | mShift, 0, "Aacute"},
		{kcAC11, 0, 0, "dead_acute"},
		{kcAC11, mMod5, 0, "apostrophe"},
	})
	km = load(t, "usru.xkb")
	checkSyms(t, km, []symCase{
		{kcAC01, 0, 0, "a"},
		{kcAC01, 0, 1, "Cyrillic_ef"},
		{kcAC01, mShift, 1, "Cyrillic_EF"},
		{kcAC01, mLock, 1, "Cyrillic_EF"},
		{kcAC01, 0, 2, "a"}, // wraps
		{kcEsc, 0, 1, "Escape"},
	})
}

// xkbcommon-style keymap: implicit types, no compat interpretations,
// vmods resolved from the keysym defaults, multi-keysym levels, actions.
const commonStyle = `xkb_keymap {
xkb_keycodes "(unnamed)" {
	minimum = 8;
	maximum = 255;
	<ESC> = 9; <AE01> = 10; <AC01> = 38; <LFSH> = 50; <CAPS> = 66;
	<NMLK> = 77; <KP7> = 79; <RALT> = 108; <LALT> = 64; <AD01> = 24;
	<AC11> = 48; <LWIN> = 133;
	indicator 1 = "Caps Lock";
	alias <AC12> = <AC01>;
};
xkb_types "(unnamed)" {
	virtual_modifiers NumLock,Alt,LevelThree,Super;
	type "ONE_LEVEL" { modifiers= none; level_name[1]= "Any"; };
	type "TWO_LEVEL" { modifiers= Shift; map[Shift]= 2; level_name[1]= "Base"; level_name[2]= "Shift"; };
	type "ALPHABETIC" { modifiers= Shift+Lock; map[Shift]= 2; map[Lock]= 2; };
	type "KEYPAD" { modifiers= Shift+NumLock; map[Shift]= 2; map[NumLock]= 2; };
};
xkb_compatibility "(unnamed)" {
	virtual_modifiers NumLock,Alt,LevelThree,Super;
	interpret.useModMapMods= AnyLevel;
	indicator "Caps Lock" { whichModState= Locked; modifiers= Lock; };
};
xkb_symbols "(unnamed)" {
	name[1]= "English (US)";
	key <ESC> { [ Escape ] };
	key <AE01> { repeat= No, [ 1, exclam ] };
	key <AC12> { [ a, A ], [ Cyrillic_ef, Cyrillic_EF ] };
	key <AD01> { symbols[1]= [ q, Q, at, Greek_OMEGA ], actions[1]= [ NoAction(), NoAction(), SetMods(modifiers=Shift+Mod1), NoAction() ] };
	key <AC11> { [ { apostrophe, U2019 }, quotedbl ] };
	key <LFSH> { [ Shift_L ] };
	key <CAPS> { [ Caps_Lock ] };
	key <NMLK> { [ Num_Lock ] };
	key <KP7> { [ KP_Home, KP_7 ] };
	key <RALT> { type= "ONE_LEVEL", [ ISO_Level3_Shift ] };
	key <LALT> { [ Alt_L, Meta_L ] };
	key <LWIN> { [ Super_L ] };
	modifier_map Shift { <LFSH> };
	modifier_map Lock { Caps_Lock };
	modifier_map Mod1 { <LALT> };
	modifier_map Mod2 { <NMLK> };
	modifier_map Mod4 { <LWIN> };
	modifier_map Mod5 { <RALT> };
};
};
`

func TestCommonStyle(t *testing.T) {
	km, err := Parse([]byte(commonStyle + "\x00\x00"))
	if err != nil {
		t.Fatal(err)
	}
	checkSyms(t, km, []symCase{
		{kcAC01, 0, 0, "a"},
		{kcAC01, mLock, 0, "A"},
		{kcAC01, mShift, 1, "Cyrillic_EF"},
		{kcAE01, mShift, 0, "exclam"},
		{kcAD01, 0, 0, "q"},
		{kcAD01, mShift, 0, "Q"},
		{kcAD01, mMod5, 0, "at"}, // builtin FOUR_LEVEL_SEMIALPHABETIC, LevelThree=Mod5 via default
		{kcAD01, mMod5 | mShift, 0, "Greek_OMEGA"},
		{kcAD01, mLock | mMod5, 0, "at"},
		{kcAC11, 0, 0, "apostrophe"},
		{kcAC11, mShift, 0, "quotedbl"},
		{kcKP7, mMod2, 0, "KP_7"},
		{kcKP7, 1 << 8, 0, "KP_7"},
		{kcKP7, 0, 0, "KP_Home"},
	})
	if km.ModMask("LevelThree") != mMod5 || km.ModMask("NumLock") != mMod2 || km.ModMask("Super") != mMod4 {
		t.Errorf("vmod defaults: l3 %#x num %#x super %#x", km.ModMask("LevelThree"), km.ModMask("NumLock"), km.ModMask("Super"))
	}
	if km.Repeats(kcAE01) || !km.Repeats(kcAC01) || km.Repeats(kcCAPS) {
		t.Error("Repeats")
	}
}

// Unmapped virtual modifiers (xkbcommon >= 1.8 may send them with their
// own bits) still select levels.
func TestPureVirtualModifier(t *testing.T) {
	src := `xkb_keymap {
	xkb_keycodes { <AD01> = 24; };
	xkb_types { virtual_modifiers Foo;
		type "FOO_LEVEL" { modifiers= Shift+Foo; map[Shift]= Level2; map[Foo]= Level3; }; };
	xkb_symbols { key <AD01> { type= "FOO_LEVEL", [ q, Q, at ] }; };
	};`
	km, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	foo := uint32(1) << uint(km.ModIndex("Foo"))
	if km.ModIndex("Foo") != 8 || km.ModMask("Foo") != foo {
		t.Fatalf("Foo index %d mask %#x", km.ModIndex("Foo"), km.ModMask("Foo"))
	}
	if km.KeySym(24, foo, 0) != '@' || km.KeySym(24, mShift, 0) != 'Q' || km.KeySym(24, mMod5, 0) != 'q' {
		t.Error("pure virtual modifier levels")
	}
}

func TestBadKeymaps(t *testing.T) {
	for _, src := range []string{
		"",
		"xkb_keymap {",
		"xkb_keymap { xkb_symbols { key <A> { [ a ] }; }; };", // no keycodes
		"xkb_keymap { xkb_keycodes { <A> = 9; }; xkb_symbols { key <A> { [ a ",
		strings.Repeat("{", 100),
		strings.Repeat("xkb_keymap {", 100),
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("Parse(%.40q) succeeded", src)
		}
	}
	if _, err := Parse(make([]byte, MaxKeymapBytes+1)); err == nil {
		t.Error("oversized keymap accepted")
	}
}

func TestPathological(t *testing.T) {
	big := func(unit string) []byte {
		return bytes.Repeat([]byte(unit), (MaxKeymapBytes-200)/len(unit))
	}
	var many strings.Builder
	many.WriteString("xkb_keymap { xkb_keycodes {")
	for i := 0; i < 70000; i++ {
		many.WriteString("<K")
		many.WriteString(strings.Repeat("x", i%5))
		many.WriteString("> = 999999999999999999999; <A")
		many.WriteString(string(rune('a' + i%26)))
		many.WriteString("> = 9;")
	}
	many.WriteString("}; xkb_symbols {")
	for i := 0; i < 20000; i++ {
		many.WriteString("key <Aa> { [ a, b, c, d, e, f, g, h, i, j, k, l, m, n, o, p, q ], [x], [y], [z], [w], [v] };")
	}
	many.WriteString("}; };")
	// Worst case for vmod derivation: many keys full of one keysym, all in
	// the modifier map, and many never-matching interpretations for it.
	var interps strings.Builder
	interps.WriteString("xkb_keymap { xkb_compat { virtual_modifiers X; ")
	for i := 0; i < 1100; i++ {
		interps.WriteString("interpret a+Exactly(Mod3) { virtualModifier= X; }; interpret Any+Exactly(Mod3) { virtualModifier= X; }; ")
	}
	interps.WriteString("}; xkb_keycodes { ")
	for i := 0; i < 4096; i++ {
		fmt.Fprintf(&interps, "<K%d> = %d; ", i, i+8)
	}
	interps.WriteString("}; xkb_symbols { ")
	grp := "[" + strings.TrimSuffix(strings.Repeat("a,", 64), ",") + "]"
	for i := 0; i < 4096; i++ {
		fmt.Fprintf(&interps, "key <K%d> { %s, %s, %s, %s }; modifier_map Mod1 { <K%d> }; ", i, grp, grp, grp, grp, i)
	}
	interps.WriteString("}; };")
	inputs := [][]byte{
		[]byte(interps.String()),
		big("{"),
		big("["),
		big("<"),
		big("\""),
		big("key "),
		big("xkb_keymap { "),
		append([]byte("xkb_symbols { key <A> { "), big("[ a, ")...),
		append([]byte("xkb_symbols { key <A> { [ "), big("Zzunknown_Keysym, ")...),
		append([]byte("xkb_compat { "), big("interpret Unknown_Sym+AnyOf(all) { virtualModifier= X; }; ")...),
		append([]byte("xkb_types { type \"T\" { "), big("map[Shift]=Level2;")...),
		append([]byte("xkb_types { "), big("virtual_modifiers A,B,C,D,E,F,G,H,I,J,K,L,M,N,O,P,Q,R,S,T,U,V,W,X,Y,Z,AA,BB;")...),
		append([]byte("xkb_symbols { "), big("modifier_map Mod1 { a, b, <A> }; ")...),
		[]byte(many.String()),
		[]byte("xkb_keycodes { <A> = 99999999999999999999999999999999999; <B> = 0x1ffff; };"),
	}
	for i, in := range inputs {
		start := time.Now()
		km, _ := Parse(in)
		if d := time.Since(start); testing.Verbose() && d > 100*time.Millisecond {
			t.Logf("input %d: %v", i, d)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("input %d took %v", i, d)
		}
		if km != nil {
			km.KeySym(9, 0xffffffff, 0xffffffff)
			km.Mods(0xffffffff)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, name := range []string{"us.xkb", "de.xkb", "usru.xkb", "intl.xkb"} {
		src, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(src)
		f.Add(src[:len(src)/3])
		f.Add(src[len(src)/2:])
	}
	f.Add([]byte(commonStyle))
	f.Add([]byte(commonStyle[:len(commonStyle)/2]))
	f.Fuzz(func(t *testing.T, src []byte) {
		fuzzcheck.Run(t, func() {
			km, err := Parse(src)
			if err != nil {
				return
			}
			for _, kc := range km.Keycodes() {
				for _, m := range []uint32{0, 1, 2, 0x80, 0xffffffff} {
					km.KeySym(kc, m, 0)
					km.KeySym(kc, m, 3)
				}
				km.Repeats(kc)
			}
			km.Mods(0xffffffff)
			km.KeycodeFor('a')
		}, src)
	})
}

func TestExplicitVmodsAndIndexedTypes(t *testing.T) {
	src := `xkb_keymap {
	xkb_keycodes "k" { <AD01> = 24; <KP7> = 79; };
	xkb_types "t" {
		virtual_modifiers NumLock=Mod2,LevelThree=0x80;
		type "FOUR_LEVEL" { modifiers= Shift+LevelThree; map[Shift]= 2; map[LevelThree]= 3; map[Shift+LevelThree]= 4; };
	};
	xkb_symbols "s" {
		key <AD01> { type[1]= "FOUR_LEVEL", symbols[1]= [ q, Q, at, Greek_OMEGA ] };
		replace key <KP7> { [ KP_Home, KP_7 ] };
	};
	};`
	km, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if km.ModMask("NumLock") != mMod2 || km.ModMask("LevelThree") != mMod5 {
		t.Fatalf("explicit vmods: %#x %#x", km.ModMask("NumLock"), km.ModMask("LevelThree"))
	}
	checkSyms(t, km, []symCase{
		{kcAD01, mMod5, 0, "at"},
		{kcAD01, mLock, 0, "Q"}, // FOUR_LEVEL does not consume Lock: capitalized
		{kcAD01, mShift | mMod5, 0, "Greek_OMEGA"},
		{kcKP7, mMod2, 0, "KP_7"},
	})
}
