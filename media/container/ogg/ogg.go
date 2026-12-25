// Package ogg demuxes Ogg files (RFC 3533) carrying Vorbis, Opus (RFC
// 7845) or FLAC (FLAC-in-Ogg mapping) audio. Other logical streams
// (Theora, Skeleton, ...) are skipped.
//
// Pages are CRC-checked; packets are reassembled across pages (bounded by
// media.MaxSampleSize). Sample timestamps come from page granule
// positions and per-codec packet durations (Vorbis block sizes from the
// setup header's mode table, Opus TOC frame counts, FLAC frame headers);
// end trimming on the last page becomes Sample.DiscardPadding. Seeking
// bisects over pages. Chained streams (a new link after the last EOS)
// continue on the same track when the codec allows it: a chained Vorbis
// link passes its header packets in-band (the Vorbis decoder reconfigures
// itself); timestamps continue from the end of the previous link.
//
// Track.Config: Vorbis the three headers Xiph-laced (with an empty comment
// header), Opus the OpusHead packet, FLAC the 34-byte STREAMINFO.
package ogg

import (
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"browser/media"
	"browser/media/codec/audio/vorbis"
)

func init() {
	media.RegisterContainer(&media.ContainerFormat{
		Name:      "ogg",
		MIMETypes: []string{"audio/ogg", "application/ogg", "video/ogg", "audio/opus", "audio/x-ogg", "audio/vorbis"},
		Sniff:     Sniff,
		Open:      func(src media.Source) (media.Demuxer, error) { return Open(src) },
	})
}

// Sniff reports whether head starts with an Ogg capture pattern.
func Sniff(head []byte) bool {
	return len(head) >= 5 && string(head[:4]) == "OggS" && head[4] == 0
}

const (
	// maxHeaderScan bounds the bytes Open reads looking for complete
	// codec headers (comment headers may carry cover art).
	maxHeaderScan = 64 << 20
	// maxResync bounds one resynchronisation scan over corrupt data.
	maxResync = 64 << 20
	// maxStreams bounds the logical streams tracked per link.
	maxStreams     = media.MaxTracks
	maxBisectSteps = 64
	// tailScanMax bounds the tail scan for the duration.
	tailScanMax = 4 << 20
	// maxGranule: larger granule positions are treated as unset (2^40
	// samples is 265 days at 48 kHz); keeps timestamp arithmetic in range.
	maxGranule = 1 << 40
	// maxChainOffset caps the timestamp offset of chained links.
	maxChainOffset = 1 << 60
)

type stream struct {
	serial uint32
	codec  codecKind
	track  int // index into Demuxer.tracks; -1 = ignored
	link   int

	first   bool // no packet seen yet
	headers [][]byte
	needHdr int // header packets still expected; -1 = until the FLAC last-block flag
	ready   bool
	hdrSize int

	partial  []byte
	inPkt    bool // partial holds the start of a packet
	skipping bool // dropping the rest of a packet whose start was lost
	seq      uint32
	haveSeq  bool
	eos      bool

	rate      int
	delay     int64 // granule units before time zero (Opus pre-skip)
	sizer     *vorbis.PacketSizer
	prevBlock int
	pos       int64 // granule at the end of the last emitted packet
	posValid  bool
	firstData bool // no data page emitted yet
	offset    time.Duration
}

// Demuxer reads an Ogg file. It implements media.Demuxer.
type Demuxer struct {
	r       reader
	tracks  []media.Track
	trkEnd  []time.Duration // end of the last sample emitted per track
	trkStr  []*stream       // current stream of each track
	streams map[uint32]*stream
	link    int
	inData  bool // a non-BOS page was seen in the current link

	off          int64   // next page
	dataStart    int64   // first page that may hold audio data of the first link
	firstDataOff int64   // offset of the first page with data packets (-1 none yet)
	primary      *stream // first track's stream of the first link (seek, duration)
	firstLink    map[uint32]*stream

	queue []media.Sample
	qhead int
	eof   bool

	duration time.Duration
	durDone  bool
	pkts     [][]byte // per-page scratch
}

func corrupt(msg string) error {
	return fmt.Errorf("ogg: %s: %w", msg, media.ErrInvalid)
}

