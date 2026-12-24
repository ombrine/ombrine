package androidenv

import (
	"errors"
	"os"
	"testing"
	"time"
)

type fakeStarter struct{ stops int }

func (f *fakeStarter) StartMedia(size int, test bool) (*os.File, *os.File, error) {
	return nil, nil, errors.New("fake")
}
func (f *fakeStarter) StopMedia() { f.stops++ }

// The hook runs registered functions once, when the starter arrives, and
// StartMedia fails rather than waits outside the shell.
func TestMediaStarterHook(t *testing.T) {
	if Active() {
		t.Skip("running under the shell")
	}
	if _, _, err := StartMedia(1<<20, false, time.Second); !errors.Is(err, ErrNoShell) {
		t.Fatalf("outside the shell: %v", err)
	}
	StopMedia() // no starter: no-op

	ran := 0
	OnMediaStarter(func() { ran++ })
	if ran != 0 {
		t.Fatal("ran before the starter")
	}
	f := &fakeStarter{}
	SetMediaStarter(nil)
	SetMediaStarter(f)
	if ran != 1 {
		t.Fatalf("ran %d times", ran)
	}
	SetMediaStarter(&fakeStarter{}) // ignored
	OnMediaStarter(func() { ran++ })
	if ran != 2 {
		t.Fatalf("late registration ran %d times", ran)
	}
	StopMedia()
	if f.stops != 1 {
		t.Fatal("StopMedia not passed on")
	}
}
