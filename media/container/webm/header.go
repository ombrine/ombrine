package webm

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"browser/media"
	"browser/media/codec/audio/pcm"
)

// Caps for the in-memory top-level elements and lists.
const (
	maxEBMLHeaderSize = 4096
	maxInfoSize       = 1 << 20
	maxTracksSize     = 32 << 20
	maxSeekHeadSize   = 1 << 20
	maxCuesSize       = 64 << 20
	maxCuePoints      = 1 << 20
	maxBlockGroupSize = media.MaxSampleSize + 1<<20
	maxEncodings      = 4
	maxCodecPrivate   = 1 << 20
	// Compression limits (decompression bombs): zlib is accepted only for
	// text tracks (its only real use in Matroska) and header-stripping
	// prefixes are a few bytes in practice.
	maxZlibFrame      = 256 << 10
	maxZlibPrivate    = 1 << 20
	maxStripPrefix    = 64
	maxTrackEntries   = 4 * media.MaxTracks
	maxZlibTracks     = 4 * maxZlibPrivate // inflated CodecPrivate per Tracks element
	maxTimestampScale = 1 << 40
	defaultTSScale    = 1000000
	// Largest |timestamp| in ns accepted for blocks and cues: keeps
	// sums of timestamps and durations far from int64 overflow.
	maxNs = 1 << 62
)

var (
	errNotEBML    = errors.Join(media.ErrInvalid, errors.New("webm: not an EBML file"))
	errDocType    = errors.Join(media.ErrUnsupported, errors.New("webm: unsupported DocType"))
	errDocVersion = errors.Join(media.ErrUnsupported, errors.New("webm: unsupported DocTypeReadVersion"))
	errNoTracks   = errors.Join(media.ErrInvalid, errors.New("webm: no Tracks element"))
)

// encoding is one ContentEncoding applied to a track's frames, in
// decoding order.
type encoding struct {
	zlib     bool   // ContentCompAlgo 0
	strip    []byte // ContentCompAlgo 3: header stripping prefix
	frames   bool   // scope bit 1: applies to frame contents
	private  bool   // scope bit 2: applies to CodecPrivate
	encrypt  bool   // ContentEncryption (frames passed through untouched)
	settings []byte
}

// trackInfo is a parsed TrackEntry.
type trackInfo struct {
	t          media.Track
	number     uint64
	defaultDur int64   // DefaultDuration in ns, 0 = unknown
	scale      float64 // TrackTimestampScale, 1 = none
	encodings  []encoding
}

// header is what an initialization segment describes.
type header struct {
	maxSizeLen int
	tsScale    int64 // ns per tick
	duration   time.Duration
	tracks     []*trackInfo
}

func (h *header) track(num uint64) *trackInfo {
	for _, t := range h.tracks {
		if t.number == num {
			return t
		}
	}
	return nil
}

// publicTracks returns the media.Track list (copies).
func (h *header) publicTracks() []media.Track {
	out := make([]media.Track, len(h.tracks))
	for i, t := range h.tracks {
		out[i] = t.t
		out[i].Config = slices.Clone(t.t.Config)
		out[i].Duration = h.duration
	}
	return out
}

// parseEBMLHeader checks the EBML header body and returns
// EBMLMaxSizeLength.
func parseEBMLHeader(b []byte) (int, error) {
	it := elemIter{b: b}
	docType := "matroska" // spec default
	readVer, docReadVer := uint64(1), uint64(1)
	maxID, maxSize := uint64(4), uint64(8)
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		var good = true
		switch id {
		case idEBMLReadVersion:
			readVer, good = getUint(d)
		case idEBMLMaxIDLength:
			maxID, good = getUint(d)
		case idEBMLMaxSizeLength:
			maxSize, good = getUint(d)
		case idDocType:
			docType = getString(d)
		case idDocTypeReadVersion:
			docReadVer, good = getUint(d)
		}
		if !good {
			return 0, errors.Join(media.ErrInvalid, errors.New("webm: bad EBML header field"))
		}
	}
	if it.err != nil {
		return 0, errors.Join(media.ErrInvalid, it.err)
	}
	if docType != "webm" && docType != "matroska" {
		return 0, errDocType
	}
	if readVer != 1 || docReadVer < 1 || docReadVer > 4 {
		return 0, errDocVersion
	}
	if maxID < 1 || maxID > 4 || maxSize < 1 || maxSize > 8 {
		return 0, errors.Join(media.ErrUnsupported, errors.New("webm: unsupported EBML ID/size length"))
	}
	return int(maxSize), nil
}

