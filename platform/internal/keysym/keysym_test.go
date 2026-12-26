package keysym

import (
	"strconv"
	"testing"
)

func TestNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		ks   uint32
	}{
		{"a", 'a'}, {"A", 'A'}, {"Shift_L", ShiftL}, {"dead_acute", 0xfe51}, {"Multi_key", MultiKey},
		{"XF86AudioMute", 0x1008ff12}, {"EuroSign", 0x20ac}, {"U20AC", 0x10020ac}, {"U0041", 'A'},
		{"0x1234", 0x1234}, {"shift_l", ShiftL}, {"ISO_Level3_Shift", ISOLevel3Shift}, {"KP_Enter", 0xff8d},
	} {
		if ks, ok := FromName(tc.name); !ok || ks != tc.ks {
			t.Errorf("FromName(%q) = %#x %v, want %#x", tc.name, ks, ok, tc.ks)
		}
	}
	for _, bad := range []string{"", "nosuchkeysym", "Uzz", "U110000", "0x", "0xgg", string(make([]byte, 100))} {
		if _, ok := FromName(bad); ok {
			t.Errorf("FromName(%q) accepted", bad)
		}
	}
	if Name('a') != "a" || Name(MultiKey) != "Multi_key" || Name(0x1002603) != "U2603" || Name(0x7fffffff) != "" {
		t.Error("Name")
	}
}

func TestConversions(t *testing.T) {
	if ToRune(0xe9) != 'é' || ToRune(0x7e1) != 'α' || ToRune(0x100263a) != '☺' || ToRune(ShiftL) != -1 {
		t.Error("ToRune")
	}
	if FromRune('é') != 0xe9 || FromRune('α') != 0x7e1 || FromRune('☺') != 0x100263a {
		t.Error("FromRune")
	}
	if lo, up := Case('a'); lo != 'a' || up != 'A' {
		t.Error("Case a")
	}
	if lo, up := Case(0x7e1); lo != 0x7e1 || up != 0x7c1 {
		t.Errorf("Case alpha %#x %#x", lo, up)
	}
	if !IsModifier(ShiftL) || !IsModifier(ISOLevel3Shift) || IsModifier('a') || !IsDead(0xfe51) {
		t.Error("classes")
	}
	if k, p := Key(0xfe51); k != "Dead" || p {
		t.Error("Key dead")
	}
	if k, p := Key('x'); k != "x" || !p {
		t.Error("Key x")
	}
	if EvdevCode(30) != "KeyA" || EvdevCode(-1) != "" {
		t.Error("EvdevCode")
	}
}

func TestFunctionKeysF13ToF24(t *testing.T) {
	for n := 13; n <= 24; n++ {
		want := "F" + strconv.Itoa(n)
		ks := uint32(0xffbe + n - 1)
		if got, ok := FromName(want); !ok || got != ks {
			t.Errorf("FromName(%q) = %#x %v, want %#x", want, got, ok, ks)
		}
		if got := Name(ks); got != want {
			t.Errorf("Name(%#x) = %q, want %q", ks, got, want)
		}
		if got, printable := Key(ks); got != want || printable {
			t.Errorf("Key(%#x) = %q, %v, want %q, false", ks, got, printable, want)
		}
		evdev := 183 + (n - 13) // KEY_F13..KEY_F24
		if got := EvdevCode(evdev); got != want {
			t.Errorf("EvdevCode(%d) = %q, want %q", evdev, got, want)
		}
	}
}
