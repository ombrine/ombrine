package macbundle

import (
	"bytes"
	"testing"

	"browser/internal/brand"
	"browser/internal/iconfile"
)

// The bundle's AppIcon.icns is the logo's macOS tile at every icns size.
func TestAppIconIsLogo(t *testing.T) {
	b, err := AppIcon()
	if err != nil {
		t.Fatal(err)
	}
	ents, err := iconfile.ParseICNS(b)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]byte{}
	for _, e := range ents {
		got[e.Type] = e.Data
	}
	for _, typ := range iconfile.ICNSTypes {
		if !bytes.Equal(got[typ.Type], brand.MacIconPNG(typ.Size)) {
			t.Errorf("%s is not the %d px macOS tile", typ.Type, typ.Size)
		}
	}
	for _, typ := range []string{"ic07", "ic08", "ic09", "ic10", "ic11", "ic12", "ic13", "ic14"} {
		if got[typ] == nil {
			t.Errorf("missing %s", typ)
		}
	}
	// iconData without a file gives the same icon
	if d, err := iconData(""); err != nil || !bytes.Equal(d, b) {
		t.Errorf("iconData(\"\"): %v", err)
	}
}