// parseInfo reads Segment Info.
func parseInfo(b []byte, h *header) error {
	it := elemIter{b: b}
	scale := uint64(defaultTSScale)
	var dur float64
	haveDur := false
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		switch id {
		case idTimestampScale:
			v, ok := getUint(d)
			if ok && v > 0 && v <= maxTimestampScale {
				scale = v
			}
		case idDuration:
			if v, ok := getFloat(d); ok {
				dur, haveDur = v, true
			}
		}
	}
	if it.err != nil {
		return errors.Join(media.ErrInvalid, it.err)
	}
	h.tsScale = int64(scale)
	h.duration = 0
	if haveDur {
		ns := dur * float64(scale)
		if ns > 0 && ns < 1e18 && !math.IsNaN(ns) {
			h.duration = time.Duration(ns)
		}
	}
	return nil
}

// parseTracks reads the Tracks element, replacing h.tracks. Tracks with
// unknown or unsupported codecs are dropped (their blocks are skipped).
func parseTracks(b []byte, h *header) error {
	it := elemIter{b: b}
	var tracks []*trackInfo
	entries := 0
	zlibBudget := maxZlibTracks
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		if id != idTrackEntry {
			continue
		}
		// Dropped entries (unmodelled types, duplicate numbers) do not
		// count against MaxTracks but each may inflate a CodecPrivate:
		// bound the entries examined too.
		if entries++; entries > maxTrackEntries {
			return errors.Join(media.ErrTooLarge, errors.New("webm: too many track entries"))
		}
		t, err := parseTrackEntry(d, &zlibBudget)
		if err != nil {
			return err
		}
		if t == nil || t.number == 0 {
			continue
		}
		dup := false
		for _, o := range tracks {
			if o.number == t.number {
				dup = true
			}
		}
		if dup {
			continue
		}
		if len(tracks) >= media.MaxTracks {
			return errors.Join(media.ErrTooLarge, errors.New("webm: too many tracks"))
		}
		tracks = append(tracks, t)
	}
	if it.err != nil {
		return errors.Join(media.ErrInvalid, it.err)
	}
	h.tracks = tracks
	return nil
}

// entry holds the raw TrackEntry fields.
type entry struct {
	number, typ          uint64
	enabled              bool
	isDefault            bool
	defaultDur           uint64
	scale                float64
	name, lang, langIETF string
	codecID              string
	private              []byte
	codecDelay, preRoll  uint64
	pixW, pixH           uint64
	dispW, dispH, unit   uint64
	color                media.ColorInfo
	haveMatrix           bool
	rate, outRate        float64
	channels, bitDepth   uint64
	encodings            []encoding
	zlibBudget           *int // shared CodecPrivate inflate budget (nil: none)
	badEncoding          bool
}

