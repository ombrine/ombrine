package mp4

import (
	"errors"

	"browser/media"
)

// movie is the parsed moov box.
type movie struct {
	timescale uint32
	duration  uint64 // mvhd duration in timescale units (0 = unknown)
	mehd      uint64 // mvex/mehd fragment_duration (movie timescale)
	hasMvex   bool
	tracks    []*track
	// ignored lists track IDs of trak boxes we do not expose (text,
	// metadata, unusable): their trafs are skipped, not errors.
	ignored []uint32
}

// track is one usable trak of the movie.
type track struct {
	t         media.Track
	timescale uint32
	duration  uint64 // mdhd duration (track timescale)
	// editOffset is subtracted from every decode/composition time
	// (Chromium behaviour): the media time of the first non-empty edit
	// minus a leading empty edit's duration (in track ticks).
	editOffset int64
	emptyEdit  uint64 // leading empty edit duration (movie timescale)

	// raw sample table boxes (payloads, sub-slices of the moov buffer)
	stts, ctts, stss, stsc, stsz, stz2, stco, co64 []byte

	// PCM: bytes per audio frame (all channels), > 0 for PCM tracks.
	pcmFrameBytes int

	trex trexDefaults

	// fragment decode time continuation (no tfdt)
	nextDTS int64
}

type trexDefaults struct {
	sdi, dur, size, flags uint32
}

// isQuickTime reports whether an ftyp payload declares a QuickTime file.
func isQuickTime(ftyp []byte) bool {
	if len(ftyp) < 4 {
		return true
	}
	if string(ftyp[:4]) == "qt  " {
		return true
	}
	for i := 8; i+4 <= len(ftyp); i += 4 {
		if string(ftyp[i:i+4]) == "qt  " {
			return true
		}
	}
	return false
}

// parseMoov parses a moov payload. Tracks that are not audio/video, use
// malformed boxes or exceed MaxTracks are skipped; a moov with no usable
// track is an error.
func parseMoov(b []byte, qt bool) (*movie, error) {
	mv := &movie{}
	var trexs []trexDefaults
	var trexIDs []uint32
	it := boxIter{b: b}
	sawMvhd := false
	for it.next() {
		switch it.typ {
		case fourcc("mvhd"):
			r := reader{b: it.data}
			v, _ := r.fullBox()
			if v == 1 {
				r.skip(16)
				mv.timescale = r.u32()
				mv.duration = r.u64()
			} else {
				r.skip(8)
				mv.timescale = r.u32()
				mv.duration = uint64(r.u32())
			}
			if r.err {
				return nil, errInvalid("mvhd truncated")
			}
			if mv.duration == 0xffffffff || mv.duration == 0xffffffffffffffff {
				mv.duration = 0
			}
			sawMvhd = true
		case fourcc("trak"):
			if len(mv.tracks) >= media.MaxTracks {
				continue
			}
			tr, err := parseTrak(it.data, qt)
			if err != nil {
				if errors.Is(err, media.ErrTooLarge) {
					return nil, err
				}
			}
			if err != nil || tr == nil {
				// skip unusable tracks, remembering their IDs
				if tk, ok := child(it.data, fourcc("tkhd")); ok && len(mv.ignored) < media.MaxTracks {
					r := reader{b: tk}
					v, _ := r.fullBox()
					if v == 1 {
						r.skip(16)
					} else {
						r.skip(8)
					}
					if id := r.u32(); !r.err {
						mv.ignored = append(mv.ignored, id)
					}
				}
				continue
			}
			dup := false
			for _, o := range mv.tracks {
				if o.t.ID == tr.t.ID {
					dup = true
				}
			}
			if !dup {
				mv.tracks = append(mv.tracks, tr)
			}
		case fourcc("mvex"):
			mv.hasMvex = true
			mit := boxIter{b: it.data}
			for mit.next() {
				r := reader{b: mit.data}
				switch mit.typ {
				case fourcc("mehd"):
					v, _ := r.fullBox()
					if v == 1 {
						mv.mehd = r.u64()
					} else {
						mv.mehd = uint64(r.u32())
					}
					if r.err {
						mv.mehd = 0
					}
				case fourcc("trex"):
					r.fullBox()
					id := r.u32()
					d := trexDefaults{sdi: r.u32(), dur: r.u32(), size: r.u32(), flags: r.u32()}
					if !r.err && len(trexs) < media.MaxTracks*2 {
						trexs = append(trexs, d)
						trexIDs = append(trexIDs, id)
					}
				}
			}
		}
	}
	if it.err != nil && len(mv.tracks) == 0 {
		return nil, it.err
	}
	if !sawMvhd {
		mv.timescale = 0
	}
	if len(mv.tracks) == 0 {
		return nil, errInvalid("moov has no supported track")
	}
	for _, tr := range mv.tracks {
		if tr.emptyEdit > 0 && mv.timescale > 0 {
			prod := tr.emptyEdit * uint64(tr.timescale)
			if prod/uint64(tr.timescale) == tr.emptyEdit {
				if u := prod / uint64(mv.timescale); u < 1<<56 {
					tr.editOffset -= int64(u)
				}
			}
		}
		for i, id := range trexIDs {
			if int(id) == tr.t.ID {
				tr.trex = trexs[i]
			}
		}
		if mv.duration > 0 && mv.timescale > 0 && tr.t.Duration == 0 {
			tr.t.Duration = ticksToDur(int64(min(mv.duration, 1<<62)), mv.timescale)
		}
	}
	return mv, nil
}

