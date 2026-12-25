package mp4

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"

	"browser/media"
	"browser/media/codec/audio/pcm"
)

// parseSampleEntry fills tr.t from the first stsd sample entry.
func parseSampleEntry(tr *track, typ uint32, b []byte, qt bool) error {
	// Protected entries: the original format is in sinf/frma; the entry
	// layout is the original one.
	if typ == fourcc("encv") || typ == fourcc("enca") {
		tr.t.Encrypted = true
		orig := uint32(0)
		off := 78
		if typ == fourcc("enca") {
			off = 28
		}
		if len(b) >= off {
			if sinf, ok := child(b[off:], fourcc("sinf")); ok {
				if frma, ok := child(sinf, fourcc("frma")); ok && len(frma) >= 4 {
					orig = binary.BigEndian.Uint32(frma)
				}
			}
		}
		if orig == 0 && typ == fourcc("enca") && qt {
			// QuickTime v1/v2 audio entry: the children start later.
			for _, o := range []int{44, 64} {
				if len(b) >= o {
					if sinf, ok := child(b[o:], fourcc("sinf")); ok {
						if frma, ok := child(sinf, fourcc("frma")); ok && len(frma) >= 4 {
							orig = binary.BigEndian.Uint32(frma)
							break
						}
					}
				}
			}
		}
		if orig == 0 {
			return errInvalid("encrypted sample entry without frma")
		}
		typ = orig
	}
	switch tr.t.Kind {
	case media.KindVideo:
		return parseVideoEntry(tr, typ, b)
	case media.KindAudio:
		return parseAudioEntry(tr, typ, b, qt)
	}
	return nil
}

const maxCodecConfig = 1 << 20

func cloneConfig(b []byte) ([]byte, error) {
	if len(b) > maxCodecConfig {
		return nil, errTooLarge("codec configuration of %d bytes", len(b))
	}
	return clone(b), nil
}