// parseTrackEntry parses one TrackEntry; zlibBudget (shared by the
// entries of a Tracks element) bounds the CodecPrivate bytes inflated.
func parseTrackEntry(b []byte, zlibBudget *int) (*trackInfo, error) {
	e := entry{enabled: true, isDefault: true, scale: 1, channels: 1, rate: 8000, zlibBudget: zlibBudget}
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		switch id {
		case idTrackNumber:
			e.number, _ = getUint(d)
		case idTrackType:
			e.typ, _ = getUint(d)
		case idFlagEnabled:
			v, _ := getUint(d)
			e.enabled = v != 0
		case idFlagDefault:
			v, _ := getUint(d)
			e.isDefault = v != 0
		case idDefaultDuration:
			e.defaultDur, _ = uintIn(d, uint64(time.Hour))
		case idTrackTimestampScale:
			if v, ok := getFloat(d); ok && v > 0 && v < 1e6 {
				e.scale = v
			}
		case idName:
			e.name = getString(d)
		case idLanguage:
			e.lang = getString(d)
		case idLanguageIETF:
			e.langIETF = getString(d)
		case idCodecID:
			e.codecID = getString(d)
		case idCodecPrivate:
			if len(d) > maxCodecPrivate {
				return nil, errors.Join(media.ErrTooLarge, errors.New("webm: CodecPrivate too large"))
			}
			e.private = append([]byte(nil), d...)
		case idCodecDelay:
			e.codecDelay, _ = uintIn(d, uint64(time.Minute))
		case idSeekPreRoll:
			e.preRoll, _ = uintIn(d, uint64(time.Minute))
		case idVideo:
			parseVideo(d, &e)
		case idAudio:
			parseAudio(d, &e)
		case idContentEncodings:
			parseEncodings(d, &e)
		}
	}
	if it.err != nil {
		return nil, errors.Join(media.ErrInvalid, it.err)
	}
	if !e.enabled || e.number >= 1<<31 {
		return nil, nil
	}
	return buildTrack(&e), nil
}

func parseVideo(b []byte, e *entry) {
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			return
		}
		switch id {
		case idPixelWidth:
			e.pixW, _ = uintIn(d, 1<<20)
		case idPixelHeight:
			e.pixH, _ = uintIn(d, 1<<20)
		case idDisplayWidth:
			e.dispW, _ = uintIn(d, 1<<20)
		case idDisplayHeight:
			e.dispH, _ = uintIn(d, 1<<20)
		case idDisplayUnit:
			e.unit, _ = uintIn(d, 255)
		case idColour:
			parseColour(d, e)
		}
	}
}

func parseColour(b []byte, e *entry) {
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			return
		}
		v, ok := uintIn(d, 255)
		if !ok {
			continue
		}
		switch id {
		case idMatrixCoefficients:
			e.color.Matrix = media.MatrixCoefficients(v)
			e.haveMatrix = true
		case idRange:
			e.color.FullRange = v == 2
		case idTransferCharacteristics:
			e.color.Transfer = int(v)
		case idPrimaries:
			e.color.Primaries = int(v)
		}
	}
}

func parseAudio(b []byte, e *entry) {
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			return
		}
		switch id {
		case idSamplingFrequency:
			if v, ok := getFloat(d); ok {
				e.rate = v
			}
		case idOutputSamplingFrequency:
			if v, ok := getFloat(d); ok {
				e.outRate = v
			}
		case idChannels:
			e.channels, _ = uintIn(d, 255)
		case idBitDepth:
			e.bitDepth, _ = uintIn(d, 255)
		}
	}
}

