package webm

import (
	"errors"
	"io"
	"sort"
	"time"

	"browser/media"
)

const (
	maxHeaderElems = 1 << 16 // top-level elements before the first Cluster
	maxScanSteps   = 1 << 20 // element headers visited by one Seek scan
	maxIndex       = 1 << 20 // clusters remembered by the scan index
	maxBlockSize   = media.MaxSampleSize + 1<<16
)

// clusterEntry is one cluster found by the seek scan.
type clusterEntry struct {
	pos int64
	t   time.Duration
	key bool // first video block is a keyframe (or unknown)
}

// Demuxer reads a progressive WebM/Matroska file. It implements
// media.Demuxer.
type Demuxer struct {
	src          media.Source
	h            header
	tracks       []media.Track
	segStart     int64
	segEnd       int64 // -1: unknown size (live)
	firstCluster int64
	seekHead     map[uint32]int64

	pos       int64 // next element header
	inCluster bool
	clOpen    bool  // unknown-size cluster: ends at the next non-child element
	clEnd     int64 // end bound (segment end for open clusters); -1 unknown
	clTS      int64
	clHaveTS  bool

	queue []media.Sample
	qi    int
	// needKey: after a seek, video samples of these tracks are dropped
	// until a keyframe with PTS >= the value (the last keyframe at or
	// before the seek target when the seek found it, else any keyframe).
	needKey map[int]time.Duration

	cuesState int // 0 not loaded, 1 loaded, 2 absent/unusable
	cues      []cuePoint

	idx     []clusterEntry
	scanPos int64 // next segment-level position the scan indexes; -1 done
}

var errNoTimestamp = errors.Join(media.ErrInvalid, errors.New("webm: block before cluster Timestamp"))

// Open parses the headers of a WebM/Matroska file (EBML header, Segment
// Info, Tracks, SeekHead and Cues when they precede the clusters). It
// returns media.ErrNeedMore while those have not been received yet.
func Open(src media.Source) (d *Demuxer, err error) {
	defer func() {
		if r := recover(); r != nil {
			d, err = nil, errors.Join(media.ErrInvalid, errors.New("webm: internal error"))
		}
	}()
	d = &Demuxer{src: src, h: header{maxSizeLen: 8, tsScale: defaultTSScale}, seekHead: map[uint32]int64{}}
	id, size, n, err := d.readHeader(0)
	if err != nil {
		if errors.Is(err, media.ErrNeedMore) {
			return nil, err
		}
		return nil, errNotEBML
	}
	if id != idEBML || size == unknownSize || size > maxEBMLHeaderSize {
		return nil, errNotEBML
	}
	body, err := d.readBody(int64(n), size)
	if err != nil {
		return nil, eofInvalid(err)
	}
	if d.h.maxSizeLen, err = parseEBMLHeader(body); err != nil {
		return nil, err
	}
	pos := int64(n) + size
	for i := 0; ; i++ {
		id, size, n, err := d.readHeader(pos)
		if err != nil {
			return nil, eofInvalid(err)
		}
		if id == idSegment {
			d.segStart = pos + int64(n)
			d.segEnd = -1
			if size != unknownSize {
				d.segEnd = d.segStart + size
			}
			break
		}
		if i >= 16 || size == unknownSize {
			return nil, errors.Join(media.ErrInvalid, errors.New("webm: no Segment"))
		}
		pos += int64(n) + size
	}

	haveInfo, haveTracks := false, false
	pos = d.segStart
	d.firstCluster = -1
scan:
	for i := 0; d.segEnd < 0 || pos < d.segEnd; i++ {
		if i >= maxHeaderElems {
			return nil, errors.Join(media.ErrTooLarge, errors.New("webm: too many elements before the first Cluster"))
		}
		id, size, n, err := d.readHeader(pos)
		if err != nil {
			if errors.Is(err, io.EOF) || (errors.Is(err, media.ErrNeedMore) && haveTracks && haveInfo) {
				break
			}
			return nil, err
		}
		if id == idCluster {
			d.firstCluster = pos
			break
		}
		if size == unknownSize {
			return nil, errors.Join(media.ErrInvalid, errUnknown)
		}
		if (id == idInfo && haveInfo) || (id == idTracks && haveTracks) {
			id = idVoid // only the first Info/Tracks of a Segment counts
		}
		switch id {
		case idSeekHead, idInfo, idTracks, idCues:
			err := d.parseTopLevel(id, pos+int64(n), size)
			switch {
			case err == nil:
				haveInfo = haveInfo || id == idInfo
				haveTracks = haveTracks || id == idTracks
			case errors.Is(err, media.ErrNeedMore):
				if haveTracks && haveInfo {
					// play what has arrived; ReadSample walks on from here
					break scan
				}
				return nil, err
			case id == idCues:
				d.cuesState = 2
			case id == idSeekHead:
			default:
				return nil, eofInvalid(err)
			}
		}
		pos += int64(n) + size
	}
	if d.firstCluster < 0 {
		d.firstCluster = pos
	}
	// Info/Tracks after the clusters (rare): follow the SeekHead.
	for _, want := range []uint32{idInfo, idTracks} {
		if (want == idInfo && haveInfo) || (want == idTracks && haveTracks) {
			continue
		}
		rel, ok := d.seekHead[want]
		if !ok {
			continue
		}
		p := d.segStart + rel
		id, size, n, err := d.readHeader(p)
		if err != nil {
			return nil, eofInvalid(err)
		}
		if id != want || size == unknownSize {
			continue
		}
		if err := d.parseTopLevel(id, p+int64(n), size); err != nil {
			return nil, eofInvalid(err)
		}
		haveTracks = haveTracks || id == idTracks
	}
	if !haveTracks {
		return nil, errNoTracks
	}
	d.tracks = d.h.publicTracks()
	d.pos = d.firstCluster
	d.scanPos = d.firstCluster
	if _, complete := src.Size(); complete && d.cuesState == 0 {
		if rel, ok := d.seekHead[idCues]; ok {
			d.loadCuesAt(d.segStart + rel)
		}
	}
	return d, nil
}

