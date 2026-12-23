package mse_test

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"runtime"
	"testing"
	"time"

	"browser/media"
	_ "browser/media/all"
	"browser/media/mse"
	"browser/media/support"
)

// customParser lets FuzzMSECodedFrameExtremes deliver arbitrary init segments
// (including track ID/kind swaps) and extreme timestamps/durations directly
// through SourceBuffer.Append.
type customParser struct {
	initTracks []media.Track
	initDur    time.Duration
	samples    []media.Sample
	emitInit   bool
}

func (p *customParser) Reset() {}

func (p *customParser) Append(b []byte, h media.SegmentHandler) error {
	if p.emitInit {
		if err := h.InitSegment(p.initTracks, p.initDur); err != nil {
			return err
		}
	}
	if len(p.samples) > 0 {
		if err := h.Samples(p.samples); err != nil {
			return err
		}
	}
	return nil
}

func checkSourceBufferInvariants(t *testing.T, sb *mse.SourceBuffer) {
	t.Helper()
	if b := sb.Bytes(); b < 0 {
		t.Fatalf("negative SourceBuffer.Bytes(): %d", b)
	}
	for _, tb := range sb.TrackBuffers() {
		if cfg := tb.Config(); cfg != nil && cfg.Kind != tb.Kind() {
			t.Fatalf("TrackBuffer kind mismatch: buffer kind=%v, cfg kind=%v (codec=%q id=%d)",
				tb.Kind(), cfg.Kind, cfg.Codec, cfg.ID)
		}
		if tb.Bytes() < 0 {
			t.Fatalf("negative TrackBuffer.Bytes(): %d", tb.Bytes())
		}
		rs := tb.Ranges()
		for i := range rs {
			if rs[i].End <= rs[i].Start {
				t.Fatalf("invalid TrackBuffer range [%v, %v)", rs[i].Start, rs[i].End)
			}
			if i > 0 && rs[i].Start <= rs[i-1].End {
				t.Fatalf("non-normalized TrackBuffer ranges: %v", rs)
			}
		}
		r := tb.NewReader()
		r.Seek(0)
		for i := 0; ; i++ {
			_, _, st := r.Next()
			if st != mse.ReadOK {
				break
			}
			if i > 200000 {
				r.Close()
				t.Fatal("TrackBuffer Reader does not terminate")
			}
		}
		r.Close()
	}
	for _, ended := range []bool{false, true} {
		rs := sb.Buffered(ended)
		for i := range rs {
			if rs[i].End <= rs[i].Start {
				t.Fatalf("invalid Buffered(%v) range [%v, %v)", ended, rs[i].Start, rs[i].End)
			}
			if i > 0 && rs[i].Start <= rs[i-1].End {
				t.Fatalf("non-normalized Buffered(%v) ranges: %v", ended, rs)
			}
		}
	}
}

