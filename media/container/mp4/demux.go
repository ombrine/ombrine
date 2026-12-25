package mp4

import (
	"errors"
	"io"
	"math"
	"sort"
	"time"

	"browser/media"
)

// Demuxer reads a progressive MP4 file (non-fragmented sample tables
// and/or movie fragments) from a media.Source.
type Demuxer struct {
	src    media.Source
	mv     *movie
	tracks []media.Track
	dur    time.Duration
	gov    int // track index that governs seeking (first video track)

	// non-fragmented sample tables, per track
	tabs [][]sampleInfo
	pos  []int

	// movie fragments
	inFrags   bool  // tables exhausted: reading fragments
	fragStart int64 // where fragment scanning starts
	scanOff   int64 // next top-level box for reading
	scanEnd   bool
	cur       []fragSample
	curPos    int
	frags     []fragRef // known fragments by offset (sidx + parsed moofs)
	idxOff    int64     // next top-level box for seek indexing
	idxEnd    bool
	seekTo    time.Duration
	seekSet   bool // apply seekTo when the next fragment loads
}

type fragRef struct {
	off   int64
	start time.Duration
}

// maxTopLevelBoxes bounds the top-level boxes examined before the moov.
const maxTopLevelBoxes = 1 << 16

// Open parses the file structure (ftyp, moov, sample tables, sidx) of
// src. It returns media.ErrNeedMore when the bytes holding the moov
// have not been received yet.
func Open(src media.Source) (d *Demuxer, err error) {
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, errInvalid("internal error: %v", r)
		}
	}()
	d = &Demuxer{src: src}
	var moov, sidx []byte
	qt := true // files without ftyp are QuickTime
	fragStart := int64(-1)
	var moovEnd, sidxEnd int64
	off := int64(0)
	for i := 0; ; i++ {
		if i > maxTopLevelBoxes {
			return nil, errInvalid("too many top-level boxes")
		}
		typ, size, hdr, err := d.header(off)
		if err == io.EOF || err != nil && moov != nil {
			// After the moov only optional boxes (sidx, first moof) are
			// looked for: don't wait for them.
			break
		}
		if err != nil {
			return nil, err
		}
		if size < 0 {
			n, complete := src.Size()
			if typ == typMoov && complete {
				size = n - off
			}
		}
		switch typ {
		case typFtyp:
			if size > 0 && size-int64(hdr) <= 4096 {
				b, err := d.read(off+int64(hdr), size-int64(hdr))
				if err != nil {
					return nil, err
				}
				qt = isQuickTime(b)
			}
		case typMoov:
			if moov != nil {
				break
			}
			if size < 0 {
				return nil, media.ErrNeedMore
			}
			if size-int64(hdr) > MaxMoovSize {
				return nil, errTooLarge("moov of %d bytes", size)
			}
			b, err := d.read(off+int64(hdr), size-int64(hdr))
			if err != nil {
				if err == io.ErrUnexpectedEOF {
					return nil, errInvalid("truncated moov")
				}
				return nil, err
			}
			moov = b
			moovEnd = off + size
		case typSidx:
			if sidx == nil && size > 0 && size-int64(hdr) <= 1<<20 {
				b, err := d.read(off+int64(hdr), size-int64(hdr))
				if err == nil {
					sidx, sidxEnd = b, off+size
				}
			}
		case typMoof:
			if fragStart < 0 {
				fragStart = off
			}
		}
		if moov != nil && (typ == typMoof || typ == typMdat || !mvexIn(moov)) {
			break
		}
		if size < 0 || off+size > 1<<62 {
			break
		}
		off += size
	}
	if moov == nil {
		n, complete := src.Size()
		if !complete {
			return nil, media.ErrNeedMore
		}
		if n == 0 {
			return nil, errInvalid("empty file")
		}
		return nil, errInvalid("no moov box")
	}
	mv, err := parseMoov(moov, qt)
	if err != nil {
		return nil, err
	}
	d.mv = mv
	if fragStart < 0 {
		fragStart = moovEnd
	}
	d.fragStart, d.scanOff, d.idxOff = fragStart, fragStart, fragStart

	var fileLimit int64
	if n, complete := src.Size(); complete {
		fileLimit = n
	}
	budget := MaxSamples
	kept := mv.tracks[:0]
	for _, tr := range mv.tracks {
		tab, err := buildTable(tr, &budget, fileLimit)
		if err != nil {
			if errors.Is(err, media.ErrTooLarge) {
				return nil, err
			}
			if !mv.hasMvex {
				continue // drop the broken track
			}
			tab = nil
		}
		kept = append(kept, tr)
		d.tabs = append(d.tabs, tab)
	}
	mv.tracks = kept
	if len(kept) == 0 {
		return nil, errInvalid("no track with a valid sample table")
	}
	d.pos = make([]int, len(kept))
	d.gov = 0
	for i, tr := range kept {
		if tr.t.Kind == media.KindVideo && tr.t.Codec != "" {
			d.gov = i
			break
		}
	}
	for _, tr := range kept {
		d.tracks = append(d.tracks, tr.t)
	}
	switch {
	case mv.duration > 0 && mv.timescale > 0 && mv.duration < 1<<62:
		d.dur = ticksToDur(int64(mv.duration), mv.timescale)
	case mv.mehd > 0 && mv.timescale > 0 && mv.mehd < 1<<62:
		d.dur = ticksToDur(int64(mv.mehd), mv.timescale)
	default:
		for _, tr := range kept {
			d.dur = max(d.dur, tr.t.Duration)
		}
	}
	if sidx != nil && mv.hasMvex {
		d.addSidx(sidx, sidxEnd)
	}
	if _, complete := src.Size(); d.dur == 0 && mv.hasMvex && complete {
		d.scanDuration()
	}
	return d, nil
}