func eofInvalid(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.Join(media.ErrInvalid, errors.New("webm: truncated header"))
	}
	return err
}

// parseTopLevel reads and parses one bounded top-level element body.
func (d *Demuxer) parseTopLevel(id uint32, pos, size int64) error {
	limit := int64(maxInfoSize)
	switch id {
	case idTracks:
		limit = maxTracksSize
	case idSeekHead:
		limit = maxSeekHeadSize
	case idCues:
		limit = maxCuesSize
	}
	if size > limit {
		return errors.Join(media.ErrTooLarge, errors.New("webm: header element too large"))
	}
	b, err := d.readBody(pos, size)
	if err != nil {
		return err
	}
	switch id {
	case idSeekHead:
		parseSeekHead(b, d.seekHead)
	case idInfo:
		return parseInfo(b, &d.h)
	case idTracks:
		return parseTracks(b, &d.h)
	case idCues:
		if d.cuesState == 0 {
			d.setCues(parseCues(b, d.h.tsScale))
		}
	}
	return nil
}

func (d *Demuxer) setCues(c []cuePoint, err error) {
	if err != nil || len(c) == 0 {
		d.cuesState = 2
		return
	}
	d.cues, d.cuesState = c, 1
}

// loadCuesAt loads the Cues element at pos. Only ErrNeedMore is returned
// (unusable cues mark the demuxer cue-less).
func (d *Demuxer) loadCuesAt(pos int64) error {
	id, size, n, err := d.readHeader(pos)
	if errors.Is(err, media.ErrNeedMore) {
		return err
	}
	if err != nil || id != idCues || size == unknownSize || size > maxCuesSize {
		d.cuesState = 2
		return nil
	}
	b, err := d.readBody(pos+int64(n), size)
	if errors.Is(err, media.ErrNeedMore) {
		return err
	}
	if err != nil {
		d.cuesState = 2
		return nil
	}
	d.setCues(parseCues(b, d.h.tsScale))
	return nil
}

