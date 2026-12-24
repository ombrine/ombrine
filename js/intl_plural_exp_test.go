package js

import "testing"

// Scientific/compact notation pick the plural from the whole value, and
// currency digits are only the default in standard notation (formatjs
// feature detection on imdb.com depends on both).
func TestIntlNumberFormatExponentPlural(t *testing.T) {
	cases := []struct{ src, want string }{
		{`new Intl.NumberFormat('en', {notation:'scientific', style:'unit', unit:'bit', unitDisplay:'long'}).format(10000)`, "1E4 bits"},
		{`new Intl.NumberFormat('en', {notation:'scientific', style:'unit', unit:'bit', unitDisplay:'long'}).format(1)`, "1E0 bit"},
		{`new Intl.NumberFormat('en', {notation:'scientific', style:'currency', currency:'USD', currencyDisplay:'name'}).format(10000)`, "1E4 US dollars"},
		{`new Intl.NumberFormat('en', {notation:'compact', style:'unit', unit:'byte', unitDisplay:'long'}).format(1000)`, "1K bytes"},
		{`new Intl.NumberFormat('en', {style:'currency', currency:'USD'}).format(1)`, "$1.00"},
		{`new Intl.NumberFormat('en', {notation:'engineering', style:'unit', unit:'meter', unitDisplay:'long'}).format(0.001)`, "1E-3 meters"},
	}
	rt := New()
	for _, c := range cases {
		v, err := rt.RunScript("t.js", c.src)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if got := v.StringValue(); got != c.want {
			t.Errorf("%s\n got  %q\n want %q", c.src, got, c.want)
		}
	}
}

func TestShiftDecimal(t *testing.T) {
	cases := []struct {
		ip, fp   string
		exp      int
		wip, wfp string
	}{
		{"1", "", 4, "10000", ""},
		{"1", "25", 1, "12", "5"},
		{"1", "", -3, "", "001"},
		{"12", "5", -1, "1", "25"},
	}
	for _, c := range cases {
		ip, fp := shiftDecimal(c.ip, c.fp, c.exp)
		if ip != c.wip || fp != c.wfp {
			t.Errorf("shiftDecimal(%q,%q,%d) = %q,%q want %q,%q", c.ip, c.fp, c.exp, ip, fp, c.wip, c.wfp)
		}
	}
	if ip, fp := shiftDecimal("1", "", 100000); len(ip) > 32 || fp != "" {
		t.Errorf("huge exponent not bounded: %d digits", len(ip))
	}
}
