package mse

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"browser/media"
	"browser/media/container/adts"
	"browser/media/container/mp3"
	"browser/media/container/mp4"
	"browser/media/container/webm"
)

// fakeConfigParser emits init segments with configurable Track.Config sizes
// and 1-byte keyframes so MSE Track.Config accounting can be tested directly.
type fakeConfigParser struct {
	cfgSize int
	pts     time.Duration
}

func (p *fakeConfigParser) Reset() {}
func (p *fakeConfigParser) Append(b []byte, h media.SegmentHandler) error {
	if len(b) == 0 {
		return nil
	}
	switch b[0] {
	case 'I': // init segment carrying cfgSize-byte Track.Config
		tr := media.Track{
			ID:     1,
			Kind:   media.KindVideo,
			Codec:  media.CodecVP9,
			Config: make([]byte, p.cfgSize),
		}
		return h.InitSegment([]media.Track{tr}, 100*time.Second)
	case 'M': // 1-byte keyframe at p.pts
		p.pts += time.Second
		return h.Samples([]media.Sample{{
			Track:    1,
			PTS:      p.pts,
			DTS:      p.pts,
			Duration: time.Second,
			Key:      true,
			Data:     []byte{0x42},
		}})
	case 'D': // frame with extreme DTS = Infinity
		return h.Samples([]media.Sample{{
			Track:    1,
			PTS:      time.Second,
			DTS:      Infinity,
			Duration: time.Second,
			Key:      true,
			Data:     []byte{0x42},
		}})
	}
	return nil
}

// TestSecMSEUnchargedTrackConfigBypass verifies that Track.Config pinned by
// coded frames is accounted against SourceBuffer.Bytes() and Budget.
func TestSecMSEUnchargedTrackConfigBypass(t *testing.T) {
	p := &fakeConfigParser{cfgSize: 1 << 20} // 1 MiB Config per init segment
	fmt := &media.ContainerFormat{
		Name:             "fake-cfg",
		NewSegmentParser: func() media.SegmentParser { return p },
	}
	sb := New("video/mp4", nil, fmt)
	b := NewBudget()
	b.SetLimit(2 << 20) // 2 MiB budget
	sb.SetBudget(b)
	defer sb.Release()

	// Append 5 distinct 1 MiB init segments each followed by a 1-byte keyframe.
	// Without charging Track.Config, 5 MiB is pinned while Budget.Used() < 1 KiB.
	var err error
	for i := 0; i < 5; i++ {
		if err = sb.Append([]byte{'I'}); err != nil {
			break
		}
		if err = sb.Append([]byte{'M'}); err != nil {
			break
		}
	}
	if err == nil && b.Used() < 2<<20 {
		t.Fatalf("pinned 5 MiB of Track.Config across 5 frames while Budget.Used()=%d, sb.Bytes()=%d", b.Used(), sb.Bytes())
	}
}

// TestSecMSEUnchargedParserBuffers verifies that bytes buffered inside a
// SegmentParser (e.g. an incomplete MP4 moov) are charged to Budget.
func TestSecMSEUnchargedParserBuffers(t *testing.T) {
	fmt := &media.ContainerFormat{
		Name:             "mp4",
		NewSegmentParser: func() media.SegmentParser { return mp4.NewSegmentParser() },
	}
	sb := New("video/mp4", nil, fmt)
	b := NewBudget()
	b.SetLimit(512 << 10) // 512 KiB budget
	sb.SetBudget(b)
	defer sb.Release()

	// Construct an incomplete 2 MiB moov box header + 1 MiB of payload.
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:], 2<<20)
	copy(hdr[4:], "moov")
	chunk := bytes.Repeat([]byte{0}, 256<<10)
	if err := sb.Append(hdr[:]); err != nil {
		t.Fatalf("append header: %v", err)
	}
	for i := 0; i < 4; i++ {
		_ = sb.Append(chunk)
	}
	if sb.Charged() < 256<<10 {
		t.Fatalf("SegmentParser buffered 1 MiB incomplete moov while sb.Charged()=%d (Budget.Used()=%d)", sb.Charged(), b.Used())
	}
}

