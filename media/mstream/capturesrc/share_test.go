package capturesrc

import (
	"sync"
	"testing"
	"time"

	"browser/media/mstream"
	"browser/platform"
	"browser/platform/headless"
)

func fakeCamera(t *testing.T) platform.DeviceInfo {
	t.Helper()
	devs, err := platform.Devices()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devs {
		if d.Kind == platform.VideoInput {
			return d
		}
	}
	t.Fatal("no fake camera")
	return platform.DeviceInfo{}
}

// busyBackend refuses a second streaming open of a camera while one is
// open, as V4L2 does (EBUSY).
type busyBackend struct {
	*headless.CaptureSet
	mu    sync.Mutex
	open  int
	opens int
}

type busyCap struct {
	platform.VideoCapture
	b    *busyBackend
	once sync.Once
}

func (c *busyCap) Close() error {
	c.once.Do(func() {
		c.b.mu.Lock()
		c.b.open--
		c.b.mu.Unlock()
	})
	return c.VideoCapture.Close()
}

func (b *busyBackend) OpenCamera(id string, f platform.VideoFormat) (platform.VideoCapture, error) {
	b.mu.Lock()
	if b.open > 0 {
		b.mu.Unlock()
		return nil, platform.ErrDeviceBusy
	}
	b.open++
	b.opens++
	b.mu.Unlock()
	c, err := b.CaptureSet.OpenCamera(id, f)
	if err != nil {
		b.mu.Lock()
		b.open--
		b.mu.Unlock()
		return nil, err
	}
	return &busyCap{VideoCapture: c, b: b}, nil
}

func busySet(t *testing.T) (*busyBackend, *headless.ManualClock) {
	t.Helper()
	clk := headless.NewManualClock(t0)
	s, err := headless.NewCaptureSet(headless.CaptureOptions{Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	b := &busyBackend{CaptureSet: s}
	t.Cleanup(platform.SetCaptureBackend(b))
	return b, clk
}

func (b *busyBackend) counts() (open, opens int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open, b.opens
}

// TestSharedCamera: a second getUserMedia on an open camera shares the
// device (Chromium) instead of failing with NotReadableError; its
// constraints are met by scaling the current format, each user ends on
// its own, and the device closes with the last one.
func TestSharedCamera(t *testing.T) {
	b, clk := busySet(t)
	cam := fakeCamera(t)
	var s Sources
	src1, err := s.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatal(err)
	}
	t1 := mstream.NewTrack(src1)
	if st := t1.Settings(); st.Width != 640 || st.Height != 480 {
		t.Fatalf("first track %+v", st)
	}
	src2, err := s.Camera(cam, parse(t, map[string]any{"width": 320.0, "height": 240.0}))
	if err != nil {
		t.Fatalf("second open of a busy camera: %v", err)
	}
	t2 := mstream.NewTrack(src2)
	if st := t2.Settings(); st.Width != 320 || st.Height != 240 || st.ResizeMode != mstream.ResizeCropAndScale {
		t.Fatalf("second track %+v", st)
	}
	// an exact size above the open format cannot be met while shared
	if _, err := s.Camera(cam, parse(t, map[string]any{"width": map[string]any{"exact": 1280.0}})); err == nil {
		t.Fatal("exact 1280 on a camera open at 640x480 succeeded")
	} else if oe, ok := err.(*mstream.OverconstrainedError); !ok || oe.Constraint != "width" {
		t.Fatalf("error %v", err)
	}
	if open, opens := b.counts(); open != 1 || opens != 1 {
		t.Fatalf("device opened %d times, %d open", opens, open)
	}
	if n := SharedCameraUsers(cam.ID); n != 2 {
		t.Fatalf("%d users", n)
	}
	var f1, f2 frames
	t1.AddVideoSink(&f1)
	t2.AddVideoSink(&f2)
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(time.Second)
	waitFor(t, func() bool { return f1.n() > 10 && f2.n() > 10 })
	f2.mu.Lock()
	sz := f2.sizes[len(f2.sizes)-1]
	f2.mu.Unlock()
	if sz != [2]int{320, 240} {
		t.Fatalf("second track frames %v", sz)
	}
	// applyConstraints cannot switch a shared device: the track scales
	if oe := t1.ApplyConstraints(parse(t, map[string]any{"width": map[string]any{"ideal": 1280.0}, "height": map[string]any{"ideal": 720.0}})); oe != nil {
		t.Fatal(oe)
	}
	if _, opens := b.counts(); opens != 1 {
		t.Fatal("shared camera reopened by applyConstraints")
	}
	if st := t1.Settings(); st.Width > 640 {
		t.Fatalf("shared track grew to %+v", st)
	}
	ended2 := false
	t2.OnEnded(func() { ended2 = true })
	t1.Stop()
	if t2.ReadyState() != mstream.Live || ended2 {
		t.Fatal("stopping one user ended the other")
	}
	if open, _ := b.counts(); open != 1 {
		t.Fatal("device closed while still used")
	}
	n := f2.n()
	clk.Advance(time.Second)
	waitFor(t, func() bool { return f2.n() > n+10 })
	t2.Stop()
	if open, _ := b.counts(); open != 0 {
		t.Fatal("device still open after the last user stopped")
	}
	if SharedCameraUsers(cam.ID) != 0 {
		t.Fatal("hub kept")
	}
	// a fresh open after the close works
	src3, err := s.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatal(err)
	}
	src3.Stop()
}