// Open parses the stream headers. It returns media.ErrNeedMore while they
// have not all been received.
func Open(src media.Source) (*Demuxer, error) {
	d := &Demuxer{r: reader{src: src}, streams: map[uint32]*stream{}, firstDataOff: -1}
	for {
		if d.headersDone() {
			break
		}
		if d.off > maxHeaderScan {
			break
		}
		p, err := d.r.readPage(d.off)
		if err != nil {
			if errors.Is(err, media.ErrNeedMore) {
				return nil, media.ErrNeedMore
			}
			if errors.Is(err, errBadPage) {
				if d.off == 0 {
					return nil, corrupt("not an Ogg stream")
				}
				var resume int64
				np, err := d.r.nextPage(d.off+1, maxResync, &resume)
				if err == nil {
					d.off = np.off
					continue
				}
				if errors.Is(err, media.ErrNeedMore) {
					return nil, media.ErrNeedMore
				}
			}
			break // end of data
		}
		d.off += int64(p.size)
		d.processPage(p)
	}
	if len(d.tracks) == 0 {
		return nil, fmt.Errorf("ogg: no supported audio stream: %w", media.ErrUnsupported)
	}
	// Streams whose headers never completed are ignored.
	for _, st := range d.streams {
		if !st.ready {
			st.codec = codecUnknown
		}
	}
	d.primary = d.trkStr[0]
	d.firstLink = make(map[uint32]*stream, len(d.streams))
	for s, st := range d.streams {
		d.firstLink[s] = st
	}
	d.dataStart = d.off
	if d.firstDataOff >= 0 && d.firstDataOff < d.dataStart {
		d.dataStart = d.firstDataOff
	}
	d.Duration()
	return d, nil
}

// headersDone reports whether every audio stream of the first link has
// its headers and the BOS section is over.
func (d *Demuxer) headersDone() bool {
	if !d.inData {
		return false
	}
	for _, st := range d.streams {
		if st.codec != codecUnknown && !st.ready {
			return false
		}
	}
	return true
}

// Tracks returns the audio tracks.
func (d *Demuxer) Tracks() []media.Track {
	t := append([]media.Track(nil), d.tracks...)
	if dur := d.Duration(); dur > 0 {
		for i := range t {
			t[i].Duration = dur
		}
	}
	return t
}

// processPage feeds one page to its logical stream.
func (d *Demuxer) processPage(p page) {
	st := d.streams[p.serial]
	if p.flags&flagBOS != 0 {
		if d.inData && !d.linkEnded() {
			// A stream starting mid-link (invalid) or a repeated BOS: skip.
			if st == nil && len(d.streams) < maxStreams {
				d.streams[p.serial] = &stream{serial: p.serial, track: -1, link: d.link}
			}
			return
		}
		if d.inData {
			// A new link of a chained stream.
			d.link++
			d.inData = false
			for s, old := range d.streams {
				if old.link < d.link {
					delete(d.streams, s)
				}
			}
			st = nil
		}
		if st != nil || len(d.streams) >= maxStreams {
			return // duplicate BOS / too many streams
		}
		st = &stream{serial: p.serial, track: -1, link: d.link, first: true, firstData: true}
		d.streams[p.serial] = st
	} else {
		d.inData = true
	}
	if st == nil || (!st.first && st.codec == codecUnknown) {
		return
	}
	// Page sequence continuity.
	if st.haveSeq && p.seq != st.seq+1 {
		st.partial, st.inPkt = nil, false
		st.skipping = p.flags&flagCont != 0
		st.posValid = false
		st.prevBlock = 0
	} else if p.flags&flagCont != 0 {
		if !st.inPkt {
			st.skipping = true
		}
	} else if st.inPkt {
		st.partial, st.inPkt = nil, false // unterminated packet
	}
	st.seq, st.haveSeq = p.seq, true
	if p.flags&flagEOS != 0 {
		st.eos = true
	}

	pkts := d.pkts[:0]
	off := 0
	for _, l := range p.segs {
		seg := p.body[off : off+int(l)]
		off += int(l)
		if st.skipping {
			if l < 255 {
				st.skipping = false
			}
			continue
		}
		if len(st.partial)+len(seg) > media.MaxSampleSize {
			st.partial, st.inPkt = nil, false
			st.skipping = l == 255
			continue
		}
		st.partial = append(st.partial, seg...)
		st.inPkt = true
		if l < 255 {
			pk := st.partial
			if pk == nil {
				pk = []byte{}
			}
			pkts = append(pkts, pk)
			st.partial, st.inPkt = nil, false
		}
	}
	d.pkts = pkts[:0]
	var data [][]byte
	for i, pk := range pkts {
		if !st.ready {
			if st.codec == codecFLAC && len(st.headers) > 0 && len(pk) > 0 && pk[0] == 0xff {
				// A frame: the mapping header's count was wrong.
				d.streamReady(st)
			} else {
				d.headerPacket(st, pk)
				continue
			}
		}
		data = pkts[i:]
		break
	}
	if st.ready && st.track >= 0 && len(data) > 0 {
		d.emit(st, p, data)
	}
}

