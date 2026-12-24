// Package webmmux writes WebM / Matroska files the way Chromium's
// MediaRecorder does (libwebm driven by media::WebmMuxer):
//
//   - EBML header (EBMLVersion 1, MaxIDLength 4, MaxSizeLength 8,
//     DocType "webm" or "matroska", DocTypeVersion 4, DocTypeReadVersion 2);
//   - a Segment whose size is written as an 8-byte "unknown" vint, then a
//     Void that reserves room for a SeekHead, Info (TimestampScale 1 ms,
//     MuxingApp/WritingApp, a Void placeholder for Duration) and Tracks
//     (video track first; Opus with its OpusHead as CodecPrivate, PCM as
//     A_PCM/FLOAT/IEEE 32-bit, H.264 as V_MPEG4/ISO/AVC with an avcC);
//   - Clusters of unknown (8-byte) size made of SimpleBlocks with
//     millisecond timestamps; a new cluster starts at every video key
//     frame and at least every MaxClusterDuration; no Cues while live.
//
// Output is produced incrementally: Take returns the bytes written since
// the last call. When nothing was ever taken, Close finalizes the file in
// place as libwebm does for a seekable output: the Segment and Cluster
// sizes are patched, the reserved Void becomes a SeekHead (Info, Tracks,
// first Cluster, Cues) plus padding, the Duration placeholder becomes the
// Duration, and Cues (one CuePoint per cluster) are appended.
//
// The muxer is driven by one goroutine. Inputs are validated (sizes,
// track indices, timestamps) and never cause a panic; memory is bounded
// by the caller taking the output (Pending), the per-block limit
// media.MaxSampleSize and the cue list cap maxCues.
package webmmux

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"browser/media"
)

// Track describes one track of the file.
type Track struct {
	Video bool
	// Codec is a canonical media codec name: media.CodecVP8, CodecVP9,
	// CodecAV1, CodecH264 (video), CodecOpus or CodecPCM (audio).
	Codec string
	// Width and Height are the coded size of a video track; they may be
	// updated with SetVideoSize until the header is written.
	Width, Height int
	// SampleRate and Channels describe an audio track.
	SampleRate int
	Channels   int
	// CodecPrivate is the codec configuration (OpusHead, avcC, av1C).
	CodecPrivate []byte
	// UID is the TrackUID; 0 picks a random 56-bit value (as libwebm).
	UID uint64
}

// MaxClusterDuration bounds the duration of one cluster (block timestamps
// are 16-bit offsets from the cluster timestamp).
const MaxClusterDuration = 5 * time.Second

// MaxTracks bounds the tracks of one file.
const MaxTracks = 8

// maxCues bounds the cue points kept for finalization (one per cluster).
const maxCues = 1 << 16

// Errors.
var (
	ErrClosed   = errors.New("webmmux: muxer closed")
	ErrTrack    = errors.New("webmmux: invalid track")
	ErrTooLarge = errors.New("webmmux: block too large")
)

// Element IDs.
const (
	idEBML               = 0x1A45DFA3
	idEBMLVersion        = 0x4286
	idEBMLReadVersion    = 0x42F7
	idEBMLMaxIDLength    = 0x42F2
	idEBMLMaxSizeLength  = 0x42F3
	idDocType            = 0x4282
	idDocTypeVersion     = 0x4287
	idDocTypeReadVersion = 0x4285
	idVoid               = 0xEC
	idSegment            = 0x18538067
	idSeekHead           = 0x114D9B74
	idSeek               = 0x4DBB
	idSeekID             = 0x53AB
	idSeekPosition       = 0x53AC
	idInfo               = 0x1549A966
	idTimestampScale     = 0x2AD7B1
	idDuration           = 0x4489
	idMuxingApp          = 0x4D80
	idWritingApp         = 0x5741
	idTracks             = 0x1654AE6B
	idTrackEntry         = 0xAE
	idTrackNumber        = 0xD7
	idTrackUID           = 0x73C5
	idTrackType          = 0x83
	idCodecID            = 0x86
	idCodecPrivate       = 0x63A2
	idVideo              = 0xE0
	idPixelWidth         = 0xB0
	idPixelHeight        = 0xBA
	idAudio              = 0xE1
	idSamplingFrequency  = 0xB5
	idChannels           = 0x9F
	idBitDepth           = 0x6264
	idCluster            = 0x1F43B675
	idTimestamp          = 0xE7
	idSimpleBlock        = 0xA3
	idCues               = 0x1C53BB6B
	idCuePoint           = 0xBB
	idCueTime            = 0xB3
	idCueTrackPositions  = 0xB7
	idCueTrack           = 0xF7
	idCueClusterPosition = 0xF1
)

