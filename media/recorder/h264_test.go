package recorder

import (
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
	"browser/media/container/mp4"

	_ "browser/media/codec/video/hw/all" // hardware / OS encoders, when the host has them
)

// TestRecordH264 records H.264 into Matroska when the host has an H.264
// encoder (VA-API, Media Foundation, VideoToolbox).
func TestRecordH264(t *testing.T) {
	if !h264Available() {
		t.Skipf("no H.264 encoder here:\n%s", hw.Describe())
	}
	t.Logf("codec backends:\n%s", hw.Describe())
	stream, fd := newStream(1, 0)
	f := avFormat(t, "video/webm;codecs=h264", true, false)
	if f.MimeType != "video/x-matroska;codecs=avc1" || f.DocType != "matroska" {
		t.Fatalf("format %+v", f)
	}
	file, ev := record(t, stream, Config{Format: f, VideoBitrate: 500000}, func(r *Recorder) { fd.run(700 * time.Millisecond) })
	for _, e := range ev.evs {
		if e.Kind == EventError {
			t.Fatalf("error: %v", e.Err)
		}
	}
	d := decode(t, file)
	if len(d.tracks) != 1 || d.tracks[0].Codec != media.CodecH264 {
		t.Fatalf("tracks %+v", d.tracks)
	}
	if _, err := h264.ParseAVCConfig(d.tracks[0].Config); err != nil {
		t.Fatalf("avcC %x: %v", d.tracks[0].Config, err)
	}
	ss := d.samples[d.tracks[0].ID]
	if len(ss) < 10 || !ss[0].Key {
		t.Fatalf("%d samples", len(ss))
	}
	for i, s := range ss {
		if _, err := h264.SplitNALs(nil, s.Data, h264.AVCC4, 4096, 16<<20); err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
	}
}

// TestRecordMP4 records H.264 and Opus into fragmented MP4 when the host
// has an H.264 encoder.
func TestRecordMP4(t *testing.T) {
	if !mp4Available() {
		t.Skip("no H.264 encoder here")
	}
	stream, fd := newStream(1, 2)
	f := avFormat(t, "video/mp4", true, true)
	if f.MimeType != "video/mp4;codecs=avc1,opus" || f.Container != MP4 {
		t.Fatalf("format %+v", f)
	}
	for _, sliced := range []bool{false, true} {
		cfg := Config{Format: f, VideoBitrate: 500000, AudioBitrate: 64000}
		if sliced {
			cfg.Timeslice = 100 * time.Millisecond
		}
		ev := newEvents()
		r, err := Start(stream, cfg, ev.notify)
		if err != nil {
			t.Fatal(err)
		}
		var file []byte
		go fd.run(700 * time.Millisecond)
		deadline := time.After(5 * time.Second)
	loop:
		for {
			select {
			case e := <-ev.ch:
				switch e.Kind {
				case EventData:
					file = append(file, r.Take()...)
				case EventError:
					t.Fatalf("error: %v", e.Err)
				case EventStopped:
					break loop
				}
			case <-time.After(800 * time.Millisecond):
				r.Stop()
			case <-deadline:
				t.Fatal("timeout")
			}
		}
		file = append(file, r.Take()...)
		r.Wait()
		d, err := mp4.Open(memSource(file))
		if err != nil {
			t.Fatalf("sliced %v: open: %v", sliced, err)
		}
		tr := d.Tracks()
		if len(tr) != 2 || tr[0].Codec != media.CodecH264 || tr[1].Codec != media.CodecOpus || tr[1].Channels != 2 {
			t.Fatalf("tracks %+v", tr)
		}
		counts := map[int]int{}
		for i := 0; i < 10000; i++ {
			s, err := d.ReadSample()
			if err != nil {
				break
			}
			counts[s.Track]++
		}
		if counts[tr[0].ID] < 10 || counts[tr[1].ID] < 8 {
			t.Fatalf("sliced %v: samples %v", sliced, counts)
		}
	}
}
