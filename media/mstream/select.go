package mstream

import "math"

// SelectSettings runs the getUserMedia selection algorithm over the
// devices of kind: it picks a device, a native format (video) or audio
// processing configuration, and the track settings, as Chromium does
// (media_stream_constraints_util_{video_device,audio}.cc):
//
//   - every (device, format, resize mode) for video, and every (device,
//     processing configuration) for audio, is a candidate;
//   - candidates that violate a mandatory (exact/min/max) value of the
//     basic set are dropped; the error names the constraint of the
//     candidate that got furthest;
//   - advanced sets are applied in order: a set that some candidate
//     satisfies narrows those candidates, a set nobody satisfies is
//     skipped (compared lexicographically);
//   - the remaining candidates are ranked by the spec's fitness distance
//     of the basic set's ideal values, then by how close the native mode
//     is to the ideal (or to 640x480 at 30 fps), then resize mode "none"
//     first, then device order.
//
// A crop-and-scale video track gets the point of its resolution set
// closest to the ideal size (Chromium's ResolutionSet rules), truncated
// to whole pixels.
func SelectSettings(devs []Device, kind Kind, c Constraints) (Selection, *OverconstrainedError) {
	if kind == Audio {
		return selectAudio(devs, c, false)
	}
	return selectVideo(devs, c)
}

// ---------------------------------------------------------------- video

type vcand struct {
	dev    int
	format Format
	mode   string
	rs     resSet
	fpsLo  float64
	fpsHi  float64
	advBad []bool
}

// video check order (failure "progress": a candidate that failed later
// in this order names the error).
var videoChecks = []string{"deviceId", "groupId", "facingMode", "resizeMode", "width", "height", "aspectRatio", "frameRate"}

// applyVideoSet narrows c by the mandatory values of cs; it returns the
// index of the failed check, or -1.
func applyVideoSet(d *Device, c *vcand, cs ConstraintSet) int {
	if k, ok := cs["deviceId"]; ok && !k.strAllows(d.ID) {
		return 0
	}
	if k, ok := cs["groupId"]; ok && !k.strAllows(d.GroupID) {
		return 1
	}
	if k, ok := cs["facingMode"]; ok && !k.strAllows(d.Facing) {
		return 2
	}
	if k, ok := cs["resizeMode"]; ok && !k.strAllows(c.mode) {
		return 3
	}
	rs := c.rs
	if k, ok := cs["width"]; ok {
		lo, hi := k.numRange()
		rs.minW, rs.maxW = math.Max(rs.minW, lo), math.Min(rs.maxW, hi)
		if !(rs.minW <= rs.maxW) {
			return 4
		}
	}
	if k, ok := cs["height"]; ok {
		lo, hi := k.numRange()
		rs.minH, rs.maxH = math.Max(rs.minH, lo), math.Min(rs.maxH, hi)
		if !(rs.minH <= rs.maxH) {
			return 5
		}
	}
	if k, ok := cs["aspectRatio"]; ok {
		lo, hi := k.numRange()
		rs.minAR, rs.maxAR = math.Max(rs.minAR, lo), math.Min(rs.maxAR, hi)
		if !(rs.minAR <= rs.maxAR) || rs.maxAR <= 0 {
			return 6
		}
	}
	if rs.empty() {
		if _, ok := cs["aspectRatio"]; ok {
			return 6
		}
		if _, ok := cs["height"]; ok {
			return 5
		}
		return 4
	}
	lo, hi := c.fpsLo, c.fpsHi
	if k, ok := cs["frameRate"]; ok {
		l, h := k.numRange()
		lo, hi = math.Max(lo, l), math.Min(hi, h)
		if !(lo <= hi) || hi <= 0 {
			return 7
		}
	}
	c.rs, c.fpsLo, c.fpsHi = rs, lo, hi
	return -1
}

type ranked struct {
	sel     Selection
	adv     []bool
	fitness float64
	native  float64
	pref    int // 0 preferred (resize none)
	def     float64
	order   int
}

func (a *ranked) better(b *ranked) bool {
	for i := range a.adv {
		if a.adv[i] != b.adv[i] {
			return !a.adv[i]
		}
	}
	if d := a.fitness - b.fitness; math.Abs(d) > 1e-9 {
		return d < 0
	}
	if d := a.native - b.native; math.Abs(d) > 1e-9 {
		return d < 0
	}
	if a.pref != b.pref {
		return a.pref < b.pref
	}
	if d := a.def - b.def; math.Abs(d) > 1e-9 {
		return d < 0
	}
	return a.order < b.order
}

