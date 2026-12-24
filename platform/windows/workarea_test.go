package windows

import (
	"image"
	"testing"

	"browser/platform/internal/ptypes"
)

func TestFitToWork(t *testing.T) {
	work := image.Rect(0, 0, 1920, 1008) // 1080p minus the taskbar
	for _, c := range []struct{ in, want image.Rectangle }{
		{image.Rect(100, 100, 900, 700), image.Rect(100, 100, 900, 700)},       // fits
		{image.Rect(160, 150, 1460, 1010), image.Rect(160, 148, 1460, 1008)},   // moved up
		{image.Rect(50, 40, 2050, 1440), image.Rect(0, 0, 1920, 1008)},         // shrunk
		{image.Rect(-30, -20, 770, 580), image.Rect(0, 0, 800, 600)},           // moved in
		{image.Rect(1500, 900, 2300, 1500), image.Rect(1120, 408, 1920, 1008)}, // moved left/up
		{image.Rect(10, 10, 20, 20), image.Rect(10, 10, 20, 20)},
	} {
		if got := fitToWork(c.in, work); got != c.want {
			t.Errorf("fitToWork(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	// Second monitor with a negative origin.
	if got := fitToWork(image.Rect(-1800, 0, 200, 1200), image.Rect(-1920, 0, 0, 1040)); got != image.Rect(-1920, 0, 0, 1040) {
		t.Errorf("negative origin: %v", got)
	}
	// Empty work area: unchanged.
	r := image.Rect(1, 2, 3000, 4000)
	if got := fitToWork(r, image.Rectangle{}); got != r {
		t.Errorf("empty work area: %v", got)
	}
}

func TestScreenInfoFrom(t *testing.T) {
	mon := image.Rect(0, 0, 1920, 1080)
	work := image.Rect(0, 0, 1920, 1008) // bottom taskbar, 72 px at 150%
	frame := image.Rect(312, 132, 1608, 948)
	si, ok := screenInfoFrom(mon, work, frame)
	if !ok || si.Monitor != mon || si.Work != work || si.Frame != frame {
		t.Fatalf("got %+v %v", si, ok)
	}
	// second monitor to the left, work area outside the monitor, minimized
	si, ok = screenInfoFrom(image.Rect(-2560, 0, 0, 1440), image.Rect(5000, 0, 6000, 10), image.Rect(-32000, -32000, -31840, -31972))
	if !ok || si.Work != image.Rect(-2560, 0, 0, 1440) || !si.Frame.Empty() {
		t.Fatalf("got %+v %v", si, ok)
	}
	if _, ok := screenInfoFrom(image.Rectangle{}, work, frame); ok {
		t.Fatal("empty monitor reported")
	}
}

func TestQueueCoalescesScreenEvents(t *testing.T) {
	q := newEvQueue()
	for range 100 {
		q.push(ptypes.ScreenEvent{})
	}
	q.mu.Lock()
	n := len(q.items)
	q.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d pending screen events, want 1", n)
	}
}
