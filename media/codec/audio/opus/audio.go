package opus

import (
	"time"

	"browser/media"
	"browser/media/codec/audio"
)

func init() {
	audio.Register(media.CodecOpus, func() audio.Decoder { return NewDecoder() })
}

// outRate is the pipeline output rate: browsers always decode Opus at 48
// kHz.
const outRate = 48000

// maxPacketSamples is the longest Opus packet (120 ms) at 48 kHz.
const maxPacketSamples = 5760

// maxConceal caps one Conceal call (longer gaps are left to the caller).
const maxConceal = 48000

// vorbisToWave[n-1][i] is the Vorbis-order (RFC 7845 section 5.1.1.2)
// channel index that goes to WAVE-order output position i for family 1.
var vorbisToWave = [8][]int{
	{0},
	{0, 1},
	{0, 2, 1},
	{0, 1, 2, 3},
	{0, 2, 1, 3, 4},
	{0, 2, 1, 5, 3, 4},
	{0, 2, 1, 6, 5, 3, 4},
	{0, 2, 1, 7, 5, 6, 3, 4},
}

// Decoder is the audio.Decoder for Opus tracks (Ogg, WebM, MP4): 48 kHz
// float32 output in WAVE channel order, OpusHead output gain applied,
// pre-skip trimmed at the start and after Flush, DiscardPadding honoured.
//
// Timestamps follow Chromium's AudioDiscardHelper: the first packet after
// Configure or Flush sets the base (clamped to 0), the trimmed pre-skip
// does not advance it, and each Buffer's PTS is the base plus the samples
// output since (re-based when a packet's PTS jumps by more than the
// pre-skip plus 50 ms: a gap or overlap in the stream).
// It also implements audio.Concealer (packet loss concealment).
//
// The returned Buffer and its Data stay valid until the next call to
// Decode, Conceal, Flush or Configure.
type Decoder struct {
	head       *Head
	ms         *MultistreamDecoder
	layout     audio.Layout
	channels   int
	preSkip    int // samples to trim after Configure/Flush
	delayNS    time.Duration
	skipLeft   int
	nextPTS    time.Duration // PTS of the next output sample
	havePTS    bool          // nextPTS is based on a packet
	pcm        []float32
	buf        audio.Buffer
	configured bool
}

// NewDecoder returns an unconfigured decoder.
func NewDecoder() *Decoder { return &Decoder{} }

// Head returns the parsed OpusHead (nil before Configure).
func (d *Decoder) Head() *Head { return d.head }

// Configure parses the OpusHead in cfg. An empty cfg means a family-0
// stream with the container's channel count (1 or 2) and no pre-skip.
// sampleRate is ignored: output is always 48 kHz.
func (d *Decoder) Configure(cfg []byte, sampleRate, channels int) error {
	d.configured = false
	var h *Head
	if len(cfg) == 0 {
		if channels != 1 && channels != 2 {
			return audio.Unsupportedf("opus: no OpusHead and %d channels", channels)
		}
		h = &Head{Version: 1, Channels: channels, Streams: 1, Coupled: channels - 1, Mapping: []byte{0, 1}[:channels]}
	} else {
		var err error
		if h, err = ParseHead(cfg); err != nil {
			return audio.Unsupportedf("opus: %v", err)
		}
	}
	mapping := h.Mapping
	layout := audio.Layout(0)
	switch {
	case h.MappingFamily <= 1 && h.Channels <= 8:
		perm := vorbisToWave[h.Channels-1]
		mapping = make([]byte, h.Channels)
		for i, src := range perm {
			mapping[i] = h.Mapping[src]
		}
		layout = audio.DefaultLayout(h.Channels)
	default:
		// Families 2 and 255: discrete channels in coded order.
		if l := audio.DefaultLayout(h.Channels); l != 0 {
			layout = l
		}
	}
	ms, err := NewMultistreamDecoder(outRate, h.Channels, h.Streams, h.Coupled, mapping)
	if err != nil {
		return audio.Unsupportedf("opus: %v", err)
	}
	ms.SetGain(h.OutputGain)
	d.head, d.ms, d.layout, d.channels = h, ms, layout, h.Channels
	d.preSkip = max(h.PreSkip, delaySamples(d.delayNS))
	if need := maxPacketSamples * h.Channels; cap(d.pcm) < need {
		d.pcm = make([]float32, need)
	}
	d.configured = true
	d.Flush()
	return nil
}

// SetCodecDelay sets media.Track.CodecDelay; the decoder trims the larger
// of it and the OpusHead pre-skip at the start and after each Flush. Call
// it before Configure or follow it with Flush.
func (d *Decoder) SetCodecDelay(t time.Duration) {
	if t < 0 {
		t = 0
	}
	d.delayNS = t
	if d.head != nil {
		d.preSkip = max(d.head.PreSkip, delaySamples(t))
	}
}

