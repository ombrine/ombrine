package mp3

import (
	"errors"
	"slices"

	"browser/media"
	mp3dec "browser/media/codec/audio/mp3"
)

// maxPending bounds the bytes buffered while waiting for a frame end or a
// sync word.
const maxPending = 1 << 20

// SegmentParser is the MSE byte stream parser for audio/mpeg (the MPEG
// audio byte stream format: MPEG audio frames, optionally with ID3v2 tags
// and ID3v1 "TAG" blocks between them). The init segment is implied by the
// first frame header and re-sent when the stream configuration (version,
// layer, sample rate, channel count) changes. Sample timestamps count
// samples from 0; SourceBuffers for this format generate their own
// timestamps. Free-format frames (no coded length) are skipped, as in
// Chromium's MPEG1AudioStreamParser.
type SegmentParser struct {
	buf      []byte
	skip     int64 // bytes of an ID3 tag still to discard
	h0       mp3dec.Header
	hdr0     [4]byte
	haveInit bool
	samples  int64
	out      []media.Sample
}

// NewSegmentParser returns a parser for an audio/mpeg SourceBuffer.
func NewSegmentParser() *SegmentParser { return &SegmentParser{} }

// BufferedBytes reports the parser's retained buffer capacity for MSE
// budget accounting.
func (p *SegmentParser) BufferedBytes() int { return cap(p.buf) }

// Reset discards partially received data.
func (p *SegmentParser) Reset() {
	p.buf = nil
	p.skip = 0
}

// Append consumes the next bytes of the stream.
func (p *SegmentParser) Append(b []byte, h media.SegmentHandler) error {
	if p.skip > 0 {
		n := min(int64(len(b)), p.skip)
		p.skip -= n
		b = b[n:]
	}
	p.buf = append(p.buf, b...)
	p.out = p.out[:0]
	buf := p.buf
	for len(buf) > 0 {
		if len(buf) >= 3 && string(buf[:3]) == "ID3" {
			if len(buf) < 10 {
				break
			}
			if n := id3Size(buf); n > 0 {
				if n > len(buf) {
					p.skip = int64(n - len(buf))
					buf = buf[len(buf):]
					break
				}
				buf = buf[n:]
				continue
			}
		}
		if len(buf) >= 3 && string(buf[:3]) == "TAG" {
			// ID3v1 tag: 128 bytes
			if len(buf) < 128 {
				break
			}
			buf = buf[128:]
			continue
		}
		if len(buf) < mp3dec.HeaderSize {
			break
		}
		hd, ok := mp3dec.ParseHeader(buf)
		if !ok || hd.FrameSize < mp3dec.HeaderSize {
			// garbage or a free-format frame: skip to the next possible
			// sync word or tag
			i := 1
			for i < len(buf) && buf[i] != 0xFF && buf[i] != 'I' && buf[i] != 'T' {
				i++
			}
			buf = buf[i:]
			continue
		}
		if hd.FrameSize > len(buf) {
			break
		}
		if !p.haveInit || !mp3dec.Compatible(p.hdr0[:], buf) || hd.Channels != p.h0.Channels {
			if len(p.out) > 0 {
				buf = p.compact(buf)
				if err := p.flush(h); err != nil {
					return err
				}
			}
			if err := p.init(buf, hd, h); err != nil {
				p.compact(buf)
				return err
			}
		}
		p.emit(buf[:hd.FrameSize], hd)
		buf = buf[hd.FrameSize:]
	}
	p.compact(buf)
	if len(p.buf) > maxPending {
		return errors.Join(media.ErrInvalid, errors.New("mp3: no frame in buffered data"))
	}
	return p.flush(h)
}

// compact drops the consumed prefix before rem and shrinks p.buf when more
// than 64 KiB of consumed/slack capacity would stay pinned.
func (p *SegmentParser) compact(rem []byte) []byte {
	consumed := len(p.buf) - len(rem)
	if len(rem) == 0 {
		p.buf = p.buf[:0]
		if cap(p.buf) > 64<<10 {
			p.buf = nil
		}
		return p.buf
	}
	if consumed > 0 && cap(p.buf) > len(rem)+64<<10 {
		p.buf = slices.Clone(rem)
		return p.buf
	}
	if consumed > 0 {
		n := copy(p.buf, rem)
		p.buf = p.buf[:n]
	}
	return p.buf
}

func (p *SegmentParser) init(b []byte, hd mp3dec.Header, h media.SegmentHandler) error {
	p.h0 = hd
	copy(p.hdr0[:], b)
	p.haveInit = true
	tr := media.Track{
		ID:          1,
		Kind:        media.KindAudio,
		Codec:       media.CodecMP3,
		CodecString: "mp3",
		SampleRate:  hd.SampleRate,
		Channels:    hd.Channels,
		Default:     true,
	}
	if hd.Layer != 3 {
		tr.CodecString = "mp4a.6B"
	}
	return h.InitSegment([]media.Track{tr}, 0)
}

func (p *SegmentParser) emit(fb []byte, hd mp3dec.Header) {
	n := int64(hd.Samples)
	rate := hd.SampleRate
	s := media.Sample{
		Track:    1,
		PTS:      samplesDur(p.samples, rate),
		Duration: samplesDur(p.samples+n, rate) - samplesDur(p.samples, rate),
		Key:      true,
		Data:     append([]byte(nil), fb...),
	}
	s.DTS = s.PTS
	p.samples += n
	p.out = append(p.out, s)
}

func (p *SegmentParser) flush(h media.SegmentHandler) error {
	if len(p.out) == 0 {
		return nil
	}
	s := p.out
	p.out = nil
	return h.Samples(s)
}