// linkEnded reports whether every track stream of the current link has
// reached its end of stream (a BOS page then starts a chained link).
func (d *Demuxer) linkEnded() bool {
	for _, st := range d.streams {
		if st.track >= 0 && st.link == d.link && !st.eos {
			return false
		}
	}
	return true
}

// headerPacket collects the codec header packets of a stream.
func (d *Demuxer) headerPacket(st *stream, pk []byte) {
	if st.first {
		st.first = false
		st.codec = identify(pk)
		switch st.codec {
		case codecVorbis:
			st.needHdr = 3
		case codecOpus:
			st.needHdr = 2
		case codecFLAC:
			n := int(pk[7])<<8 | int(pk[8])
			st.needHdr = 1 + n
			if n == 0 {
				st.needHdr = -1
			}
			if pk[13]&0x80 != 0 && n == 0 { // STREAMINFO is the last metadata block
				st.needHdr = 1
			}
		default:
			return
		}
	}
	if st.codec == codecUnknown {
		return
	}
	st.hdrSize += len(pk) + 64
	if st.hdrSize > media.MaxSampleSize {
		st.codec = codecUnknown
		return
	}
	switch st.codec {
	case codecVorbis:
		typ := byte(2*len(st.headers) + 1)
		if !vorbis.IsHeader(pk, typ) {
			st.codec = codecUnknown
			return
		}
		if typ == 3 {
			pk = minimalComment
		}
	case codecFLAC:
		if len(st.headers) > 0 && st.needHdr < 0 && len(pk) > 0 && pk[0]&0x80 != 0 {
			st.needHdr = 1 // last metadata block
		}
		if len(st.headers) > 0 {
			if st.needHdr > 0 {
				st.needHdr--
			}
			if st.needHdr == 0 {
				d.streamReady(st)
			}
			return
		}
	case codecOpus:
		if len(st.headers) == 1 {
			if len(pk) < 8 || string(pk[:8]) != "OpusTags" {
				st.codec = codecUnknown
				return
			}
			pk = nil
		}
	}
	st.headers = append(st.headers, pk)
	if st.needHdr > 0 {
		st.needHdr--
	}
	if st.needHdr == 0 {
		d.streamReady(st)
	}
}

