package hw

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/media/codec/video"
	"browser/media/codec/video/h264"
)

// Accel says how a codec runs.
type Accel int

const (
	AccelUnknown  Accel = iota
	AccelHardware       // GPU / fixed-function block (DXVA, VideoToolbox hardware, VA-API, V4L2 m2m)
	AccelSoftware       // the operating system's software codec (Microsoft MFTs, Apple software codecs)
	// AccelGo: a pure-Go codec shipped with the browser (vp8enc). It is
	// the fallback of last resort: ranked after hardware and OS software,
	// and never removed by Policy or BROWSER_HWCODEC, which only govern
	// platform codecs.
	AccelGo
)

func (a Accel) String() string {
	switch a {
	case AccelHardware:
		return "hardware"
	case AccelSoftware:
		return "software"
	case AccelGo:
		return "go"
	}
	return "unknown"
}

// Framing is the input format a backend wants for H.264/HEVC.
type Framing int

const (
	// FramingAnnexB: start codes, parameter sets in band before every IDR
	// (Media Foundation, V4L2 stateful decoders).
	FramingAnnexB Framing = iota
	// FramingAVCC: 4-byte length prefixes. Parameter sets stay in band
	// where the stream has them (a PPS re-sent between pictures or between
	// the two fields of a frame) and also arrive out of band, for a format
	// description: DecoderConfig.ParamSets at open, AccessUnit.ParamSets
	// (the active SPS and all its PPS) whenever the unit carried any
	// (VideoToolbox).
	FramingAVCC
	// FramingParsed: Annex B data plus the parsed headers in
	// AccessUnit.H264 (stateless APIs: VA-API, V4L2 stateless).
	FramingParsed
)

// Capability is one thing a backend can do.
type Capability struct {
	Codec  string // media.CodecH264, media.CodecHEVC, media.CodecVP9, media.CodecAV1, media.CodecVP8
	Encode bool   // false: decoder
	Accel  Accel
	// Profiles lists the codec's profile numbers (H.264 profile_idc: 66,
	// 77, 100, ...; HEVC general_profile_idc; VP9 0..3; AV1 0..2). nil =
	// unknown (treated as the codec's main profile only).
	Profiles []int
	// BitDepths supported (nil = 8 only).
	BitDepths []int
	// MaxWidth, MaxHeight bound the coded size (0 = unknown; the media
	// limits then apply).
	MaxWidth, MaxHeight int
	// MinWidth, MinHeight: smallest size the codec accepts (0 = no
	// minimum; some hardware encoders refuse small frames).
	MinWidth, MinHeight int
	// AnySize (encoders): the backend accepts every size from 1x1 up to
	// MaxWidth x MaxHeight, odd sizes included. Without it the encoder
	// wrapper also requires even sizes, at least 16x16 and, where
	// MaxWidth/MaxHeight are 0, at most 4096x4096 (what OS encoders
	// reliably take).
	AnySize bool
	// MaxLevel is the highest level (H.264 level_idc; 0 = unknown).
	MaxLevel int
	// Framing the decoder wants (H.264/HEVC only).
	Framing Framing
	// DecodeOrder: the decoder returns frames in decode order and the
	// wrapper must reorder them (VideoToolbox).
	DecodeOrder bool
	// Interlaced: the decoder handles field and MBAFF coding
	// (frame_mbs_only_flag 0), returning interleaved frames.
	Interlaced bool

	// Encoder features.
	MaxTemporalLayers int  // 1 = no temporal scalability
	SliceSizeLimit    bool // honours EncoderConfig.MaxNALSize (packetization-mode 0)
	LowLatency        bool // no frame delay (real-time encode/decode)
}

func (c Capability) hasProfile(p int) bool {
	if p < 0 {
		return true
	}
	if c.Profiles == nil {
		return false
	}
	for _, x := range c.Profiles {
		if x == p {
			return true
		}
	}
	return false
}

func (c Capability) hasBitDepth(d int) bool {
	if d <= 8 {
		return true
	}
	for _, x := range c.BitDepths {
		if x == d {
			return true
		}
	}
	return false
}

func (c Capability) fits(w, h int) bool {
	return (c.MaxWidth == 0 || w <= c.MaxWidth) && (c.MaxHeight == 0 || h <= c.MaxHeight) &&
		w >= c.MinWidth && h >= c.MinHeight
}

// Default encoder size rule for capabilities without AnySize.
const (
	defaultEncodeMin = 16
	defaultEncodeMax = 4096
)

// encodeFits reports whether an encoder capability takes w x h.
func (c Capability) encodeFits(w, h int) bool {
	if c.AnySize {
		return w >= 1 && h >= 1 && c.fits(w, h)
	}
	maxW, maxH := c.MaxWidth, c.MaxHeight
	if maxW == 0 {
		maxW = defaultEncodeMax
	}
	if maxH == 0 {
		maxH = defaultEncodeMax
	}
	return w%2 == 0 && h%2 == 0 && w <= maxW && h <= maxH &&
		w >= max(c.MinWidth, defaultEncodeMin) && h >= max(c.MinHeight, defaultEncodeMin)
}

