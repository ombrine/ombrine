package recorder

import (
	"testing"
	"time"
)

// A recording that failed ends its worker when the page goes away
// (Config.Done) even if the page never calls Stop: a closed page does
// not run the error event whose handler stops the recorder, and the
// worker used to wait for Stop for ever, keeping the page.
func TestFailedRecorderEndsWithPage(t *testing.T) {
	stream, fd := newStream(0, 1)
	f := avFormat(t, "", false, true)
	ev := newEvents()
	page := make(chan struct{})
	r, err := Start(stream, Config{Format: f, MaxBuffered: 1000, AudioBitrate: 128000, Done: page}, ev.notify)
	if err != nil {
		t.Fatal(err)
	}
	fd.run(300 * time.Millisecond)
	ev.waitFor(t, EventError) // nobody takes the data: the buffer fills
	close(page)
	done := make(chan struct{})
	go func() { r.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		r.Stop()
		t.Fatal("the worker of a failed recording outlived its page")
	}
}
