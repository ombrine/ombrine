// Command macdemo is a manual test of the macOS platform backend (it
// also runs on X11/Wayland/Windows). It opens a window, draws a
// gradient, echoes every event to stdout and shows IME composition.
//
//	GOOS=darwin GOARCH=arm64 go build -o macdemo ./platform/darwin/cmd/macdemo
//	./macdemo        # from Terminal.app in a GUI session
//
// Keys: c cycles the cursor, t sets the title, y copies text, p prints
// the clipboard, f toggles full screen, s prints the scale factor,
// i toggles a fake text field (IME candidate window placement and
// inline preedit), q or Escape quits (also ⌘Q and the close button).
//
// It is written the way cmd/browser must be on macOS: main() calls
// platform.RunMain and the whole GUI runs inside it.
package main

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"runtime"
	"time"

	"browser/platform"
)

func init() { runtime.LockOSThread() } // keep main() on the main thread (AppKit)

func main() {
	code := 0
	platform.RunMain(func() {
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, "macdemo:", err)
			code = 1
		}
	})
	os.Exit(code)
}

func gradient(img *image.RGBA, phase int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((phase * 8) & 255), 255})
		}
	}
}

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func run() error {
	win, err := platform.Open("macdemo ✓", 640, 400)
	if err != nil {
		return err
	}
	defer win.Close()
	w, h := win.Size()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	phase := 0
	gradient(img, phase)
	win.Present(img, img.Rect)
	cursor := platform.CursorDefault
	var mouse image.Point
	field := false
	fieldRect := func() image.Rectangle { return image.Rect(20, h-60, w-20, h-20) }
	preedit, typed := "", ""
	redrawField := func() {
		if !field {
			return
		}
		fill(img, fieldRect(), color.RGBA{255, 255, 255, 255})
		win.Present(img, fieldRect())
		win.SetTitle(fmt.Sprintf("typed %q  preedit %q", typed, preedit))
	}

	for ev := range win.Events() {
		fmt.Printf("%T %+v\n", ev, ev)
		switch e := ev.(type) {
		case platform.ExposeEvent:
			win.Present(img, e.Rect)
		case platform.ResizeEvent:
			w, h = e.W, e.H
			img = image.NewRGBA(image.Rect(0, 0, w, h))
			gradient(img, phase)
			win.Present(img, img.Rect)
			redrawField()
		case platform.CloseEvent:
			return nil
		case platform.MouseEvent:
			if e.Kind == platform.MouseMove && e.Buttons&platform.ButtonsLeft != 0 {
				r := image.Rect(e.X-3, e.Y-3, e.X+3, e.Y+3)
				fill(img, r, color.RGBA{255, 255, 255, 255})
				win.Present(img, r)
			}
			mouse = image.Pt(e.X, e.Y)
		case platform.WheelEvent:
			phase += int(e.DY / 16)
			gradient(img, phase)
			win.Present(img, img.Rect)
			redrawField()
		case platform.CompositionEvent:
			if e.Kind == platform.CompositionUpdate {
				preedit = e.Text
			} else {
				preedit = ""
			}
			redrawField()
		case platform.KeyEvent:
			if !e.Down {
				continue
			}
			if field && e.Text != "" {
				typed += e.Text
				redrawField()
				continue
			}
			switch e.Key {
			case "q", "Escape":
				return nil
			case "c":
				cursor = (cursor + 1) % platform.Cursor(platform.NumCursors)
				win.SetCursor(cursor)
				fmt.Println("cursor:", cursor)
			case "t":
				win.SetTitle(fmt.Sprintf("macdemo %s — mouse at %v", time.Now().Format("15:04:05"), mouse))
			case "y":
				if cb, ok := win.(platform.Clipboard); ok {
					fmt.Println("copy:", cb.WriteClipboard("macdemo says héllo ✓"))
				}
			case "p":
				if cb, ok := win.(platform.Clipboard); ok {
					s, err := cb.ReadClipboard()
					fmt.Printf("paste: %q %v\n", s, err)
				}
			case "f":
				if fs, ok := win.(platform.Fullscreener); ok {
					fmt.Println("fullscreen:", fs.SetFullscreen(!fs.IsFullscreen()))
				}
			case "s":
				if sc, ok := win.(platform.Scaler); ok {
					fmt.Println("scale factor:", sc.ScaleFactor())
				}
			case "i":
				field = true
				if ti, ok := win.(platform.TextInput); ok {
					ti.SetPreeditInline(true)
					r := fieldRect()
					ti.SetTextInputRect(image.Rect(r.Min.X+8, r.Min.Y+4, r.Min.X+10, r.Max.Y-4))
				}
				fmt.Println("text field on: type (IME ok); Escape quits")
				redrawField()
			}
		}
	}
	return nil
}