// DecoderConfig is what a backend decoder is opened with.
type DecoderConfig struct {
	Codec    string
	Profile  int // -1 unknown
	Level    int // -1 unknown
	BitDepth int // 8 unless known otherwise
	// Width, Height: visible size; CodedWidth, CodedHeight: decoded
	// buffer size (macroblock aligned for H.264). 0 when unknown.
	Width, Height           int
	CodedWidth, CodedHeight int
	// ParamSets are the escaped SPS and PPS NAL units (header byte
	// included) of the first sequence (H.264), for backends that build a
	// format description from them.
	ParamSets [][]byte
	SPS       *h264.SPS // parsed active SPS (H.264)
	// Config is the container's codec configuration (avcC, hvcC, vpcC,
	// av1C) as received; already validated for H.264.
	Config []byte
	// LowLatency asks for no output delay beyond what the stream's
	// reordering needs (WebRTC).
	LowLatency bool
	Options    video.Options // frame size limits and thread budget
	Accel      Accel         // which of the backend's paths to use
}

// AccessUnit is one validated compressed picture for a backend.
type AccessUnit struct {
	Data []byte // in the backend's Framing
	PTS  time.Duration
	Dur  time.Duration
	Key  bool
	// NewSequence: the stream format changed at this key frame (new SPS,
	// resolution). ParamSets then holds the new parameter sets.
	NewSequence bool
	ParamSets   [][]byte
	// H264 is the validated unit with parsed headers (valid during the
	// Decode call only).
	H264 *h264.AccessUnit
	// VP9 holds the frames of a VP9 sample (superframe split) with their
	// parsed, validated headers. Valid during the Decode call only. Data
	// is the whole sample.
	VP9 []VP9Frame
	// AV1 is the parsed temporal unit (frame headers and tile positions
	// relative to Data, the whole sample). Valid during the Decode call
	// only.
	AV1 *AV1Unit
}

// Decoder is implemented by backends.
type Decoder interface {
	// Decode submits one access unit and returns the frames that became
	// ready (in presentation order unless the capability says
	// DecodeOrder). Frame.PTS must be the PTS of the access unit that
	// produced the frame.
	Decode(au *AccessUnit) ([]*video.Frame, error)
	// Drain returns all frames still held by the decoder (end of stream,
	// before a seek), without dropping reference state.
	Drain() []*video.Frame
	// Reset drops all state that depends on earlier access units; the
	// next one is a key frame.
	Reset()
	Close()
}

// SurfaceLayerSetter is optionally implemented by a backend Decoder
// (Android MediaCodec proxy) that supports direct-to-Surface decoding
// and switching between Surface mode (layerID > 0) and CPU YUV mode (0).
type SurfaceLayerSetter interface {
	SetSurfaceLayer(layerID uint32) error
}

// Backend is a platform codec implementation.
type Backend interface {
	// Name is a short identifier ("mediafoundation", "videotoolbox",
	// "vaapi", "v4l2", "fake").
	Name() string
	// Probe lists what the backend can do on this machine. It may be
	// slow the first time; Install bounds the wait.
	Probe() ([]Capability, error)
	// NewDecoder opens a decoder; cap is the capability Probe returned
	// that the registry chose.
	NewDecoder(cap Capability, c DecoderConfig) (Decoder, error)
	// NewEncoder opens an encoder for cap (Configure is called next).
	NewEncoder(cap Capability) (video.Encoder, error)
}

// Policy selects which kinds of platform backends may be used (browser
// prefs; the environment variable BROWSER_HWCODEC=off|hardware|software
// overrides). Pure-Go backends (AccelGo) are always allowed.
type Policy struct {
	DisableHardware   bool
	DisableOSSoftware bool
}

type entry struct {
	b     Backend
	caps  []Capability
	err   error
	ready bool
	done  chan struct{}
}

var (
	regMu    sync.Mutex
	backends []*entry
	policy   Policy
	envOnce  sync.Once
	envPol   Policy
)

// Register adds a backend. Backends call it from init.
func Register(b Backend) {
	regMu.Lock()
	defer regMu.Unlock()
	for _, e := range backends {
		if e.b.Name() == b.Name() {
			return
		}
	}
	backends = append(backends, &entry{b: b, done: make(chan struct{})})
}

// SetPolicy changes the policy for decoders and encoders created later.
func SetPolicy(p Policy) {
	regMu.Lock()
	policy = p
	regMu.Unlock()
}

