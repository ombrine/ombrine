package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestHeadlessWithoutOutput: -headless alone is a usage error; with an
// output (or without -headless) it is not.
func TestHeadlessWithoutOutput(t *testing.T) {
	if !headlessWithoutOutput(true, "", false, "") {
		t.Error("-headless alone accepted")
	}
	for _, c := range []struct {
		headless bool
		out      string
		dom      bool
		pdf      string
	}{{true, "a.png", false, ""}, {true, "", true, ""}, {true, "", false, "a.pdf"}, {false, "", false, ""}} {
		if headlessWithoutOutput(c.headless, c.out, c.dom, c.pdf) {
			t.Errorf("%+v rejected", c)
		}
	}
}

func solidPNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readPNG(t *testing.T, path string) *image.RGBA {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := m.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			out.Set(x-b.Min.X, y-b.Min.Y, m.At(x, y))
		}
	}
	return out
}

// TestHeadlessColorScheme verifies that headless screenshots honour
// BROWSER_COLOR_SCHEME=dark|light for prefers-color-scheme media queries.
func TestHeadlessColorScheme(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><style>
html, body { margin: 0; width: 100%; height: 100%; background: rgb(240, 240, 240); }
@media (prefers-color-scheme: dark) { html, body { background: rgb(16, 24, 48); } }
</style><body></body>`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	cases := []struct {
		name string
		env  string
		want color.RGBA
	}{
		{"dark", "dark", color.RGBA{16, 24, 48, 255}},
		{"light", "light", color.RGBA{240, 240, 240, 255}},
		{"unset", "", color.RGBA{240, 240, 240, 255}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BROWSER_COLOR_SCHEME", tc.env)
			out := filepath.Join(dir, tc.name+".png")
			code := runHeadless(nil, srv.URL+"/", 200, 120, 1, out, 0, 15*time.Second, false, false, true, true, "")
			if code != 0 {
				t.Fatalf("runHeadless exited %d", code)
			}
			img := readPNG(t, out)
			got := img.RGBAAt(20, 20)
			if got != tc.want {
				t.Errorf("BROWSER_COLOR_SCHEME=%q: pixel (20,20) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

// TestHeadlessFullCaptureLazyAndNoScrollbar verifies that -full headless
// screenshots load loading="lazy" images below the fold and omit the page
// scrollbar (both visually and from layout width).
func TestHeadlessFullCaptureLazyAndNoScrollbar(t *testing.T) {
	green := color.RGBA{0, 200, 0, 255}
	greenPNG := solidPNGBytes(t, 100, 100, green)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/far.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(greenPNG)
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!doctype html><body style="margin:0;background:rgb(0,120,240)">
<div style="height:2600px;background:rgb(0,120,240)"></div>
<img loading="lazy" src="/far.png" width="100" height="100" style="display:block">
</body>`)
		}
	}))
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "full.png")
	code := runHeadless(nil, srv.URL+"/", 320, 240, 1, out, 0, 15*time.Second, true, false, true, true, "")
	if code != 0 {
		t.Fatalf("runHeadless exited %d", code)
	}
	img := readPNG(t, out)
	if img.Bounds().Dx() != 320 || img.Bounds().Dy() < 2700 {
		t.Fatalf("full screenshot size = %v, want 320x>=2700", img.Bounds())
	}
	blue := color.RGBA{0, 120, 240, 255}
	// Right edge (where a 15px scrollbar would sit) must show page blue,
	// both in the top viewport height and further down the page.
	for _, y := range []int{40, 120, 800, 2000} {
		if got := img.RGBAAt(314, y); got != blue {
			t.Errorf("right edge pixel (314,%d) = %v, want %v (scrollbar present or layout narrowed)", y, got, blue)
		}
	}
	// The lazy image at y=2600..2700 must have loaded and painted green.
	if got := img.RGBAAt(50, 2650); got != green {
		t.Errorf("lazy image pixel (50,2650) = %v, want %v (lazy image left blank)", got, green)
	}
}