func selectVideo(devs []Device, c Constraints) (Selection, *OverconstrainedError) {
	advanced := make([]ConstraintSet, len(c.Advanced))
	for i, s := range c.Advanced {
		advanced[i] = asExact(s)
	}
	var cands []vcand
	failAt, failName := -1, "deviceId"
	order := 0
	for di := range devs {
		d := &devs[di]
		if d.Kind != Video {
			continue
		}
		formats := d.Formats
		if len(formats) == 0 {
			formats = []Format{DefaultFormat}
		}
		for _, f := range formats {
			if f.Width <= 0 || f.Height <= 0 {
				continue
			}
			fps := f.FPS
			if fps <= 0 {
				fps = DefaultFormat.FPS
			}
			for _, mode := range []string{ResizeNone, ResizeCropAndScale} {
				vc := vcand{dev: di, format: Format{f.Width, f.Height, fps}, mode: mode, fpsLo: 0, fpsHi: fps}
				if mode == ResizeNone {
					w, h := float64(f.Width), float64(f.Height)
					vc.rs = resSet{minW: w, maxW: w, minH: h, maxH: h, minAR: 0, maxAR: math.Inf(1)}
				} else {
					vc.rs = fullResSet(float64(f.Width), float64(f.Height))
				}
				if fi := applyVideoSet(d, &vc, c.Basic); fi >= 0 {
					if fi > failAt {
						failAt, failName = fi, videoChecks[fi]
					}
					continue
				}
				vc.advBad = make([]bool, len(advanced))
				for i, s := range advanced {
					t := vc
					if applyVideoSet(d, &t, s) >= 0 {
						vc.advBad[i] = true
						continue
					}
					vc.rs, vc.fpsLo, vc.fpsHi = t.rs, t.fpsLo, t.fpsHi
				}
				cands = append(cands, vc)
				order++
			}
		}
	}
	if len(cands) == 0 {
		return Selection{}, overconstrained(failName)
	}
	var best *ranked
	for i, vc := range cands {
		r := rankVideo(devs, vc, c.Basic, i)
		if best == nil || r.better(best) {
			best = r
		}
	}
	return best.sel, nil
}

// videoPoint computes the adapter settings and track settings of a
// candidate.
func videoPoint(vc vcand, basic ConstraintSet) (AdapterSettings, Settings) {
	f := vc.format
	var ad AdapterSettings
	if vc.mode == ResizeCropAndScale {
		p := vc.rs.selectClosestPointToIdeal(basic, float64(f.Width), float64(f.Height))
		tw, th := floorDim(p.w), floorDim(p.h)
		minAR := math.Max(vc.rs.minAR, vc.rs.minW/vc.rs.maxH)
		maxAR := math.Min(vc.rs.maxAR, vc.rs.maxW/vc.rs.minH)
		if ta := float64(tw) / float64(th); ta > 0 {
			maxAR = math.Max(maxAR, ta)
			minAR = math.Min(minAR, ta)
		}
		ad = AdapterSettings{TargetWidth: tw, TargetHeight: th, MinAspect: minAR, MaxAspect: maxAR}
	}
	fps := vc.fpsHi
	if v, ok := basic["frameRate"].idealNum(); ok {
		fps = math.Max(vc.fpsLo, math.Min(vc.fpsHi, v))
	}
	if fps < f.FPS-1e-9 {
		ad.MaxFPS = fps
	}
	w, h := ad.DesiredSize(f.Width, f.Height)
	s := Settings{Width: w, Height: h, AspectRatio: float64(w) / float64(h), FrameRate: fps, ResizeMode: vc.mode}
	return ad, s
}

func rankVideo(devs []Device, vc vcand, basic ConstraintSet, order int) *ranked {
	d := devs[vc.dev]
	ad, s := videoPoint(vc, basic)
	s.DeviceID, s.GroupID, s.FacingMode = d.ID, d.GroupID, d.Facing
	fit := basic["deviceId"].strFitness(d.ID) + basic["groupId"].strFitness(d.GroupID) +
		basic["facingMode"].strFitness(d.Facing) + basic["resizeMode"].strFitness(vc.mode)
	if v, ok := positiveIdeal(basic, "width"); ok {
		fit += numFitness(float64(s.Width), v)
	}
	if v, ok := positiveIdeal(basic, "height"); ok {
		fit += numFitness(float64(s.Height), v)
	}
	if v, ok := positiveIdeal(basic, "aspectRatio"); ok {
		fit += numFitness(s.AspectRatio, v)
	}
	if v, ok := basic["frameRate"].idealNum(); ok {
		fit += numFitness(s.FrameRate, v)
	}
	// prefer native modes that need no scaling or decimation for the
	// chosen settings, then (no ideals) modes close to 640x480 at 30 fps
	f := vc.format
	nat := numFitness(float64(f.Width), float64(s.Width)) + numFitness(float64(f.Height), float64(s.Height)) +
		numFitness(f.FPS, s.FrameRate)
	def := numFitness(float64(f.Width), float64(DefaultFormat.Width)) + numFitness(float64(f.Height), float64(DefaultFormat.Height)) +
		numFitness(f.FPS, DefaultFormat.FPS)
	pref := 0
	if vc.mode != ResizeNone {
		pref = 1
	}
	return &ranked{
		sel: Selection{Device: d, Format: f, Settings: s, Adapter: ad},
		adv: vc.advBad, fitness: fit, native: nat, pref: pref, def: def, order: order,
	}
}