// seekReserve is the room reserved after the Segment header for the
// SeekHead of a finalized file (libwebm reserves the same 110 bytes).
const seekReserve = 110

// appName is written as MuxingApp and WritingApp (as Chromium does).
const appName = "Chrome"

// unknownSize8 is an 8-byte vint with all value bits set (unknown size).
var unknownSize8 = []byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}

type trackState struct {
	Track
	codecID string
	last    int64 // last block timestamp (ms), -1 before the first
}

type cue struct {
	tc  int64
	pos int64 // absolute offset of the Cluster element
}

// Muxer writes one file.
type Muxer struct {
	docType string
	tracks  []trackState
	video   int // index of the first video track, -1 if none

	out     []byte // output not yet taken
	base    int64  // absolute offset of out[0]
	taken   bool
	header  bool
	closed  bool
	segData int64 // absolute offset of the Segment's data
	durPos  int64 // absolute offset of the Duration placeholder

	clusterOpen  bool
	clusterTC    int64
	clusterPos   int64
	clusterEmpty bool
	cues         []cue
	cuesFull     bool  // more clusters than maxCues: Close keeps the file live
	end          int64 // largest block end time (ms)
}

// New returns a muxer for tracks. docType is "webm" or "matroska" (H.264
// and PCM need "matroska", as Chromium writes them).
func New(docType string, tracks []Track) (*Muxer, error) {
	if docType != "webm" && docType != "matroska" {
		return nil, fmt.Errorf("%w: doc type %q", ErrTrack, docType)
	}
	if len(tracks) == 0 || len(tracks) > MaxTracks {
		return nil, fmt.Errorf("%w: %d tracks", ErrTrack, len(tracks))
	}
	m := &Muxer{docType: docType, video: -1}
	for i, t := range tracks {
		id, err := codecID(t, docType)
		if err != nil {
			return nil, err
		}
		if t.Video {
			if t.Width < 0 || t.Height < 0 || t.Width > media.MaxVideoWidth || t.Height > media.MaxVideoHeight {
				return nil, fmt.Errorf("%w: video size %dx%d", ErrTrack, t.Width, t.Height)
			}
			if m.video < 0 {
				m.video = i
			}
		} else if t.SampleRate < 1 || t.SampleRate > media.MaxSampleRate || t.Channels < 1 || t.Channels > media.MaxChannels {
			return nil, fmt.Errorf("%w: audio %d Hz, %d channels", ErrTrack, t.SampleRate, t.Channels)
		}
		if len(t.CodecPrivate) > 1<<16 {
			return nil, fmt.Errorf("%w: codec private of %d bytes", ErrTrack, len(t.CodecPrivate))
		}
		t.CodecPrivate = append([]byte(nil), t.CodecPrivate...)
		if t.UID == 0 {
			t.UID = randomUID()
		}
		m.tracks = append(m.tracks, trackState{Track: t, codecID: id, last: -1})
	}
	return m, nil
}

func codecID(t Track, docType string) (string, error) {
	if t.Video {
		switch t.Codec {
		case media.CodecVP8:
			return "V_VP8", nil
		case media.CodecVP9:
			return "V_VP9", nil
		case media.CodecAV1:
			return "V_AV1", nil
		case media.CodecH264:
			if docType == "matroska" {
				return "V_MPEG4/ISO/AVC", nil
			}
		}
	} else {
		switch t.Codec {
		case media.CodecOpus:
			return "A_OPUS", nil
		case media.CodecPCM:
			if docType == "matroska" {
				return "A_PCM/FLOAT/IEEE", nil
			}
		}
	}
	return "", fmt.Errorf("%w: codec %q in %s", ErrTrack, t.Codec, docType)
}

func randomUID() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	u := binary.BigEndian.Uint64(b[:]) >> 8 // 56 bits, as libwebm
	if u == 0 {
		u = 1
	}
	return u
}

// SetVideoSize sets the size written for video track i (before the
// header is written; ignored afterwards).
func (m *Muxer) SetVideoSize(i, w, h int) {
	if m.header || i < 0 || i >= len(m.tracks) || !m.tracks[i].Video ||
		w < 1 || h < 1 || w > media.MaxVideoWidth || h > media.MaxVideoHeight {
		return
	}
	m.tracks[i].Width, m.tracks[i].Height = w, h
}

