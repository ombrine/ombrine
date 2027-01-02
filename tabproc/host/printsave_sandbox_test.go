//go:build linux || (windows && !nogpu) || (darwin && !ios && !nogpu)

package host

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
	"browser/tabproc/proto"
)

// A 8x8 PNG, distinct per index by its color.
func testPNG(t *testing.T, i int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	c := color.RGBA{byte(i), byte(i >> 8), 0x40, 0xff}
	for p := 0; p < len(img.Pix); p += 4 {
		img.Pix[p], img.Pix[p+1], img.Pix[p+2], img.Pix[p+3] = c.R, c.G, c.B, c.A
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestTabSavePageWithManyResources: a "Webpage, complete" save of a page
// with several hundred resources goes through the print stream's JSON
// head, which once held only 16 KiB and failed from a few hundred
// resources. Every file must come back under a plain name the browser
// can write into the companion folder.
func TestTabSavePageWithManyResources(t *testing.T) {
	skipUnavailable(t)
	const n = 600
	icon := testPNG(t, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			var b strings.Builder
			b.WriteString(`<title>many</title><body>`)
			for i := 0; i < n; i++ {
				b.WriteString(`<img src="/resource-` + fmt.Sprintf("%03d", i) + `-with-a-longer-name.png">`)
			}
			b.WriteString(`</body>`)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(b.String()))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/resource-") {
			w.Write(icon)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	w := newWatcher()
	tab, err := Start(Options{W: 400, H: 300, Loader: netload.NewLoader(), OnFrame: w.onFrame, OnState: w.onState, Stderr: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	if err := tab.Navigate(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}
	w.until(t, "the page", func(s proto.State, _ *image.RGBA) bool {
		return !s.Loading && s.Title == "many"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	saved, err := tab.SavePage(ctx, engine.SaveOptions{Format: engine.SaveComplete})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if len(saved.Files) != n {
		t.Fatalf("saved %d files, want %d (skipped %d)", len(saved.Files), n, saved.Skipped)
	}
	if len(saved.Data) == 0 {
		t.Fatal("no HTML in the save")
	}
	names := map[string]bool{}
	for _, f := range saved.Files {
		if !plainFileName(f.Name) {
			t.Fatalf("resource name %q is not a plain file name", f.Name)
		}
		if names[f.Name] {
			t.Fatalf("resource name %q used twice", f.Name)
		}
		names[f.Name] = true
		if len(f.Data) == 0 {
			t.Fatalf("resource %q is empty", f.Name)
		}
	}
}

// TestTabPrintLongDocument: a print of a document that paginates to
// thousands of pages carries every page index in its JSON head (once
// capped at 16 KiB, failing from about 2,300 pages) and the PDF body
// behind it.
func TestTabPrintLongDocument(t *testing.T) {
	skipUnavailable(t)
	const pages = 2500
	var b strings.Builder
	b.WriteString(`<title>long</title><body>`)
	for i := 0; i < pages; i++ {
		b.WriteString(`<p style="page-break-after:always">x</p>`)
	}
	b.WriteString(`</body>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(b.String()))
	}))
	defer srv.Close()
	w := newWatcher()
	tab, err := Start(Options{W: 400, H: 300, Loader: netload.NewLoader(), OnFrame: w.onFrame, OnState: w.onState, Stderr: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	if err := tab.Navigate(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}
	w.until(t, "the page", func(s proto.State, _ *image.RGBA) bool {
		return !s.Loading && s.Title == "long"
	})
	ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
	defer cancel()
	pdf, info, err := tab.PrintToPDF(ctx, engine.PrintSettings{})
	if err != nil {
		t.Fatalf("print: %v", err)
	}
	if len(info.Selected) < pages {
		t.Fatalf("the head lists %d of %d pages", len(info.Selected), pages)
	}
	if len(pdf) == 0 {
		t.Fatal("empty PDF")
	}
	if !bytes.Contains(pdf, []byte("%PDF")) {
		t.Fatal("not a PDF")
	}
}
