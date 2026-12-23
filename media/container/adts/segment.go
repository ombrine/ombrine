package adts

import (
	"errors"
	"fmt"

	"browser/media"
	"browser/media/codec/audio/aac"
)

// maxPending bounds the bytes buffered while waiting for a frame end or a
// sync word.
const maxPending = 1 << 20

// SegmentParser is the MSE byte stream parser for audio/aac (the MPEG
// audio byte stream format: ADTS frames, optionally with ID3 tags). The
// init segment is implied by the first frame header and re-sent when the
// stream configuration changes. Sample timestamps count frames from 0;
// SourceBuffers for this format generate their own timestamps.
type SegmentParser struct {
	buf      []byte
	skip     int64 // bytes of an ID3 tag still to discard
	h0       aac.ADTSHeader
	haveInit bool
	samples  int64
	out      []media.Sample
}

// NewSegmentParser returns a parser for an audio/aac SourceBuffer.
func NewSegmentParser() *SegmentParser { return &SegmentParser{} }

// Reset discards partially received data.
func (p *SegmentParser) Reset() {
	p.buf = p.buf[:0]
	p.skip = 0
}

// Append consumes the next bytes of the stream.
func (p *SegmentParser) Append(b []byte, h media.SegmentHandler) error {
	if p.skip > 0 {
		n := int64(len(b))
		if n > p.skip {
			n = p.skip
		}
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
			n := id3Size(buf)
			if n > 0 {
				if n > len(buf) {
					p.skip = int64(n - len(buf))
					buf = buf[len(buf):]
					break
				}
				buf = buf[n:]
				continue
			}
		}
		if len(buf) < aac.ADTSHeaderSize {
			break
		}
		hd, ok := header(buf)
		if !ok {
			// Garbage: skip to the next possible sync word.
			i := 1
			for i < len(buf) && buf[i] != 0xFF && buf[i] != 'I' {
				i++
			}
			buf = buf[i:]
			continue
		}
		if hd.FrameLength > len(buf) {
			break
		}
		if !p.haveInit || !compatible(&p.h0, &hd) {
			if err := p.flush(h); err != nil {
				return err
			}
			if err := p.init(hd, h); err != nil {
				return err
			}
		}
		p.emit(buf[:hd.FrameLength], hd)
		buf = buf[hd.FrameLength:]
	}
	n := copy(p.buf, buf)
	p.buf = p.buf[:n]
	if len(p.buf) > maxPending {
		return errors.Join(media.ErrInvalid, errors.New("adts: no frame in buffered data"))
	}
	return p.flush(h)
}

func (p *SegmentParser) init(hd aac.ADTSHeader, h media.SegmentHandler) error {
	p.h0 = hd
	p.haveInit = true
	tr := media.Track{
		ID:          1,
		Kind:        media.KindAudio,
		Codec:       media.CodecAAC,
		CodecString: fmt.Sprintf("mp4a.40.%d", hd.ObjectType),
		SampleRate:  hd.SampleRate,
		Channels:    channels(hd.ChannelConfig),
		Config:      hd.AudioSpecificConfig(),
		Default:     true,
	}
	return h.InitSegment([]media.Track{tr}, 0)
}

func (p *SegmentParser) emit(fb []byte, hd aac.ADTSHeader) {
	n := int64(hd.RawBlocks) * samplesPerRaw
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