// readHeader reads the element header at pos.
func (d *Demuxer) readHeader(pos int64) (id uint32, size int64, n int, err error) {
	var buf [12]byte
	k, rerr := d.src.ReadAt(buf[:], pos)
	if k < 0 || k > len(buf) {
		return 0, 0, 0, errors.Join(media.ErrInvalid, errors.New("webm: bad ReadAt"))
	}
	id, size, n, perr := readHeaderBytes(buf[:k], d.h.maxSizeLen)
	if perr != nil {
		return 0, 0, 0, errors.Join(media.ErrInvalid, perr)
	}
	if n == 0 {
		if rerr == nil || errors.Is(rerr, io.ErrUnexpectedEOF) {
			rerr = io.EOF
		}
		return 0, 0, 0, rerr
	}
	return id, size, n, nil
}

// readBody reads size bytes at pos into a new buffer. Nothing is
// allocated before the bytes are known to be available.
func (d *Demuxer) readBody(pos, size int64) ([]byte, error) {
	if size < 0 || size > maxTracksSize*4 {
		return nil, errors.Join(media.ErrTooLarge, errors.New("webm: element too large"))
	}
	avail, complete := d.src.Size()
	if pos+size > avail {
		if complete {
			return nil, io.EOF
		}
		return nil, media.ErrNeedMore
	}
	b := make([]byte, size)
	k, err := d.src.ReadAt(b, pos)
	if k == len(b) {
		return b, nil
	}
	if err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}
	return nil, err
}

// Tracks returns the tracks of the file.
func (d *Demuxer) Tracks() []media.Track {
	out := make([]media.Track, len(d.tracks))
	copy(out, d.tracks)
	return out
}

// Duration returns the Segment Info duration (0 when absent).
func (d *Demuxer) Duration() time.Duration { return d.h.duration }

// ReadSample returns the next sample in file order.
func (d *Demuxer) ReadSample() (s media.Sample, err error) {
	defer func() {
		if r := recover(); r != nil {
			s, err = media.Sample{}, errors.Join(media.ErrInvalid, errors.New("webm: internal error"))
		}
	}()
	for {
		for d.qi < len(d.queue) {
			s := d.queue[d.qi]
			d.queue[d.qi] = media.Sample{}
			d.qi++
			if min, ok := d.needKey[s.Track]; ok {
				if !s.Key || s.PTS < min {
					continue
				}
				delete(d.needKey, s.Track)
			}
			return s, nil
		}
		d.queue, d.qi = d.queue[:0], 0
		if err := d.step(); err != nil {
			return media.Sample{}, err
		}
	}
}

func isClusterChild(id uint32) bool {
	switch id {
	case idTimestamp, idSilentTracks, idPosition, idPrevSize, idSimpleBlock, idBlockGroup,
		idEncryptedBlock, idVoid, idCRC32, idBlockVirtual:
		return true
	}
	return false
}

