//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"errors"
	"fmt"
	"sync"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// backend adapts this package to the hardware codec registry
// (media/codec/video/hw). One capability per (codec, direction); the first
// device offering it serves it.
type hwBackend struct{}

func init() { hw.Register(hwBackend{}) }

func (hwBackend) Name() string { return "v4l2m2m" }

// adapterDev is the device layer the adapter uses (tests swap in fakes).
var adapterDev = sysBackend

var (
	pathsMu sync.Mutex
	paths   = map[string]string{} // capKey -> device path
)

func capKey(codec string, encode bool) string { return fmt.Sprintf("%s/%v", codec, encode) }

// hwCodec reports whether this backend offers the codec to the registry:
// decoders only where a validator sits in front (H.264, HEVC).
func hwCodec(c Codec, encode bool) bool {
	switch c {
	case media.CodecH264, media.CodecHEVC:
		return true
	case media.CodecVP8, media.CodecVP9:
		return encode
	}
	return false
}

// codecProfiles returns the profile numbers advertised to hw.Capability.
// hw.Capability.hasProfile rejects every stream when Profiles is nil.
func codecProfiles(c Codec) []int {
	switch c {
	case media.CodecH264:
		return []int{66, 77, 100}
	case media.CodecHEVC:
		return []int{1}
	case media.CodecVP8, media.CodecVP9:
		return []int{0}
	}
	return nil
}

// Probe implements hw.Backend.
func (hwBackend) Probe() ([]hw.Capability, error) {
	devs := probe(adapterDev, probeBudget)
	pathsMu.Lock()
	defer pathsMu.Unlock()
	var out []hw.Capability
	add := func(d Device, c Codec, encode bool) {
		k := capKey(c, encode)
		if _, ok := paths[k]; ok || !hwCodec(c, encode) {
			return
		}
		paths[k] = d.Path
		cp := hw.Capability{
			Codec:             c,
			Encode:            encode,
			Accel:             hw.AccelHardware,
			Profiles:          codecProfiles(c),
			BitDepths:         []int{8},
			MaxWidth:          d.MaxW,
			MaxHeight:         d.MaxH,
			MaxTemporalLayers: 1,
		}
		if !encode {
			cp.Framing = hw.FramingAnnexB
		}
		out = append(out, cp)
	}
	for k := range paths {
		delete(paths, k)
	}
	for _, d := range devs {
		for _, c := range d.Decode {
			add(d, c, false)
		}
		for _, c := range d.Encode {
			add(d, c, true)
		}
	}
	if len(out) == 0 {
		return nil, ErrUnavailable
	}
	return out, nil
}

func devicePath(c hw.Capability) (string, error) {
	pathsMu.Lock()
	defer pathsMu.Unlock()
	p, ok := paths[capKey(c.Codec, c.Encode)]
	if !ok {
		return "", fmt.Errorf("%w: v4l2m2m: no device for %s", video.ErrUnsupported, c.Codec)
	}
	return p, nil
}

// NewDecoder implements hw.Backend.
func (hwBackend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	p, err := devicePath(c)
	if err != nil {
		return nil, err
	}
	maxW, maxH, maxPix := cfg.Options.Limits()
	w, h := cfg.CodedWidth, cfg.CodedHeight
	if w == 0 || h == 0 {
		w, h = cfg.Width, cfg.Height
	}
	d, err := openDecoder(adapterDev, p, c.Codec, DecoderOptions{Width: w, Height: h, MaxWidth: maxW, MaxHeight: maxH, MaxPixels: maxPix, LowLatency: cfg.LowLatency})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	}
	return hwDecoder{d}, nil
}

// hwDecoder maps hw.Decoder onto Decoder.
type hwDecoder struct{ d *Decoder }

func (h hwDecoder) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	return h.d.Decode(au.Data, au.PTS, au.Key)
}
func (h hwDecoder) Drain() []*video.Frame { return h.d.Flush() }
func (h hwDecoder) Reset()                { h.d.Reset() }
func (h hwDecoder) Close()                { h.d.Close() }

// NewEncoder implements hw.Backend. The device session opens at the
// first Configure (OpenEncoder negotiates formats up front).
func (hwBackend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	p, err := devicePath(c)
	if err != nil {
		return nil, err
	}
	return &lazyEncoder{path: p, codec: c.Codec}, nil
}

type lazyEncoder struct {
	path  string
	codec Codec
	e     *Encoder
}

func (l *lazyEncoder) Configure(c video.EncoderConfig) error {
	if l.e != nil {
		return l.e.Configure(c)
	}
	e, err := openEncoder(adapterDev, l.path, l.codec, c, defaultTimeout)
	if err != nil {
		return err
	}
	l.e = e
	return nil
}

func (l *lazyEncoder) Encode(f *video.Frame, forceKey bool) (*video.EncodedFrame, error) {
	if l.e == nil {
		return nil, errors.New("v4l2m2m: encoder not configured")
	}
	return l.e.Encode(f, forceKey)
}

func (l *lazyEncoder) SetRates(bitrate int, fps float64) {
	if l.e != nil {
		l.e.SetRates(bitrate, fps)
	}
}

func (l *lazyEncoder) Close() {
	if l.e != nil {
		l.e.Close()
		l.e = nil
	}
}
