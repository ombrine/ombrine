package dbus

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
)

func TestSignatureValidation(t *testing.T) {
	good := []string{"", "s", "a{sv}", "(ii)", "aai", "a(sa{sv})", "v", "ay", "(y(y(y)))", "a{oa{sa{sv}}}"}
	bad := []string{"a", "(", ")", "()", "a{vs}", "a{s}", "a{sss}", "{ss}", "z", "(s", "a{s(i}", strings.Repeat("a", 33) + "y", strings.Repeat("(", 33) + "y" + strings.Repeat(")", 33)}
	for _, s := range good {
		if !validSignature(s) {
			t.Errorf("validSignature(%q) = false", s)
		}
	}
	for _, s := range bad {
		if validSignature(s) {
			t.Errorf("validSignature(%q) = true", s)
		}
	}
	if validSignature(strings.Repeat("y", 256)) {
		t.Error("256-byte signature accepted")
	}
}

func TestNames(t *testing.T) {
	for _, p := range []string{"/", "/a", "/org/freedesktop/portal/desktop", "/a_b/C9"} {
		if !validObjectPath(p) {
			t.Errorf("path %q rejected", p)
		}
	}
	for _, p := range []string{"", "a", "/a/", "//", "/a//b", "/a-b", "/é"} {
		if validObjectPath(p) {
			t.Errorf("path %q accepted", p)
		}
	}
	for _, n := range []string{":1.42", "org.freedesktop.DBus", "org.a11y.Bus", "a.b-c"} {
		if !validBusName(n) {
			t.Errorf("bus name %q rejected", n)
		}
	}
	for _, n := range []string{"", "org", "org..x", "1org.x", "org.x!"} {
		if validBusName(n) {
			t.Errorf("bus name %q accepted", n)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	cases := []struct {
		sig  Signature
		in   []any
		want []any
	}{
		{"ybnqiuxtd", []any{byte(7), true, int16(-3), uint16(65000), int32(-70000), uint32(4e9), int64(-1 << 40), uint64(1 << 63), 1.5},
			[]any{byte(7), true, int16(-3), uint16(65000), int32(-70000), uint32(4e9), int64(-1 << 40), uint64(1 << 63), 1.5}},
		{"sog", []any{"héllo", ObjectPath("/a/b"), Signature("a{sv}")}, []any{"héllo", ObjectPath("/a/b"), Signature("a{sv}")}},
		{"ay", []any{[]byte{1, 2, 3}}, []any{[]byte{1, 2, 3}}},
		{"as", []any{[]string{"a", "bc"}}, []any{[]any{"a", "bc"}}},
		{"a{sv}", []any{map[string]Variant{"b": MakeVariant(uint32(2)), "a": MakeVariant("x")}},
			[]any{[]DictEntry{{"a", Variant{"s", "x"}}, {"b", Variant{"u", uint32(2)}}}}},
		{"(ia(sy))", []any{Struct{int32(1), []Struct{{"x", byte(2)}}}}, []any{Struct{int32(1), []any{Struct{"x", byte(2)}}}}},
		{"v", []any{Variant{"v", Variant{"i", int32(5)}}}, []any{Variant{"v", Variant{"i", int32(5)}}}},
		{"v", []any{uint32(9)}, []any{Variant{"u", uint32(9)}}},
		{"ai", []any{[]any{}}, []any{[]any{}}},
		{"ax", []any{[]int64{1, 2}}, []any{[]any{int64(1), int64(2)}}},
		{"a{ss}", []any{map[string]string{}}, []any{[]DictEntry{}}},
		{"yx", []any{byte(1), int64(2)}, []any{byte(1), int64(2)}}, // padding
	}
	for _, c := range cases {
		b, err := Marshal(c.sig, c.in...)
		if err != nil {
			t.Errorf("Marshal(%q): %v", c.sig, err)
			continue
		}
		got, err := Unmarshal(c.sig, b)
		if err != nil {
			t.Errorf("Unmarshal(%q): %v", c.sig, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %#v, want %#v", c.sig, got, c.want)
		}
	}
}

func TestMarshalErrors(t *testing.T) {
	bad := []struct {
		sig Signature
		in  []any
	}{
		{"s", []any{"a\x00b"}},
		{"s", []any{"\xff"}},
		{"o", []any{"not/a/path"}},
		{"y", []any{300}},
		{"u", []any{-1}},
		{"s", []any{1}},
		{"ss", []any{"a"}},
		{"g", []any{Signature("a")}},
		{"v", []any{Variant{"ss", "x"}}},
		{"q", []any{70000}},
	}
	for _, c := range bad {
		if _, err := Marshal(c.sig, c.in...); err == nil {
			t.Errorf("Marshal(%q, %#v) succeeded", c.sig, c.in)
		}
	}
}

func TestBigEndianDecode(t *testing.T) {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, 3)
	b = append(b, "abc\x00"...)
	b = binary.BigEndian.AppendUint32(b, 0xdeadbeef)
	got, err := unmarshal("su", b, binary.BigEndian)
	if err != nil || got[0] != "abc" || got[1] != uint32(0xdeadbeef) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestHostileBodies(t *testing.T) {
	le := binary.LittleEndian
	u32 := func(v uint32) []byte { return le.AppendUint32(nil, v) }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	cases := map[string]struct {
		sig  Signature
		body []byte
	}{
		"string length past end": {"s", cat(u32(1000), []byte("ab\x00"))},
		"string length huge":     {"s", u32(0xffffffff)},
		"string no NUL":          {"s", cat(u32(2), []byte("abc"))},
		"string bad utf8":        {"s", cat(u32(1), []byte{0xff, 0})},
		"string inner NUL":       {"s", cat(u32(2), []byte{'a', 0, 0})},
		"array huge":             {"ai", u32(0x7fffffff)},
		"array past end":         {"ai", cat(u32(8), u32(1))},
		"array element straddle": {"ai", cat(u32(6), u32(1), []byte{1, 2})},
		"bool 2":                 {"b", u32(2)},
		"bad path":               {"o", cat(u32(3), []byte("abc\x00"))},
		"bad variant sig":        {"v", []byte{2, 'a', 'z', 0}},
		"variant two types":      {"v", []byte{2, 's', 's', 0}},
		"sig no NUL":             {"g", []byte{1, 's', 's'}},
		"trailing":               {"y", []byte{1, 2}},
		"truncated int64":        {"x", []byte{1, 2, 3}},
		"empty":                  {"s", nil},
	}
	// deeply nested variants: v -> v -> v ... (each 'v' sig is 1 byte)
	var deep []byte
	for i := 0; i < 200; i++ {
		deep = append(deep, 1, 'v', 0)
	}
	deep = append(deep, 1, 'y', 0, 7)
	cases["nested variants"] = struct {
		sig  Signature
		body []byte
	}{"v", deep}
	for name, c := range cases {
		if v, err := Unmarshal(c.sig, c.body); err == nil {
			t.Errorf("%s: decoded %#v", name, v)
		}
	}
}

// TestManyValuesBounded checks that an array of many tiny values is
// refused instead of allocating a value per byte without limit.
func TestManyValuesBounded(t *testing.T) {
	n := maxValues + 10
	body := binary.LittleEndian.AppendUint32(nil, uint32(n*4))
	body = append(body, make([]byte, n*4)...)
	if _, err := Unmarshal("ab", body); err == nil {
		t.Fatal("decoded more than maxValues values")
	}
}

func TestMessageRoundTrip(t *testing.T) {
	m := &Message{Type: TypeMethodCall, Path: "/org/freedesktop/portal/desktop", Interface: "org.freedesktop.portal.Settings",
		Member: "ReadOne", Destination: "org.freedesktop.portal.Desktop", Signature: "ss", Body: []any{"org.freedesktop.appearance", "color-scheme"}}
	b, err := EncodeMessage(m, 7)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadMessage(bytes.NewReader(b), DefaultMaxMessageSize)
	if err != nil {
		t.Fatal(err)
	}
	m.Serial = 7
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("got %#v\nwant %#v", got, m)
	}
	// size limit
	if _, err := ReadMessage(bytes.NewReader(b), 32); err == nil {
		t.Fatal("size limit not applied")
	}
}

func TestMatchRule(t *testing.T) {
	r := MatchRule{Sender: "org.freedesktop.portal.Desktop", Interface: "org.freedesktop.portal.Settings", Member: "SettingChanged",
		Args: map[int]string{1: "it's", 0: "org.freedesktop.appearance"}}
	want := `type='signal',sender='org.freedesktop.portal.Desktop',interface='org.freedesktop.portal.Settings',member='SettingChanged',arg0='org.freedesktop.appearance',arg1='it'\''s'`
	if r.String() != want {
		t.Fatalf("rule %s\nwant %s", r.String(), want)
	}
	sig := &Message{Type: TypeSignal, Sender: ":1.5", Path: "/x", Interface: "org.freedesktop.portal.Settings", Member: "SettingChanged", Body: []any{"org.freedesktop.appearance", "it's", Variant{}}}
	if !r.Matches(sig) {
		t.Fatal("rule does not match")
	}
	sig.Body[1] = "other"
	if r.Matches(sig) {
		t.Fatal("arg1 not compared")
	}
	if (MatchRule{PathNamespace: "/a"}).Matches(&Message{Type: TypeSignal, Path: "/ab"}) {
		t.Fatal("path_namespace prefix matched a sibling")
	}
}

func FuzzReadMessage(f *testing.F) {
	m := &Message{Type: TypeSignal, Path: "/a", Interface: "a.b", Member: "C", Signature: "sa{sv}v", Body: []any{"x", map[string]Variant{"k": MakeVariant(int32(1))}, MakeVariant(Struct{"a", uint64(3)})}}
	b, _ := EncodeMessage(m, 1)
	f.Add(b)
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		for i := 0; i < 4; i++ {
			msg, err := ReadMessage(r, 1<<16)
			if err != nil && !IsInvalid(err) {
				return
			}
			if msg != nil {
				// re-encoding a decoded message must not panic
				EncodeMessage(msg, 1)
			}
		}
	})
}

func FuzzUnmarshal(f *testing.F) {
	f.Add("a{sv}", []byte{})
	f.Add("v", []byte{1, 'v', 0, 1, 'y', 0, 1})
	f.Fuzz(func(t *testing.T, sig string, body []byte) {
		if !validSignature(sig) {
			return
		}
		Unmarshal(Signature(sig), body)
		unmarshal(Signature(sig), body, binary.BigEndian)
	})
}
