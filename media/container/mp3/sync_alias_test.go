package mp3

import "testing"

// sync scans a 64 KiB view of the shared window; chainAt reloading the
// window for a candidate near the view's end (its next header lies past
// it) overwrote the view in place, so the rest of it was scanned with
// bytes from elsewhere and a real stream starting there was missed.
func TestSyncAfterWindowReload(t *testing.T) {
	stream := longStream(t, 400)
	fs := frames(t, stream)
	const p = 64<<10 - 300 // false candidate: next header past the view
	data := make([]byte, p)
	data = append(data, fs[0][:4]...) // a header followed by junk
	for len(data) < p+100 {
		data = append(data, 0x55)
	}
	data = append(data, stream...)
	d := &Demuxer{w: window{src: newSrc(data)}}
	got, err := d.sync(0, 1<<20, false)
	if err != nil || got != p+100 {
		t.Fatalf("sync = %d, %v; want %d", got, err, p+100)
	}
}