// step consumes one element (or leaves an unknown-size cluster).
func (d *Demuxer) step() error {
	if d.inCluster && d.clEnd >= 0 && d.pos >= d.clEnd {
		d.inCluster = false
	}
	if d.segEnd >= 0 && d.pos >= d.segEnd {
		return io.EOF
	}
	id, size, n, err := d.readHeader(d.pos)
	if err != nil {
		return err
	}
	end := int64(-1)
	if size != unknownSize {
		end = d.pos + int64(n) + size
	}
	if d.inCluster {
		if !isClusterChild(id) && d.clOpen {
			d.inCluster = false // an unknown-size cluster ends at the next top-level element
			return nil
		}
		if end < 0 {
			return errors.Join(media.ErrInvalid, errUnknown)
		}
		if d.clEnd >= 0 && end > d.clEnd {
			return errors.Join(media.ErrInvalid, errShort)
		}
		switch id {
		case idTimestamp:
			if size > 8 {
				return errors.Join(media.ErrInvalid, errors.New("webm: bad cluster Timestamp"))
			}
			b, err := d.readBody(d.pos+int64(n), size)
			if err != nil {
				return err
			}
			v, _ := getUint(b)
			if v > maxNs {
				return errTime
			}
			d.clTS, d.clHaveTS = int64(v), true
		case idSimpleBlock, idBlockGroup:
			if size > maxBlockGroupSize {
				return errors.Join(media.ErrTooLarge, errors.New("webm: block too large"))
			}
			if !d.clHaveTS {
				return errNoTimestamp
			}
			b, err := d.readBody(d.pos+int64(n), size)
			if err != nil {
				return err
			}
			var g *groupInfo
			if id == idBlockGroup {
				var gi groupInfo
				if b, gi, err = parseBlockGroup(b); err != nil {
					return err
				}
				if b == nil {
					break
				}
				g = &gi
			}
			if len(b) > maxBlockSize {
				return errors.Join(media.ErrTooLarge, errors.New("webm: block too large"))
			}
			if d.queue, err = d.h.parseBlock(b, g, d.clTS, d.queue); err != nil {
				return err
			}
		}
		d.pos = end
		return nil
	}
	switch id {
	case idCluster:
		d.inCluster, d.clOpen, d.clEnd, d.clTS, d.clHaveTS = true, end < 0, end, 0, false
		if d.segEnd >= 0 && (end < 0 || end > d.segEnd) {
			d.clEnd = d.segEnd
		}
		d.pos += int64(n)
		return nil
	case idEBML, idSegment:
		return io.EOF // chained segments are not supported
	}
	if end < 0 {
		return errors.Join(media.ErrInvalid, errUnknown)
	}
	if id == idCues && d.cuesState == 0 {
		if err := d.loadCuesAt(d.pos); err != nil {
			return err
		}
	}
	d.pos = end
	return nil
}

// Seek positions the demuxer at the cluster holding the last keyframe at
// or before t (Cues when present, else a bounded linear cluster scan).
func (d *Demuxer) Seek(t time.Duration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.Join(media.ErrInvalid, errors.New("webm: internal error"))
		}
	}()
	pos, err := d.seekTarget(max(t, 0))
	if err != nil {
		return err
	}
	d.pos, d.inCluster = pos, false
	for i := range d.queue {
		d.queue[i] = media.Sample{}
	}
	d.queue, d.qi = d.queue[:0], 0
	d.needKey = map[int]time.Duration{}
	for _, tr := range d.tracks {
		if tr.Kind == media.KindVideo {
			d.needKey[tr.ID] = -1 << 63
		}
	}
	if vt := d.videoTrack(); vt != nil {
		if kf, ok := d.lastKeyBefore(pos, t, vt); ok {
			d.needKey[vt.t.ID] = kf
		}
	}
	return nil
}

func (d *Demuxer) videoTrack() *trackInfo {
	for _, t := range d.h.tracks {
		if t.t.Kind == media.KindVideo {
			return t
		}
	}
	return nil
}