// streamReady builds (or, for a chained link, matches) the track of a
// stream whose headers are complete.
func (d *Demuxer) streamReady(st *stream) {
	t := media.Track{Kind: media.KindAudio}
	var inband [][]byte
	switch st.codec {
	case codecVorbis:
		ps, err := vorbis.NewPacketSizer(st.headers[0], st.headers[2])
		if err != nil {
			st.codec = codecUnknown
			return
		}
		st.sizer = ps
		st.rate = ps.Info.SampleRate
		t.Codec, t.CodecString = media.CodecVorbis, "vorbis"
		t.SampleRate, t.Channels = ps.Info.SampleRate, ps.Info.Channels
		t.Config = vorbis.XiphLace(st.headers[0], minimalComment, st.headers[2])
		inband = [][]byte{st.headers[0], minimalComment, st.headers[2]}
	case codecOpus:
		h, ok := parseOpusHead(st.headers[0])
		if !ok || h.channels > media.MaxChannels {
			st.codec = codecUnknown
			return
		}
		st.rate = 48000
		st.delay = int64(h.preSkip)
		t.Codec, t.CodecString = media.CodecOpus, "opus"
		t.SampleRate, t.Channels = 48000, h.channels
		t.Config = append([]byte(nil), st.headers[0]...)
		t.CodecDelay = time.Duration(h.preSkip) * time.Second / 48000
		t.SeekPreRoll = 80 * time.Millisecond
	case codecFLAC:
		m := st.headers[0]
		fi, ok := parseStreamInfo(m[17:])
		if !ok || fi.channels > media.MaxChannels {
			st.codec = codecUnknown
			return
		}
		st.rate = fi.rate
		t.Codec, t.CodecString = media.CodecFLAC, "flac"
		t.SampleRate, t.Channels, t.BitsPerSample = fi.rate, fi.channels, fi.bits
		t.Config = append([]byte(nil), m[17:17+34]...)
	default:
		return
	}
	st.ready = true
	st.headers = nil
	if st.link == 0 {
		if len(d.tracks) >= media.MaxTracks {
			st.codec = codecUnknown
			return
		}
		t.ID = len(d.tracks) + 1
		st.track = len(d.tracks)
		d.tracks = append(d.tracks, t)
		d.trkEnd = append(d.trkEnd, 0)
		d.trkStr = append(d.trkStr, st)
		return
	}
	// Chained link: continue a track of the same codec whose stream ended.
	for i, old := range d.tracks {
		cur := d.trkStr[i]
		if old.Codec != t.Codec || (cur != nil && cur.link == st.link) {
			continue
		}
		if t.Codec != media.CodecVorbis && (old.SampleRate != t.SampleRate || old.Channels != t.Channels ||
			old.BitsPerSample != t.BitsPerSample) {
			continue
		}
		st.track = i
		// The new link's pre-skip is not trimmed by the decoder (no
		// reconfiguration); keep its timestamps after the previous link.
		st.offset = min(d.trkEnd[i], maxChainOffset) + time.Duration(st.delay)*time.Second/time.Duration(st.rate)
		d.trkStr[i] = st
		for _, h := range inband {
			d.queue = append(d.queue, media.Sample{Track: old.ID, PTS: st.offset, DTS: st.offset, Key: true,
				Data: append([]byte(nil), h...)})
		}
		return
	}
	st.codec = codecUnknown
}

// isHeaderPacket reports whether pk is a codec header packet.
func (st *stream) isHeaderPacket(pk []byte) bool {
	switch st.codec {
	case codecVorbis:
		return len(pk) > 0 && pk[0]&1 != 0
	case codecOpus:
		return len(pk) >= 8 && (string(pk[:8]) == "OpusHead" || string(pk[:8]) == "OpusTags")
	case codecFLAC:
		return len(pk) > 0 && pk[0] != 0xff
	}
	return false
}

// duration of a data packet in granule units.
func (st *stream) packetDuration(pk []byte) int64 {
	switch st.codec {
	case codecVorbis:
		bs := st.sizer.BlockSize(pk)
		if bs == 0 {
			return 0
		}
		d := 0
		if st.prevBlock != 0 {
			d = st.prevBlock/4 + bs/4
		}
		st.prevBlock = bs
		return int64(d)
	case codecOpus:
		return int64(opusDuration(pk))
	case codecFLAC:
		return int64(flacFrameBlockSize(pk))
	}
	return 0
}

func (st *stream) toTime(g int64) time.Duration {
	v := min(max(g-st.delay, -maxGranule), 2*maxGranule)
	sec := v / int64(st.rate)
	rem := v % int64(st.rate)
	const maxSec = math.MaxInt64 / int64(time.Second)
	if sec >= maxSec {
		return math.MaxInt64
	}
	if sec <= -maxSec {
		return math.MinInt64
	}
	d := time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(st.rate)
	if st.offset > 0 && d > math.MaxInt64-st.offset {
		return math.MaxInt64
	}
	if st.offset < 0 && d < math.MinInt64-st.offset {
		return math.MinInt64
	}
	return st.offset + d
}