func parseEncodings(b []byte, e *entry) {
	type ord struct {
		order uint64
		enc   encoding
	}
	var list []ord
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		if id != idContentEncoding {
			continue
		}
		if len(list) >= maxEncodings {
			e.badEncoding = true
			return
		}
		var o ord
		scope, typ := uint64(1), uint64(0)
		var comp, encr []byte
		haveComp := false
		ci := elemIter{b: d}
		for {
			cid, cd, ok := ci.next()
			if !ok {
				break
			}
			switch cid {
			case idContentEncodingOrder:
				o.order, _ = getUint(cd)
			case idContentEncodingScope:
				scope, _ = getUint(cd)
			case idContentEncodingType:
				typ, _ = getUint(cd)
			case idContentCompression:
				comp, haveComp = cd, true
			case idContentEncryption:
				encr = cd
			}
		}
		if ci.err != nil {
			e.badEncoding = true
			return
		}
		o.enc.frames = scope&1 != 0
		o.enc.private = scope&2 != 0
		switch {
		case typ == 1 || (encr != nil && !haveComp):
			o.enc.encrypt = true
		case typ == 0:
			algo := uint64(0)
			var settings []byte
			cc := elemIter{b: comp}
			for {
				cid, cd, ok := cc.next()
				if !ok {
					break
				}
				switch cid {
				case idContentCompAlgo:
					algo, _ = getUint(cd)
				case idContentCompSettings:
					settings = cd
				}
			}
			switch algo {
			case 0:
				o.enc.zlib = true
			case 3:
				o.enc.strip = append([]byte(nil), settings...)
			default: // bzlib, lzo1x: not supported
				e.badEncoding = true
				return
			}
		default:
			e.badEncoding = true
			return
		}
		list = append(list, o)
	}
	if it.err != nil {
		e.badEncoding = true
		return
	}
	// Decoding applies the highest ContentEncodingOrder first.
	slices.SortStableFunc(list, func(a, b ord) int {
		switch {
		case a.order > b.order:
			return -1
		case a.order < b.order:
			return 1
		}
		return 0
	})
	for _, o := range list {
		e.encodings = append(e.encodings, o.enc)
	}
}

// buildTrack maps a TrackEntry to a media.Track with a normalised Config.
// Tracks we cannot play (unknown codec, unsupported ContentEncoding,
// codec/TrackType mismatch) are reported with Codec "" (consumers skip
// them; MSE treats them as unsupported); nil for track types we do not
// model at all.
func buildTrack(e *entry) *trackInfo {
	if ti := buildKnown(e); ti != nil {
		return ti
	}
	ti := &trackInfo{number: e.number, scale: e.scale}
	t := &ti.t
	switch e.typ {
	case 1:
		t.Kind = media.KindVideo
		if e.pixW > 0 && e.pixH > 0 && e.pixW <= media.MaxVideoWidth && e.pixH <= media.MaxVideoHeight {
			t.Width, t.Height = int(e.pixW), int(e.pixH)
		}
		t.Color.Matrix = media.MatrixUnspecified
	case 2:
		t.Kind = media.KindAudio
		if e.rate >= 1 && e.rate <= media.MaxSampleRate {
			t.SampleRate = int(e.rate + 0.5)
		}
		if e.channels >= 1 && e.channels <= media.MaxChannels {
			t.Channels = int(e.channels)
		}
	case 0x11, 0x21:
		t.Kind = media.KindText
	default:
		return nil
	}
	setCommon(t, e)
	for _, enc := range e.encodings {
		t.Encrypted = t.Encrypted || enc.encrypt
	}
	return ti
}

func setCommon(t *media.Track, e *entry) {
	t.ID = int(e.number)
	t.Default = e.isDefault
	t.Name = e.name
	switch {
	case e.langIETF != "":
		t.Language = e.langIETF
	case e.lang != "" && e.lang != "und":
		t.Language = e.lang
	}
	t.CodecDelay = time.Duration(e.codecDelay)
	t.SeekPreRoll = time.Duration(e.preRoll)
}

