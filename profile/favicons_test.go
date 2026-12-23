package profile

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestFavicons(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	fv := p.Favicons()
	pix := bytes.Repeat([]byte{1, 2, 3, 255}, FaviconSize*FaviconSize)
	fv.Put("https://a.example", pix)
	fv.Put("https://bad.example", pix[:10]) // wrong size: ignored
	if fv.Get("https://bad.example") != nil || !bytes.Equal(fv.Get("https://a.example"), pix) {
		t.Fatal("put/get")
	}
	g := fv.Gen()
	for i := 0; i < MaxFavicons+20; i++ {
		fv.Put(fmt.Sprintf("https://h%d.example", i), pix)
	}
	if fv.Gen() == g || len(fv.icons) != MaxFavicons {
		t.Errorf("eviction: %d icons", len(fv.icons))
	}
	p.Close()
	if _, err := os.Stat(filepath.Join(dir, "favicons.json")); err != nil {
		t.Fatal("not saved on close:", err)
	}
	p = open(t, dir)
	defer p.Close()
	if n := len(p.Favicons().icons); n != MaxFavicons {
		t.Errorf("reloaded %d", n)
	}
	// private profiles keep icons in memory
	m := OpenInMemory()
	m.Favicons().Put("https://x.example", pix)
	if m.Favicons().Get("https://x.example") == nil {
		t.Error("in-memory store")
	}
	m.Close()
}