func effectivePolicy() Policy {
	envOnce.Do(func() {
		switch strings.ToLower(os.Getenv("BROWSER_HWCODEC")) {
		case "off", "0", "none":
			envPol = Policy{DisableHardware: true, DisableOSSoftware: true}
		case "hardware":
			envPol = Policy{DisableOSSoftware: true}
		case "software":
			envPol = Policy{DisableHardware: true}
		}
	})
	regMu.Lock()
	p := policy
	regMu.Unlock()
	p.DisableHardware = p.DisableHardware || envPol.DisableHardware
	p.DisableOSSoftware = p.DisableOSSoftware || envPol.DisableOSSoftware
	return p
}

// ProbeTimeout bounds how long Install waits for one backend's Probe.
var ProbeTimeout = 300 * time.Millisecond

// probe runs (or waits for) a backend's Probe, at most wait long (wait < 0:
// no limit). It returns whether the result is ready.
func (e *entry) probe(wait time.Duration) bool {
	regMu.Lock()
	if e.ready {
		regMu.Unlock()
		return true
	}
	started := e.caps != nil || e.err != nil
	if !started {
		e.caps = []Capability{} // mark as started
		go func() {
			var caps []Capability
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("hw: %s probe panicked: %v", e.b.Name(), r)
					}
				}()
				caps, err = e.b.Probe()
			}()
			regMu.Lock()
			e.caps, e.err, e.ready = caps, err, true
			regMu.Unlock()
			close(e.done)
		}()
	}
	regMu.Unlock()
	if wait < 0 {
		<-e.done
		return true
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-e.done:
		return true
	case <-t.C:
		return false
	}
}

// candidate is a backend capability matching a request.
type candidate struct {
	b   Backend
	cap Capability
}

// Capabilities returns the capabilities of every backend whose probe has
// completed (waiting up to ProbeTimeout for each), filtered by the policy;
// after FreezeCaps, the media helper's backends report the frozen ones.
func Capabilities() []Capability {
	var out []Capability
	for _, c := range candidatesFor("", false, true, true) {
		out = append(out, c.cap)
	}
	for _, c := range candidatesFor("", true, true, true) {
		out = append(out, c.cap)
	}
	return out
}

// candidates lists matching capabilities, hardware first. codec "" = all.
func candidates(codec string, encode bool, wait bool) []candidate {
	return candidatesFor(codec, encode, wait, false)
}

// candidatesFor is candidates; answers: for capability answers (the codec
// registries, Capabilities), where frozen backends report their frozen
// capabilities (FreezeCaps) instead of the live probe.
func candidatesFor(codec string, encode, wait, answers bool) []candidate {
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	regMu.Unlock()
	pol := effectivePolicy()
	var out []candidate
	for _, e := range list {
		caps, ok := []Capability(nil), false
		if answers {
			caps, ok = answerCaps(e)
		}
		if !ok {
			w := time.Duration(0)
			if wait {
				w = ProbeTimeout
				if codec != "" {
					w = openProbeWait(e.b) // an open: wait for slow first probes (ProbeWaiter)
				}
			}
			if !e.probe(w) {
				continue
			}
			var err error
			regMu.Lock()
			caps, err = e.caps, e.err
			regMu.Unlock()
			if err != nil {
				continue
			}
		}
		for _, c := range caps {
			if c.Encode != encode || (codec != "" && c.Codec != codec) {
				continue
			}
			if (c.Accel == AccelHardware && pol.DisableHardware) ||
				(c.Accel != AccelHardware && c.Accel != AccelGo && pol.DisableOSSoftware) {
				continue
			}
			out = append(out, candidate{e.b, c})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return accelRank(out[i].cap.Accel) < accelRank(out[j].cap.Accel)
	})
	return out
}

// accelRank orders candidates: hardware, then OS software (and unknown),
// then pure Go.
func accelRank(a Accel) int {
	switch a {
	case AccelHardware:
		return 0
	case AccelGo:
		return 2
	}
	return 1
}

// Describe returns a human-readable summary of the backends and their
// capabilities (for about: pages and logs).
func Describe() string {
	regMu.Lock()
	list := append([]*entry(nil), backends...)
	regMu.Unlock()
	var sb strings.Builder
	for _, e := range list {
		e.probe(ProbeTimeout)
		regMu.Lock()
		caps, err, ready := e.caps, e.err, e.ready
		regMu.Unlock()
		fmt.Fprintf(&sb, "%s:", e.b.Name())
		switch {
		case !ready:
			sb.WriteString(" probing\n")
			continue
		case err != nil:
			fmt.Fprintf(&sb, " unavailable (%v)\n", err)
			continue
		}
		sb.WriteString("\n")
		for _, c := range caps {
			dir := "decode"
			if c.Encode {
				dir = "encode"
			}
			fmt.Fprintf(&sb, "  %s %s %s profiles=%v max=%dx%d", c.Codec, dir, c.Accel, c.Profiles, c.MaxWidth, c.MaxHeight)
			if c.MinWidth > 0 || c.MinHeight > 0 {
				fmt.Fprintf(&sb, " min=%dx%d", c.MinWidth, c.MinHeight)
			}
			sb.WriteString("\n")
		}
	}
	return sb.String()
}