// buildKnown builds a playable track; nil when buildTrack must report it
// as unknown.
func buildKnown(e *entry) *trackInfo {
	if e.badEncoding {
		return nil
	}
	ti := &trackInfo{number: e.number, scale: e.scale, encodings: e.encodings}
	if e.defaultDur > 0 {
		ti.defaultDur = int64(e.defaultDur)
	}
	t := &ti.t
	setCommon(t, e)
	// Frame-scope encodings the checks at the end reject: reject them
	// before inflating CodecPrivate for nothing.
	for _, enc := range e.encodings {
		if enc.frames && (len(enc.strip) > maxStripPrefix || (enc.zlib && !isWebVTTCodecID(e.codecID))) {
			return nil
		}
	}
	private := e.private
	budget := maxZlibPrivate // shared by chained encodings
	if e.zlibBudget != nil {
		budget = min(budget, *e.zlibBudget)
	}
	for _, enc := range e.encodings {
		if enc.encrypt {
			t.Encrypted = true
			continue
		}
		if !enc.private || private == nil {
			continue
		}
		limit := maxZlibPrivate
		if enc.zlib {
			limit = budget
		}
		var err error
		if private, err = decodeOne(enc, private, limit); err != nil {
			if enc.zlib && e.zlibBudget != nil {
				*e.zlibBudget -= limit + 1 // (inflated up to limit+1 bytes)
			}
			return nil
		}
		if enc.zlib {
			budget -= len(private)
			if e.zlibBudget != nil {
				*e.zlibBudget -= len(private)
			}
		}
	}
	// Frames go through the frame-scope encodings only (encryption
	// stops the chain: such frames are passed through undecoded).
	ti.encodings = nil
	for _, enc := range e.encodings {
		if enc.encrypt || enc.frames {
			ti.encodings = append(ti.encodings, enc)
		}
	}

	switch e.codecID {
	case "V_VP8":
		t.Codec, t.CodecString = media.CodecVP8, "vp8"
	case "V_VP9":
		t.Codec, t.CodecString = media.CodecVP9, vp9CodecString(private)
	case "V_AV1":
		t.Codec = media.CodecAV1
		if len(private) >= 4 && private[0] == 0x81 {
			t.Config = private
			t.CodecString = av1CodecString(private)
		}
	case "V_MPEG4/ISO/AVC":
		t.Codec, t.Config = media.CodecH264, private
		if len(private) >= 4 && private[0] == 1 {
			t.CodecString = fmt.Sprintf("avc1.%02x%02x%02x", private[1], private[2], private[3])
		}
	case "V_MPEGH/ISO/HEVC":
		t.Codec, t.Config = media.CodecHEVC, private
	case "A_OPUS":
		t.Codec, t.CodecString = media.CodecOpus, "opus"
		if len(private) >= 19 && string(private[:8]) == "OpusHead" {
			t.Config = private
		} else {
			t.Config = opusHead(e)
		}
	case "A_VORBIS":
		t.Codec, t.CodecString, t.Config = media.CodecVorbis, "vorbis", private
	case "A_FLAC":
		t.Codec, t.CodecString, t.Config = media.CodecFLAC, "flac", flacStreamInfo(private)
	case "A_MPEG/L3":
		t.Codec, t.CodecString = media.CodecMP3, "mp3"
	case "A_PCM/INT/LIT", "A_PCM/INT/BIG", "A_PCM/FLOAT/IEEE":
		var enc pcm.Encoding
		switch e.codecID {
		case "A_PCM/INT/LIT":
			enc = pcm.IntEncoding(int(e.bitDepth), false, false)
			t.CodecString = "1"
		case "A_PCM/INT/BIG":
			enc = pcm.IntEncoding(int(e.bitDepth), false, true)
			t.CodecString = "1"
		default:
			enc = pcm.FloatEncoding(int(e.bitDepth), false)
			t.CodecString = "3"
		}
		if enc == pcm.EncodingInvalid || e.channels < 1 || e.channels > media.MaxChannels {
			return nil
		}
		t.Codec = media.CodecPCM
		t.BitsPerSample = int(e.bitDepth)
		t.Config = pcm.Format{Encoding: enc, Channels: int(e.channels)}.Encode()
	case "D_WEBVTT/SUBTITLES", "D_WEBVTT/CAPTIONS", "D_WEBVTT/DESCRIPTIONS", "D_WEBVTT/METADATA", "S_TEXT/WEBVTT":
		t.Codec, t.CodecString = media.CodecWebVTT, "wvtt"
	default:
		if len(e.codecID) > 6 && e.codecID[:6] == "A_AAC/" || e.codecID == "A_AAC" {
			t.Codec = media.CodecAAC
			t.Config = private
			if len(private) < 2 {
				t.Config = buildASC(e)
			}
			t.CodecString = "mp4a.40.2"
			if len(t.Config) > 0 {
				if aot := int(t.Config[0] >> 3); aot > 0 && aot < 31 {
					t.CodecString = fmt.Sprintf("mp4a.40.%d", aot)
				}
			}
			break
		}
		return nil
	}

	switch t.Codec {
	case media.CodecVP8, media.CodecVP9, media.CodecAV1, media.CodecH264, media.CodecHEVC:
		if e.typ != 1 && e.typ != 0 {
			return nil
		}
		t.Kind = media.KindVideo
		if e.pixW > 0 && e.pixH > 0 && e.pixW <= media.MaxVideoWidth && e.pixH <= media.MaxVideoHeight {
			t.Width, t.Height = int(e.pixW), int(e.pixH)
		}
		if t.Width > 0 && e.dispW > 0 && e.dispH > 0 {
			switch e.unit {
			case 0: // pixels
				if e.dispW <= 4*media.MaxVideoWidth && e.dispH <= 4*media.MaxVideoHeight {
					t.DisplayWidth, t.DisplayHeight = int(e.dispW), int(e.dispH)
				}
			case 3: // display aspect ratio
				w := (uint64(t.Height)*e.dispW + e.dispH/2) / e.dispH
				if w > 0 && w <= 4*media.MaxVideoWidth {
					t.DisplayWidth, t.DisplayHeight = int(w), t.Height
				}
			}
			if t.DisplayWidth == t.Width && t.DisplayHeight == t.Height {
				t.DisplayWidth, t.DisplayHeight = 0, 0
			}
		}
		t.Color = e.color
		if !e.haveMatrix {
			t.Color.Matrix = media.MatrixUnspecified
		}
	case media.CodecWebVTT:
		if e.typ != 0x11 && e.typ != 0x21 && e.typ != 0 {
			return nil
		}
		t.Kind = media.KindText
	default:
		if e.typ != 2 && e.typ != 0 {
			return nil
		}
		t.Kind = media.KindAudio
		rate := e.rate
		if e.outRate > 0 {
			rate = e.outRate
		}
		if rate >= 1 && rate <= media.MaxSampleRate {
			t.SampleRate = int(rate + 0.5)
		}
		if e.channels >= 1 && e.channels <= media.MaxChannels {
			t.Channels = int(e.channels)
		}
	}
	for _, enc := range ti.encodings {
		if (enc.zlib && t.Kind != media.KindText) || len(enc.strip) > maxStripPrefix {
			return nil
		}
	}
	return ti
}

