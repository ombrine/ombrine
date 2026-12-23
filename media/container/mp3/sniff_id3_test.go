package mp3

import (
	"os"
	"testing"
)

// ADTS AAC behind an ID3 tag (radio captures) is not MP3; MP3 behind one is.
func TestSniffID3ThenADTS(t *testing.T) {
	tag := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x14"), make([]byte, 20)...)
	for _, c := range []struct {
		path string
		want bool
	}{
		{"../../codec/audio/aac/testdata/sine_44k_st.aac", false},
		{"../../codec/audio/mp3/testdata/sine_44k_st.mp3", true},
	} {
		data, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		head := append(append([]byte(nil), tag...), data...)
		if len(head) > 4096 {
			head = head[:4096]
		}
		if got := Sniff(head); got != c.want {
			t.Errorf("%s with ID3: Sniff = %v, want %v", c.path, got, c.want)
		}
	}
}
