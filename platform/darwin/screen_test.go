package darwin

import (
	"image"
	"testing"
)

func TestScreenFromCocoa(t *testing.T) {
	// 1440x900 pt Retina primary screen: 25 pt menu bar, 70 pt Dock at
	// the bottom; window 800x600 pt at x=100, 50 pt below the menu bar
	frame := Rect{0, 0, 1440, 900}
	visible := Rect{0, 70, 1440, 805}
	win := Rect{100, 900 - 25 - 50 - 600, 800, 600}
	si, ok := ScreenFromCocoa(900, frame, visible, win, 2)
	if !ok {
		t.Fatal("not ok")
	}
	if si.Monitor != image.Rect(0, 0, 2880, 1800) || si.Work != image.Rect(0, 50, 2880, 1660) ||
		si.Frame != image.Rect(200, 150, 1800, 1350) {
		t.Fatalf("got %+v", si)
	}
	// secondary screen above the primary one: negative top in desktop coordinates
	si, ok = ScreenFromCocoa(900, Rect{0, 900, 1920, 1080}, Rect{}, Rect{}, 1)
	if !ok || si.Monitor != image.Rect(0, -1080, 1920, 0) || si.Work != si.Monitor || !si.Frame.Empty() {
		t.Fatalf("got %+v %v", si, ok)
	}
	if _, ok := ScreenFromCocoa(900, Rect{}, visible, win, 2); ok {
		t.Fatal("empty frame reported")
	}
}
