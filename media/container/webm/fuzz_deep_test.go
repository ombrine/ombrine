package webm

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

type webmGen struct {
	b []byte
}

func (g *webmGen) u8() byte {
	if len(g.b) == 0 {
		return 0
	}
	v := g.b[0]
	g.b = g.b[1:]
	return v
}

func (g *webmGen) u16() uint16 { return uint16(g.u8())<<8 | uint16(g.u8()) }

func (g *webmGen) u64() uint64 {
	var v uint64
	for i := 0; i < 8; i++ {
		v = v<<8 | uint64(g.u8())
	}
	return v
}

func (g *webmGen) bytes(n int) []byte {
	if n <= 0 {
		return nil
	}
	if len(g.b) < n {
		out := make([]byte, n)
		copy(out, g.b)
		g.b = nil
		return out
	}
	out := g.b[:n]
	g.b = g.b[n:]
	return out
}

func zlibCompress(in []byte) []byte {
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	_, _ = w.Write(in)
	_ = w.Close()
	return buf.Bytes()
}

func buildStructuredWebM(raw []byte, forMSE bool) []byte {
	g := &webmGen{b: raw}
	docType := "webm"
	if g.u8()&1 != 0 {
		docType = "matroska"
	}
	hdr := ebmlHeader(docType)

	// Info
	tsScale := uint64(defaultTSScale)
	switch g.u8() % 5 {
	case 1:
		tsScale = 1
	case 2:
		tsScale = 1 << 40
	case 3:
		tsScale = 1000
	case 4:
		tsScale = 0
	}
	var infoKids [][]byte
	infoKids = append(infoKids, U(idTimestampScale, tsScale))
	switch g.u8() % 4 {
	case 0:
		infoKids = append(infoKids, Fl(idDuration, float64(g.u16())))
	case 1:
		infoKids = append(infoKids, Fl(idDuration, math.Inf(1)))
	case 2:
		infoKids = append(infoKids, Fl(idDuration, -100))
	}
	infoEl := M(idInfo, infoKids...)

	// Tracks (1..4 normally, occasionally > MaxTracks)
	nTracks := 1 + int(g.u8()%3)
	if g.u8()&0x1f == 0x1f {
		nTracks = 65 + int(g.u8()%6)
	}
	var trackEls [][]byte
	for i := 0; i < nTracks; i++ {
		num := uint64(i + 1)
		var teKids [][]byte
		teKids = append(teKids, U(idTrackNumber, num))
		mode := g.u8() % 6
		switch mode {
		case 0: // VP9 video
			teKids = append(teKids, U(idTrackType, 1), Str(idCodecID, "V_VP9"),
				M(idVideo, U(idPixelWidth, 64), U(idPixelHeight, 64)))
		case 1: // Opus audio
			head := []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")
			teKids = append(teKids, U(idTrackType, 2), Str(idCodecID, "A_OPUS"),
				M(idCodecPrivate, head),
				M(idAudio, Fl(idSamplingFrequency, 48000), U(idChannels, 2)))
		case 2: // H264 with header stripping
			stripLen := 1 + int(g.u8()%64)
			stripBytes := bytes.Repeat([]byte{0x00, 0x00, 0x00, 0x01}, (stripLen+3)/4)[:stripLen]
			var encs [][]byte
			nEnc := 1 + int(g.u8()%4) // up to maxEncodings (4)
			for e := 0; e < nEnc; e++ {
				encs = append(encs, M(idContentEncoding,
					U(idContentEncodingOrder, uint64(e)),
					U(idContentEncodingScope, 1),
					U(idContentEncodingType, 0),
					M(idContentCompression, U(idContentCompAlgo, 3), M(idContentCompSettings, stripBytes))))
			}
			teKids = append(teKids, U(idTrackType, 1), Str(idCodecID, "V_MPEG4/ISO/AVC"),
				M(idVideo, U(idPixelWidth, 32), U(idPixelHeight, 32)),
				M(idContentEncodings, encs...))
		case 3: // WebVTT text with zlib compression!
			teKids = append(teKids, U(idTrackType, 0x11), Str(idCodecID, "D_WEBVTT/SUBTITLES"),
				M(idContentEncodings, M(idContentEncoding,
					U(idContentEncodingScope, 3), // frames + private
					U(idContentEncodingType, 0),
					M(idContentCompression, U(idContentCompAlgo, 0)))))
		case 4: // Vorbis with zlib CodecPrivate
			if g.u8()&1 != 0 {
				zpriv := zlibCompress(bytes.Repeat([]byte{'A'}, 4096))
				teKids = append(teKids, U(idTrackType, 2), Str(idCodecID, "A_VORBIS"),
					M(idCodecPrivate, zpriv),
					M(idContentEncodings, M(idContentEncoding,
						U(idContentEncodingScope, 2),
						U(idContentEncodingType, 0),
						M(idContentCompression, U(idContentCompAlgo, 0)))))
			} else {
				teKids = append(teKids, U(idTrackType, 2), Str(idCodecID, "A_VORBIS"))
			}
		default: // AV1
			teKids = append(teKids, U(idTrackType, 1), Str(idCodecID, "V_AV1"),
				M(idCodecPrivate, []byte{0x81, 0x04, 0x0c, 0x00}),
				M(idVideo, U(idPixelWidth, 16), U(idPixelHeight, 16)))
		}
		if g.u8()&3 == 0 {
			teKids = append(teKids, U(idDefaultDuration, uint64(g.u16())*1000))
		}
		if g.u8()&7 == 0 {
			teKids = append(teKids, Fl(idTrackTimestampScale, float64(1+g.u8()%10)))
		}
		trackEls = append(trackEls, M(idTrackEntry, teKids...))
	}
	tracksEl := M(idTracks, trackEls...)

	// Optional SeekHead (including lying huge positions)
	var segKids [][]byte
	if !forMSE && g.u8()&1 != 0 {
		pos := uint64(g.u16())
		if g.u8()&7 == 0 {
			pos = (1 << 55) + uint64(g.u16())
		}
		sh := M(idSeekHead,
			M(idSeek, U(idSeekID, idCues), U(idSeekPosition, pos)),
			M(idSeek, U(idSeekID, idInfo), U(idSeekPosition, uint64(g.u8()))))
		segKids = append(segKids, sh)
	}
	segKids = append(segKids, infoEl, tracksEl)

	// Clusters
	nClusters := 1 + int(g.u8()%3)
	for ci := 0; ci < nClusters; ci++ {
		var clKids [][]byte
		clTS := uint64(ci*1000 + int(g.u8()))
		if g.u8()&0x1f == 0x1f {
			clTS = g.u64()
		}
		if g.u8()&0x0f != 0 { // occasionally omit Timestamp
			clKids = append(clKids, U(idTimestamp, clTS))
		}
		nBlocks := 1 + int(g.u8()%6)
		for bi := 0; bi < nBlocks; bi++ {
			tnum := 1 + int(g.u8())%min(nTracks, 64)
			rel := int16(g.u16())
			lacing := g.u8() & 3
			flags := byte(0x80) | (lacing << 1)
			if g.u8()&1 == 0 {
				flags &^= 0x80
			}
			var payload []byte
			switch lacing {
			case 0: // no lacing
				if g.u8()&3 == 0 {
					// zlib-compressible blob for text track testing
					payload = zlibCompress(bytes.Repeat([]byte{'Z'}, 1024+int(g.u8())*64))
				} else {
					payload = g.bytes(int(g.u8()%32) + 1)
				}
			case 2: // fixed lacing (up to 256 zero-byte or small frames!)
				cnt := g.u8()
				frameLen := int(g.u8() % 4)
				payload = append([]byte{cnt}, g.bytes(frameLen*(int(cnt)+1))...)
			case 1: // Xiph lacing
				cnt := g.u8() % 16
				payload = append(payload, cnt)
				for k := 0; k < int(cnt); k++ {
					payload = append(payload, g.u8()%8)
				}
				payload = append(payload, g.bytes(int(cnt)*8+8)...)
			case 3: // EBML lacing
				cnt := g.u8() % 8
				payload = append(payload, cnt)
				if cnt > 0 {
					payload = append(payload, 0x82) // size 2
					for k := 1; k < int(cnt); k++ {
						payload = append(payload, 0xbf) // delta 0
					}
					payload = append(payload, g.bytes((int(cnt)+1)*2)...)
				}
			}
			if g.u8()&1 == 0 {
				clKids = append(clKids, simpleBlock(tnum, rel, flags, payload))
			} else {
				var extras [][]byte
				if g.u8()&1 != 0 {
					extras = append(extras, U(idBlockDuration, uint64(g.u16())))
				}
				if g.u8()&1 != 0 {
					extras = append(extras, U(idReferenceBlock, 0))
				}
				if g.u8()&1 != 0 {
					extras = append(extras, U(idDiscardPadding, uint64(g.u16())))
				}
				clKids = append(clKids, blockGroup(tnum, rel, payload, extras...))
			}
		}
		if g.u8()&1 != 0 {
			segKids = append(segKids, MU(idCluster, clKids...))
		} else {
			segKids = append(segKids, M(idCluster, clKids...))
		}
	}

	// Optional Cues
	if !forMSE && g.u8()&1 != 0 {
		var cues [][]byte
		nCues := 1 + int(g.u8()%8)
		for i := 0; i < nCues; i++ {
			cues = append(cues, M(idCuePoint,
				U(idCueTime, uint64(g.u16())),
				M(idCueTrackPositions, U(idCueTrack, 1), U(idCueClusterPosition, uint64(g.u16())))))
		}
		segKids = append(segKids, M(idCues, cues...))
	}

	var seg []byte
	if g.u8()&1 != 0 {
		seg = MU(idSegment, segKids...)
	} else {
		seg = M(idSegment, segKids...)
	}
	return cat(hdr, seg)
}