// FuzzMSECodedFrameExtremes exercises interleaved init segments (including
// track ID/kind swaps), extreme timestamps/durations near int64 limits,
// sequence/segments mode transitions, append windows, removals, and eviction.
func FuzzMSECodedFrameExtremes(f *testing.F) {
	// Seed 1: track ID/kind swap across two init segments
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	// Seed 2: extreme duration / PTS overflow
	f.Add([]byte{1, 0xff, 0xff, 0xff, 0xff, 0x7f, 0x7f, 2, 3, 4, 5, 6})
	// Seed 3: sequence mode + extreme TimestampOffset + remove
	f.Add([]byte{6, 1, 3, 0xff, 1, 0xff, 0xff, 5, 0, 10, 4, 0, 5})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 4096 {
			return
		}
		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("mse FuzzMSECodedFrameExtremes hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		cp := &customParser{}
		fmtObj := &media.ContainerFormat{
			Name:             "fuzz-mse",
			NewSegmentParser: func() media.SegmentParser { return cp },
		}
		sb := mse.New("video/webm", nil, fmtObj)
		sb.Quota = 1 << 16

		vidTrack := func(id int) media.Track {
			return media.Track{ID: id, Kind: media.KindVideo, Codec: media.CodecVP9, Width: 16, Height: 16}
		}
		audTrack := func(id int) media.Track {
			return media.Track{
				ID: id, Kind: media.KindAudio, Codec: media.CodecOpus,
				SampleRate: 48000, Channels: 2,
				Config: []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"),
			}
		}

		// Initial init segment: video=1, audio=2
		cp.emitInit = true
		cp.initTracks = []media.Track{vidTrack(1), audTrack(2)}
		cp.initDur = 2 * time.Second
		cp.samples = nil
		if err := sb.Append([]byte{1}); err != nil {
			t.Fatalf("first init failed: %v", err)
		}

		idx := 0
		next := func() byte {
			if idx >= len(data) {
				return 0
			}
			v := data[idx]
			idx++
			return v
		}
		extremeDur := func(sel byte) time.Duration {
			switch sel % 10 {
			case 0:
				return 0
			case 1:
				return time.Duration(next()) * time.Millisecond
			case 2:
				return -time.Duration(next()) * time.Millisecond
			case 3:
				return math.MaxInt64
			case 4:
				return math.MaxInt64 - time.Duration(next())
			case 5:
				return math.MinInt64
			case 6:
				return math.MinInt64 + time.Duration(next())
			case 7:
				return math.MaxInt64 / 2
			case 8:
				return -time.Hour * 2
			default:
				return time.Duration(int8(next())) * time.Second
			}
		}

		for ops := 0; idx < len(data) && ops < 128; ops++ {
			switch next() % 9 {
			case 0: // Interleaved init segment (possibly swapping track IDs/kinds!)
				cp.emitInit = true
				cp.samples = nil
				switch next() % 4 {
				case 0: // Swap IDs: video=2, audio=1
					cp.initTracks = []media.Track{audTrack(1), vidTrack(2)}
				case 1: // New IDs: video=10, audio=20
					cp.initTracks = []media.Track{vidTrack(10), audTrack(20)}
				case 2: // Same IDs: video=1, audio=2
					cp.initTracks = []media.Track{vidTrack(1), audTrack(2)}
				case 3: // Mismatched track count
					cp.initTracks = []media.Track{vidTrack(1)}
				}
				cp.initDur = extremeDur(next())
				_ = sb.Append([]byte{1})
			case 1, 2, 3: // Coded frames with extreme PTS/DTS/Duration
				cp.emitInit = false
				n := 1 + int(next()%4)
				cp.samples = make([]media.Sample, n)
				for i := 0; i < n; i++ {
					tid := 1 + int(next()%2)
					pts := extremeDur(next())
					dts := pts
					if next()&1 != 0 {
						dts = extremeDur(next())
					}
					dur := extremeDur(next())
					cp.samples[i] = media.Sample{
						Track:    tid,
						PTS:      pts,
						DTS:      dts,
						Duration: dur,
						Key:      next()%2 == 0,
						Data:     make([]byte, 1+int(next()%32)),
					}
				}
				if sb.PrepareAppend(64*n) == nil {
					_ = sb.Append([]byte{1})
				}
			case 4: // TimestampOffset
				sb.SetTimestampOffset(extremeDur(next()))
			case 5: // Append window
				ws := extremeDur(next())
				if ws < 0 {
					ws = 0
				}
				we := extremeDur(next())
				if we <= ws {
					we = mse.Infinity
				}
				sb.AppendWindowStart, sb.AppendWindowEnd = ws, we
			case 6: // Remove
				s := extremeDur(next())
				e := extremeDur(next())
				if s < 0 {
					s = 0
				}
				if e > s {
					sb.Remove(s, e)
				}
			case 7: // Mode toggle
				if next()&1 == 0 {
					sb.SetMode(mse.ModeSequence)
				} else {
					sb.SetMode(mse.ModeSegments)
				}
			case 8: // Abort / EOS
				sb.Abort()
				sb.SetEOS(next()&1 == 0)
			}
			checkSourceBufferInvariants(t, sb)
		}
	})
}

func mkMP4Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

