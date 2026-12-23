package vault

import (
	"strings"
	"testing"
)

func TestGenerateDefault(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p := GeneratePassword(GenerateOptions{})
		if len(p) != DefaultGenLength {
			t.Fatalf("length %d", len(p))
		}
		if !strings.ContainsAny(p, genLower) || !strings.ContainsAny(p, genUpper) || !strings.ContainsAny(p, genDigit) {
			t.Fatalf("missing class: %q", p)
		}
		if strings.ContainsAny(p, "lIoO01") {
			t.Fatalf("ambiguous character: %q", p)
		}
		if seen[p] {
			t.Fatal("repeated password")
		}
		seen[p] = true
	}
}

func TestPasswordRules(t *testing.T) {
	pr := ParsePasswordRules("required: upper; required: digit; required: [-().&@?'#,/\"+]; allowed: lower; max-consecutive: 2; minlength: 20; maxlength: 30; bogus: 1; required")
	if len(pr.Required) != 3 || pr.MaxConsecutive != 2 || pr.MinLength != 20 || pr.MaxLength != 30 || pr.Allowed != genLower {
		t.Fatalf("parsed %+v", pr)
	}
	for i := 0; i < 200; i++ {
		p := GeneratePassword(GenerateOptions{Rules: "required: upper; required: digit; required: [-().&@?'#,/\"+]; allowed: lower; max-consecutive: 2; minlength: 20; maxlength: 30;"})
		if len(p) < 20 || len(p) > 30 {
			t.Fatalf("length %d", len(p))
		}
		if !strings.ContainsAny(p, genUpper) || !strings.ContainsAny(p, genDigit) || !strings.ContainsAny(p, "-().&@?'#,/\"+") {
			t.Fatalf("required class missing: %q", p)
		}
		if maxRun(p) > 2 {
			t.Fatalf("max-consecutive violated: %q", p)
		}
		for _, c := range p {
			if !strings.ContainsRune(genUpper+genDigit+genLower+"-().&@?'#,/\"+", c) {
				t.Fatalf("disallowed char %q in %q", c, p)
			}
		}
	}
	// custom class with ] first and - last
	pr = ParsePasswordRules("required: []-]")
	if len(pr.Required) != 1 || pr.Required[0] != "]-" {
		t.Fatalf("custom class %+v", pr)
	}
	// field maxlength wins over default length
	if p := GeneratePassword(GenerateOptions{MaxLength: 8}); len(p) != 8 {
		t.Fatalf("maxlength: %q", p)
	}
	if p := GeneratePassword(GenerateOptions{MinLength: 40}); len(p) != 40 {
		t.Fatalf("minlength: %q", p)
	}
	// only digits allowed (PIN)
	p := GeneratePassword(GenerateOptions{Rules: "allowed: digit; maxlength: 6;"})
	if len(p) != 6 || strings.Trim(p, genDigit) != "" {
		t.Fatalf("digits only: %q", p)
	}
	// hostile input: bounded, no panic
	GeneratePassword(GenerateOptions{Rules: strings.Repeat("required: [", 5000), MinLength: 1 << 30, MaxLength: -5})
	GeneratePassword(GenerateOptions{Rules: "max-consecutive: 1; allowed: [a]; minlength: 10"})
}

func FuzzPasswordRules(f *testing.F) {
	f.Add("required: upper; allowed: [-_]; max-consecutive: 2; minlength: 5; maxlength: 9")
	f.Add("required: []-]; required: [")
	f.Fuzz(func(t *testing.T, rules string) {
		p := GeneratePassword(GenerateOptions{Rules: rules})
		if len(p) == 0 || len(p) > MaxGenLength {
			t.Fatalf("length %d", len(p))
		}
	})
}

func TestAddressValue(t *testing.T) {
	a := Address{GivenName: "Ada", FamilyName: "Lovelace", Street: "12 St James's Square\nFlat 3\nWing B", City: "London",
		PostalCode: "SW1Y 4JH", Country: "GB", Phone: "+44 20 7946 0000", Email: "ada@example.org"}
	cases := map[string]string{
		"name": "Ada Lovelace", "given-name": "Ada", "family-name": "Lovelace", "country": "GB",
		"country-name": "United Kingdom", "tel": "+44 20 7946 0000", "tel-national": "20 7946 0000",
		"tel-country-code": "+44", "email": "ada@example.org", "cc-number": "",
	}
	for tok, want := range cases {
		if got := a.Value(tok, 2); got != want {
			t.Errorf("Value(%s) = %q want %q", tok, got, want)
		}
	}
	if a.Value("address-line1", 2) != "12 St James's Square" || a.Value("address-line2", 2) != "Flat 3, Wing B" {
		t.Fatalf("lines: %q %q", a.Value("address-line1", 2), a.Value("address-line2", 2))
	}
	if a.Value("address-line1", 1) != "12 St James's Square, Flat 3, Wing B" {
		t.Fatal("single line")
	}
	if !CountryMatches("GB", "United Kingdom") || !CountryMatches("United Kingdom", "gb") || CountryMatches("GB", "France") {
		t.Fatal("CountryMatches")
	}
	v := OpenMemory(Options{})
	id, err := v.SaveAddress(a)
	if err != nil {
		t.Fatal(err)
	}
	if id2, _ := v.SaveAddress(a); id2 != id || len(v.Addresses()) != 1 {
		t.Fatal("duplicate address saved")
	}
	a.ID = id
	a.City = "Paris"
	v.SaveAddress(a)
	if got, _ := v.Address(id); got.City != "Paris" {
		t.Fatal("edit lost")
	}
	if _, err := v.SaveAddress(Address{Email: "\x00\x01"}); err == nil {
		t.Fatal("empty (control-only) address saved")
	}
}
