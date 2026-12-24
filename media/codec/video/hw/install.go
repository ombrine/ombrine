package hw

import (
	"sort"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

var (
	installMu   sync.Mutex
	installed   = map[string]bool{} // "dec:<codec>" / "enc:<codec>"
	installOnce sync.Once
)

// Codecs the media pipeline and WebRTC look up in the video registries.
var installCodecs = []string{media.CodecH264, media.CodecHEVC, media.CodecVP8, media.CodecVP9, media.CodecAV1}

// Install registers decoders (video.Register, video.RegisterCaps) and
// encoders (video.RegisterEncoder) for every codec a backend serves. It
// waits up to ProbeTimeout per backend; backends that answer later are
// registered when they do. Safe to call more than once.
func Install() {
	installOnce.Do(func() {
		registerReady()
		regMu.Lock()
		list := append([]*entry(nil), backends...)
		regMu.Unlock()
		for _, e := range list {
			if !e.probe(ProbeTimeout) {
				go func(e *entry) {
					<-e.done
					registerReady()
				}(e)
			}
		}
		registerReady()
		autoFreeze()
	})
}

func registerReady() {
	installMu.Lock()
	defer installMu.Unlock()
	for _, codec := range installCodecs {
		if dec := candidatesFor(codec, false, false, true); len(dec) > 0 && validatedCodecs[codec] && !installed["dec:"+codec] {
			installed["dec:"+codec] = true
			c := codec
			video.Register(c, func() video.Decoder {
				d, err := NewDecoder(c, DecoderOptions{})
				if err != nil {
					return errDecoder{err}
				}
				return d
			})
			if fallbackFor(c) == nil {
				// With a Go fallback (VP9) the Go decoder's caps, a
				// superset of the hardware's, stay registered.
				video.RegisterCaps(c, mergeCaps(dec))
			}
		}
		if enc := candidatesFor(codec, true, false, true); len(enc) > 0 && !installed["enc:"+codec] {
			installed["enc:"+codec] = true
			c := codec
			video.RegisterEncoder(c, func() video.Encoder { return NewEncoder(c) })
		}
	}
}

func mergeCaps(cs []candidate) video.Caps {
	prof := map[int]bool{}
	depth := map[int]bool{8: true}
	for _, c := range cs {
		for _, p := range c.cap.Profiles {
			prof[p] = true
		}
		for _, d := range c.cap.BitDepths {
			depth[d] = true
		}
	}
	var out video.Caps
	for p := range prof {
		out.Profiles = append(out.Profiles, p)
	}
	for d := range depth {
		out.BitDepths = append(out.BitDepths, d)
	}
	sort.Ints(out.Profiles)
	sort.Ints(out.BitDepths)
	if out.Profiles == nil {
		out.Profiles = []int{} // nothing known: no profile-qualified string passes
	}
	return out
}

// errDecoder is returned by registry factories when no decoder can be
// opened (video.Factory has no error result).
type errDecoder struct{ err error }

func (e errDecoder) Configure([]byte, int, int) error            { return e.err }
func (e errDecoder) Decode(media.Sample) ([]*video.Frame, error) { return nil, e.err }
func (e errDecoder) Flush() []*video.Frame                       { return nil }
func (e errDecoder) Close()                                      {}

// waitForProbes blocks until every registered backend finished probing or
// d elapsed (tests, tools).
func waitForProbes(d time.Duration) {
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	regMu.Unlock()
	for _, e := range list {
		e.probe(d)
	}
}