// isWebVTTCodecID reports whether id maps to media.CodecWebVTT (the
// only codec of KindText tracks, which alone may use zlib frames).
func isWebVTTCodecID(id string) bool {
	switch id {
	case "D_WEBVTT/SUBTITLES", "D_WEBVTT/CAPTIONS", "D_WEBVTT/DESCRIPTIONS", "D_WEBVTT/METADATA", "S_TEXT/WEBVTT":
		return true
	}
	return false
}

// vp9CodecString builds "vp09.PP.LL.DD" from the WebM VP9 CodecPrivate
// feature list when it carries profile, level and bit depth.
func vp9CodecString(p []byte) string {
	prof, lvl, bd := -1, -1, -1
	for len(p) >= 2 {
		id, l := p[0], int(p[1])
		if len(p) < 2+l {
			break
		}
		if l == 1 {
			switch id {
			case 1:
				prof = int(p[2])
			case 2:
				lvl = int(p[2])
			case 3:
				bd = int(p[2])
			}
		}
		p = p[2+l:]
	}
	if prof < 0 || prof > 3 || lvl <= 0 || (bd != 8 && bd != 10 && bd != 12) {
		return "vp9"
	}
	return fmt.Sprintf("vp09.%02d.%02d.%02d", prof, lvl, bd)
}