// emit timestamps the data packets completed on a page and queues them.
func (d *Demuxer) emit(st *stream, p page, pkts [][]byte) {
	if d.firstDataOff < 0 {
		d.firstDataOff = p.off
	}
	// Header packets re-read after a seek to the start are not data.
	keep := pkts[:0]
	for _, pk := range pkts {
		if !st.isHeaderPacket(pk) {
			keep = append(keep, pk)
		}
	}
	pkts = keep
	if len(pkts) == 0 {
		return
	}
	var durBuf [64]int64
	durs := durBuf[:0]
	var sum int64
	for _, pk := range pkts {
		dd := st.packetDuration(pk)
		durs = append(durs, dd)
		sum += dd
	}
	g := p.granule
	if g < -1 || g > maxGranule {
		g = -1 // absurd granule (hostile): ignore, keeps the arithmetic in range
	}
	var start, discard int64
	switch {
	case g < 0:
		if st.posValid {
			start = st.pos
		}
	case st.posValid:
		start = st.pos
		if start+sum != g {
			if p.flags&flagEOS != 0 && g < start+sum && g >= start {
				discard = start + sum - g
			} else {
				start = g - sum
			}
		}
	default:
		start = g - sum
		if start < 0 && st.firstData && p.flags&flagEOS != 0 {
			start = 0
			discard = sum - g
		}
	}
	st.firstData = false
	id := d.tracks[st.track].ID
	pos := start
	rest := sum // duration of this packet and the ones after it
	for i, pk := range pkts {
		dd := durs[i]
		rest -= dd
		var trim int64
		// Distribute end trimming from the last packet backwards.
		if discard > rest {
			trim = min(discard-rest, dd)
		}
		pts := st.toTime(pos)
		s := media.Sample{
			Track:    id,
			PTS:      pts,
			DTS:      pts,
			Duration: st.toTime(pos+dd-trim) - pts,
			Key:      true,
			Data:     pk,
		}
		if trim > 0 {
			// Rounded up so that decoders truncating back to samples
			// (and those rounding) get exactly trim samples.
			s.DiscardPadding = time.Duration((trim*int64(time.Second) + int64(st.rate) - 1) / int64(st.rate))
		}
		d.queue = append(d.queue, s)
		pos += dd
		if end := pts + s.Duration; end > d.trkEnd[st.track] {
			d.trkEnd[st.track] = end
		}
	}
	if g >= 0 {
		st.pos = g
		if start+sum-discard != g {
			st.pos = start + sum - discard
		}
	} else {
		st.pos = pos
	}
	st.posValid = true
}

// ReadSample returns the next sample in file order.
func (d *Demuxer) ReadSample() (media.Sample, error) {
	for {
		if d.qhead < len(d.queue) {
			s := d.queue[d.qhead]
			d.queue[d.qhead] = media.Sample{}
			d.qhead++
			if d.qhead == len(d.queue) {
				d.queue, d.qhead = d.queue[:0], 0
			}
			return s, nil
		}
		if d.eof {
			return media.Sample{}, io.EOF
		}
		p, err := d.r.readPage(d.off)
		switch {
		case err == nil:
			d.off += int64(p.size)
			d.processPage(p)
		case errors.Is(err, media.ErrNeedMore):
			return media.Sample{}, media.ErrNeedMore
		case errors.Is(err, errBadPage):
			resume := d.off + 1
			np, err := d.r.nextPage(d.off+1, maxResync, &resume)
			switch {
			case err == nil:
				d.off = np.off
			case errors.Is(err, media.ErrNeedMore):
				if resume > d.off {
					d.off = resume
				}
				return media.Sample{}, media.ErrNeedMore
			case errors.Is(err, errBadPage):
				d.off += maxResync
			case errors.Is(err, io.EOF):
				d.eof = true
			default:
				return media.Sample{}, err
			}
		case errors.Is(err, io.EOF):
			d.eof = true
		default:
			return media.Sample{}, err // source I/O error
		}
	}
}

// Duration returns the end time of the first track from the last page's
// granule position (0 while the resource is incomplete or when the tail
// does not hold a page of that stream, e.g. chained files).
func (d *Demuxer) Duration() time.Duration {
	if d.durDone || d.primary == nil {
		return d.duration
	}
	n, complete := d.r.src.Size()
	if !complete {
		return 0
	}
	d.durDone = true
	st := d.primary
	var r reader
	r.src = d.r.src
	for size := int64(64 << 10); ; size *= 4 {
		start := max(n-size, d.dataStart)
		g := int64(-1)
		off := start
		for off < n {
			p, err := r.nextPage(off, n-off, nil)
			if err != nil {
				break
			}
			if p.serial == st.serial && p.granule >= 0 && p.flags&flagBOS == 0 {
				g = p.granule
			}
			off = p.off + int64(p.size)
		}
		if g >= 0 {
			if dur := st.toTime(g) - st.offset; dur > 0 {
				d.duration = dur
			}
			break
		}
		if start == d.dataStart || size >= tailScanMax {
			break
		}
	}
	return d.duration
}