func parseVideoEntry(tr *track, typ uint32, b []byte) error {
	r := reader{b: b}
	r.skip(6 + 2 + 16)
	w, h := int(r.u16()), int(r.u16())
	r.skip(50)
	if r.err {
		return errInvalid("visual sample entry truncated")
	}
	tr.t.Width, tr.t.Height = w, h
	// No colr/vpcC colour: unspecified (Matrix 0 would mean identity/GBR).
	tr.t.Color = media.ColorInfo{Matrix: media.MatrixUnspecified, Primaries: 2, Transfer: 2}
	kids := r.rest()
	var colrSet bool
	it := boxIter{b: kids}
	for it.next() {
		switch it.typ {
		case fourcc("colr"):
			if c, ok := parseColr(it.data); ok {
				tr.t.Color = c
				colrSet = true
			}
		case fourcc("pasp"):
			if len(it.data) >= 8 {
				hs := binary.BigEndian.Uint32(it.data)
				vs := binary.BigEndian.Uint32(it.data[4:])
				tr.t.DisplayWidth, tr.t.DisplayHeight = naturalSize(w, h, hs, vs)
			}
		}
	}
	fcc := fourccString(typ)
	switch typ {
	case fourcc("avc1"), fourcc("avc3"):
		tr.t.Codec = media.CodecH264
		cfg, ok := child(kids, fourcc("avcC"))
		if !ok || len(cfg) < 4 {
			return errInvalid("avc sample entry without avcC")
		}
		var err error
		if tr.t.Config, err = cloneConfig(cfg); err != nil {
			return err
		}
		tr.t.CodecString = fmt.Sprintf("%s.%02X%02X%02X", fcc, cfg[1], cfg[2], cfg[3])
	case fourcc("hvc1"), fourcc("hev1"):
		tr.t.Codec = media.CodecHEVC
		cfg, ok := child(kids, fourcc("hvcC"))
		if !ok || len(cfg) < 23 {
			return errInvalid("hevc sample entry without hvcC")
		}
		var err error
		if tr.t.Config, err = cloneConfig(cfg); err != nil {
			return err
		}
		tr.t.CodecString = hevcCodecString(fcc, cfg)
	case fourcc("vp09"):
		tr.t.Codec = media.CodecVP9
		tr.t.CodecString = "vp09.00.10.08"
		if cfg, ok := child(kids, fourcc("vpcC")); ok {
			var err error
			if tr.t.Config, err = cloneConfig(cfg); err != nil {
				return err
			}
			if s, c, ok := parseVpcC(cfg); ok {
				tr.t.CodecString = s
				if !colrSet {
					tr.t.Color = c
				}
			}
		}
	case fourcc("vp08"):
		tr.t.Codec = media.CodecVP8
		tr.t.CodecString = "vp8"
		if cfg, ok := child(kids, fourcc("vpcC")); ok {
			var err error
			if tr.t.Config, err = cloneConfig(cfg); err != nil {
				return err
			}
		}
	case fourcc("av01"):
		tr.t.Codec = media.CodecAV1
		// FFmpeg with -movflags empty_moov writes an empty av1C (the
		// encoder's sequence header is not known yet): accept it; the
		// decoder takes the sequence header from the first key frame.
		tr.t.CodecString = "av01"
		if cfg, ok := child(kids, fourcc("av1C")); ok && len(cfg) >= 4 && cfg[0]&0x80 != 0 {
			var err error
			if tr.t.Config, err = cloneConfig(cfg); err != nil {
				return err
			}
			tr.t.CodecString = av1CodecString(cfg)
		}
	default:
		// Unsupported codec: reported with an empty Codec so the pipeline
		// can skip it.
		tr.t.CodecString = strings.TrimSpace(fcc)
	}
	return nil
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// naturalSize applies a pixel aspect ratio like Chromium: a ratio > 1
// widens, < 1 makes the picture taller.
func naturalSize(w, h int, hs, vs uint32) (int, int) {
	if hs == 0 || vs == 0 || hs == vs || w <= 0 || h <= 0 {
		return 0, 0
	}
	if hs > vs {
		dw := uint64(w) * uint64(hs) / uint64(vs)
		if dw > media.MaxVideoWidth*4 {
			return 0, 0
		}
		return int(dw), h
	}
	dh := uint64(h) * uint64(vs) / uint64(hs)
	if dh > media.MaxVideoHeight*4 {
		return 0, 0
	}
	return w, int(dh)
}

// parseColr reads a colr box of type nclx (ISO) or nclc (QuickTime).
func parseColr(b []byte) (media.ColorInfo, bool) {
	r := reader{b: b}
	t := r.u32()
	if t != fourcc("nclx") && t != fourcc("nclc") {
		return media.ColorInfo{}, false
	}
	c := media.ColorInfo{Primaries: int(r.u16()), Transfer: int(r.u16()), Matrix: media.MatrixCoefficients(r.u16())}
	if t == fourcc("nclx") {
		c.FullRange = r.u8()&0x80 != 0
	}
	if r.err {
		return media.ColorInfo{}, false
	}
	return c, true
}

// parseVpcC builds the vp09 codec string and colour info from a vpcC
// FullBox payload (version 1; version 0 drafts handled for depth).
func parseVpcC(b []byte) (string, media.ColorInfo, bool) {
	r := reader{b: b}
	v, _ := r.fullBox()
	profile, level := r.u8(), r.u8()
	x := r.u8()
	var c media.ColorInfo
	depth := int(x >> 4)
	if v >= 1 {
		c.FullRange = x&1 != 0
		c.Primaries = int(r.u8())
		c.Transfer = int(r.u8())
		c.Matrix = media.MatrixCoefficients(r.u8())
	} else {
		y := r.u8()
		c.FullRange = y&1 != 0
		c.Matrix = media.MatrixUnspecified
	}
	if r.err || depth == 0 {
		return "", c, false
	}
	return fmt.Sprintf("vp09.%02d.%02d.%02d", profile, level, depth), c, true
}

// av1CodecString builds "av01.P.LLT.DD" from an av1C record.
func av1CodecString(b []byte) string {
	profile := b[1] >> 5
	level := b[1] & 31
	tier := byte('M')
	if b[2]&0x80 != 0 {
		tier = 'H'
	}
	depth := 8
	if b[2]&0x40 != 0 {
		depth = 10
		if profile == 2 && b[2]&0x20 != 0 {
			depth = 12
		}
	}
	return fmt.Sprintf("av01.%d.%02d%c.%02d", profile, level, tier, depth)
}

// hevcCodecString builds the ISO/IEC 14496-15 Annex E codecs parameter
// from an hvcC record.
func hevcCodecString(fcc string, b []byte) string {
	space := b[1] >> 6
	tier := b[1] >> 5 & 1
	idc := b[1] & 31
	compat := binary.BigEndian.Uint32(b[2:])
	// compatibility flags in reverse bit order
	var rev uint32
	for i := 0; i < 32; i++ {
		if compat&(1<<i) != 0 {
			rev |= 1 << (31 - i)
		}
	}
	var sb strings.Builder
	sb.WriteString(fcc)
	sb.WriteByte('.')
	if space > 0 {
		sb.WriteByte('A' + space - 1)
	}
	fmt.Fprintf(&sb, "%d.%X.", idc, rev)
	if tier == 1 {
		sb.WriteByte('H')
	} else {
		sb.WriteByte('L')
	}
	fmt.Fprintf(&sb, "%d", b[12])
	cons := b[6:12]
	last := -1
	for i, c := range cons {
		if c != 0 {
			last = i
		}
	}
	for i := 0; i <= last; i++ {
		fmt.Fprintf(&sb, ".%X", cons[i])
	}
	return sb.String()
}

// audio entry -------------------------------------------------------------

func parseAudioEntry(tr *track, typ uint32, b []byte, qt bool) error {
	r := reader{b: b}
	r.skip(6 + 2)
	version := r.u16()
	r.skip(6)
	channels := int(r.u16())
	bits := int(r.u16())
	r.skip(4)
	rate := float64(r.u32() >> 16)
	// QuickTime sound description v1/v2 fields.
	var v2flags uint32
	var v2bits int
	if qt || typ == fourcc("lpcm") {
		switch version {
		case 1:
			r.skip(16)
		case 2:
			r.skip(4)
			rate = math.Float64frombits(r.u64())
			channels = int(r.u32())
			r.skip(4)
			v2bits = int(r.u32())
			v2flags = r.u32()
			r.skip(8)
		}
	}
	if r.err {
		return errInvalid("audio sample entry truncated")
	}
	kids := r.rest()
	// QuickTime nests codec boxes in 'wave'.
	wave, _ := child(kids, fourcc("wave"))
	find := func(t uint32) ([]byte, bool) {
		if d, ok := child(kids, t); ok {
			return d, true
		}
		if wave != nil {
			return child(wave, t)
		}
		return nil, false
	}
	if srat, ok := find(fourcc("srat")); ok && len(srat) >= 8 {
		if v := binary.BigEndian.Uint32(srat[4:]); v > 0 {
			rate = float64(v)
		}
	}
	if !(rate > 0 && rate <= media.MaxSampleRate) {
		rate = 0
	}
	tr.t.SampleRate = int(rate)
	if channels < 0 || channels > 255 {
		channels = 0
	}
	tr.t.Channels = channels

	switch typ {
	case fourcc("mp4a"):
		esds, ok := find(fourcc("esds"))
		if !ok {
			return errInvalid("mp4a without esds")
		}
		return applyEsds(tr, esds)
	case fourcc(".mp3"), fourcc("mp3 "):
		tr.t.Codec = media.CodecMP3
		tr.t.CodecString = "mp4a.6B"
	case fourcc("Opus"):
		dops, ok := find(fourcc("dOps"))
		if !ok {
			return errInvalid("Opus entry without dOps")
		}
		head, preSkip, ch, err := opusHeadFromDOps(dops)
		if err != nil {
			return err
		}
		tr.t.Codec, tr.t.CodecString = media.CodecOpus, "opus"
		tr.t.Config = head
		tr.t.SampleRate = 48000
		tr.t.Channels = ch
		tr.t.CodecDelay = time.Duration(preSkip) * time.Second / 48000
		tr.t.SeekPreRoll = 80 * time.Millisecond
	case fourcc("fLaC"):
		dfla, ok := find(fourcc("dfLa"))
		if !ok {
			return errInvalid("fLaC entry without dfLa")
		}
		si, err := flacStreamInfo(dfla)
		if err != nil {
			return err
		}
		tr.t.Codec, tr.t.CodecString = media.CodecFLAC, "flac"
		tr.t.Config = si
		// STREAMINFO: rate 20 bits, channels-1 3 bits, bps-1 5 bits.
		sr := int(si[10])<<12 | int(si[11])<<4 | int(si[12])>>4
		if sr > 0 && sr <= media.MaxSampleRate {
			tr.t.SampleRate = sr
		}
		tr.t.Channels = int(si[12]>>1&7) + 1
		tr.t.BitsPerSample = int(si[12]&1)<<4 | int(si[13]>>4) + 1
	default:
		if enc, ok := pcmEncoding(typ, bits, v2bits, v2flags, version, find); ok {
			if channels <= 0 || channels > media.MaxChannels {
				return errInvalid("pcm channel count %d", channels)
			}
			tr.t.Codec, tr.t.CodecString = media.CodecPCM, ""
			tr.t.BitsPerSample = enc.BytesPerSample() * 8
			tr.t.Config = pcm.Format{Encoding: enc, Channels: channels}.Encode()
			tr.pcmFrameBytes = enc.BytesPerSample() * channels
			return nil
		}
		tr.t.CodecString = strings.TrimSpace(fourccString(typ))
	}
	return nil
}

// pcmEncoding maps the PCM sample entry types to a pcm.Encoding.
func pcmEncoding(typ uint32, bits, v2bits int, v2flags uint32, version uint16, find func(uint32) ([]byte, bool)) (pcm.Encoding, bool) {
	// 'enda' (in wave) selects little-endian for in24/in32/fl32/fl64.
	little := false
	if e, ok := find(fourcc("enda")); ok && len(e) >= 2 {
		little = binary.BigEndian.Uint16(e) != 0
	}
	switch typ {
	case fourcc("sowt"):
		return pcm.IntEncoding(bits, true, false), bits == 8 || bits == 16 || bits == 24 || bits == 32
	case fourcc("twos"):
		return pcm.IntEncoding(bits, true, true), bits == 8 || bits == 16 || bits == 24 || bits == 32
	case fourcc("raw "):
		if bits == 8 {
			return pcm.U8, true
		}
		return pcm.IntEncoding(bits, false, true), bits == 16
	case fourcc("NONE"):
		return pcm.IntEncoding(bits, true, true), bits == 8 || bits == 16
	case fourcc("in24"):
		return pcm.IntEncoding(24, true, !little), true
	case fourcc("in32"):
		return pcm.IntEncoding(32, true, !little), true
	case fourcc("fl32"):
		return pcm.FloatEncoding(32, !little), true
	case fourcc("fl64"):
		return pcm.FloatEncoding(64, !little), true
	case fourcc("alaw"):
		return pcm.ALaw, true
	case fourcc("ulaw"):
		return pcm.MuLaw, true
	case fourcc("lpcm"):
		if version != 2 {
			return 0, false
		}
		// kAudioFormatFlagIsFloat 1, IsBigEndian 2, IsSignedInteger 4.
		var e pcm.Encoding
		if v2flags&1 != 0 {
			e = pcm.FloatEncoding(v2bits, v2flags&2 != 0)
		} else {
			e = pcm.IntEncoding(v2bits, v2flags&4 != 0, v2flags&2 != 0)
		}
		return e, e != pcm.EncodingInvalid
	case fourcc("ipcm"), fourcc("fpcm"):
		// ISO/IEC 23003-5: pcmC FullBox {format_flags, PCM_sample_size}.
		c, ok := find(fourcc("pcmC"))
		if !ok || len(c) < 6 {
			return 0, false
		}
		le := c[4]&1 != 0
		size := int(c[5])
		var e pcm.Encoding
		if typ == fourcc("fpcm") {
			e = pcm.FloatEncoding(size, !le)
		} else {
			e = pcm.IntEncoding(size, true, !le)
		}
		return e, e != pcm.EncodingInvalid
	}
	return 0, false
}

// esds ------------------------------------------------------------------------

// descriptor reads an MPEG-4 descriptor header (tag + expandable length).
func descriptor(r *reader) (tag byte, body []byte) {
	tag = r.u8()
	n := 0
	for i := 0; i < 4; i++ {
		c := r.u8()
		n = n<<7 | int(c&0x7f)
		if c&0x80 == 0 {
			break
		}
	}
	if r.err {
		return 0, nil
	}
	if n > r.left() {
		n = r.left() // tolerate over-long lengths (common in the wild)
	}
	return tag, r.bytes(n)
}

func applyEsds(tr *track, b []byte) error {
	r := reader{b: b}
	r.fullBox()
	tag, es := descriptor(&r)
	if r.err || tag != 3 {
		return errInvalid("esds: no ES_Descriptor")
	}
	er := reader{b: es}
	er.skip(2)
	flags := er.u8()
	if flags&0x80 != 0 {
		er.skip(2)
	}
	if flags&0x40 != 0 {
		er.skip(int(er.u8()))
	}
	if flags&0x20 != 0 {
		er.skip(2)
	}
	var dcd []byte
	for !er.err && er.left() > 0 {
		t, body := descriptor(&er)
		if er.err {
			break
		}
		if t == 4 {
			dcd = body
			break
		}
	}
	if dcd == nil {
		return errInvalid("esds: no DecoderConfigDescriptor")
	}
	dr := reader{b: dcd}
	oti := dr.u8()
	dr.skip(12)
	var dsi []byte
	for !dr.err && dr.left() > 0 {
		t, body := descriptor(&dr)
		if dr.err {
			break
		}
		if t == 5 {
			dsi = body
			break
		}
	}
	switch oti {
	case 0x40, 0x66, 0x67, 0x68:
		tr.t.Codec = media.CodecAAC
		if len(dsi) < 2 {
			return errInvalid("aac without AudioSpecificConfig")
		}
		if len(dsi) > maxCodecConfig {
			return errTooLarge("codec configuration of %d bytes", len(dsi))
		}
		tr.t.Config = clone(dsi)
		if oti != 0x40 {
			tr.t.CodecString = fmt.Sprintf("mp4a.%02X", oti)
		} else {
			tr.t.CodecString = "mp4a.40"
		}
		if aot, rate, ch, ok := parseASC(dsi); ok {
			if oti == 0x40 {
				tr.t.CodecString = fmt.Sprintf("mp4a.40.%d", aot)
			}
			if rate > 0 {
				tr.t.SampleRate = rate
			}
			if ch > 0 {
				tr.t.Channels = ch
			}
		}
	case 0x69, 0x6B:
		tr.t.Codec = media.CodecMP3
		tr.t.CodecString = fmt.Sprintf("mp4a.%02X", oti)
	default:
		tr.t.CodecString = fmt.Sprintf("mp4a.%02X", oti)
	}
	return nil
}

var aacRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// parseASC reads the object type, output sample rate and channel count
// of an AudioSpecificConfig.
func parseASC(b []byte) (aot, rate, channels int, ok bool) {
	var pos uint
	bit := func(n uint) int {
		v := 0
		for i := uint(0); i < n; i++ {
			if int(pos>>3) >= len(b) {
				ok = false
				return 0
			}
			v = v<<1 | int(b[pos>>3]>>(7-pos&7)&1)
			pos++
		}
		return v
	}
	ok = true
	aot = bit(5)
	if aot == 31 {
		aot = 32 + bit(6)
	}
	freq := func() int {
		i := bit(4)
		if i == 15 {
			return bit(24)
		}
		if i < len(aacRates) {
			return aacRates[i]
		}
		return 0
	}
	rate = freq()
	cc := bit(4)
	if aot == 5 || aot == 29 {
		if r := freq(); r > 0 {
			rate = r
		}
		if aot == 29 && cc == 1 {
			cc = 2
		}
	}
	switch {
	case cc >= 1 && cc <= 6:
		channels = cc
	case cc == 7:
		channels = 8
	}
	if rate > media.MaxSampleRate {
		rate = 0
	}
	return aot, rate, channels, ok
}

// opusHeadFromDOps converts an MP4 dOps payload (big-endian) into the
// OpusHead layout (RFC 7845, little-endian).
func opusHeadFromDOps(b []byte) (head []byte, preSkip, channels int, err error) {
	r := reader{b: b}
	if r.u8() != 0 {
		return nil, 0, 0, errInvalid("dOps version")
	}
	ch := r.u8()
	pre := r.u16()
	rate := r.u32()
	gain := r.u16()
	family := r.u8()
	if r.err || ch == 0 {
		return nil, 0, 0, errInvalid("dOps truncated")
	}
	h := make([]byte, 19, 21+int(ch))
	copy(h, "OpusHead")
	h[8] = 1
	h[9] = ch
	binary.LittleEndian.PutUint16(h[10:], pre)
	binary.LittleEndian.PutUint32(h[12:], rate)
	binary.LittleEndian.PutUint16(h[16:], gain)
	h[18] = family
	if family != 0 {
		streams, coupled := r.u8(), r.u8()
		mapping := r.bytes(int(ch))
		if r.err {
			return nil, 0, 0, errInvalid("dOps channel mapping truncated")
		}
		h = append(h, streams, coupled)
		h = append(h, mapping...)
	} else if ch > 2 {
		return nil, 0, 0, errInvalid("dOps family 0 with %d channels", ch)
	}
	return h, int(pre), int(ch), nil
}

// flacStreamInfo returns the 34-byte STREAMINFO body of a dfLa payload.
func flacStreamInfo(b []byte) ([]byte, error) {
	r := reader{b: b}
	r.fullBox()
	for i := 0; !r.err && r.left() >= 4 && i < 128; i++ {
		h := r.u8()
		n := int(r.u24())
		body := r.bytes(n)
		if r.err {
			break
		}
		if h&0x7f == 0 && n >= 34 {
			return clone(body[:34]), nil
		}
		if h&0x80 != 0 {
			break
		}
	}
	return nil, errInvalid("dfLa without STREAMINFO")
}