// FuzzMSEByteStreams feeds real container byte streams (MP4, WebM, ADTS)
// through mse.SourceBuffer with arbitrary chunking, ChangeType, Reset,
// Remove, and Quota checks.
func FuzzMSEByteStreams(f *testing.F) {
	if b, err := os.ReadFile("../container/mp4/testdata/frag_sidx.mp4"); err == nil && len(b) > 0 {
		f.Add(byte(0), byte(37), b)
	}
	if b, err := os.ReadFile("../container/mp4/testdata/dash_v.mp4"); err == nil && len(b) > 0 {
		f.Add(byte(0), byte(19), b)
	}
	if b, err := os.ReadFile("../container/webm/testdata/vp9_live.webm"); err == nil && len(b) > 0 {
		f.Add(byte(1), byte(23), b)
	}
	if b, err := os.ReadFile("../container/webm/testdata/vp9_opus.webm"); err == nil && len(b) > 0 {
		f.Add(byte(1), byte(41), b)
	}
	if b, err := os.ReadFile("../codec/audio/aac/testdata/sine_8k_mono.aac"); err == nil && len(b) > 0 {
		f.Add(byte(2), byte(17), b[:min(len(b), 4096)])
	}
	// Crafted MP4 init + lying 64-bit mdat seed
	f.Add(byte(0), byte(11), bytes.Join([][]byte{mkMP4Box("ftyp", []byte("isom\x00\x00\x00\x00isom"))}, nil))

	f.Fuzz(func(t *testing.T, mode byte, chunkSeed byte, data []byte) {
		if len(data) == 0 || len(data) > 512<<10 {
			return
		}
		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("mse FuzzMSEByteStreams hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		mimes := []string{
			`video/mp4`,
			`video/webm`,
			`audio/aac`,
		}
		mimeStr := mimes[int(mode)%len(mimes)]
		cf, essence, codecs := support.MSEContainer(mimeStr)
		if cf == nil {
			t.Fatalf("missing MSE container for %s", mimeStr)
		}

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)

		sb := mse.New(essence, codecs, cf)
		sb.Quota = 1 << 20 // 1 MiB quota

		step := 1 + int(chunkSeed%127)
		if mode&8 != 0 {
			step = len(data) // whole buffer
		}
		for off := 0; off < len(data); off += step {
			end := min(len(data), off+step)
			chunk := data[off:end]
			if err := sb.PrepareAppend(len(chunk)); err != nil {
				break
			}
			if err := sb.Append(chunk); err != nil {
				sb.ResetParserState()
				break
			}
			// Occasionally switch type mid-stream (testing ChangeType)
			if mode&16 != 0 && off == step {
				nextMime := mimes[(int(mode)+1)%len(mimes)]
				cf2, ess2, cod2 := support.MSEContainer(nextMime)
				if cf2 != nil {
					sb.ChangeType(ess2, cod2, cf2)
				}
			}
		}
		checkSourceBufferInvariants(t, sb)
		if mode&32 != 0 {
			sb.Remove(0, 500*time.Millisecond)
			checkSourceBufferInvariants(t, sb)
		}
		sb.SetEOS(true)
		checkSourceBufferInvariants(t, sb)

		runtime.ReadMemStats(&msAfter)
		limit := uint64(8<<20) + 64*uint64(max(len(data), 1))
		if delta := msAfter.TotalAlloc - msBefore.TotalAlloc; delta > limit {
			t.Fatalf("memory amplification in MSE %s: %d bytes for %d input (limit %d)", mimeStr, delta, len(data), limit)
		}
	})
}

// FuzzMSETrackRemap exercises interleaved initialization segments with track ID
// reuse/swaps across audio/video kinds, codec changes, and normal timestamps.
func FuzzMSETrackRemap(f *testing.F) {
	f.Add([]byte{0, 0, 1, 2, 3, 4, 5, 6})
	f.Add([]byte{1, 1, 2, 0, 0, 1, 2, 3})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 2048 {
			return
		}
		cp := &customParser{}
		fmtObj := &media.ContainerFormat{
			Name:             "fuzz-mse-remap",
			NewSegmentParser: func() media.SegmentParser { return cp },
		}
		sb := mse.New("video/webm", nil, fmtObj)
		sb.Quota = 1 << 16

		vidTrack := func(id int) media.Track {
			return media.Track{ID: id, Kind: media.KindVideo, Codec: media.CodecVP9, Width: 16, Height: 16}
		}
		audTrack := func(id int) media.Track {
			return media.Track{
				ID: id, Kind: media.KindAudio, Codec: media.CodecOpus,
				SampleRate: 48000, Channels: 2,
				Config: []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00"),
			}
		}

		cp.emitInit = true
		cp.initTracks = []media.Track{vidTrack(1), audTrack(2)}
		cp.initDur = 2 * time.Second
		cp.samples = nil
		if err := sb.Append([]byte{1}); err != nil {
			t.Fatalf("first init failed: %v", err)
		}

		for i := 0; i < len(data) && i < 64; i++ {
			b := data[i]
			switch b % 4 {
			case 0: // Interleaved init segment
				cp.emitInit = true
				cp.samples = nil
				switch (b >> 2) % 4 {
				case 0: // Swap IDs across kinds!
					cp.initTracks = []media.Track{audTrack(1), vidTrack(2)}
				case 1:
					cp.initTracks = []media.Track{vidTrack(10), audTrack(20)}
				case 2:
					cp.initTracks = []media.Track{vidTrack(1), audTrack(2)}
				case 3:
					cp.initTracks = []media.Track{vidTrack(2), audTrack(3)}
				}
				_ = sb.Append([]byte{1})
			case 1, 2: // Normal samples
				cp.emitInit = false
				tid := 1 + int((b>>2)%2)
				pts := time.Duration(i*40) * time.Millisecond
				cp.samples = []media.Sample{{
					Track: tid, PTS: pts, DTS: pts, Duration: 40 * time.Millisecond,
					Key: true, Data: []byte{1, 2, 3, 4},
				}}
				_ = sb.Append([]byte{1})
			case 3:
				sb.Abort()
			}
			checkSourceBufferInvariants(t, sb)
		}
	})
}
