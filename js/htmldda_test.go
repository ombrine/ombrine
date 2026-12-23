package js

import "testing"

type arrayHooks struct{ n int }

func (h *arrayHooks) GetOwn(rt *Runtime, key PropertyKey) (Value, bool, error) {
	if key.String() == "length" {
		return Int(h.n), true, nil
	}
	if i, ok := key.Index(); ok && int(i) < h.n {
		return Int(int(i) * 10), true, nil
	}
	return Undefined, false, nil
}
func (h *arrayHooks) SetOwn(rt *Runtime, key PropertyKey, v Value) (bool, error) { return true, nil }
func (h *arrayHooks) Delete(rt *Runtime, key PropertyKey) (bool, error)          { return true, nil }
func (h *arrayHooks) OwnKeys(rt *Runtime) []PropertyKey {
	var ks []PropertyKey
	for i := 0; i < h.n; i++ {
		ks = append(ks, StrKey(string(rune('0'+i))))
	}
	return ks
}
func (h *arrayHooks) IsArray() bool { return true }

// TestHTMLDDA covers objects with [[IsHTMLDDA]] (document.all, Annex B.3.6)
// through every VM path that tests truthiness, typeof or loose equality.
func TestHTMLDDA(t *testing.T) {
	rt := New()
	dda := rt.NewObject()
	dda.Set(rt, "length", Int(3))
	dda.MarkHTMLDDA(rt, func(rt *Runtime, this Value, args []Value) (Value, error) {
		if len(args) == 0 {
			return Null, nil
		}
		return args[0], nil
	})
	rt.Global().Set(rt, "dda", dda.Value())
	tests := []struct{ src, want string }{
		{`typeof dda`, "undefined"},
		{`var g = dda; typeof g`, "undefined"},
		{`(function (x) { return typeof x })(dda)`, "undefined"},
		{`(function () { var o = {d: dda}; return typeof o.d })()`, "undefined"},
		{`!dda`, "true"},
		{`!!dda`, "false"},
		{`Boolean(dda)`, "false"},
		{`dda ? "t" : "f"`, "f"},
		{`if (dda) "t"; else "f"`, "f"},
		{`(function () { var n = 0; while (dda) { if (++n > 2) break } return n })()`, "0"},
		{`(dda && "and") === dda`, "true"},
		{`(dda || "or")`, "or"},
		{`(dda ?? "nullish") === dda`, "true"},
		{`dda?.length`, "3"},
		{`dda == null`, "true"},
		{`null == dda`, "true"},
		{`dda == undefined`, "true"},
		{`undefined == dda`, "true"},
		{`dda != null`, "false"},
		{`dda === undefined`, "false"},
		{`dda === null`, "false"},
		{`dda == dda`, "true"},
		{`dda == 0`, "false"},
		{`dda == ""`, "false"},
		{`dda()`, "null"},
		{`dda("x")`, "x"},
		{`dda.length`, "3"},
		{`[dda].filter(Boolean).length`, "0"},
		{`(function () { var x = dda; x ||= "assigned"; return x })()`, "assigned"},
		{`(function () { var x = dda; x ??= "assigned"; return typeof x })()`, "undefined"},
		{`(function (z) { if (!z && z !== dda) return z; return "kept" })(undefined)`, "undefined"},
		{`(function (z) { if (!z && z !== dda) return z; return "kept" })(dda)`, "kept"},
		{`(function () { var r = 0; for (var i = 0; i < 3; i++) { if (dda == null) r++ } return r })()`, "3"},
		{`Object.is(dda, undefined)`, "false"},
		{`[1, 2].includes(dda)`, "false"},
	}
	for _, tc := range tests {
		v, err := rt.RunScript("t.js", tc.src)
		if err != nil {
			t.Errorf("%s: %v", tc.src, err)
			continue
		}
		s, err := rt.ToString(v)
		if err != nil {
			s = "<" + err.Error() + ">"
		}
		if s != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, s, tc.want)
		}
	}
	if !dda.IsHTMLDDA() || rt.NewObject().IsHTMLDDA() {
		t.Error("IsHTMLDDA")
	}
}

// TestHostArrayHooks checks that an exotic host object whose hooks report
// IsArray (a cross-realm proxy of another window's Array) is an array for
// Array.isArray, JSON.stringify and concat.
func TestHostArrayHooks(t *testing.T) {
	rt := New()
	rt.Global().Set(rt, "ha", rt.NewExoticObject(nil, nil, &arrayHooks{n: 3}).Value())
	tests := []struct{ src, want string }{
		{`Array.isArray(ha)`, "true"},
		{`JSON.stringify(ha)`, "[0,10,20]"},
		{`JSON.stringify({a: ha})`, `{"a":[0,10,20]}`},
		{`[].concat(ha).length`, "3"},
		{`[ha].flat().join()`, "0,10,20"},
		{`ha instanceof Array`, "false"},
		{`Array.isArray(new Proxy(ha, {}))`, "true"},
	}
	for _, tc := range tests {
		v, err := rt.RunScript("t.js", tc.src)
		if err != nil {
			t.Errorf("%s: %v", tc.src, err)
			continue
		}
		s, _ := rt.ToString(v)
		if s != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, s, tc.want)
		}
	}
}
