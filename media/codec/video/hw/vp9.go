package hw

import (
	"errors"
	"fmt"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp9"
)

// VP9Frame is one frame of a VP9 sample with its parsed header
// (vp9.HeaderParser: the software decoder's own header parser, run here
// before any byte reaches a hardware decoder).
type VP9Frame struct {
	Data   []byte
	Header *vp9.FrameHeader
}

// vp9State validates VP9 samples for backends: superframe split and
// every frame's uncompressed header, with the stream state the headers
// depend on.
type vp9State struct {
	p      *vp9.HeaderParser
	frames [][]byte
	hdrs   []vp9.FrameHeader
	out    []VP9Frame
}

func newVP9State(o video.Options) *vp9State {
	return &vp9State{p: vp9.NewHeaderParser(o)}
}

func (s *vp9State) reset() { s.p.Reset() }

// vp9Info is what the wrapper needs from a parsed sample.
type vp9Info struct {
	key     bool // a key frame (or an intra-only frame resynchronising the stream)
	w, h    int  // frame size (of the key frame when there is one)
	profile int
	depth   int
	last    *vp9.FrameHeader // last frame of the sample (colour)
	frames  []VP9Frame
}

// parse splits and validates one sample. On error the parser waits for
// the next key frame.
func (s *vp9State) parse(data []byte) (vp9Info, error) {
	var info vp9Info
	var err error
	s.frames, err = vp9.Frames(s.frames[:0], data)
	if err != nil {
		s.p.Reset()
		return info, err
	}
	if len(s.frames) == 0 {
		return info, nil
	}
	if len(s.frames) > 8 {
		s.p.Reset()
		return info, video.Corruptf("vp9: %d frames in one sample", len(s.frames))
	}
	if cap(s.hdrs) < len(s.frames) {
		s.hdrs = make([]vp9.FrameHeader, len(s.frames))
	}
	s.hdrs = s.hdrs[:len(s.frames)]
	s.out = s.out[:0]
	for i, f := range s.frames {
		resync := s.p.NeedKey()
		h := &s.hdrs[i]
		if err := s.p.Parse(f, h); err != nil {
			if !errors.Is(err, video.ErrNeedKeyFrame) {
				s.p.Reset()
				if !errors.Is(err, video.ErrCorrupt) && !errors.Is(err, video.ErrUnsupported) && !errors.Is(err, video.ErrTooLarge) {
					err = fmt.Errorf("%w: %v", video.ErrCorrupt, err)
				}
			}
			return info, err
		}
		s.out = append(s.out, VP9Frame{Data: f, Header: h})
		info.last = h
		info.profile = h.Profile
		if h.ShowExisting {
			if info.w == 0 {
				info.w, info.h, info.depth = h.Width, h.Height, h.BitDepth
			}
			continue
		}
		if h.KeyFrame || (h.IntraOnly && resync) {
			if !info.key {
				info.w, info.h = h.Width, h.Height
			}
			info.key = true
		} else if !info.key {
			info.w, info.h = h.Width, h.Height
		}
		info.depth = h.BitDepth
	}
	info.frames = s.out
	return info, nil
}

// vp9Sample validates a VP9 sample for d (decoder.Decode).
func (d *decoder) vp9Sample(s media.Sample) (AccessUnit, vp9Info, error) {
	info, err := d.vp9.parse(s.Data)
	if err != nil {
		return AccessUnit{}, info, err
	}
	if info.last != nil {
		d.color, d.hasColor = info.last.Color(d.container), true
	}
	return AccessUnit{Data: s.Data, PTS: s.PTS, Dur: s.Duration, Key: info.key, NewSequence: info.key, VP9: info.frames}, info, nil
}