// av1CodecString builds "av01.P.LLT.DD" from an AV1CodecConfigurationRecord.
func av1CodecString(c []byte) string {
	prof := int(c[1] >> 5)
	lvl := int(c[1] & 31)
	tier := "M"
	if c[2]&0x80 != 0 {
		tier = "H"
	}
	bd := 8
	if c[2]&0x40 != 0 {
		bd = 10
		if prof == 2 && c[2]&0x20 != 0 {
			bd = 12
		}
	}
	return fmt.Sprintf("av01.%d.%02d%s.%02d", prof, lvl, tier, bd)
}

// opusHead synthesises an OpusHead for A_OPUS tracks without
// CodecPrivate (mono/stereo only).
func opusHead(e *entry) []byte {
	if e.channels < 1 || e.channels > 2 {
		return nil
	}
	h := make([]byte, 19)
	copy(h, "OpusHead")
	h[8] = 1
	h[9] = byte(e.channels)
	pre := e.codecDelay * 48000 / uint64(time.Second)
	h[10], h[11] = byte(pre), byte(pre>>8)
	rate := uint32(48000)
	if e.rate >= 1 && e.rate <= media.MaxSampleRate {
		rate = uint32(e.rate)
	}
	h[12], h[13], h[14], h[15] = byte(rate), byte(rate>>8), byte(rate>>16), byte(rate>>24)
	return h
}

// flacStreamInfo extracts the 34-byte STREAMINFO body from a Matroska
// A_FLAC CodecPrivate ("fLaC" + metadata blocks).
func flacStreamInfo(p []byte) []byte {
	if len(p) >= 4 && string(p[:4]) == "fLaC" {
		p = p[4:]
	}
	if len(p) >= 4+34 && p[0]&0x7F == 0 {
		if n := int(p[1])<<16 | int(p[2])<<8 | int(p[3]); n >= 34 && len(p) >= 4+n {
			return p[4 : 4+34 : 4+34]
		}
	}
	if len(p) == 34 {
		return p
	}
	return nil
}

var aacRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// buildASC builds an AudioSpecificConfig for A_AAC* tracks without
// CodecPrivate, from the profile in the codec id and the Audio element.
func buildASC(e *entry) []byte {
	aot := 2
	sbr := false
	switch e.codecID {
	case "A_AAC/MPEG2/MAIN", "A_AAC/MPEG4/MAIN":
		aot = 1
	case "A_AAC/MPEG2/SSR", "A_AAC/MPEG4/SSR":
		aot = 3
	case "A_AAC/MPEG4/LTP":
		aot = 4
	case "A_AAC/MPEG2/LC/SBR", "A_AAC/MPEG4/LC/SBR", "A_AAC/MPEG4/SBR":
		sbr = true
	}
	rate := int(e.rate + 0.5)
	if rate <= 0 || rate > media.MaxSampleRate {
		return nil
	}
	chcfg := int(e.channels)
	switch {
	case chcfg == 8:
		chcfg = 7
	case chcfg < 1 || chcfg > 6:
		return nil
	}
	var w bitWriter
	writeRate := func(r int) {
		if i := slices.Index(aacRates[:], r); i >= 0 {
			w.put(uint32(i), 4)
		} else {
			w.put(15, 4)
			w.put(uint32(r), 24)
		}
	}
	if sbr {
		out := int(e.outRate + 0.5)
		if out <= 0 || out > media.MaxSampleRate {
			out = 2 * rate
		}
		w.put(5, 5)
		writeRate(rate)
		w.put(uint32(chcfg), 4)
		writeRate(out)
		w.put(2, 5)
	} else {
		w.put(uint32(aot), 5)
		writeRate(rate)
		w.put(uint32(chcfg), 4)
	}
	w.put(0, 3) // GASpecificConfig: frameLengthFlag, dependsOnCoreCoder, extensionFlag
	return w.bytes()
}