func mvexIn(moov []byte) bool {
	_, ok := child(moov, fourcc("mvex"))
	return ok
}

// maxDurationScan bounds the fragments indexed by scanDuration.
const maxDurationScan = 4096

// scanDuration indexes the fragments of a complete fragmented file that
// declares no duration (no mvhd/mehd duration, no sidx) and takes the
// end of the last sample as the duration, as FFmpeg does. The index is
// kept for seeking.
func (d *Demuxer) scanDuration() {
	var end time.Duration
	totalSamples := 0
	for i := 0; i < maxDurationScan; i++ {
		moofOff, size, payload, err := d.scanMoof(d.idxOff)
		if err != nil {
			d.idxEnd = err == io.EOF
			break
		}
		d.idxOff = moofOff + size
		samples, err := parseMoof(payload, moofOff, d.mv, false)
		if err != nil {
			continue
		}
		totalSamples += len(samples)
		if totalSamples > MaxSamples {
			break
		}
		d.noteFragment(moofOff, samples)
		for j := range samples {
			s := &samples[j]
			tr := d.mv.tracks[s.tr]
			end = max(end, ticksToDur(s.dts+int64(s.cto)+int64(s.dur)-tr.editOffset, tr.timescale))
		}
	}
	for _, tr := range d.mv.tracks {
		tr.nextDTS = 0 // decode-time continuation restarts for reading
	}
	if d.idxEnd {
		d.dur = end
	}
}

// Tracks implements media.Demuxer.
func (d *Demuxer) Tracks() []media.Track { return append([]media.Track(nil), d.tracks...) }

// Duration implements media.Demuxer.
func (d *Demuxer) Duration() time.Duration { return d.dur }