// SetCodecPrivate replaces the codec configuration of track i (before the
// header is written; ignored afterwards).
func (m *Muxer) SetCodecPrivate(i int, p []byte) {
	if m.header || i < 0 || i >= len(m.tracks) || len(p) > 1<<16 {
		return
	}
	m.tracks[i].CodecPrivate = append([]byte(nil), p...)
}

// HeaderWritten reports whether the header was written.
func (m *Muxer) HeaderWritten() bool { return m.header }

// Pending returns the number of bytes waiting to be taken.
func (m *Muxer) Pending() int { return len(m.out) }

// Written returns the number of bytes produced so far (taken or not).
func (m *Muxer) Written() int64 { return m.base + int64(len(m.out)) }

// Take returns the bytes produced since the last call (the caller owns
// them). Once anything was taken the file stays live (Close does not
// finalize it).
func (m *Muxer) Take() []byte {
	if len(m.out) == 0 {
		return nil
	}
	b := m.out
	m.base += int64(len(b))
	m.out = nil
	m.taken = true
	return b
}

// WriteHeader writes the EBML header, the Segment start, Info and Tracks
// (once; Write calls it).
func (m *Muxer) WriteHeader() {
	if m.header || m.closed {
		return
	}
	m.header = true
	b := m.out
	b = element(b, idEBML, func(b []byte) []byte {
		b = uintElem(b, idEBMLVersion, 1)
		b = uintElem(b, idEBMLReadVersion, 1)
		b = uintElem(b, idEBMLMaxIDLength, 4)
		b = uintElem(b, idEBMLMaxSizeLength, 8)
		b = strElem(b, idDocType, m.docType)
		b = uintElem(b, idDocTypeVersion, 4)
		return uintElem(b, idDocTypeReadVersion, 2)
	})
	b = putID(b, idSegment)
	b = append(b, unknownSize8...)
	m.segData = m.base + int64(len(b))
	b = void(b, seekReserve)
	b = element(b, idInfo, func(b []byte) []byte {
		b = uintElem(b, idTimestampScale, 1000000)
		m.durPos = m.base + int64(len(b))
		b = void(b, 7) // becomes Duration (2-byte ID, size, float32)
		b = strElem(b, idMuxingApp, appName)
		return strElem(b, idWritingApp, appName)
	})
	b = element(b, idTracks, func(b []byte) []byte {
		for i := range m.tracks {
			t := &m.tracks[i]
			b = element(b, idTrackEntry, func(b []byte) []byte {
				b = uintElem(b, idTrackNumber, uint64(i+1))
				b = uintElem(b, idTrackUID, t.UID)
				typ := uint64(2)
				if t.Video {
					typ = 1
				}
				b = uintElem(b, idTrackType, typ)
				b = strElem(b, idCodecID, t.codecID)
				if len(t.CodecPrivate) > 0 {
					b = binElem(b, idCodecPrivate, t.CodecPrivate)
				}
				if t.Video {
					w, h := t.Width, t.Height
					if w < 1 || h < 1 {
						w, h = 640, 480
					}
					return element(b, idVideo, func(b []byte) []byte {
						b = uintElem(b, idPixelWidth, uint64(w))
						return uintElem(b, idPixelHeight, uint64(h))
					})
				}
				return element(b, idAudio, func(b []byte) []byte {
					b = float32Elem(b, idSamplingFrequency, float32(t.SampleRate))
					b = uintElem(b, idChannels, uint64(t.Channels))
					return uintElem(b, idBitDepth, 32)
				})
			})
		}
		return b
	})
	m.out = b
}

