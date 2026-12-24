package iconfile

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"image/png"
	"testing"

	"browser/internal/brand"
)

var icoSizes = []int{16, 24, 32, 48, 64, 128, 256}

func brandImages(t *testing.T) []Image {
	t.Helper()
	var imgs []Image
	for _, n := range icoSizes {
		p := brand.IconPNG(n)
		if p == nil {
			t.Fatalf("no brand icon at %d", n)
		}
		imgs = append(imgs, Image{Size: n, PNG: p})
	}
	return imgs
}

func TestICORoundTrip(t *testing.T) {
	imgs := brandImages(t)
	ico, err := EncodeICO(imgs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseICO(ico)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(imgs) {
		t.Fatalf("%d entries, want %d", len(got), len(imgs))
	}
	for i, im := range got {
		if im.Size != imgs[i].Size || !bytes.Equal(im.PNG, imgs[i].PNG) {
			t.Errorf("entry %d: size %d, %d bytes; want %d, %d bytes", i, im.Size, len(im.PNG), imgs[i].Size, len(imgs[i].PNG))
		}
		if cfg, err := png.DecodeConfig(bytes.NewReader(im.PNG)); err != nil || cfg.Width != im.Size {
			t.Errorf("entry %d does not decode at its size: %v", i, err)
		}
	}
	// 256 is stored as 0 in the directory
	if ico[6+16*6] != 0 || ico[6+16*0] != 16 {
		t.Errorf("directory sizes %d, %d", ico[6+16*0], ico[6+16*6])
	}
	// bad input
	if _, err := EncodeICO([]Image{{Size: 512, PNG: brand.IconPNG(512)}}); err == nil {
		t.Error("512 px ICO entry accepted")
	}
	if _, err := EncodeICO([]Image{{Size: 32, PNG: brand.IconPNG(16)}}); err == nil {
		t.Error("size mismatch accepted")
	}
	if _, err := EncodeICO(nil); err == nil {
		t.Error("empty ICO accepted")
	}
	noPanic(t, ico, func(b []byte) { ParseICO(b) })
}

func TestICNSRoundTrip(t *testing.T) {
	icns, err := EncodeICNS(brand.MacIconPNG)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := ParseICNS(icns)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != len(ICNSTypes) {
		t.Fatalf("%d entries, want %d", len(ents), len(ICNSTypes))
	}
	seen := map[string]bool{}
	for i, e := range ents {
		want := ICNSTypes[i]
		if e.Type != want.Type {
			t.Errorf("entry %d type %q, want %q", i, e.Type, want.Type)
		}
		seen[e.Type] = true
		if !bytes.Equal(e.Data, brand.MacIconPNG(want.Size)) {
			t.Errorf("%s: not the %d px tile", e.Type, want.Size)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(e.Data))
		if err != nil || cfg.Width != want.Size || cfg.Height != want.Size {
			t.Errorf("%s: %v %dx%d, want %d", e.Type, err, cfg.Width, cfg.Height, want.Size)
		}
	}
	for _, typ := range []string{"ic07", "ic08", "ic09", "ic10", "ic11", "ic12", "ic13", "ic14"} {
		if !seen[typ] {
			t.Errorf("missing %s", typ)
		}
	}
	if binary.BigEndian.Uint32(icns[4:]) != uint32(len(icns)) {
		t.Error("icns length field")
	}
	// only the sizes the source has
	part, err := EncodeICNS(func(n int) []byte {
		if n == 128 {
			return brand.MacIconPNG(128)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ents, _ := ParseICNS(part); len(ents) != 1 || ents[0].Type != "ic07" {
		t.Errorf("partial icns: %v", ents)
	}
	if _, err := EncodeICNS(func(int) []byte { return nil }); err == nil {
		t.Error("empty icns accepted")
	}
	noPanic(t, icns[:4096], func(b []byte) { ParseICNS(b) })
}

func TestResourceObject(t *testing.T) {
	imgs := brandImages(t)
	for _, arch := range SysoArchs {
		obj, err := ResourceObject(arch, imgs)
		if err != nil {
			t.Fatal(arch, err)
		}
		f, err := pe.NewFile(bytes.NewReader(obj))
		if err != nil {
			t.Fatalf("%s: debug/pe: %v", arch, err)
		}
		if f.Machine != coffArch[arch].machine || len(f.Sections) != 1 || f.Sections[0].Name != ".rsrc" {
			t.Fatalf("%s: machine %#x, sections %v", arch, f.Machine, f.Sections)
		}
		if len(f.COFFSymbols) != 1 || f.COFFSymbols[0].StorageClass != 3 || f.COFFSymbols[0].SectionNumber != 1 {
			t.Errorf("%s: symbols %+v", arch, f.COFFSymbols)
		}
		s := f.Sections[0]
		sec, err := s.Data()
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Relocs) != len(imgs)+1 {
			t.Errorf("%s: %d relocations, want %d", arch, len(s.Relocs), len(imgs)+1)
		}
		for _, r := range s.Relocs {
			if r.Type != coffArch[arch].reloc || r.SymbolTableIndex != 0 || int(r.VirtualAddress)+4 > len(sec) {
				t.Errorf("%s: relocation %+v", arch, r)
			}
		}
		res, err := ParseResources(sec, 0)
		if err != nil {
			t.Fatal(arch, err)
		}
		checkIconResources(t, res, imgs)
	}
	if _, err := ResourceObject("mips", imgs); err == nil {
		t.Error("unknown arch accepted")
	}
	obj, _ := ResourceObject("amd64", imgs)
	noPanic(t, obj[60:60+512], func(b []byte) { ParseResources(b, 0) })
}

// checkIconResources checks that res holds one icon group listing imgs
// and the icons themselves.
func checkIconResources(t *testing.T, res []Resource, imgs []Image) {
	t.Helper()
	icons := map[uint32][]byte{}
	var group []byte
	for _, r := range res {
		if r.Lang != langEnUS {
			t.Errorf("resource %d/%d language %#x", r.Type, r.ID, r.Lang)
		}
		switch r.Type {
		case rtIcon:
			icons[r.ID] = r.Data
		case rtGroupIcon:
			if group != nil || r.ID != 1 {
				t.Errorf("icon group %d", r.ID)
			}
			group = r.Data
		}
	}
	g, err := IconGroup(group)
	if err != nil {
		t.Fatal(err)
	}
	if len(g) != len(imgs) || len(icons) != len(imgs) {
		t.Fatalf("group has %d entries, %d icons; want %d", len(g), len(icons), len(imgs))
	}
	for i, e := range g {
		if e[0] != imgs[i].Size || !bytes.Equal(icons[uint32(e[1])], imgs[i].PNG) {
			t.Errorf("group entry %d: size %d id %d", i, e[0], e[1])
		}
	}
}

// noPanic runs parse on every truncation and on single-byte corruptions
// of b.
func noPanic(t *testing.T, b []byte, parse func([]byte)) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("parser panicked: %v", r)
		}
	}()
	for n := 0; n <= len(b); n++ {
		parse(b[:n])
	}
	c := make([]byte, len(b))
	for i := 0; i < len(b); i++ {
		for _, v := range []byte{0, 0x80, 0xff} {
			copy(c, b)
			c[i] = v
			parse(c)
		}
	}
}