// read reads n bytes at off. io.ErrUnexpectedEOF when the (complete)
// source ends first, media.ErrNeedMore when the bytes are not there yet.
func (d *Demuxer) read(off, n int64) ([]byte, error) {
	if n < 0 || n > MaxMoovSize+MaxMoofSize {
		return nil, errTooLarge("read of %d bytes", n)
	}
	if sz, complete := d.src.Size(); off+n > sz {
		if complete {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, media.ErrNeedMore // don't allocate before the bytes exist
	}
	b := make([]byte, n)
	if err := readFull(d.src, b, off); err != nil {
		return nil, err
	}
	return b, nil
}

func readFull(src media.Source, b []byte, off int64) error {
	k, err := src.ReadAt(b, off)
	if k == len(b) {
		return nil
	}
	if errors.Is(err, media.ErrNeedMore) {
		return media.ErrNeedMore
	}
	if err == nil || err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// header reads the box header at off; io.EOF when no complete header
// remains in a complete source.
func (d *Demuxer) header(off int64) (typ uint32, size int64, hdr int, err error) {
	var b [32]byte
	sz, complete := d.src.Size()
	if complete && off+8 > sz {
		return 0, 0, 0, io.EOF
	}
	need := 8
	for {
		if complete && off+int64(need) > sz {
			return 0, 0, 0, io.EOF
		}
		if err := readFull(d.src, b[:need], off); err != nil {
			if err == io.ErrUnexpectedEOF {
				return 0, 0, 0, io.EOF
			}
			return 0, 0, 0, err
		}
		typ, size, hdr, err = boxHeader(b[:need])
		if err == errTruncated {
			need += 8
			if need > len(b) {
				return 0, 0, 0, errInvalid("box header")
			}
			continue
		}
		return typ, size, hdr, err
	}
}

// ReadSample implements media.Demuxer.
func (d *Demuxer) ReadSample() (s media.Sample, err error) {
	defer func() {
		if r := recover(); r != nil {
			s, err = media.Sample{}, errInvalid("internal error: %v", r)
		}
	}()
	if !d.inFrags {
		best := -1
		var bestOff int64
		for i, tab := range d.tabs {
			if p := d.pos[i]; p < len(tab) && (best < 0 || tab[p].off < bestOff) {
				best, bestOff = i, tab[p].off
			}
		}
		if best >= 0 {
			si := d.tabs[best][d.pos[best]]
			s, err := d.sample(best, si.off, si.size, si.dts, si.cto, si.dur, si.key)
			if err == media.ErrNeedMore {
				return s, err
			}
			d.pos[best]++
			return s, err
		}
		if !d.mv.hasMvex {
			return media.Sample{}, io.EOF
		}
		d.inFrags = true
	}
	for {
		if d.curPos < len(d.cur) {
			fs := d.cur[d.curPos]
			s, err := d.sample(fs.tr, fs.off, fs.size, fs.dts, fs.cto, fs.dur, fs.key)
			if err == media.ErrNeedMore {
				return s, err
			}
			d.curPos++
			return s, err
		}
		if err := d.nextFragment(); err != nil {
			return media.Sample{}, err
		}
	}
}

func (d *Demuxer) sample(ti int, off int64, size uint32, dts int64, cto int32, dur uint32, key bool) (media.Sample, error) {
	if size > media.MaxSampleSize {
		return media.Sample{}, errTooLarge("sample of %d bytes", size)
	}
	data, err := d.read(off, int64(size))
	if err != nil {
		if err == io.ErrUnexpectedEOF {
			// Truncated file: end of the presentation.
			return media.Sample{}, io.EOF
		}
		return media.Sample{}, err
	}
	return d.mv.sample(&fragSample{tr: ti, dts: dts, cto: cto, dur: dur, key: key}, data), nil
}

// scanMoof finds the next moof box at or after off and reads it.
func (d *Demuxer) scanMoof(off int64) (moofOff, size int64, payload []byte, err error) {
	for boxes := 0; boxes < maxTopLevelBoxes; boxes++ {
		typ, size, hdr, err := d.header(off)
		if err != nil {
			return 0, 0, nil, err
		}
		if typ == typMoof {
			if size < 0 {
				return 0, 0, nil, errInvalid("moof without size")
			}
			if size-int64(hdr) > MaxMoofSize {
				return 0, 0, nil, errTooLarge("moof of %d bytes", size)
			}
			b, err := d.read(off+int64(hdr), size-int64(hdr))
			if err == io.ErrUnexpectedEOF {
				return 0, 0, nil, io.EOF
			}
			if err != nil {
				return 0, 0, nil, err
			}
			return off, size, b, nil
		}
		if size < 0 || off+size > 1<<62 {
			return 0, 0, nil, io.EOF
		}
		off += size
	}
	return 0, 0, nil, io.EOF
}

// nextFragment loads the next moof after scanOff into cur.
func (d *Demuxer) nextFragment() error {
	if d.scanEnd {
		return io.EOF
	}
	moofOff, size, payload, err := d.scanMoof(d.scanOff)
	if err == io.EOF {
		d.scanEnd = true
	}
	if err != nil {
		return err
	}
	d.scanOff = moofOff + size
	samples, err := parseMoof(payload, moofOff, d.mv, false)
	if err != nil {
		return err // skips the broken fragment; the next call continues
	}
	d.noteFragment(moofOff, samples)
	if d.seekSet {
		d.seekSet = false
		samples = d.trimFragment(samples, d.seekTo)
	}
	d.cur, d.curPos = samples, 0
	return nil
}

func (d *Demuxer) pts(fs *fragSample) time.Duration {
	tr := d.mv.tracks[fs.tr]
	return ticksToDur(fs.dts+int64(fs.cto)-tr.editOffset, tr.timescale)
}

// noteFragment records a parsed fragment's start time (earliest PTS of
// the governing track, else of any track) in the fragment index.
func (d *Demuxer) noteFragment(off int64, samples []fragSample) {
	if len(samples) == 0 {
		return
	}
	var start time.Duration
	found := false
	for pass := 0; pass < 2 && !found; pass++ {
		for i := range samples {
			if pass == 0 && samples[i].tr != d.gov {
				continue
			}
			if p := d.pts(&samples[i]); !found || p < start {
				start, found = p, true
			}
		}
	}
	d.setFrag(off, start)
}

func (d *Demuxer) setFrag(off int64, start time.Duration) {
	i := sort.Search(len(d.frags), func(i int) bool { return d.frags[i].off >= off })
	if i < len(d.frags) && d.frags[i].off == off {
		d.frags[i].start = start
		return
	}
	d.frags = append(d.frags, fragRef{})
	copy(d.frags[i+1:], d.frags[i:])
	d.frags[i] = fragRef{off: off, start: start}
}

func satSubDur(a, b time.Duration) time.Duration {
	if b < 0 && a > math.MaxInt64+b {
		return math.MaxInt64
	}
	if b > 0 && a < math.MinInt64+b {
		return math.MinInt64
	}
	return a - b
}

// addSidx seeds the fragment index from a segment index box.
func (d *Demuxer) addSidx(b []byte, end int64) {
	r := reader{b: b}
	v, _ := r.fullBox()
	id := r.u32()
	ts := r.u32()
	var ept, first uint64
	if v == 0 {
		ept, first = uint64(r.u32()), uint64(r.u32())
	} else {
		ept, first = r.u64(), r.u64()
	}
	r.skip(2)
	n := int(r.u16())
	if r.err || ts == 0 || ept > 1<<56 || first > 1<<56 || uint64(n)*12 > uint64(r.left()) {
		return
	}
	ti := -1
	for i, tr := range d.mv.tracks {
		if uint32(tr.t.ID) == id {
			ti = i
		}
	}
	if ti < 0 {
		return
	}
	edit := d.mv.tracks[ti].editOffset
	editDur := ticksToDur(edit, d.mv.tracks[ti].timescale)
	off := end + int64(first)
	t := ept
	for i := 0; i < n; i++ {
		ref := r.u32()
		dur := r.u32()
		r.skip(4)
		if ref>>31 != 0 {
			return // hierarchical sidx: not used
		}
		pts := ticksToDur(int64(t), ts)
		d.setFrag(off, satSubDur(pts, editDur))
		off += int64(ref & 0x7fffffff)
		t += uint64(dur)
	}
}

// Seek implements media.Demuxer: every track restarts at the last random
// access point at or before t; the governing (video) track picks the
// key frame, the other tracks follow its time.
func (d *Demuxer) Seek(t time.Duration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errInvalid("internal error: %v", r)
		}
	}()
	d.cur, d.curPos, d.seekSet = nil, 0, false
	d.scanOff, d.scanEnd, d.inFrags = d.fragStart, false, false
	if len(d.tabs[d.gov]) > 0 || !d.mv.hasMvex {
		target := t
		if t <= d.firstKeyPTS() {
			// Seeking to the start: restart every track from its first
			// sample (keeps AAC priming / pre-roll samples).
			for i := range d.pos {
				d.pos[i] = 0
			}
			return nil
		}
		if len(d.tabs[d.gov]) > 0 {
			i := d.keyAtOrBefore(d.gov, t)
			d.pos[d.gov] = i
			if i < len(d.tabs[d.gov]) {
				si := d.tabs[d.gov][i]
				tr := d.mv.tracks[d.gov]
				target = ticksToDur(si.dts+int64(si.cto)-tr.editOffset, tr.timescale)
				if target > t {
					target = t
				}
			}
		}
		for i := range d.tabs {
			if i != d.gov {
				d.pos[i] = d.keyAtOrBefore(i, target)
			}
		}
		return nil
	}
	// Fragmented: skip the (empty) tables, find the fragment.
	for i := range d.pos {
		d.pos[i] = len(d.tabs[i])
	}
	d.inFrags = true
	const maxSeekFrags = 1 << 16
	for !d.idxEnd && len(d.frags) < maxSeekFrags && (len(d.frags) == 0 || d.frags[len(d.frags)-1].start <= t) {
		moofOff, size, payload, err := d.scanMoof(d.idxOff)
		if err == media.ErrNeedMore {
			return err
		}
		if err != nil {
			d.idxEnd = true
			break
		}
		d.idxOff = moofOff + size
		if samples, err := parseMoof(payload, moofOff, d.mv, false); err == nil {
			d.noteFragment(moofOff, samples)
		}
	}
	i := sort.Search(len(d.frags), func(i int) bool { return d.frags[i].start > t }) - 1
	if i < 0 {
		return nil // before the first fragment: read from the start
	}
	d.scanOff = d.frags[i].off
	d.seekTo, d.seekSet = t, true
	return nil
}