// Write adds one coded frame of track i (index in the New list) with
// presentation time pts (from the start of the recording) and duration
// dur (used for the file duration only). key marks a video key frame
// (audio frames are always key). Timestamps are rounded down to
// milliseconds and kept non-decreasing per track.
func (m *Muxer) Write(i int, pts, dur time.Duration, key bool, data []byte) error {
	if m.closed {
		return ErrClosed
	}
	if i < 0 || i >= len(m.tracks) {
		return ErrTrack
	}
	if len(data) > media.MaxSampleSize {
		return ErrTooLarge
	}
	m.WriteHeader()
	t := &m.tracks[i]
	if !t.Video {
		key = true
	}
	tc := max(int64(pts/time.Millisecond), 0)
	if tc > math.MaxInt64/4 {
		tc = math.MaxInt64 / 4
	}
	if tc < t.last {
		tc = t.last
	}
	newCluster := !m.clusterOpen || tc-m.clusterTC >= int64(MaxClusterDuration/time.Millisecond) ||
		(t.Video && key && i == m.video && !m.clusterEmpty)
	if m.clusterOpen && tc < m.clusterTC {
		// an older block of another track: keep it in this cluster at
		// the cluster's start (offsets stay non-negative)
		tc = m.clusterTC
		newCluster = false
	}
	if newCluster {
		m.openCluster(tc)
	}
	t.last = tc
	if d := max(int64(dur/time.Millisecond), 0); tc+d > m.end && d < 1<<40 {
		m.end = tc + d
	}
	rel := tc - m.clusterTC
	b := putID(m.out, idSimpleBlock)
	b = putSize(b, uint64(4+len(data)))
	b = append(b, 0x80|byte(i+1), byte(rel>>8), byte(rel))
	flags := byte(0)
	if key {
		flags = 0x80
	}
	b = append(b, flags)
	m.out = append(b, data...)
	m.clusterEmpty = false
	return nil
}

func (m *Muxer) openCluster(tc int64) {
	m.clusterOpen, m.clusterTC, m.clusterEmpty = true, tc, true
	m.clusterPos = m.Written()
	if len(m.cues) < maxCues {
		m.cues = append(m.cues, cue{tc: tc, pos: m.clusterPos})
	} else {
		m.cuesFull = true
	}
	b := putID(m.out, idCluster)
	b = append(b, unknownSize8...)
	m.out = uintElem(b, idTimestamp, uint64(tc))
}

// Duration returns the end time of the latest block written.
func (m *Muxer) Duration() time.Duration { return time.Duration(m.end) * time.Millisecond }

// Close ends the file: it writes the header if no block was written and,
// when nothing was taken yet, finalizes the file (sizes, SeekHead,
// Duration, Cues). The remaining bytes are then available from Take.
func (m *Muxer) Close() {
	if m.closed {
		return
	}
	m.WriteHeader()
	m.closed = true
	if m.taken || m.cuesFull {
		return
	}
	m.finalize()
}

// finalize patches the complete file held in m.out (m.base == 0).
func (m *Muxer) finalize() {
	if m.base != 0 {
		return
	}
	b := m.out
	// Cues
	cuesPos := int64(-1)
	if len(m.cues) > 0 && m.clusterOpen {
		cuesPos = int64(len(b))
		track := uint64(1)
		if m.video >= 0 {
			track = uint64(m.video + 1)
		}
		b = element(b, idCues, func(b []byte) []byte {
			for _, c := range m.cues {
				b = element(b, idCuePoint, func(b []byte) []byte {
					b = uintElem(b, idCueTime, uint64(c.tc))
					return element(b, idCueTrackPositions, func(b []byte) []byte {
						b = uintElem(b, idCueTrack, track)
						return uintElem(b, idCueClusterPosition, uint64(c.pos-m.segData))
					})
				})
			}
			return b
		})
	}
	// cluster sizes: each runs to the next cluster (or the Cues / end)
	end := int64(len(b))
	if cuesPos >= 0 {
		end = cuesPos
	}
	for k, c := range m.cues {
		next := end
		if k+1 < len(m.cues) {
			next = m.cues[k+1].pos
		}
		if c.pos+12 <= next && next <= int64(len(b)) {
			putSize8(b[c.pos+4:], uint64(next-c.pos-12))
		}
	}
	// Segment size
	segHdr := m.segData - 8
	if segHdr >= 0 && m.segData <= int64(len(b)) {
		putSize8(b[segHdr:], uint64(int64(len(b))-m.segData))
	}
	// Duration
	if m.durPos+7 <= int64(len(b)) {
		d := b[m.durPos : m.durPos+7]
		d[0], d[1], d[2] = idDuration>>8, idDuration&0xff, 0x84
		binary.BigEndian.PutUint32(d[3:], math.Float32bits(float32(m.end)))
	}
	// SeekHead in the reserved space
	var sh []byte
	sh = element(sh, idSeekHead, func(sh []byte) []byte {
		seek := func(sh []byte, id uint32, pos int64) []byte {
			return element(sh, idSeek, func(sh []byte) []byte {
				var idb []byte
				idb = putID(idb, id)
				sh = binElem(sh, idSeekID, idb)
				return uintElem(sh, idSeekPosition, uint64(pos))
			})
		}
		info := m.segData + seekReserve
		sh = seek(sh, idInfo, info-m.segData)
		if tr := findTracks(b, info); tr >= 0 {
			sh = seek(sh, idTracks, tr-m.segData)
		}
		if len(m.cues) > 0 && m.clusterOpen {
			sh = seek(sh, idCluster, m.cues[0].pos-m.segData)
		}
		if cuesPos >= 0 {
			sh = seek(sh, idCues, cuesPos-m.segData)
		}
		return sh
	})
	if len(sh)+2 <= seekReserve && m.segData+seekReserve <= int64(len(b)) {
		r := b[m.segData : m.segData+seekReserve]
		n := copy(r, sh)
		v := void(nil, seekReserve-n)
		copy(r[n:], v)
	}
	m.out = b
}

