package engine

import (
	"net/url"
	"strings"
	"testing"

	"browser/internal/origin"
)

func mustOrigin(t testing.TB, s string) origin.Origin {
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return origin.FromURL(u)
}

func TestPermissionsPolicyHeaderParse(t *testing.T) {
	self := mustOrigin(t, "https://self.example")
	a := mustOrigin(t, "https://a.example")
	b := mustOrigin(t, "https://b.example:8443")
	cases := []struct {
		name   string
		hdr    []string
		ok     bool
		f      permFeature
		decl   bool
		allow  []origin.Origin
		refuse []origin.Origin
	}{
		{"empty-list", []string{"camera=()"}, true, featCamera, true, nil, []origin.Origin{self, a}},
		{"self", []string{"camera=self"}, true, featCamera, true, []origin.Origin{self}, []origin.Origin{a}},
		{"self-list", []string{`camera=(self "https://a.example")`}, true, featCamera, true, []origin.Origin{self, a}, []origin.Origin{b}},
		{"star", []string{"microphone=*"}, true, featMicrophone, true, []origin.Origin{self, a, b}, nil},
		{"port", []string{`display-capture=("https://b.example:8443")`}, true, featDisplayCapture, true, []origin.Origin{b}, []origin.Origin{self, a}},
		{"undeclared", []string{"geolocation=()"}, true, featCamera, false, nil, nil},
		{"multi-field", []string{"geolocation=()", "camera=()"}, true, featCamera, true, nil, []origin.Origin{self}},
		{"last-wins", []string{"camera=*, camera=()"}, true, featCamera, true, nil, []origin.Origin{self}},
		{"params", []string{`camera=(self;x=1 "https://a.example");report-to=main`}, true, featCamera, true, []origin.Origin{self, a}, []origin.Origin{b}},
		{"ignored-items", []string{`camera=(1 ?1 :YWJj: self)`}, true, featCamera, true, []origin.Origin{self}, []origin.Origin{a}},
		{"bad-syntax", []string{"camera=(self"}, false, featCamera, false, nil, nil},
		{"uppercase-key", []string{"Camera=()"}, false, featCamera, false, nil, nil},
		{"trailing-comma", []string{"camera=(),"}, false, featCamera, false, nil, nil},
		{"bad-string", []string{`camera=("https://a.example)`}, false, featCamera, false, nil, nil},
		{"boolean-member", []string{"camera"}, true, featCamera, true, nil, []origin.Origin{self}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pol, ok := parsePermissionsPolicyHeader(c.hdr)
			if ok != c.ok {
				t.Fatalf("ok = %v, want %v", ok, c.ok)
			}
			al := pol[c.f]
			if al.declared != c.decl {
				t.Fatalf("declared = %v, want %v", al.declared, c.decl)
			}
			for _, o := range c.allow {
				if !al.matches(o, self, origin.Origin{}) {
					t.Errorf("%v should match", o)
				}
			}
			for _, o := range c.refuse {
				if al.matches(o, self, origin.Origin{}) {
					t.Errorf("%v should not match", o)
				}
			}
		})
	}
}

