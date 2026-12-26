package pdffont

import "testing"

func TestType1ISOLatin1Encoding(t *testing.T) {
	f := testFont()
	f.encoding = "ISOLatin1Encoding def"
	ft, err := ParseType1(f.binary())
	if err != nil {
		t.Fatal(err)
	}
	enc := ft.Encoding()
	checks := map[int]string{
		0x20: "space",
		0x27: "quoteright",
		0x2D: "minus",
		0x41: "A",
		0x60: "quoteleft",
		0x7F: "",
		0x8F: "",
		0x90: "dotlessi",
		0x91: "grave",
		0x92: "acute",
		0x98: "dieresis",
		0x99: "",
		0x9A: "ring",
		0x9B: "cedilla",
		0x9C: "",
		0x9D: "hungarumlaut",
		0x9E: "ogonek",
		0x9F: "caron",
		0xA0: "space",
		0xA1: "exclamdown",
		0xAD: "hyphen",
		0xC0: "Agrave",
		0xC6: "AE",
		0xD7: "multiply",
		0xDF: "germandbls",
		0xE9: "eacute",
		0xF7: "divide",
		0xFF: "ydieresis",
	}
	for code, want := range checks {
		if got := enc[code]; got != want {
			t.Errorf("ISOLatin1Encoding[0x%02X] = %q, want %q", code, got, want)
		}
	}
}