// TestSecMSETrackBufferRetainsBackingArrayAfterRemove verifies that removing
// all frames releases the large frames backing slice instead of retaining it
// uncharged.
func TestSecMSETrackBufferRetainsBackingArrayAfterRemove(t *testing.T) {
	p := &fakeConfigParser{cfgSize: 16}
	fmt := &media.ContainerFormat{
		Name:             "fake-rm",
		NewSegmentParser: func() media.SegmentParser { return p },
	}
	sb := New("video/mp4", nil, fmt)
	defer sb.Release()

	if err := sb.Append([]byte{'I'}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5000; i++ {
		if err := sb.Append([]byte{'M'}); err != nil {
			t.Fatal(err)
		}
	}
	sb.Remove(0, Infinity)
	tb := sb.buffers[1]
	if cap(tb.frames) > 0 {
		t.Fatalf("TrackBuffer retained %d-slot backing array after Remove(0, Infinity)", cap(tb.frames))
	}
}

// TestSecMSEUpperDTSOverflow verifies frames with DTS >= Infinity - time.Second
// are rejected so Reader.Next cannot overflow lastDTS + tol.
func TestSecMSEUpperDTSOverflow(t *testing.T) {
	p := &fakeConfigParser{cfgSize: 16}
	fmt := &media.ContainerFormat{
		Name:             "fake-dts",
		NewSegmentParser: func() media.SegmentParser { return p },
	}
	sb := New("video/mp4", nil, fmt)
	defer sb.Release()

	if err := sb.Append([]byte{'I'}); err != nil {
		t.Fatal(err)
	}
	if err := sb.Append([]byte{'D'}); err != nil {
		t.Fatal(err)
	}
	tb := sb.buffers[1]
	if len(tb.frames) != 0 {
		t.Fatalf("stored frame with extreme DTS=%v (would overflow gap detection)", tb.frames[0].DTS)
	}
}

// TestSecMSEPrepareAppendRejectsNegative verifies PrepareAppend rejects
// negative byte sizes instead of subtracting from the budget.
func TestSecMSEPrepareAppendRejectsNegative(t *testing.T) {
	sb := newSB(t)
	b := NewBudget()
	sb.SetBudget(b)
	defer sb.Release()

	if err := sb.PrepareAppend(-1024); err == nil {
		t.Fatalf("PrepareAppend(-1024) succeeded; Budget.Used()=%d", b.Used())
	}
}

// Minimal EBML helpers for constructing valid WebM segments in MSE tests.
func mseEncID(id uint32) []byte {
	switch {
	case id >= 1<<24:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<16:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<8:
		return []byte{byte(id >> 8), byte(id)}
	}
	return []byte{byte(id)}
}

func mseEncSize(n int) []byte {
	for l := 1; l <= 8; l++ {
		if uint64(n) < 1<<(7*l)-1 {
			b := make([]byte, l)
			v := uint64(n) | 1<<(7*l)
			for i := l - 1; i >= 0; i-- {
				b[i] = byte(v)
				v >>= 8
			}
			return b
		}
	}
	panic("size")
}

func mseEBML(id uint32, parts ...[]byte) []byte {
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	out := append(mseEncID(id), mseEncSize(len(body))...)
	return append(out, body...)
}

func mseEBMLU(id uint32, v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return mseEBML(id, b[i:])
}

func mseWebMInit() []byte {
	ebml := mseEBML(0x1A45DFA3,
		mseEBMLU(0x4286, 1), mseEBMLU(0x42F7, 1), mseEBMLU(0x42F2, 4),
		mseEBMLU(0x42F3, 8), mseEBML(0x4282, []byte("webm")),
		mseEBMLU(0x4287, 4), mseEBMLU(0x4285, 2),
	)
	info := mseEBML(0x1549A966, mseEBMLU(0x2AD7B1, 1_000_000))
	track := mseEBML(0xAE,
		mseEBMLU(0xD7, 1), mseEBMLU(0x83, 1), mseEBML(0x86, []byte("V_VP9")),
		mseEBML(0xE0, mseEBMLU(0xB0, 320), mseEBMLU(0xBA, 240)),
	)
	tracks := mseEBML(0x1654AE6B, track)
	// Unknown-size Segment header followed by Info and Tracks.
	segHdr := append(mseEncID(0x18538067), 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	var out []byte
	out = append(out, ebml...)
	out = append(out, segHdr...)
	out = append(out, info...)
	out = append(out, tracks...)
	return out
}

func mseWebMCluster(ts uint64, blocks int, payloadSize int) []byte {
	var parts [][]byte
	parts = append(parts, mseEBMLU(0xE7, ts))
	payload := bytes.Repeat([]byte{0x82}, payloadSize)
	for i := 0; i < blocks; i++ {
		rel := int16(i * 33)
		blk := append(mseEncSize(1), byte(uint16(rel)>>8), byte(rel), 0x80)
		blk = append(blk, payload...)
		parts = append(parts, mseEBML(0xA3, blk))
	}
	return mseEBML(0x1F43B675, parts...)
}

// TestSecMSEWebMAppendNoDoubleCount verifies that WebM MSE Append does not
// double-count already-consumed cluster bytes from the parser buffer against
// appendLimit, causing spurious ErrQuota on valid segments that fit the budget.
func TestSecMSEWebMAppendNoDoubleCount(t *testing.T) {
	fmt := &media.ContainerFormat{
		Name:             "webm",
		NewSegmentParser: func() media.SegmentParser { return webm.NewSegmentParser() },
	}
	sb := New("video/webm", []string{"vp9"}, fmt)
	b := NewBudget()
	b.SetLimit(2600 << 10) // ~2.54 MiB budget
	sb.SetBudget(b)
	defer sb.Release()

	initSeg := mseWebMInit()
	if err := sb.PrepareAppend(len(initSeg)); err != nil {
		t.Fatalf("PrepareAppend(init): %v", err)
	}
	if err := sb.Append(initSeg); err != nil {
		t.Fatalf("Append(init): %v", err)
	}

	// Append a single ~1.8 MiB cluster (18 blocks x 100 KiB), well within 2.54 MiB.
	cluster := mseWebMCluster(0, 18, 100<<10)
	if err := sb.PrepareAppend(len(cluster)); err != nil {
		t.Fatalf("PrepareAppend(cluster): %v", err)
	}
	if err := sb.Append(cluster); err != nil {
		t.Fatalf("Append(1.8MiB WebM cluster under 2.54MiB budget) failed: %v (double-counted consumed parser buffer)", err)
	}

	// Also verify mid-append flush before a second init segment (idTracks)
	// does not double-count consumed bytes from the preceding cluster.
	sb.Remove(0, Infinity)
	combo := append(mseWebMCluster(1000, 16, 100<<10), mseWebMInit()...)
	if err := sb.PrepareAppend(len(combo)); err != nil {
		t.Fatalf("PrepareAppend(cluster+init): %v", err)
	}
	if err := sb.Append(combo); err != nil {
		t.Fatalf("Append(1.6MiB cluster + init under 2.54MiB budget) failed: %v", err)
	}
}

// TestSecMSEAbortSyncsBudgetCharge verifies that SourceBuffer.Abort() /
// ResetParserState() releases buffered parser bytes from the page Budget.
func TestSecMSEAbortSyncsBudgetCharge(t *testing.T) {
	fmt := &media.ContainerFormat{
		Name:             "webm",
		NewSegmentParser: func() media.SegmentParser { return webm.NewSegmentParser() },
	}
	sb := New("video/webm", []string{"vp9"}, fmt)
	b := NewBudget()
	b.SetLimit(2 << 20)
	sb.SetBudget(b)
	defer sb.Release()

	initSeg := mseWebMInit()
	if err := sb.Append(initSeg); err != nil {
		t.Fatalf("Append(init): %v", err)
	}
	// Append an incomplete cluster containing a partial 512 KiB SimpleBlock
	// (only 256 KiB delivered so far) so the parser retains >= 256 KiB.
	fullCluster := mseWebMCluster(0, 1, 512<<10)
	partial := fullCluster[:len(fullCluster)/2]
	if err := sb.Append(partial); err != nil {
		t.Fatalf("Append(partial): %v", err)
	}
	if b.Used() < 200<<10 {
		t.Fatalf("expected partial WebM cluster to charge >= 200 KiB, got %d", b.Used())
	}
	sb.Abort()
	if b.Used() != int64(sb.Bytes()) || b.Used() >= 64<<10 {
		t.Fatalf("Budget.Used() after Abort() = %d (sb.Bytes()=%d), want parser bytes released", b.Used(), sb.Bytes())
	}
}

func mseADTSFrame(rateIdx, ch, frameLen int) []byte {
	f := make([]byte, frameLen)
	f[0] = 0xFF
	f[1] = 0xF1 // MPEG-4, layer 0, protection_absent=1
	f[2] = byte(1<<6 | (rateIdx&0xF)<<2 | (ch>>2)&1)
	f[3] = byte((ch&3)<<6 | (frameLen>>11)&3)
	f[4] = byte((frameLen >> 3) & 0xFF)
	f[5] = byte((frameLen&7)<<5 | 0x1F)
	f[6] = 0xFC
	return f
}

func mseMP3Frame(rateIdx int) []byte {
	// MPEG1 Layer 3, no CRC, 128 kbps stereo.
	// rateIdx=0 (44100 Hz) -> 417 bytes; rateIdx=1 (48000 Hz) -> 384 bytes.
	frameLen := 417
	if rateIdx == 1 {
		frameLen = 384
	}
	f := make([]byte, frameLen)
	f[0] = 0xFF
	f[1] = 0xFB
	f[2] = byte(9<<4 | (rateIdx&3)<<2)
	f[3] = 0x00
	return f
}

// TestSecMSENonBoundaryAppendNoDoubleCount verifies that non-boundary MSE
// streaming chunks in WebM, ADTS, and MP3 release consumed parser bytes
// before delivering samples and do not pin the full chunk capacity in Budget.
func TestSecMSENonBoundaryAppendNoDoubleCount(t *testing.T) {
	const budgetLimit = 2600 << 10 // ~2.54 MiB

	t.Run("webm", func(t *testing.T) {
		fmt := &media.ContainerFormat{
			Name:             "webm",
			NewSegmentParser: func() media.SegmentParser { return webm.NewSegmentParser() },
		}
		sb := New("video/webm", []string{"vp9"}, fmt)
		b := NewBudget()
		b.SetLimit(budgetLimit)
		sb.SetBudget(b)
		defer sb.Release()

		initSeg := mseWebMInit()
		if err := sb.PrepareAppend(len(initSeg)); err != nil {
			t.Fatalf("PrepareAppend(init): %v", err)
		}
		if err := sb.Append(initSeg); err != nil {
			t.Fatalf("Append(init): %v", err)
		}

		// 1.8 MiB complete cluster + 300 KiB prefix of next cluster (cap <= 4*rest + 1 MiB).
		c1 := mseWebMCluster(0, 18, 100<<10)
		c2 := mseWebMCluster(1000, 1, 400<<10)
		chunk := append(append([]byte(nil), c1...), c2[:300<<10]...)
		if err := sb.PrepareAppend(len(chunk)); err != nil {
			t.Fatalf("PrepareAppend(non-boundary webm): %v", err)
		}
		if err := sb.Append(chunk); err != nil {
			t.Fatalf("Append(1.8MiB cluster + 300KiB partial cluster) failed: %v", err)
		}
		if pb := sb.parserBytes(); pb > 450<<10 {
			t.Fatalf("webm parserBytes after non-boundary append = %d, want <= 450 KiB", pb)
		}
		// Finish the split cluster and verify it delivers cleanly.
		tail := c2[300<<10:]
		if err := sb.PrepareAppend(len(tail)); err != nil {
			t.Fatalf("PrepareAppend(tail): %v", err)
		}
		if err := sb.Append(tail); err != nil {
			t.Fatalf("Append(tail): %v", err)
		}
	})

	t.Run("adts", func(t *testing.T) {
		fmt := &media.ContainerFormat{
			Name:             "adts",
			NewSegmentParser: func() media.SegmentParser { return adts.NewSegmentParser() },
		}
		sb := New("audio/aac", nil, fmt)
		b := NewBudget()
		b.SetLimit(budgetLimit)
		sb.SetBudget(b)
		defer sb.Release()

		f44 := mseADTSFrame(4, 2, 512) // 44.1 kHz stereo
		chunk := make([]byte, 0, 3000*len(f44)+10)
		for range 3000 {
			chunk = append(chunk, f44...)
		}
		chunk = append(chunk, f44[:10]...)
		if err := sb.PrepareAppend(len(chunk)); err != nil {
			t.Fatalf("PrepareAppend(non-boundary adts): %v", err)
		}
		if err := sb.Append(chunk); err != nil {
			t.Fatalf("Append(3000 ADTS frames + 10 trailing bytes) failed: %v", err)
		}
		if pb := sb.parserBytes(); pb > 64<<10 {
			t.Fatalf("adts parserBytes after non-boundary append = %d, want <= 64 KiB", pb)
		}

		// Mid-loop config change (44.1 kHz -> 48 kHz) plus trailing bytes.
		sb.Remove(0, Infinity)
		f48 := mseADTSFrame(3, 2, 512) // 48 kHz stereo
		mixed := make([]byte, 0, len(f44)-10+2400*len(f44)+600*len(f48)+10)
		mixed = append(mixed, f44[10:]...)
		for range 2400 {
			mixed = append(mixed, f44...)
		}
		for range 600 {
			mixed = append(mixed, f48...)
		}
		mixed = append(mixed, f48[:10]...)
		if err := sb.PrepareAppend(len(mixed)); err != nil {
			t.Fatalf("PrepareAppend(mixed adts): %v", err)
		}
		if err := sb.Append(mixed); err != nil {
			t.Fatalf("Append(ADTS mid-chunk config change + trailing bytes) failed: %v", err)
		}
		if pb := sb.parserBytes(); pb > 64<<10 {
			t.Fatalf("adts parserBytes after mixed append = %d, want <= 64 KiB", pb)
		}
	})

	t.Run("mp3", func(t *testing.T) {
		fmt := &media.ContainerFormat{
			Name:             "mp3",
			NewSegmentParser: func() media.SegmentParser { return mp3.NewSegmentParser() },
		}
		sb := New("audio/mpeg", nil, fmt)
		b := NewBudget()
		b.SetLimit(budgetLimit)
		sb.SetBudget(b)
		defer sb.Release()

		f48 := mseMP3Frame(1) // 48 kHz, 384 bytes
		chunk := make([]byte, 0, 4000*len(f48)+10)
		for range 4000 {
			chunk = append(chunk, f48...)
		}
		chunk = append(chunk, f48[:10]...)
		if err := sb.PrepareAppend(len(chunk)); err != nil {
			t.Fatalf("PrepareAppend(non-boundary mp3): %v", err)
		}
		if err := sb.Append(chunk); err != nil {
			t.Fatalf("Append(4000 MP3 frames + 10 trailing bytes) failed: %v", err)
		}
		if pb := sb.parserBytes(); pb > 64<<10 {
			t.Fatalf("mp3 parserBytes after non-boundary append = %d, want <= 64 KiB", pb)
		}

		// Mid-loop config change (48 kHz -> 44.1 kHz) plus trailing bytes.
		sb.Remove(0, Infinity)
		f44 := mseMP3Frame(0) // 44.1 kHz, 417 bytes
		mixed := make([]byte, 0, len(f48)-10+3000*len(f48)+700*len(f44)+10)
		mixed = append(mixed, f48[10:]...)
		for range 3000 {
			mixed = append(mixed, f48...)
		}
		for range 700 {
			mixed = append(mixed, f44...)
		}
		mixed = append(mixed, f44[:10]...)
		if err := sb.PrepareAppend(len(mixed)); err != nil {
			t.Fatalf("PrepareAppend(mixed mp3): %v", err)
		}
		if err := sb.Append(mixed); err != nil {
			t.Fatalf("Append(MP3 mid-chunk config change + trailing bytes) failed: %v", err)
		}
		if pb := sb.parserBytes(); pb > 64<<10 {
			t.Fatalf("mp3 parserBytes after mixed append = %d, want <= 64 KiB", pb)
		}
	})
}