func checkWebMMemDelta(t *testing.T, delta uint64, inputLen int, phase string) {
	limit := uint64(4<<20) + 64*uint64(max(inputLen, 1))
	if delta > limit {
		t.Fatalf("memory amplification in %s: allocated %d bytes for %d-byte input (limit %d)", phase, delta, inputLen, limit)
	}
}

// FuzzDeepStructured tests structure-aware WebM/Matroska files with
// unknown-size Segments/Clusters, ContentEncodings, lacing, Cues/SeekHead,
// sample-byte bounds, memory bounds, and wall-clock limits.
func FuzzDeepStructured(f *testing.F) {
	f.Add([]byte{0, 0, 0, 2, 0, 0, 0, 0, 2, 0xff, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0, 1, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0, 1, 0, 4, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	m, _ := filepath.Glob("testdata/*.webm")
	m2, _ := filepath.Glob("testdata/*.mkv")
	for _, p := range append(m, m2...) {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 && len(b) <= 256<<10 {
			f.Add(append([]byte{1}, b...))
		}
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 || len(raw) > 512<<10 {
			return
		}
		var data []byte
		if raw[0]&3 == 1 {
			data = raw[1:]
		} else {
			data = buildStructuredWebM(raw[1:], false)
		}
		if len(data) == 0 || len(data) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("webm FuzzDeepStructured hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		start := time.Now()

		d, err := Open(newMem(data))
		if err != nil {
			runtime.ReadMemStats(&msAfter)
			checkWebMMemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc, len(data), "Open error")
			return
		}
		tracks := d.Tracks()
		if len(tracks) > media.MaxTracks {
			t.Fatalf("too many tracks %d", len(tracks))
		}
		if dur := d.Duration(); dur < 0 {
			t.Fatalf("negative duration %v", dur)
		}

		for i := 0; ; i++ {
			if i&63 == 63 && time.Since(start) > 3*time.Second {
				t.Fatalf("ReadSample too slow (%v after %d samples)", time.Since(start), i)
			}
			s, err := d.ReadSample()
			if err == io.EOF {
				break
			}
			if errors.Is(err, media.ErrNeedMore) {
				t.Fatalf("ErrNeedMore on complete source")
			}
			if err != nil {
				break
			}
			if len(s.Data) > media.MaxSampleSize {
				t.Fatalf("oversized sample %d", len(s.Data))
			}
			if s.Duration < 0 || s.DiscardPadding < 0 {
				t.Fatalf("negative duration/padding: dur=%v pad=%v", s.Duration, s.DiscardPadding)
			}
			// (header stripping adds up to 256 bytes per frame and zlib
			// text frames inflate: the sum may exceed the input, each
			// frame and each block is bounded, see parseBlock)
			if len(s.Data) > max(len(data)+256, maxZlibFrame) {
				t.Fatalf("frame of %d bytes from %d bytes", len(s.Data), len(data))
			}
			if i > 4*len(data)+4096 {
				t.Fatalf("unbounded sample count %d from %d bytes", i, len(data))
			}
		}

		for _, target := range []time.Duration{-time.Second, 0, time.Second, d.Duration() / 2, math.MaxInt64 / 2} {
			if d.Seek(target) == nil {
				for j := 0; j < 16; j++ {
					if _, err := d.ReadSample(); err != nil {
						break
					}
				}
			}
		}

		runtime.ReadMemStats(&msAfter)
		checkWebMMemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc, len(data), "Open+Demux+Seek")
	})
}

