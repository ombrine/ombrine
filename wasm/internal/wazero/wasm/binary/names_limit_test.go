// browser-go addition (not upstream).

package binary

import (
	"bytes"
	"testing"
)

// An oversized name subsection must not wrap the section limit and make the
// decoder parse the bytes after the section as further subsections.
func TestNameSubsectionExceedsSection(t *testing.T) {
	sec := []byte{0x00, 0xff, 0xff, 0xff, 0xff, 0x0f} // module-name subsection, size 2^32-1
	after := []byte{0x00, 0x02, 0x01, 'x'}            // would decode as a valid module name
	r := bytes.NewReader(append(append([]byte{}, sec...), after...))
	if _, err := decodeNameSection(r, uint64(len(sec))); err == nil {
		t.Fatal("oversized subsection accepted")
	}
}