func positiveIdeal(cs ConstraintSet, name string) (float64, bool) {
	v, ok := cs[name].idealNum()
	if !ok || v <= 0 {
		return 0, false
	}
	return v, true
}

// SelectTrackSettings re-runs video selection for one more track (clone
// or applyConstraints) of an open source whose native format is f: the
// device and format are fixed, only the resize mode, target size and
// frame rate are chosen.
func SelectTrackSettings(d Device, f Format, c Constraints) (Selection, *OverconstrainedError) {
	d.Formats = []Format{f}
	d.Kind = Video
	return selectVideo([]Device{d}, c)
}

// ---------------------------------------------------------------- audio

type acand struct {
	dev        int
	processing bool
	ec         bool
	ecMode     string // "remote-only" or ""
	agc, ns    bool
	rate, ch   int
	latency    float64
	advBad     []bool
}

var audioChecks = []string{"deviceId", "groupId", "echoCancellation", "autoGainControl", "noiseSuppression",
	"voiceIsolation", "sampleRate", "sampleSize", "channelCount", "latency"}

func numAllows(cs ConstraintSet, name string, v float64) bool {
	k, ok := cs[name]
	if !ok {
		return true
	}
	lo, hi := k.numRange()
	return v >= lo && v <= hi
}

func ecAllows(k Constraint, ec bool, mode string) bool {
	if k.ExactBool != nil && (*k.ExactBool != ec || mode != "") {
		return false
	}
	if len(k.Exact) > 0 && !k.strAllows(mode) {
		return false
	}
	return true
}

func applyAudioSet(d *Device, a *acand, cs ConstraintSet) int {
	if k, ok := cs["deviceId"]; ok && !k.strAllows(d.ID) {
		return 0
	}
	if k, ok := cs["groupId"]; ok && !k.strAllows(d.GroupID) {
		return 1
	}
	if k, ok := cs["echoCancellation"]; ok && !ecAllows(k, a.ec, a.ecMode) {
		return 2
	}
	if k, ok := cs["autoGainControl"]; ok && !k.boolAllows(a.agc) {
		return 3
	}
	if k, ok := cs["noiseSuppression"]; ok && !k.boolAllows(a.ns) {
		return 4
	}
	if k, ok := cs["voiceIsolation"]; ok && !k.boolAllows(false) {
		return 5
	}
	if !numAllows(cs, "sampleRate", float64(a.rate)) {
		return 6
	}
	if !numAllows(cs, "sampleSize", DefaultSampleSize) {
		return 7
	}
	if !numAllows(cs, "channelCount", float64(a.ch)) {
		return 8
	}
	if !numAllows(cs, "latency", a.latency) {
		return 9
	}
	return -1
}

func audioCandidates(d *Device, di int) []acand {
	rate, ch := d.SampleRate, d.Channels
	if rate <= 0 {
		rate = defaultNativeRate
	}
	if ch <= 0 {
		ch = defaultNativeChannels
	}
	lat := d.Latency
	if lat <= 0 {
		lat = DefaultAudioLatency
	}
	var out []acand
	if !d.NoProcessing {
		maxCh := max(1, min(MaxProcessedChannels, ch))
		for _, ec := range []struct {
			on   bool
			mode string
		}{{true, ""}, {false, ""}, {true, "remote-only"}} {
			for _, agc := range []bool{true, false} {
				for _, ns := range []bool{true, false} {
					if !ec.on && !agc && !ns {
						continue // no processing: the native path below
					}
					for n := 1; n <= maxCh; n++ {
						out = append(out, acand{dev: di, processing: true, ec: ec.on, ecMode: ec.mode, agc: agc, ns: ns,
							rate: ProcessedSampleRate, ch: n, latency: lat})
					}
				}
			}
		}
	}
	out = append(out, acand{dev: di, rate: rate, ch: ch, latency: lat})
	return out
}