// findTracks returns the absolute offset of the Tracks element that
// follows the Info element at info.
func findTracks(b []byte, info int64) int64 {
	if info+5 > int64(len(b)) {
		return -1
	}
	// Info: 4-byte ID, 1-byte size (the header writer keeps it small)
	sz, n := readSize(b[info+4:])
	if n == 0 {
		return -1
	}
	p := info + 4 + int64(n) + int64(sz)
	if p+4 > int64(len(b)) || binary.BigEndian.Uint32(b[p:]) != idTracks {
		return -1
	}
	return p
}

func readSize(b []byte) (uint64, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	l := 1
	for m := byte(0x80); b[0]&m == 0; m >>= 1 {
		l++
	}
	if len(b) < l {
		return 0, 0
	}
	v := uint64(b[0]) & (0xFF >> l)
	for i := 1; i < l; i++ {
		v = v<<8 | uint64(b[i])
	}
	return v, l
}

// ---------------------------------------------------------------- EBML

func putID(b []byte, id uint32) []byte {
	switch {
	case id >= 1<<24:
		return append(b, byte(id>>24), byte(id>>16), byte(id>>8), byte(id))
	case id >= 1<<16:
		return append(b, byte(id>>16), byte(id>>8), byte(id))
	case id >= 1<<8:
		return append(b, byte(id>>8), byte(id))
	}
	return append(b, byte(id))
}

// putSize appends the shortest vint for n (n < 2^56-1).
func putSize(b []byte, n uint64) []byte {
	l := 1
	for l < 8 && n >= 1<<(7*l)-1 {
		l++
	}
	v := n | 1<<(7*l)
	for i := l - 1; i >= 0; i-- {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

// putSize8 writes n as an 8-byte vint into b[:8].
func putSize8(b []byte, n uint64) {
	binary.BigEndian.PutUint64(b, n|1<<56)
}

// element appends a master element whose body body() appends.
func element(b []byte, id uint32, body func([]byte) []byte) []byte {
	b = putID(b, id)
	start := len(b)
	b = append(b, 0) // 1-byte size placeholder
	b = body(b)
	n := len(b) - start - 1
	if n < 127 {
		b[start] = 0x80 | byte(n)
		return b
	}
	var sz []byte
	sz = putSize(sz, uint64(n))
	b = append(b, sz[1:]...) // grow by len(sz)-1
	copy(b[start+len(sz):], b[start+1:start+1+n])
	copy(b[start:], sz)
	return b
}

func uintElem(b []byte, id uint32, v uint64) []byte {
	n := 1
	for n < 8 && v>>(8*n) != 0 {
		n++
	}
	b = putID(b, id)
	b = append(b, 0x80|byte(n))
	for i := n - 1; i >= 0; i-- {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

func strElem(b []byte, id uint32, s string) []byte {
	b = putID(b, id)
	b = putSize(b, uint64(len(s)))
	return append(b, s...)
}

func binElem(b []byte, id uint32, d []byte) []byte {
	b = putID(b, id)
	b = putSize(b, uint64(len(d)))
	return append(b, d...)
}

func float32Elem(b []byte, id uint32, f float32) []byte {
	b = putID(b, id)
	b = append(b, 0x84)
	return binary.BigEndian.AppendUint32(b, math.Float32bits(f))
}

// void appends a Void element of exactly n bytes in total (n >= 2).
func void(b []byte, n int) []byte {
	if n < 2 {
		return b
	}
	body := n - 2
	if body >= 127 {
		// 2-byte size
		body = n - 3
		b = append(b, idVoid, 0x40|byte(body>>8), byte(body))
	} else {
		b = append(b, idVoid, 0x80|byte(body))
	}
	return append(b, make([]byte, body)...)
}