type deepWebMSink struct {
	inits      int
	sampleCnt  int
	totalBytes int64
	sig        []string
}

func (s *deepWebMSink) InitSegment(t []media.Track, d time.Duration) error {
	s.inits++
	s.sig = append(s.sig, "I")
	return nil
}

func (s *deepWebMSink) Samples(smp []media.Sample) error {
	for _, x := range smp {
		s.sampleCnt++
		s.totalBytes += int64(len(x.Data))
		s.sig = append(s.sig, x.PTS.String())
	}
	return nil
}

// FuzzDeepMSEInterleaved exercises the WebM SegmentParser with interleaved
// init and media segments, unknown-size clusters, chunked differential checks,
// sample-byte bounds, and memory bounds.
func FuzzDeepMSEInterleaved(f *testing.F) {
	f.Add([]byte{0, 13, 0, 0, 2, 0, 0, 0, 0, 2, 0xff, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0, 7, 1, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	if b, err := os.ReadFile("testdata/vp9_live.webm"); err == nil && len(b) > 0 {
		f.Add(append([]byte{1, 19}, b...))
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) < 2 || len(raw) > 512<<10 {
			return
		}
		chunkSeed := raw[1]
		var stream []byte
		if raw[0]&3 == 1 {
			stream = raw[2:]
		} else {
			mid := 2 + (len(raw)-2)/2
			s1 := buildStructuredWebM(raw[2:mid], true)
			s2 := buildStructuredWebM(raw[mid:], true)
			stream = append(s1, s2...)
		}
		if len(stream) == 0 || len(stream) > 2<<20 {
			return
		}

		timer := time.AfterFunc(10*time.Second, func() {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("webm FuzzDeepMSEInterleaved hang:\n" + string(buf[:n]))
		})
		defer timer.Stop()

		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)

		whole := &deepWebMSink{}
		pw := NewSegmentParser()
		errW := pw.Append(stream, whole)

		if whole.totalBytes > int64(len(stream))+256*int64(whole.sampleCnt)+maxZlibFrame*int64(whole.sampleCnt) {
			t.Fatalf("MSE demuxed bytes (%d) from %d input bytes, %d samples", whole.totalBytes, len(stream), whole.sampleCnt)
		}

		runtime.ReadMemStats(&msAfter)
		checkWebMMemDelta(t, msAfter.TotalAlloc-msBefore.TotalAlloc, len(stream), "SegmentParser.Append")

		chunked := &deepWebMSink{}
		pc := NewSegmentParser()
		var errC error
		step := 1 + int(chunkSeed%63)
		for off := 0; off < len(stream) && errC == nil; off += step {
			end := min(len(stream), off+step)
			errC = pc.Append(stream[off:end], chunked)
		}
		if (errW == nil) != (errC == nil) {
			t.Fatalf("whole err %v != chunked err %v", errW, errC)
		}
		if errW == nil && (whole.inits != chunked.inits || whole.sampleCnt != chunked.sampleCnt) {
			t.Fatalf("whole (%d inits, %d samples) != chunked (%d inits, %d samples)",
				whole.inits, whole.sampleCnt, chunked.inits, chunked.sampleCnt)
		}
		pc.Reset()
		_ = pc.Append(stream[:min(len(stream), 64)], &deepWebMSink{})
	})
}
