package css

import "testing"

func TestRuleSubjects(t *testing.T) {
	for _, tc := range []struct {
		src            string
		ok, all, pseud bool
		classes, tags  []string
	}{
		{src: ".a .b > .c { color: red }", ok: true, classes: []string{"c"}},
		{src: "div.x, #y span { color: red }", ok: true, classes: []string{"x"}, tags: []string{"span"}},
		{src: ".a::before { content: 'x' }", ok: true, pseud: true, classes: []string{"a"}},
		{src: "@media (min-width: 1px) { .m { color: red } }", ok: true, classes: []string{"m"}},
		{src: "@supports (display: grid) { @media all { p { color: red } } }", ok: true, tags: []string{"p"}},
		{src: "@layer { .l { color: red } }", ok: true, classes: []string{"l"}},
		{src: ":root { --x: 1 }", ok: true, all: true},
		{src: ".n { color: red; .k { color: blue } }", ok: true, classes: []string{"n", "k"}},
		{src: "@layer named { .l { color: red } }"},
		{src: "@layer a, b;"},
		{src: "@keyframes k { to { color: red } }", ok: true},
		{src: ".s * { color: red }", ok: true},
		{src: ".s > * { color: red }", ok: true},
		{src: ".s + * { color: red }", ok: true, all: true},
		{src: "@font-face { font-family: x; src: url(x.woff) }", ok: true},
		{src: "@import url(x.css);"},
		{src: "::slotted(.s) { color: red }"},
		{src: "x-el::part(p) { color: red }"},
		{src: "@scope (.a) { .b { color: red } }"},
	} {
		s := ParseStylesheet(tc.src, "", OriginAuthor)
		sub, ok := RuleSubjectsOf(s.Rules)
		f, ps := &sub.Subj, sub.Pseudo
		if ok != tc.ok {
			t.Errorf("%q: ok = %v", tc.src, ok)
			continue
		}
		if !ok {
			continue
		}
		if f.All() != tc.all || ps != tc.pseud {
			t.Errorf("%q: all = %v pseudo = %v", tc.src, f.All(), ps)
		}
		for _, c := range tc.classes {
			if !f.HasClass(c) {
				t.Errorf("%q: class %s missing", tc.src, c)
			}
		}
		for _, g := range tc.tags {
			if !f.HasTag(g) {
				t.Errorf("%q: tag %s missing", tc.src, g)
			}
		}
	}
	sub, _ := RuleSubjectsOf(ParseStylesheet(".s * { color: red } .t > * { color: red } @keyframes k { to { color: red } }", "", OriginAuthor).Rules)
	if !sub.Desc.HasClass("s") || !sub.Child.HasClass("t") || sub.Subj.All() || len(sub.Keyframes) != 1 || sub.Keyframes[0] != "k" {
		t.Errorf("scoped subjects: %+v", sub)
	}
}