func selectAudio(devs []Device, c Constraints, _ bool) (Selection, *OverconstrainedError) {
	advanced := make([]ConstraintSet, len(c.Advanced))
	for i, s := range c.Advanced {
		advanced[i] = asExact(s)
	}
	failAt, failName := -1, "deviceId"
	var best *ranked
	order := 0
	for di := range devs {
		d := &devs[di]
		if d.Kind != Audio {
			continue
		}
		for _, a := range audioCandidates(d, di) {
			if fi := applyAudioSet(d, &a, c.Basic); fi >= 0 {
				if fi > failAt {
					failAt, failName = fi, audioChecks[fi]
				}
				continue
			}
			a.advBad = make([]bool, len(advanced))
			for i, s := range advanced {
				if applyAudioSet(d, &a, s) >= 0 {
					a.advBad[i] = true
				}
			}
			r := rankAudio(d, a, c.Basic, order)
			order++
			if best == nil || r.better(best) {
				best = r
			}
		}
	}
	if best == nil {
		return Selection{}, overconstrained(failName)
	}
	return best.sel, nil
}

func audioSettings(d *Device, a acand) Settings {
	return Settings{DeviceID: d.ID, GroupID: d.GroupID, SampleRate: a.rate, SampleSize: DefaultSampleSize,
		ChannelCount: a.ch, EchoCancellation: a.ec, EchoCancellationMode: a.ecMode, AutoGainControl: a.agc,
		NoiseSuppression: a.ns, Latency: a.latency}
}

func rankAudio(d *Device, a acand, basic ConstraintSet, order int) *ranked {
	s := audioSettings(d, a)
	fit := basic["deviceId"].strFitness(d.ID) + basic["groupId"].strFitness(d.GroupID)
	if k, ok := basic["echoCancellation"]; ok {
		fit += k.boolFitness(a.ec)
		if len(k.Ideal) > 0 {
			fit += k.strFitness(a.ecMode)
		}
	}
	fit += basic["autoGainControl"].boolFitness(a.agc) + basic["noiseSuppression"].boolFitness(a.ns)
	for _, p := range []struct {
		name string
		v    float64
	}{{"sampleRate", float64(a.rate)}, {"sampleSize", DefaultSampleSize}, {"channelCount", float64(a.ch)}, {"latency", a.latency}} {
		if v, ok := basic[p.name].idealNum(); ok {
			fit += numFitness(p.v, v)
		}
	}
	if k, ok := basic["suppressLocalAudioPlayback"]; ok {
		v := false
		if k.ExactBool != nil {
			v = *k.ExactBool
		} else if k.IdealBool != nil {
			v = *k.IdealBool
		}
		s.SuppressLocalAudioPlayback = &v
	}
	// defaults: echo cancellation on; gain control and noise suppression
	// follow echo cancellation; processed audio is mono
	def := 0.0
	if !a.ec || a.ecMode != "" {
		def++
	}
	if a.agc != a.ec {
		def++
	}
	if a.ns != a.ec {
		def++
	}
	if a.processing && a.ch != 1 {
		def++
	}
	return &ranked{sel: Selection{Device: *d, Settings: s, Processing: a.processing},
		adv: a.advBad, fitness: fit, native: def, order: order}
}

// CheckAudioSettings implements applyConstraints for an audio track: the
// source cannot be reconfigured, so the current settings must satisfy
// every mandatory value of the basic set (ideals and advanced sets are
// ignored, as in Chromium).
func CheckAudioSettings(s Settings, c Constraints) *OverconstrainedError {
	d := Device{ID: s.DeviceID, GroupID: s.GroupID, Kind: Audio}
	a := acand{ec: s.EchoCancellation, ecMode: s.EchoCancellationMode, agc: s.AutoGainControl, ns: s.NoiseSuppression,
		rate: s.SampleRate, ch: s.ChannelCount, latency: s.Latency}
	if fi := applyAudioSet(&d, &a, c.Basic); fi >= 0 {
		return overconstrained(audioChecks[fi])
	}
	return nil
}

// UnsupportedMandatory returns the name of a mandatory constraint that
// getUserMedia rejects with a TypeError (pan, tilt, zoom), or "".
func UnsupportedMandatory(c Constraints) string {
	for _, n := range []string{"pan", "tilt", "zoom"} {
		if k, ok := c.Basic[n]; ok && k.hasRequired() {
			return n
		}
	}
	return ""
}