func TestAllowAttributeParse(t *testing.T) {
	parent := mustOrigin(t, "https://parent.example")
	src := mustOrigin(t, "https://child.example")
	other := mustOrigin(t, "https://other.example")
	cases := []struct {
		attr   string
		f      permFeature
		decl   bool
		allow  []origin.Origin
		refuse []origin.Origin
	}{
		{"camera", featCamera, true, []origin.Origin{src}, []origin.Origin{parent, other}},
		{"camera; microphone", featMicrophone, true, []origin.Origin{src}, []origin.Origin{other}},
		{"camera 'self'", featCamera, true, []origin.Origin{parent}, []origin.Origin{src}},
		{"camera 'src' https://other.example", featCamera, true, []origin.Origin{src, other}, []origin.Origin{parent}},
		{"display-capture *", featDisplayCapture, true, []origin.Origin{src, other, parent}, nil},
		{"camera 'none'", featCamera, true, nil, []origin.Origin{src, parent}},
		{"camera /relative", featCamera, true, nil, []origin.Origin{parent, src}},
		{"microphone", featCamera, false, nil, nil},
		{"camera 'none'; camera *", featCamera, true, nil, []origin.Origin{src}}, // first wins
		{"  \tcamera\n'src'  ;;", featCamera, true, []origin.Origin{src}, nil},
		{"fullscreen; autoplay", featCamera, false, nil, nil},
	}
	for _, c := range cases {
		pol := parseAllowAttribute(c.attr)
		al := pol[c.f]
		if al.declared != c.decl {
			t.Errorf("%q: declared = %v", c.attr, al.declared)
			continue
		}
		for _, o := range c.allow {
			if !al.matches(o, parent, src) {
				t.Errorf("%q: %v should match", c.attr, o)
			}
		}
		for _, o := range c.refuse {
			if al.matches(o, parent, src) {
				t.Errorf("%q: %v should not match", c.attr, o)
			}
		}
	}
	// opaque origins match only *
	op := origin.NewOpaque()
	if pol := parseAllowAttribute("camera"); pol[featCamera].matches(op, parent, op) {
		t.Error("opaque origin matched 'src'")
	}
}

func TestPermissionsPolicyBounds(t *testing.T) {
	huge := strings.Repeat("camera=(), ", 100000)
	if _, ok := parsePermissionsPolicyHeader([]string{huge}); ok {
		t.Error("oversized header accepted")
	}
	many := strings.Repeat("a=1, ", maxPPMembers+5) + "camera=()"
	if _, ok := parsePermissionsPolicyHeader([]string{many}); ok {
		t.Error("too many members accepted")
	}
	items := "camera=(" + strings.Repeat(`"https://a.example" `, 1000) + ")"
	pol, _ := parsePermissionsPolicyHeader([]string{items})
	if n := len(pol[featCamera].origins); n > maxPPItems {
		t.Errorf("allowlist grew to %d", n)
	}
	attr := strings.Repeat("camera https://a.example ", 100000)
	if p := parseAllowAttribute(attr); len(p[featCamera].origins) > maxPPItems {
		t.Error("attribute allowlist unbounded")
	}
}

func FuzzPermissionsPolicyHeader(f *testing.F) {
	for _, s := range []string{
		"camera=()", `camera=(self "https://a.example"), microphone=*`, "display-capture=self;a=?1",
		`camera=("\"\\")`, "camera=(1.5 -3 :AAA=: ?0)", "camera=(self", "*a=b", "", ",",
	} {
		f.Add(s)
	}
	self := mustOrigin(f, "https://self.example")
	f.Fuzz(func(t *testing.T, s string) {
		pol, ok := parsePermissionsPolicyHeader([]string{s})
		if !ok {
			for _, a := range pol {
				if a.declared {
					t.Fatal("failed parse declared a feature")
				}
			}
		}
		for i := range pol {
			if len(pol[i].origins) > maxPPItems {
				t.Fatal("unbounded allowlist")
			}
			pol[i].matches(self, self, origin.Origin{})
		}
	})
}

func FuzzAllowAttribute(f *testing.F) {
	for _, s := range []string{"camera", "camera 'src'; microphone 'self' https://a.example", "display-capture *",
		"camera 'none'", "camera http://[::1]:80/x", ";;;", "camera \x00 %zz"} {
		f.Add(s)
	}
	self := mustOrigin(f, "https://parent.example")
	f.Fuzz(func(t *testing.T, s string) {
		pol := parseAllowAttribute(s)
		for i := range pol {
			if len(pol[i].origins) > maxPPItems {
				t.Fatal("unbounded allowlist")
			}
			pol[i].matches(self, self, self)
		}
	})
}