// lastKeyBefore walks block headers from the cluster at pos (bounded) and
// returns the PTS of the last keyframe of track vt at or before t, so
// that ReadSample can skip the frames before it (Cues usually index only
// the first keyframe of a cluster).
func (d *Demuxer) lastKeyBefore(pos int64, t time.Duration, vt *trackInfo) (time.Duration, bool) {
	var (
		best         time.Duration
		found        bool
		inCl, clOpen bool
		clEnd, clTS  int64
		haveTS       bool
		p            = pos
	)
	blockHead := func(at int64, size int64) (uint64, int64, byte, bool) {
		var hb [12]byte
		k, _ := d.src.ReadAt(hb[:min(int64(len(hb)), size)], at)
		k = max(0, min(k, len(hb)))
		num, ln := readSize(hb[:k], 8)
		if ln <= 0 || num == unknownSize || k < ln+3 {
			return 0, 0, 0, false
		}
		return uint64(num), int64(int16(uint16(hb[ln])<<8 | uint16(hb[ln+1]))), hb[ln+2], true
	}
	for steps := 0; steps < 1<<16; steps++ {
		if inCl && !clOpen && p >= clEnd {
			inCl = false
		}
		id, size, n, err := d.readHeader(p)
		if err != nil {
			break
		}
		if !inCl {
			if id != idCluster {
				if size == unknownSize || id == idEBML || id == idSegment {
					break
				}
				p += int64(n) + size
				continue
			}
			inCl, clOpen, haveTS = true, size == unknownSize, false
			clEnd = p + int64(n) + size
			p += int64(n)
			continue
		}
		if !isClusterChild(id) && clOpen {
			inCl = false
			continue
		}
		if size == unknownSize {
			break
		}
		body := p + int64(n)
		var num uint64
		var rel int64
		key, isBlock := false, false
		switch id {
		case idTimestamp:
			b, err := d.readBody(body, min(size, 8))
			if err != nil {
				return best, found
			}
			v, _ := getUint(b)
			if v > maxNs {
				return best, found
			}
			clTS, haveTS = int64(v), true
		case idSimpleBlock:
			var flags byte
			var ok bool
			if num, rel, flags, ok = blockHead(body, size); ok {
				key, isBlock = flags&0x80 != 0, true
			}
		case idBlockGroup:
			// children headers only: Block (its header) and ReferenceBlock
			key = true
			q, gEnd := body, body+size
			for i := 0; i < 16 && q < gEnd; i++ {
				cid, csize, cn, err := d.readHeader(q)
				if err != nil || csize == unknownSize {
					break
				}
				switch cid {
				case idBlock:
					var ok bool
					if num, rel, _, ok = blockHead(q+int64(cn), csize); ok {
						isBlock = true
					}
				case idReferenceBlock:
					key = false
				}
				q += int64(cn) + csize
			}
		}
		if isBlock && haveTS && num == vt.number {
			pts, err := d.h.scaleTicks(clTS+rel, vt)
			if err != nil {
				break
			}
			pts -= vt.t.CodecDelay
			if pts > t {
				break
			}
			if key {
				best, found = pts, true
			}
		}
		p = body + size
	}
	return best, found
}

func (d *Demuxer) videoTrackNumber() uint64 {
	for _, t := range d.h.tracks {
		if t.t.Kind == media.KindVideo {
			return t.number
		}
	}
	return 0
}