// TestApplyConstraintsReconfigures: the only user of a camera asking for
// a size its current mode cannot give switches the device format, as
// Chromium does (640x480 -> 1280x720 on the same camera).
func TestApplyConstraintsReconfigures(t *testing.T) {
	b, clk := busySet(t)
	cam := fakeCamera(t)
	src, err := Sources{}.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatal(err)
	}
	tr := mstream.NewTrack(src)
	t.Cleanup(tr.Stop)
	var f frames
	tr.AddVideoSink(&f)
	c := parse(t, map[string]any{"width": map[string]any{"ideal": 1280.0}, "height": map[string]any{"ideal": 720.0}})
	if !tr.WouldReconfigure(c) {
		t.Fatal("WouldReconfigure false")
	}
	if oe := tr.ApplyConstraints(c); oe != nil {
		t.Fatal(oe)
	}
	st := tr.Settings()
	if st.Width != 1280 || st.Height != 720 || st.ResizeMode != mstream.ResizeNone {
		t.Fatalf("settings after applyConstraints %+v", st)
	}
	if open, opens := b.counts(); open != 1 || opens != 2 {
		t.Fatalf("open %d opens %d", open, opens)
	}
	if tr.ReadyState() != mstream.Live {
		t.Fatal("track ended by the reconfiguration")
	}
	clk.WaitSleepers(1, 5*time.Second)
	clk.Advance(time.Second)
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sizes) > 0 && f.sizes[len(f.sizes)-1] == [2]int{1280, 720}
	})
	// asking for what the mode already gives does not reopen
	if tr.WouldReconfigure(parse(t, map[string]any{"width": 1280.0, "height": 720.0, "frameRate": 30.0})) {
		t.Fatal("the current mode would reopen the camera")
	}
	// a clone makes the device shared: no more switching
	cl := tr.Clone()
	if tr.WouldReconfigure(parse(t, map[string]any{"width": 1920.0, "height": 1080.0})) {
		t.Fatal("reconfiguring with a clone alive")
	}
	cl.Stop()
	tr.Stop()
	if open, _ := b.counts(); open != 0 {
		t.Fatal("device left open")
	}
}

// TestSharedCameraUnplug: losing the device ends every user's tracks.
func TestSharedCameraUnplug(t *testing.T) {
	set, _ := fakeSet(t)
	cam := fakeCamera(t)
	var tracks []*mstream.Track
	for i := 0; i < 3; i++ {
		src, err := Sources{}.Camera(cam, mstream.Constraints{})
		if err != nil {
			t.Fatal(err)
		}
		tracks = append(tracks, mstream.NewTrack(src))
	}
	if n := set.OpenCount(headless.FakeCameraID); n != 1 {
		t.Fatalf("%d opens", n)
	}
	set.Unplug(headless.FakeCameraID)
	waitFor(t, func() bool {
		for _, tr := range tracks {
			if tr.ReadyState() != mstream.Ended {
				return false
			}
		}
		return true
	})
	for _, tr := range tracks {
		if tr.StoppedLocally() {
			t.Fatal("unplug reported as a local stop")
		}
	}
	if SharedCameraUsers(cam.ID) != 0 {
		t.Fatal("hub kept after unplug")
	}
	set.Plug(headless.FakeCameraID)
}

// TestOpenRetriesBusy: a camera still held by a closing capture is
// waited for (bounded) instead of failing at once.
func TestOpenRetriesBusy(t *testing.T) {
	b, _ := busySet(t)
	cam := fakeCamera(t)
	held, err := b.OpenCamera(cam.ID, platform.VideoFormat{Width: 640, Height: 480, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		held.Close()
	}()
	src, err := Sources{}.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatalf("open after release: %v", err)
	}
	src.Stop()
}

// TestSharedCameraNotAcrossBackends: a camera left open on a previous
// capture backend is not shared with requests on the new one.
func TestSharedCameraNotAcrossBackends(t *testing.T) {
	fakeSet(t)
	cam := fakeCamera(t)
	old, err := Sources{}.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Stop()
	set2, _ := fakeSet(t)
	src, err := Sources{}.Camera(cam, mstream.Constraints{})
	if err != nil {
		t.Fatal(err)
	}
	tr := mstream.NewTrack(src)
	if n := set2.OpenCount(headless.FakeCameraID); n != 1 {
		t.Fatalf("new backend opened %d times", n)
	}
	set2.Unplug(headless.FakeCameraID)
	waitFor(t, func() bool { return tr.ReadyState() == mstream.Ended })
	set2.Plug(headless.FakeCameraID)
}