type bitWriter struct {
	b    []byte
	nbit int
}

func (w *bitWriter) put(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.nbit%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 0x80 >> uint(w.nbit%8)
		}
		w.nbit++
	}
}

func (w *bitWriter) bytes() []byte { return w.b }

// decodeOne applies one compression encoding to b; the result never
// aliases b's spare capacity and is at most limit bytes.
func decodeOne(enc encoding, b []byte, limit int) ([]byte, error) {
	switch {
	case enc.strip != nil:
		if len(enc.strip)+len(b) > limit {
			return nil, errors.Join(media.ErrTooLarge, errors.New("webm: frame too large"))
		}
		out := make([]byte, 0, len(enc.strip)+len(b))
		return append(append(out, enc.strip...), b...), nil
	case enc.zlib:
		r, err := zlib.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, errors.Join(media.ErrInvalid, err)
		}
		out, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
		if err != nil {
			return nil, errors.Join(media.ErrInvalid, err)
		}
		if len(out) > limit {
			return nil, errors.Join(media.ErrTooLarge, errors.New("webm: decompressed frame too large"))
		}
		return out[:len(out):len(out)], nil
	}
	return b, nil
}

// seekHead maps top-level element IDs to their first SeekPosition
// (relative to the Segment data start).
func parseSeekHead(b []byte, out map[uint32]int64) {
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			return
		}
		if id != idSeek {
			continue
		}
		var sid uint32
		pos := int64(-1)
		si := elemIter{b: d}
		for {
			cid, cd, ok := si.next()
			if !ok {
				break
			}
			switch cid {
			case idSeekID:
				if v, ok := getUint(cd); ok && v <= math.MaxUint32 {
					sid = uint32(v)
				}
			case idSeekPosition:
				if v, ok := getUint(cd); ok && v < 1<<56 {
					pos = int64(v)
				}
			}
		}
		if sid != 0 && pos >= 0 && len(out) < 64 {
			if _, dup := out[sid]; !dup {
				out[sid] = pos
			}
		}
	}
}

// cuePoint is one CueTrackPositions entry.
type cuePoint struct {
	t       time.Duration
	track   uint64
	cluster int64 // relative to the Segment data start
}

// parseCues reads the Cues element, sorted by time.
func parseCues(b []byte, tsScale int64) ([]cuePoint, error) {
	var out []cuePoint
	it := elemIter{b: b}
	for {
		id, d, ok := it.next()
		if !ok {
			break
		}
		if id != idCuePoint {
			continue
		}
		var ticks uint64
		haveTime := false
		start := len(out)
		ci := elemIter{b: d}
		for {
			cid, cd, ok := ci.next()
			if !ok {
				break
			}
			switch cid {
			case idCueTime:
				ticks, haveTime = getUint(cd)
			case idCueTrackPositions:
				p := cuePoint{cluster: -1}
				pi := elemIter{b: cd}
				for {
					pid, pd, ok := pi.next()
					if !ok {
						break
					}
					switch pid {
					case idCueTrack:
						p.track, _ = getUint(pd)
					case idCueClusterPosition:
						if v, ok := getUint(pd); ok && v < 1<<56 {
							p.cluster = int64(v)
						}
					}
				}
				if p.cluster >= 0 && len(out) < maxCuePoints {
					out = append(out, p)
				}
			}
		}
		if !haveTime || ticks > uint64(maxNs)/uint64(tsScale) {
			out = out[:start]
			continue
		}
		for i := start; i < len(out); i++ {
			out[i].t = time.Duration(int64(ticks) * tsScale)
		}
	}
	if it.err != nil && len(out) == 0 {
		return nil, errors.Join(media.ErrInvalid, it.err)
	}
	slices.SortStableFunc(out, func(a, b cuePoint) int {
		switch {
		case a.t < b.t:
			return -1
		case a.t > b.t:
			return 1
		}
		return 0
	})
	return out, nil
}