func (d *Demuxer) seekTarget(t time.Duration) (int64, error) {
	if t == 0 {
		return d.firstCluster, nil
	}
	if d.cuesState == 0 {
		if rel, ok := d.seekHead[idCues]; ok {
			if err := d.loadCuesAt(d.segStart + rel); err != nil {
				// cues not downloaded yet: fall back to the scan
				_ = err
			}
		}
	}
	if d.cuesState == 1 {
		vt := d.videoTrackNumber()
		haveVT := false
		for _, c := range d.cues {
			if c.track == vt {
				haveVT = true
				break
			}
		}
		best := int64(-1)
		i := sort.Search(len(d.cues), func(i int) bool { return d.cues[i].t > t })
		for j := i - 1; j >= 0; j-- {
			if !haveVT || d.cues[j].track == vt {
				best = d.cues[j].cluster
				break
			}
		}
		if best < 0 {
			return d.firstCluster, nil
		}
		pos := d.segStart + best
		id, _, _, err := d.readHeader(pos)
		if errors.Is(err, media.ErrNeedMore) {
			return 0, err
		}
		if err == nil && id == idCluster {
			return pos, nil
		}
		d.cuesState = 2 // cues point at garbage: scan instead
	}
	err := d.scanTo(t)
	if errors.Is(err, media.ErrNeedMore) {
		if _, complete := d.src.Size(); !complete {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	best := d.firstCluster
	for _, e := range d.idx {
		if e.t > t {
			break
		}
		if e.key {
			best = e.pos
		}
	}
	return best, nil
}

// scanTo extends the cluster index until it holds a cluster starting after
// t or the scan reaches the end.
func (d *Demuxer) scanTo(t time.Duration) error {
	if len(d.idx) > 0 && d.idx[len(d.idx)-1].t > t {
		return nil
	}
	steps := 0
	for d.scanPos >= 0 && len(d.idx) < maxIndex {
		if steps >= maxScanSteps {
			return nil
		}
		steps++
		pos := d.scanPos
		if d.segEnd >= 0 && pos >= d.segEnd {
			d.scanPos = -1
			return nil
		}
		id, size, n, err := d.readHeader(pos)
		if errors.Is(err, io.EOF) {
			d.scanPos = -1
			return nil
		}
		if err != nil {
			if errors.Is(err, media.ErrNeedMore) {
				return err
			}
			d.scanPos = -1
			return nil
		}
		if id != idCluster {
			if size == unknownSize || id == idEBML || id == idSegment {
				d.scanPos = -1
				return nil
			}
			d.scanPos = pos + int64(n) + size
			continue
		}
		e, end, err := d.probeCluster(pos, n, size, &steps)
		if err != nil {
			if errors.Is(err, media.ErrNeedMore) {
				return err
			}
			d.scanPos = -1
			return nil
		}
		if e != nil && (len(d.idx) == 0 || d.idx[len(d.idx)-1].pos < e.pos) {
			if len(d.idx) == 0 || d.idx[len(d.idx)-1].t <= e.t {
				d.idx = append(d.idx, *e)
			}
		}
		d.scanPos = end
		if e != nil && e.t > t {
			return nil
		}
	}
	return nil
}

// probeCluster reads a cluster's Timestamp and whether its first video
// block is a keyframe; end is the position after the cluster (-1 when it
// runs to the end of the file).
func (d *Demuxer) probeCluster(pos int64, n int, size int64, steps *int) (*clusterEntry, int64, error) {
	clEnd := int64(-1)
	if size != unknownSize {
		clEnd = pos + int64(n) + size
		if d.segEnd >= 0 && clEnd > d.segEnd {
			clEnd = d.segEnd
		}
	}
	vt := d.videoTrackNumber()
	haveTS, keyKnown := false, vt == 0
	e := clusterEntry{pos: pos, key: true}
	p := pos + int64(n)
	for {
		if clEnd >= 0 && (p >= clEnd || (haveTS && keyKnown)) {
			break
		}
		if *steps >= maxScanSteps {
			return nil, 0, errors.Join(media.ErrTooLarge, errors.New("webm: scan limit"))
		}
		*steps++
		id, csize, cn, err := d.readHeader(p)
		if errors.Is(err, io.EOF) && clEnd < 0 {
			p = -1
			break
		}
		if err != nil {
			return nil, 0, err
		}
		if !isClusterChild(id) {
			if clEnd < 0 {
				break
			}
		}
		if csize == unknownSize {
			return nil, 0, errors.Join(media.ErrInvalid, errUnknown)
		}
		body := p + int64(cn)
		switch id {
		case idTimestamp:
			if !haveTS && csize <= 8 {
				b, err := d.readBody(body, csize)
				if err != nil {
					return nil, 0, err
				}
				v, _ := getUint(b)
				if v <= uint64(maxNs)/uint64(d.h.tsScale) {
					e.t = time.Duration(int64(v) * d.h.tsScale)
					haveTS = true
				}
			}
		case idSimpleBlock:
			if !keyKnown && csize >= 4 {
				var hb [12]byte
				k, _ := d.src.ReadAt(hb[:min(int64(len(hb)), csize)], body)
				num, ln := readSize(hb[:max(0, min(k, len(hb)))], 8)
				if ln > 0 && k >= ln+3 && uint64(num) == vt {
					e.key = hb[ln+2]&0x80 != 0
					keyKnown = true
				}
			}
		case idBlockGroup:
			keyKnown = true // assume a keyframe; BlockGroups rarely start clusters
		}
		p = body + csize
	}
	if !haveTS {
		return nil, d.endOf(clEnd, p), nil
	}
	return &e, d.endOf(clEnd, p), nil
}

func (d *Demuxer) endOf(clEnd, p int64) int64 {
	if clEnd >= 0 {
		return clEnd
	}
	return p
}