// firstKeyPTS is the PTS of the governing track's first sync sample in
// the sample tables (MinInt64 when there is none).
func (d *Demuxer) firstKeyPTS() time.Duration {
	tab := d.tabs[d.gov]
	tr := d.mv.tracks[d.gov]
	for i := range tab {
		if tab[i].key {
			return ticksToDur(tab[i].dts+int64(tab[i].cto)-tr.editOffset, tr.timescale)
		}
	}
	return math.MinInt64
}

// keyAtOrBefore returns the index of the last sync sample of track ti
// whose PTS is <= t (the first sync sample when none is).
func (d *Demuxer) keyAtOrBefore(ti int, t time.Duration) int {
	tab := d.tabs[ti]
	tr := d.mv.tracks[ti]
	if len(tab) == 0 {
		return 0
	}
	// last sample with DTS <= t (DTS is non-decreasing)
	j := sort.Search(len(tab), func(i int) bool {
		return ticksToDur(tab[i].dts-tr.editOffset, tr.timescale) > t
	}) - 1
	for ; j >= 0; j-- {
		if tab[j].key && ticksToDur(tab[j].dts+int64(tab[j].cto)-tr.editOffset, tr.timescale) <= t {
			return j
		}
	}
	for i := range tab {
		if tab[i].key {
			return i
		}
	}
	return 0
}

// trimFragment drops the samples of a freshly loaded fragment that come
// before the seek target: the governing track starts at its last key
// frame with PTS <= t, the other tracks at their last sample with PTS <=
// that key frame's PTS.
func (d *Demuxer) trimFragment(s []fragSample, t time.Duration) []fragSample {
	keyIdx := -1
	firstGov := -1
	for i := range s {
		if s[i].tr != d.gov {
			continue
		}
		if firstGov < 0 {
			firstGov = i
		}
		if s[i].key && d.pts(&s[i]) <= t {
			keyIdx = i
		}
	}
	if keyIdx < 0 {
		return s // target before this fragment: start at its beginning
	}
	target := d.pts(&s[keyIdx])
	start := make([]int, len(d.mv.tracks))
	for i := range start {
		start[i] = -1
	}
	start[d.gov] = keyIdx
	for i := range s {
		if s[i].tr != d.gov && d.pts(&s[i]) <= target {
			start[s[i].tr] = i
		}
	}
	out := s[:0:0]
	for i := range s {
		if st := start[s[i].tr]; st < 0 || i >= st {
			out = append(out, s[i])
		}
	}
	return out
}