// parseTrak returns nil (no error) for tracks we do not expose (text,
// metadata, hint).
func parseTrak(b []byte, qt bool) (*track, error) {
	tr := &track{}
	var mdia []byte
	var enabled bool
	var tkhdOK bool
	it := boxIter{b: b}
	for it.next() {
		switch it.typ {
		case fourcc("tkhd"):
			r := reader{b: it.data}
			v, flags := r.fullBox()
			if v == 1 {
				r.skip(16)
			} else {
				r.skip(8)
			}
			id := r.u32()
			if r.err || id == 0 || id > 1<<31-1 {
				return nil, errInvalid("tkhd")
			}
			tr.t.ID = int(id)
			enabled = flags&1 != 0
			tkhdOK = true
		case fourcc("edts"):
			if elst, ok := child(it.data, fourcc("elst")); ok {
				r := reader{b: elst}
				v, _ := r.fullBox()
				n := r.u32()
				// Chromium (TrackRunIterator::Init): a leading empty edit
				// (media_time < 0) delays the presentation by its segment
				// duration; the media_time of the next edit is subtracted;
				// further entries are ignored.
				for i := uint32(0); i < n && i < 2 && !r.err; i++ {
					var segDur uint64
					var mediaTime int64
					if v == 1 {
						segDur = r.u64()
						mediaTime = int64(r.u64())
					} else {
						segDur = uint64(r.u32())
						mediaTime = int64(int32(r.u32()))
					}
					r.skip(4) // media_rate
					if r.err {
						break
					}
					if mediaTime < 0 {
						if i == 0 && segDur < 1<<48 {
							tr.emptyEdit = segDur
						}
						if i == 0 {
							continue
						}
						break
					}
					if mediaTime < 1<<56 {
						tr.editOffset = mediaTime
					}
					break
				}
			}
		case fourcc("mdia"):
			mdia = it.data
		}
	}
	if !tkhdOK || mdia == nil {
		return nil, errInvalid("trak without tkhd/mdia")
	}
	tr.t.Default = enabled
	var handler uint32
	var stbl []byte
	it = boxIter{b: mdia}
	for it.next() {
		r := reader{b: it.data}
		switch it.typ {
		case fourcc("mdhd"):
			v, _ := r.fullBox()
			if v == 1 {
				r.skip(16)
				tr.timescale = r.u32()
				tr.duration = r.u64()
			} else {
				r.skip(8)
				tr.timescale = r.u32()
				tr.duration = uint64(r.u32())
				if tr.duration == 0xffffffff {
					tr.duration = 0
				}
			}
			lang := r.u16()
			if r.err {
				return nil, errInvalid("mdhd")
			}
			tr.t.Language = isoLanguage(lang)
		case fourcc("hdlr"):
			r.fullBox()
			r.skip(4)
			handler = r.u32()
		case fourcc("minf"):
			if s, ok := child(it.data, fourcc("stbl")); ok {
				stbl = s
			}
		}
	}
	switch handler {
	case fourcc("vide"):
		tr.t.Kind = media.KindVideo
	case fourcc("soun"):
		tr.t.Kind = media.KindAudio
	default:
		return nil, nil
	}
	if tr.timescale == 0 || stbl == nil {
		return nil, errInvalid("track %d: no timescale or stbl", tr.t.ID)
	}
	if tr.duration > 0 && tr.duration < 1<<62 {
		tr.t.Duration = ticksToDur(int64(tr.duration), tr.timescale)
	}
	var stsd []byte
	it = boxIter{b: stbl}
	for it.next() {
		switch it.typ {
		case fourcc("stsd"):
			stsd = it.data
		case fourcc("stts"):
			tr.stts = it.data
		case fourcc("ctts"):
			tr.ctts = it.data
		case fourcc("stss"):
			tr.stss = it.data
		case fourcc("stsc"):
			tr.stsc = it.data
		case fourcc("stsz"):
			tr.stsz = it.data
		case fourcc("stz2"):
			tr.stz2 = it.data
		case fourcc("stco"):
			tr.stco = it.data
		case fourcc("co64"):
			tr.co64 = it.data
		}
	}
	if stsd == nil {
		return nil, errInvalid("track %d: no stsd", tr.t.ID)
	}
	r := reader{b: stsd}
	r.fullBox()
	if n := r.u32(); n == 0 || r.err {
		return nil, errInvalid("track %d: empty stsd", tr.t.ID)
	}
	eit := boxIter{b: r.rest()}
	if !eit.next() {
		return nil, errInvalid("track %d: bad sample entry", tr.t.ID)
	}
	if err := parseSampleEntry(tr, eit.typ, eit.data, qt); err != nil {
		return nil, err
	}
	return tr, nil
}

// isoLanguage decodes the packed ISO-639-2/T code of mdhd. QuickTime
// Macintosh language codes (< 0x400) and "und" give "".
func isoLanguage(v uint16) string {
	if v < 0x400 || v == 0x7fff {
		return ""
	}
	b := [3]byte{byte(v>>10&31) + 0x60, byte(v>>5&31) + 0x60, byte(v&31) + 0x60}
	for _, c := range b {
		if c < 'a' || c > 'z' {
			return ""
		}
	}
	s := string(b[:])
	if s == "und" {
		return ""
	}
	return s
}