// delaySamples converts a codec delay to samples, capped at 10 s.
func delaySamples(t time.Duration) int {
	t = min(max(t, 0), 10*time.Second)
	return int(int64(t) * outRate / int64(time.Second))
}

// Flush resets the decoder state; pre-skip trimming starts again.
func (d *Decoder) Flush() {
	if d.ms != nil {
		d.ms.Reset()
	}
	d.skipLeft = d.preSkip
	d.havePTS = false
}

// Close releases the decoder.
func (d *Decoder) Close() {
	d.ms = nil
	d.pcm = nil
	d.configured = false
}

func samplesToDur(n int) time.Duration {
	return time.Duration(int64(n) * int64(time.Second) / outRate)
}

// Decode decodes one Opus packet.
func (d *Decoder) Decode(s media.Sample) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil; d.Flush() })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	if len(s.Data) == 0 {
		return nil, nil
	}
	if len(s.Data) > media.MaxSampleSize {
		return nil, audio.Corruptf("opus: packet of %d bytes", len(s.Data))
	}
	n, err := d.ms.Decode(s.Data, d.pcm, maxPacketSamples, false)
	if err != nil {
		return nil, audio.Corruptf("opus: %v", err)
	}
	if !d.havePTS {
		d.nextPTS = max(s.PTS, 0)
		d.havePTS = true
	} else if diff := s.PTS - d.nextPTS; diff > rebaseSlack+samplesToDur(d.preSkip) || -diff > rebaseSlack+samplesToDur(d.preSkip) {
		d.nextPTS = s.PTS
	}
	return d.output(n, d.nextPTS, s.DiscardPadding), nil
}

// rebaseSlack is the timestamp jump (beyond the pre-skip) that re-bases the
// output timestamps on the packet's PTS.
const rebaseSlack = 50 * time.Millisecond

// output trims pre-skip and discard padding from n decoded samples, fills
// d.buf (nil when nothing remains) and advances d.nextPTS by the samples
// output (the trimmed pre-skip does not advance it, as in Chromium).
func (d *Decoder) output(n int, pts, discard time.Duration) *audio.Buffer {
	ch := d.channels
	out := d.pcm[:n*ch]
	if d.skipLeft > 0 {
		skip := min(d.skipLeft, n)
		d.skipLeft -= skip
		out = out[skip*ch:]
		n -= skip
	}
	if discard > 0 && n > 0 {
		drop := n
		if discard < samplesToDur(n) {
			drop = int(int64(discard) * outRate / int64(time.Second))
		}
		n -= drop
		out = out[:n*ch]
	}
	if n <= 0 {
		return nil
	}
	d.nextPTS = pts + samplesToDur(n)
	d.buf = audio.Buffer{PTS: pts, SampleRate: outRate, Channels: ch, Layout: d.layout, Data: out}
	return &d.buf
}

// Conceal synthesises up to dur of audio for lost packets (Opus PLC: CELT
// pitch/noise concealment or SILK PLC, fading out over successive calls),
// rounded down to whole 2.5 ms units and capped at one second per call.
// The Buffer's PTS continues from the last decoded packet.
func (d *Decoder) Conceal(dur time.Duration) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil; d.Flush() })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	// Clamp before multiplying: a huge dur would overflow int64.
	n := int(int64(min(max(dur, 0), time.Second)) * outRate / int64(time.Second))
	n -= n % (outRate / 400)
	n = min(n, maxConceal)
	if n <= 0 {
		return nil, nil
	}
	if need := n * d.channels; cap(d.pcm) < need {
		d.pcm = make([]float32, need)
	}
	pts := d.nextPTS
	got := 0
	for got < n {
		chunk := min(n-got, maxPacketSamples)
		m, err := d.ms.Decode(nil, d.pcm[got*d.channels:], chunk, false)
		if err != nil {
			return nil, audio.Corruptf("opus: concealment: %v", err)
		}
		if m <= 0 {
			break
		}
		got += m
	}
	return d.output(got, pts, 0), nil
}

// ConcealFEC reconstructs dur of lost audio just before next (the packet
// that follows the gap) from next's in-band FEC data (SILK LBRR) where it
// has some, concealing the rest. Call it before Decode(next). dur is
// rounded down to 2.5 ms units and capped at 120 ms.
func (d *Decoder) ConcealFEC(next media.Sample, dur time.Duration) (b *audio.Buffer, err error) {
	defer audio.Guard(&err, func() { b = nil; d.Flush() })
	if !d.configured {
		return nil, audio.ErrNotConfigured
	}
	n := int(int64(min(max(dur, 0), 120*time.Millisecond)) * outRate / int64(time.Second))
	n -= n % (outRate / 400)
	if n <= 0 || len(next.Data) == 0 || len(next.Data) > media.MaxSampleSize {
		return d.Conceal(dur)
	}
	pts := d.nextPTS
	m, err := d.ms.Decode(next.Data, d.pcm, n, true)
	if err != nil {
		return nil, audio.Corruptf("opus: fec: %v", err)
	}
	return d.output(m, pts, 0), nil
}
