package windows

import (
	"image"
	"testing"

	"browser/platform/internal/ptypes"
)

func TestPlacementFrameConversions(t *testing.T) {
	in := insetsFromAdjusted(image.Rect(-8, -31, 8, 8))
	if in != (ptypes.Insets{Left: 8, Top: 31, Right: 8, Bottom: 8}) {
		t.Fatalf("insets = %+v", in)
	}
	c := image.Rect(100, 200, 900, 800)
	f := clientToFrame(c, in)
	if f != image.Rect(92, 169, 908, 808) {
		t.Fatalf("frame = %v", f)
	}
	if got := frameToClient(f, in); got != c {
		t.Fatalf("client = %v", got)
	}
	if got := frameToClient(image.Rect(0, 0, 10, 10), in); got.Dx() > 0 || got.Dy() > 0 {
		t.Fatalf("tiny frame gave client %v", got)
	}
}

func TestWorkspaceOffset(t *testing.T) {
	mon := image.Rect(0, 0, 1920, 1080)
	if got := workspaceOffset(mon, image.Rect(0, 40, 1920, 1080)); got != image.Pt(0, 40) { // taskbar on top
		t.Fatalf("top taskbar offset = %v", got)
	}
	if got := workspaceOffset(mon, image.Rect(60, 0, 1920, 1080)); got != image.Pt(60, 0) { // taskbar on the left
		t.Fatalf("left taskbar offset = %v", got)
	}
	if got := workspaceOffset(mon, image.Rectangle{}); got != (image.Point{}) {
		t.Fatalf("unknown work area offset = %v", got)
	}
}

// showNormalCmd is SW_SHOWNORMAL (swShowNormal is in a windows-only file).
const showNormalCmd = 1

func TestPlacementFrom(t *testing.T) {
	in := ptypes.Insets{Left: 8, Top: 31, Right: 8, Bottom: 8}
	disp := image.Rect(0, 0, 1920, 1080)
	normal := image.Rect(92, 169-40, 908, 808-40) // workspace: taskbar of 40 px on top
	off := image.Pt(0, 40)

	p := placementFrom(showNormalCmd, 0, normal, off, in, false, disp)
	if !p.HasPos || p.X != 100 || p.Y != 200 || p.W != 800 || p.H != 600 || p.Maximized || p.Minimized || p.Display != disp {
		t.Fatalf("normal: %+v", p)
	}
	p = placementFrom(swShowMaximized, 0, normal, off, in, false, disp)
	if !p.Maximized || p.W != 800 || p.X != 100 {
		t.Fatalf("maximized: %+v", p)
	}
	p = placementFrom(swShowMinimized, wpfRestoreToMaximized, normal, off, in, false, disp)
	if !p.Minimized || !p.Maximized {
		t.Fatalf("minimized from maximized: %+v", p)
	}
	p = placementFrom(showNormalCmd, 0, normal, off, in, true, disp)
	if !p.Minimized || p.Maximized {
		t.Fatalf("iconic normal: %+v", p)
	}
	p = placementFrom(showNormalCmd, 0, image.Rect(0, 0, 4, 4), off, in, false, disp)
	if p.HasPos || p.W != 0 {
		t.Fatalf("degenerate rect: %+v", p)
	}
}

func TestFitClientIgnoresSideBorders(t *testing.T) {
	in := ptypes.Insets{Left: 8, Top: 31, Right: 8, Bottom: 8}
	mons := []ptypes.Monitor{{Bounds: image.Rect(0, 0, 1920, 1080), Work: image.Rect(0, 0, 1920, 1040), Primary: true}}
	// a window snug against the left edge keeps its place
	c := image.Rect(1, 100, 801, 700)
	if got := fitClient(c, image.Rectangle{}, mons, in); got != c {
		t.Fatalf("left-edge window moved: %v", got)
	}
	// the title bar stays on screen
	if got := fitClient(image.Rect(100, 0, 900, 600), image.Rectangle{}, mons, in); got.Min.Y != 31 {
		t.Fatalf("title bar off screen: %v", got)
	}
	// a monitor that is gone: back on the primary, bounded
	if got := fitClient(image.Rect(5000, 5000, 7000, 7000), image.Rect(3840, 0, 7680, 2160), mons, in); !got.In(mons[0].Work) || got.Dx() > 1920 {
		t.Fatalf("lost monitor: %v", got)
	}
}
